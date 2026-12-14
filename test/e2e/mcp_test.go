//go:build e2e

package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/redwan-cpp/MicroVM/internal/audit"
	daemonv1 "github.com/redwan-cpp/MicroVM/internal/gen/sandbox/daemon/v1"
)

// The agent front end, end to end: bin/sandboxctl mcp as a subprocess (as
// Claude Code starts it), talking JSON-RPC on its stdin and stdout, with a
// real daemon and real clones behind it. No model and no API: the test is
// the MCP client.

// mcpClient is a scripted MCP client of one sandboxctl mcp process.
type mcpClient struct {
	t      *testing.T
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	lines  chan string
	stderr *lockedBuf
	waited chan struct{}
}

type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func startMCP(t *testing.T, sandboxctl string, args ...string) *mcpClient {
	t.Helper()
	c := &mcpClient{t: t, lines: make(chan string, 64), stderr: &lockedBuf{}, waited: make(chan struct{})}
	c.cmd = exec.Command(sandboxctl, append([]string{"mcp"}, args...)...) //nolint:gosec // G204: our own binary
	var err error
	if c.stdin, err = c.cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	stdout, err := c.cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	c.cmd.Stderr = c.stderr
	if err := c.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		sc := bufio.NewScanner(stdout)
		sc.Buffer(nil, 4<<20)
		for sc.Scan() {
			c.lines <- sc.Text()
		}
		close(c.lines)
		_ = c.cmd.Wait()
		close(c.waited)
	}()
	t.Cleanup(func() {
		_ = c.stdin.Close()
		select {
		case <-c.waited:
		case <-time.After(30 * time.Second):
			_ = c.cmd.Process.Kill()
			<-c.waited
		}
		t.Logf("sandboxctl mcp's stderr:\n%s", c.stderr.String())
	})
	return c
}

func (c *mcpClient) send(format string, args ...any) {
	c.t.Helper()
	if _, err := fmt.Fprintf(c.stdin, format+"\n", args...); err != nil {
		c.t.Fatal(err)
	}
}

// next reads one stdout line; every line must be a JSON-RPC 2.0 response.
func (c *mcpClient) next(timeout time.Duration) (id string, result json.RawMessage) {
	c.t.Helper()
	select {
	case line, ok := <-c.lines:
		if !ok {
			c.t.Fatalf("sandboxctl mcp's stdout ended")
		}
		var m struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Result  json.RawMessage `json:"result"`
			Error   json.RawMessage `json:"error"`
		}
		if err := json.Unmarshal([]byte(line), &m); err != nil || m.JSONRPC != "2.0" || len(m.ID) == 0 {
			c.t.Fatalf("stdout line is not JSON-RPC: %q", line)
		}
		if m.Error != nil {
			c.t.Fatalf("error response: %s", line)
		}
		return string(m.ID), m.Result
	case <-time.After(timeout):
		c.t.Fatalf("no response within %v", timeout)
	}
	return "", nil
}

// call runs one tools/call and returns its text and isError.
func (c *mcpClient) call(id int, args string, timeout time.Duration) (string, bool) {
	c.t.Helper()
	c.send(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"sandbox_run","arguments":%s}}`, id, args)
	gotID, res := c.next(timeout)
	var r struct {
		Content []struct{ Text string } `json:"content"`
		IsError bool                    `json:"isError"`
	}
	if gotID != fmt.Sprint(id) || json.Unmarshal(res, &r) != nil || len(r.Content) != 1 {
		c.t.Fatalf("tools/call %d: id %s, %s", id, gotID, res)
	}
	return r.Content[0].Text, r.IsError
}

func (c *mcpClient) initialize() {
	c.t.Helper()
	c.send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"e2e client","version":"1"}}}`)
	if id, res := c.next(10 * time.Second); id != "1" || !strings.Contains(string(res), `"protocolVersion":"2025-06-18"`) {
		c.t.Fatalf("initialize: %s %s", id, res)
	}
	c.send(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
}

// exitCode closes stdin and waits for the process.
func (c *mcpClient) end() int {
	c.t.Helper()
	_ = c.stdin.Close()
	select {
	case <-c.waited:
	case <-time.After(30 * time.Second):
		c.t.Fatal("sandboxctl mcp did not exit after its stdin closed")
	}
	for line := range c.lines {
		c.t.Errorf("stdout after the end: %q", line)
	}
	return c.cmd.ProcessState.ExitCode()
}

// heredocJob writes a script with a heredoc and runs it: it prints the
// sum of 1..100 and the SHA-256 of a file it wrote, computed in the VM.
const heredocJob = `cat > /work/sum.sh <<'EOF'
#!/bin/sh
seq 1 100 | awk '{ s += $1 } END { print "sum=" s }'
printf 'hello sandbox' > /work/f.txt
sha256sum /work/f.txt | cut -c1-16
EOF
sh /work/sum.sh; echo "in $(pwd)"`

func TestMCPWithARealDaemon(t *testing.T) {
	a := findArtifacts(t)
	sandboxd, sandboxctl := filepath.Join(a.repo, "bin", "sandboxd"), filepath.Join(a.repo, "bin", "sandboxctl")
	for _, bin := range []string{sandboxd, sandboxctl} {
		if _, err := os.Stat(bin); err != nil {
			t.Skipf("no %s (%v): run make build", bin, err)
		}
	}
	root := newStateRoot(t, a)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	version := buildSmall(ctx, t, a, root)
	socket := filepath.Join(root.Dir(), "d.sock")
	daemon := startProc(t, sandboxd, nil, "serve", "--state-dir", root.Dir(), "--socket", socket, "--firecracker", a.firecracker)
	waitForSocket(t, socket)

	c := startMCP(t, sandboxctl, "--socket", socket)
	c.initialize()
	c.send(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if _, res := c.next(10 * time.Second); !strings.Contains(string(res), `"name":"sandbox_run"`) ||
		!strings.Contains(string(res), `"name":"sandbox_info"`) || !strings.Contains(string(res), "rootless mode") {
		t.Fatalf("tools/list: %s", res)
	}

	// A job written with a heredoc, computed in the VM.
	text, isErr := c.call(3, mustJSON(t, map[string]any{"command": heredocJob}), time.Minute)
	if isErr || !strings.HasPrefix(text, "sandbox_run: EXITED, exit code 0 · run r-") || !strings.Contains(text, "sum=5050\n") ||
		!strings.Contains(text, "0ad0852eeced7b8c\n") || !strings.Contains(text, "in /work\n") || !strings.Contains(text, "rootless mode") {
		t.Errorf("the heredoc job:\n%s", text)
	}
	t.Logf("the heredoc job's result:\n%s", text)

	// What the description promises is there: bash runs the command,
	// Python 3 with its standard library.
	if text, isErr := c.call(8, mustJSON(t, map[string]any{"command": `[[ -n "$BASH_VERSION" ]] && echo "bash $BASH_VERSION"; python3 --version; python3 -c 'import json; print(json.dumps([1, 2]))'`}), time.Minute); isErr ||
		!regexp.MustCompile(`(?m)^bash 5\.`).MatchString(text) || !regexp.MustCompile(`(?m)^Python 3\.14\.`).MatchString(text) ||
		!strings.Contains(text, "[1, 2]\n") {
		t.Errorf("bash and python3: %v\n%s", isErr, text)
	}

	// A command that exits non-zero is a normal result.
	if text, isErr := c.call(4, `{"command":"echo oops >&2; exit 3"}`, time.Minute); isErr ||
		!strings.Contains(text, "EXITED, exit code 3") || !strings.Contains(text, "oops") {
		t.Errorf("exit 3: %v\n%s", isErr, text)
	}

	// Files in and out, as a client sends them: a script and a CSV go
	// in, a JSON report comes back in the result, fenced and labelled.
	filesCall := mustJSON(t, map[string]any{
		"command": "mkdir -p out && python3 analyze.py sales.csv",
		"files": []map[string]any{
			{"path": "analyze.py", "content": analyzeScript},
			{"path": "sales.csv", "content": salesCSV},
		},
		"outputs": []string{"out/report.json", "missing.txt"},
	})
	if text, isErr := c.call(9, filesCall, time.Minute); isErr ||
		!strings.Contains(text, "Files read back from /work. Their contents and statuses are reported by the guest") ||
		!regexp.MustCompile(`<<<file out/report\.json [0-9a-f]{16} \(RETURNED, \d+ bytes\)>>>\n\{"by_region": \{"east": 15\.0, "north": 15\.0, "south": 20\.0\}, "mean": 12\.5, "rows": 4, "total": 50\.0\}\n<<<end file out/report\.json [0-9a-f]{16}>>>`).MatchString(text) ||
		!strings.Contains(text, "[file missing.txt: MISSING]") {
		t.Errorf("files in and out: %v\n%s", isErr, text)
	} else {
		t.Logf("the files job's result:\n%s", text)
	}

	// A timeout: the host stops it.
	if text, isErr := c.call(5, `{"command":"sleep 30","timeout_seconds":1}`, time.Minute); isErr ||
		!strings.Contains(text, "TIMED_OUT after its 1 s limit") {
		t.Errorf("timeout: %v\n%s", isErr, text)
	}

	// A cancel: the call gets no answer and the daemon ends the run (its
	// caller went away) and destroys the clone.
	c.send(`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"sandbox_run","arguments":{"command":"sleep 60","timeout_seconds":60}}}`)
	time.Sleep(2 * time.Second) // it is RUNNING by now
	c.send(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":6,"reason":"e2e"}}`)
	c.send(`{"jsonrpc":"2.0","id":7,"method":"ping"}`)
	if id, _ := c.next(10 * time.Second); id != "7" {
		t.Errorf("after the cancel, the next response is %s, want the ping's (7)", id)
	}

	// The daemon refuses a bad label, before any clone exists.
	cc, err := grpc.NewClient("unix://"+socket, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer cc.Close() //nolint:errcheck // test
	api := daemonv1.NewSandboxServiceClient(cc)
	for _, bad := range []string{"mcp:\tx", "mcp:cläude", strings.Repeat("c", 65)} {
		if _, err := runOne(ctx, api, &daemonv1.RunRequest{Argv: []string{"true"}, Client: bad}); status.Code(err) != codes.InvalidArgument {
			t.Errorf("client %q: %v, want InvalidArgument", bad, err)
		}
	}
	// And sandboxctl run labels its runs "cli".
	ctl := func(args ...string) (int, string) {
		cmd := exec.CommandContext(ctx, sandboxctl, append([]string{"--socket", socket}, args...)...) //nolint:gosec // G204: our own binary
		out, err := cmd.Output()
		var exitErr *exec.ExitError
		if err != nil && !errors.As(err, &exitErr) {
			t.Fatal(err)
		}
		return cmd.ProcessState.ExitCode(), string(out)
	}
	if code, out := ctl("run", "--", "echo", "cli run"); code != 0 || out != "cli run\n" {
		t.Errorf("sandboxctl run: %d %q", code, out)
	}

	// The session ends when its stdin does.
	if code := c.end(); code != 0 {
		t.Errorf("sandboxctl mcp exited %d", code)
	}

	// ps: the real UID first, the claimed label after it.
	uid := os.Getuid()
	waitFor(t, "the cancelled run to end", func() bool { _, out := ctl("ps"); return !strings.Contains(out, "RUNNING") })
	_, ps := ctl("ps", "--all")
	t.Logf("sandboxctl ps --all:\n%s", ps)
	if strings.Count(ps, fmt.Sprintf(`uid %d · via "mcp:e2e-client" (claimed)`, uid)) != 6 ||
		strings.Count(ps, fmt.Sprintf(`uid %d · via "cli" (claimed)`, uid)) != 1 || !strings.Contains(ps, "TIMED_OUT") ||
		!strings.Contains(ps, "FAILED") {
		t.Errorf("ps --all lacks the labels or outcomes:\n%s", ps)
	}

	if code := daemon.stop(t, syscall.SIGTERM); code != 0 {
		t.Errorf("sandboxd exited %d", code)
	}
	// The audit log: seven records in a valid chain, each with the real
	// UID and the claimed label.
	path := audit.Path(root.AuditDir())
	if sum, err := audit.Verify(path); err != nil || sum.Records != 7 {
		t.Errorf("audit chain: %+v, %v; want 7 records", sum, err)
	}
	data, err := os.ReadFile(path) //nolint:gosec // G304: the test's own state folder
	if err != nil {
		t.Fatal(err)
	}
	var labels []string
	for _, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
		var env struct {
			Record audit.Record `json:"record"`
		}
		if err := json.Unmarshal(line, &env); err != nil || env.Record.Run == nil {
			t.Fatalf("audit line %s: %v", line, err)
		}
		if env.Record.Run.CallerUID != uint32(uid) { //nolint:gosec // G115: a UID
			t.Errorf("audit record %s: caller_uid %d", env.Record.Run.RunID, env.Record.Run.CallerUID)
		}
		labels = append(labels, env.Record.Run.ClientClaimed)
	}
	if strings.Join(labels, ",") != "mcp:e2e-client,mcp:e2e-client,mcp:e2e-client,mcp:e2e-client,mcp:e2e-client,mcp:e2e-client,cli" {
		t.Errorf("audit client_claimed: %q", labels)
	}
	checkNothingLeft(t, root, version)
}

// TestMCPAutostart: with no daemon, --autostart starts one, the session
// uses it, and it is stopped when the session ends.
func TestMCPAutostart(t *testing.T) {
	a := findArtifacts(t)
	sandboxctl := filepath.Join(a.repo, "bin", "sandboxctl")
	if _, err := os.Stat(sandboxctl); err != nil {
		t.Skipf("no %s (%v): run make build", sandboxctl, err)
	}
	root := newStateRoot(t, a)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	version := buildSmall(ctx, t, a, root)
	socket := filepath.Join(root.Dir(), "auto.sock")

	c := startMCP(t, sandboxctl, "--autostart", "--socket", socket, "--state-dir", root.Dir())
	c.initialize()
	if text, isErr := c.call(2, `{"command":"echo autostarted"}`, time.Minute); isErr || !strings.Contains(text, "\nautostarted\n") {
		t.Errorf("run: %v\n%s", isErr, text)
	}
	if code := c.end(); code != 0 {
		t.Errorf("sandboxctl mcp exited %d", code)
	}
	if !strings.Contains(c.stderr.String(), "the sandboxd it started has stopped") {
		t.Errorf("stderr does not say the daemon stopped:\n%s", c.stderr.String())
	}
	if _, err := os.Lstat(socket); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the autostarted daemon's socket is still there: %v", err)
	}
	if sum, err := audit.Verify(audit.Path(root.AuditDir())); err != nil || sum.Records != 1 {
		t.Errorf("audit chain: %+v, %v; want 1 record", sum, err)
	}
	checkNothingLeft(t, root, version)
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// waitFor polls cond for up to 20 s.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// TestMCPDroppedSession: the client goes away as a dropped SSH session
// does (ssh -T: no terminal, so no SIGHUP): first nobody reads stdout and
// stderr any more, then stdin ends. sandboxctl mcp must not die of
// SIGPIPE: it ends cleanly, stops the daemon it started (SIGTERM, which
// removes its socket), and the running clone is destroyed.
func TestMCPDroppedSession(t *testing.T) {
	a := findArtifacts(t)
	sandboxctl := filepath.Join(a.repo, "bin", "sandboxctl")
	if _, err := os.Stat(sandboxctl); err != nil {
		t.Skipf("no %s (%v): run make build", sandboxctl, err)
	}
	root := newStateRoot(t, a)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	version := buildSmall(ctx, t, a, root)
	socket := filepath.Join(root.Dir(), "drop.sock")

	cmd := exec.Command(sandboxctl, "mcp", "--autostart", "--socket", socket, "--state-dir", root.Dir()) //nolint:gosec // G204: our own binary
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(waited)
	}()
	t.Cleanup(func() {
		select {
		case <-waited:
		default:
			_ = cmd.Process.Kill()
			<-waited
		}
	})
	go func() { _, _ = io.Copy(io.Discard, stderr) }()
	out := bufio.NewReader(stdout)
	if _, err := fmt.Fprintln(stdin, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","clientInfo":{"name":"dropper"}}}`); err != nil {
		t.Fatal(err)
	}
	if line, err := out.ReadString('\n'); err != nil || !strings.Contains(line, `"id":1`) {
		t.Fatalf("initialize: %q, %v", line, err)
	}
	if _, err := fmt.Fprintln(stdin, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"sandbox_run","arguments":{"command":"sleep 100","timeout_seconds":120}}}`); err != nil {
		t.Fatal(err)
	}
	// Wait until the run's clone exists.
	cc, err := grpc.NewClient("unix://"+socket, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer cc.Close() //nolint:errcheck // test
	api := daemonv1.NewSandboxServiceClient(cc)
	waitFor(t, "the run to be RUNNING", func() bool {
		l, err := api.List(ctx, &daemonv1.ListRequest{})
		return err == nil && len(l.GetRuns()) == 1 && l.GetRuns()[0].GetState() == daemonv1.RunState_RUN_STATE_RUNNING
	})

	// The client goes away: stdout and stderr first, then stdin.
	_ = stdout.Close()
	_ = stderr.Close()
	time.Sleep(200 * time.Millisecond)
	_ = stdin.Close()
	select {
	case <-waited:
	case <-time.After(30 * time.Second):
		t.Fatal("sandboxctl mcp did not exit after its client went away")
	}
	if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); !ok || ws.Signaled() || ws.ExitStatus() != 0 {
		t.Errorf("sandboxctl mcp ended with %v, want exit 0 (not a signal such as SIGPIPE)", cmd.ProcessState)
	}

	// The daemon it started got SIGTERM: it shut down, said so in its own
	// log, and removed its socket.
	logData, err := os.ReadFile(filepath.Join(root.Dir(), "sandboxd-autostart.log")) //nolint:gosec // G304: the test's own state folder
	if err != nil || !strings.Contains(string(logData), "terminated: shutting down") || !strings.Contains(string(logData), "every clone destroyed") {
		t.Errorf("the daemon's log (%v):\n%s", err, logData)
	}
	if info, err := os.Stat(filepath.Join(root.Dir(), "sandboxd-autostart.log")); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the daemon's log: %v, %v; want mode 0600", info, err)
	}
	waitFor(t, "the socket to go", func() bool { _, err := os.Lstat(socket); return errors.Is(err, os.ErrNotExist) })
	waitFor(t, "no sandboxd on this socket", func() bool {
		out, _ := exec.Command("pgrep", "-f", socket).Output() //nolint:gosec // G204: a test's own path
		return len(bytes.TrimSpace(out)) == 0
	})
	// The run was recorded (the caller went away: FAILED) and its clone
	// destroyed.
	if sum, err := audit.Verify(audit.Path(root.AuditDir())); err != nil || sum.Records != 1 {
		t.Errorf("audit chain: %+v, %v; want 1 record", sum, err)
	}
	checkNothingLeft(t, root, version)
}
