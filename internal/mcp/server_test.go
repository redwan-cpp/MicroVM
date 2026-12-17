package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/redwan-cpp/MicroVM/internal/agenttool"
	daemonv1 "github.com/redwan-cpp/MicroVM/internal/gen/sandbox/daemon/v1"
	"github.com/redwan-cpp/MicroVM/internal/sandboxrun"
)

// fakeDaemon plays sh -c commands: "block" waits until its call ends,
// anything else exits 0 and echoes the command. It remembers labels.
type fakeDaemon struct {
	daemonv1.UnimplementedSandboxServiceServer

	hangInfo bool // Info waits until its call ends

	mu        sync.Mutex
	labels    []string
	cancelled int
	running   int
	infoCalls int
}

func (f *fakeDaemon) Run(req *daemonv1.RunRequest, stream daemonv1.SandboxService_RunServer) error {
	f.mu.Lock()
	f.labels = append(f.labels, req.GetClient())
	f.running++
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.running--
		f.mu.Unlock()
	}()
	_ = stream.Send(&daemonv1.RunResponse{Event: &daemonv1.RunResponse_State{State: &daemonv1.StateChange{
		State: daemonv1.RunState_RUN_STATE_PENDING, At: timestamppb.Now(), RunId: "r-00000000000000aa"}}})
	cmd := req.GetArgv()[len(req.GetArgv())-1]
	if cmd == "block" {
		<-stream.Context().Done()
		f.mu.Lock()
		f.cancelled++
		f.mu.Unlock()
		return stream.Context().Err()
	}
	_ = stream.Send(&daemonv1.RunResponse{Event: &daemonv1.RunResponse_Stdout{Stdout: []byte(cmd + "\n")}})
	return stream.Send(&daemonv1.RunResponse{Event: &daemonv1.RunResponse_Result{Result: &daemonv1.RunResult{
		RunId: "r-00000000000000aa", Outcome: daemonv1.Outcome_OUTCOME_EXITED, Exited: true, Mode: daemonv1.Mode_MODE_ROOTLESS,
		Timings: &daemonv1.Timings{RestoreUs: 18000, ExecUs: 1000, TotalUs: 90000}}}})
}

func (f *fakeDaemon) Info(ctx context.Context, _ *daemonv1.InfoRequest) (*daemonv1.InfoResponse, error) {
	f.mu.Lock()
	f.infoCalls++
	f.mu.Unlock()
	if f.hangInfo {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return &daemonv1.InfoResponse{Mode: daemonv1.Mode_MODE_ROOTLESS, Arch: "x86_64", MaxConcurrent: 4,
		Classes: []*daemonv1.ClassInfo{{Name: "small", Vcpus: 1, MemoryMib: 256}}}, nil
}

func (f *fakeDaemon) stats() (labels []string, cancelled, running int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.labels...), f.cancelled, f.running
}

// session is a Server on pipes, with a scripted client.
type session struct {
	t      *testing.T
	in     *io.PipeWriter
	lines  chan string // every line the server wrote
	done   chan error  // Serve's result
	fake   *fakeDaemon
	stderr *bytes.Buffer
}

func newSession(t *testing.T, withDaemon bool) *session {
	t.Helper()
	return newSessionWith(t, withDaemon, &fakeDaemon{})
}

func newSessionWith(t *testing.T, withDaemon bool, fake *fakeDaemon) *session {
	t.Helper()
	runner := &sandboxrun.Runner{}
	if withDaemon {
		dir, err := os.MkdirTemp("", "mcp-") // short: socket paths
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		sock := filepath.Join(dir, "s.sock")
		lis, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		gs := grpc.NewServer()
		daemonv1.RegisterSandboxServiceServer(gs, fake)
		go func() { _ = gs.Serve(lis) }()
		t.Cleanup(gs.Stop)
		client, closeConn, err := sandboxrun.Dial(sock)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = closeConn() })
		runner.Client = client
	}
	return startSession(t, runner, fake)
}

// startSession serves runner on pipes.
func startSession(t *testing.T, runner *sandboxrun.Runner, fake *fakeDaemon) *session {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	s := &session{t: t, in: inW, lines: make(chan string, 100), done: make(chan error, 1), fake: fake, stderr: &bytes.Buffer{}}
	srv := &Server{Runner: runner, Version: "test", Log: log.New(&lockedBuffer{b: s.stderr}, "", 0)}
	go func() {
		s.done <- srv.Serve(t.Context(), inR, outW)
		_ = outW.Close()
	}()
	go func() {
		sc := bufio.NewScanner(outR)
		sc.Buffer(nil, 4<<20)
		for sc.Scan() {
			s.lines <- sc.Text()
		}
		close(s.lines)
	}()
	t.Cleanup(func() { _ = inW.Close() })
	return s
}

type lockedBuffer struct {
	mu sync.Mutex
	b  *bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (s *session) write(line string) {
	s.t.Helper()
	if _, err := io.WriteString(s.in, line+"\n"); err != nil {
		s.t.Fatal(err)
	}
}

// reply is one parsed line of the server's stdout.
type reply struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// next reads the next line and checks that it is one JSON-RPC 2.0
// response: stdout carries nothing else.
func (s *session) next() reply {
	s.t.Helper()
	select {
	case line, ok := <-s.lines:
		if !ok {
			s.t.Fatal("stdout ended")
		}
		var r reply
		dec := json.NewDecoder(strings.NewReader(line))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&r); err != nil || r.JSONRPC != "2.0" || len(r.ID) == 0 || (r.Result == nil) == (r.Error == nil) {
			s.t.Fatalf("stdout line is not a JSON-RPC 2.0 response: %q (%v)", line, err)
		}
		return r
	case <-time.After(10 * time.Second):
		s.t.Fatal("no response within 10 s")
	}
	return reply{}
}

// none checks that nothing more is written for a while.
func (s *session) none(wait time.Duration) {
	s.t.Helper()
	select {
	case line, ok := <-s.lines:
		if ok {
			s.t.Fatalf("unexpected output: %q", line)
		}
	case <-time.After(wait):
	}
}

func (s *session) request(id int, method, params string) {
	s.t.Helper()
	if params == "" {
		params = "{}"
	}
	s.write(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":%q,"params":%s}`, id, method, params))
}

func (s *session) initialize(version string) map[string]any {
	s.t.Helper()
	s.request(1, "initialize", fmt.Sprintf(`{"protocolVersion":%q,"capabilities":{},"clientInfo":{"name":"claude code\u001b[31m","version":"9"}}`, version))
	r := s.next()
	var res map[string]any
	if r.Error != nil || json.Unmarshal(r.Result, &res) != nil {
		s.t.Fatalf("initialize: %+v", r)
	}
	s.write(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	return res
}

// callResult parses a tools/call result.
type callRes struct {
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	IsError bool `json:"isError"`
}

func parseCall(t *testing.T, r reply) callRes {
	t.Helper()
	var c callRes
	if r.Error != nil || json.Unmarshal(r.Result, &c) != nil || len(c.Content) != 1 || c.Content[0].Type != "text" {
		t.Fatalf("tools/call: %+v (%s)", r, r.Result)
	}
	return c
}

func TestInitializeNegotiatesTheVersion(t *testing.T) {
	for client, want := range map[string]string{"2025-06-18": "2025-06-18", "2025-03-26": "2025-03-26", "2024-11-05": "2024-11-05",
		"1999-01-01": LatestVersion, "": LatestVersion} {
		s := newSession(t, false)
		res := s.initialize(client)
		if res["protocolVersion"] != want {
			t.Errorf("client %q: protocolVersion %v, want %s", client, res["protocolVersion"], want)
		}
		caps, _ := res["capabilities"].(map[string]any)
		info, _ := res["serverInfo"].(map[string]any)
		if caps["tools"] == nil || info["name"] != "microvm-sandbox" {
			t.Errorf("initialize result %v", res)
		}
		s.none(50 * time.Millisecond) // notifications/initialized gets no answer
	}
}

func TestToolsListPingAndErrors(t *testing.T) {
	s := newSession(t, true)
	s.initialize(LatestVersion)
	s.request(2, "tools/list", "")
	var list struct {
		Tools []struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			InputSchema json.RawMessage `json:"inputSchema"`
		} `json:"tools"`
	}
	if r := s.next(); r.Error != nil || json.Unmarshal(r.Result, &list) != nil || len(list.Tools) != 2 ||
		list.Tools[0].Name != "sandbox_run" || list.Tools[1].Name != "sandbox_info" ||
		!strings.Contains(list.Tools[0].Description, "rootless mode") || !json.Valid(list.Tools[0].InputSchema) {
		t.Fatalf("tools/list: %+v", list)
	}
	s.request(3, "ping", "")
	if r := s.next(); r.Error != nil || string(r.Result) != "{}" || string(r.ID) != "3" {
		t.Errorf("ping: %+v", r)
	}
	for _, tc := range []struct {
		line string
		code int
		id   string
	}{
		{`{"jsonrpc":"2.0","id":4,"method":"resources/list"}`, -32601, "4"},
		{`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"rm_rf","arguments":{}}}`, -32602, "5"},
		{`{"jsonrpc":"2.0","id":"six","method":"tools/call","params":"nope"}`, -32602, `"six"`},
		{`{"jsonrpc":"2.0","id":7,"method":"initialize","params":[1]}`, -32602, "7"},
		{`{not json`, -32700, "null"},
		{`[{"jsonrpc":"2.0","id":8,"method":"ping"}]`, -32600, "null"},
		{`"a string"`, -32600, "null"},
		{`{"jsonrpc":"1.0","id":9,"method":"ping"}`, -32600, "9"},
		{`{"jsonrpc":"2.0","id":{"x":1},"method":"ping"}`, -32600, "null"},
		{`{"jsonrpc":"2.0","id":10}`, -32600, "10"},
	} {
		s.write(tc.line)
		r := s.next()
		if r.Error == nil || r.Error.Code != tc.code || string(r.ID) != tc.id {
			t.Errorf("%s: %+v, want code %d and id %s", tc.line, r, tc.code, tc.id)
		}
	}
	// Ignored: a response from the client, an unknown notification, a
	// cancel for a request that never ran, blank lines.
	s.write(`{"jsonrpc":"2.0","id":99,"result":{}}`)
	s.write(`{"jsonrpc":"2.0","method":"notifications/whatever","params":{}}`)
	s.write(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":12345}}`)
	s.write(``)
	s.none(100 * time.Millisecond)

	// An oversize message is skipped and answered, and the server goes on.
	s.write(`{"jsonrpc":"2.0","id":11,"method":"ping","params":{"pad":"` + strings.Repeat("x", MaxMessage) + `"}}`)
	if r := s.next(); r.Error == nil || r.Error.Code != -32700 || string(r.ID) != "null" {
		t.Errorf("oversize: %+v", r)
	}
	s.request(12, "ping", "")
	if r := s.next(); string(r.ID) != "12" || r.Error != nil {
		t.Errorf("ping after an oversize message: %+v", r)
	}
}

func TestToolsCall(t *testing.T) {
	s := newSession(t, true)
	s.initialize(LatestVersion)
	s.request(2, "tools/call", `{"name":"sandbox_run","arguments":{"command":"echo 42"}}`)
	c := parseCall(t, s.next())
	text := c.Content[0].Text
	if c.IsError || !strings.HasPrefix(text, "sandbox_run: EXITED, exit code 0 · run r-00000000000000aa · rootless mode") ||
		!strings.Contains(text, "\necho 42\n") {
		t.Errorf("sandbox_run: %+v", c)
	}
	// The label is the client's name, reduced: nothing but [A-Za-z0-9._:-].
	if labels, _, _ := s.fake.stats(); len(labels) != 1 || labels[0] != "mcp:claude-code-31m" {
		t.Errorf("labels %q", labels)
	}
	// A schema-invalid input is an error result, and runs nothing.
	s.request(3, "tools/call", `{"name":"sandbox_run","arguments":{"command":"x","env":{"A":"b"}}}`)
	if c := parseCall(t, s.next()); !c.IsError || !strings.Contains(c.Content[0].Text, "nothing was run") {
		t.Errorf("invalid input: %+v", c)
	}
	s.request(4, "tools/call", `{"name":"sandbox_info"}`)
	if c := parseCall(t, s.next()); c.IsError || !strings.Contains(c.Content[0].Text, "mode: rootless") {
		t.Errorf("sandbox_info: %+v", c)
	}
	s.request(5, "tools/call", `{"name":"sandbox_info","arguments":{"x":1}}`)
	if c := parseCall(t, s.next()); !c.IsError {
		t.Errorf("sandbox_info with arguments: %+v", c)
	}
	if labels, _, _ := s.fake.stats(); len(labels) != 1 {
		t.Errorf("%d runs, want 1", len(labels))
	}
}

func TestConcurrencyBusyAndCancel(t *testing.T) {
	s := newSession(t, true)
	s.initialize(LatestVersion)
	s.request(2, "tools/call", `{"name":"sandbox_run","arguments":{"command":"block"}}`)
	s.write(`{"jsonrpc":"2.0","id":"three","method":"tools/call","params":{"name":"sandbox_run","arguments":{"command":"block"}}}`)
	waitFor(t, func() bool { _, _, running := s.fake.stats(); return running == 2 })
	// The read loop is free: ping answers while two runs block.
	s.request(4, "ping", "")
	if r := s.next(); string(r.ID) != "4" {
		t.Fatalf("ping while busy: %+v", r)
	}
	// A third call is refused at once, not queued.
	s.request(5, "tools/call", `{"name":"sandbox_run","arguments":{"command":"echo never"}}`)
	r := s.next()
	if c := parseCall(t, r); string(r.ID) != "5" || !c.IsError || !strings.HasPrefix(c.Content[0].Text, "busy") {
		t.Errorf("third call: %+v", c)
	}
	// Cancel one: its run ends (the daemon sees the call end) and it gets
	// no response.
	s.write(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":"three","reason":"user"}}`)
	waitFor(t, func() bool { _, cancelled, _ := s.fake.stats(); return cancelled == 1 })
	s.none(200 * time.Millisecond)
	// A slot is free again.
	s.request(6, "tools/call", `{"name":"sandbox_run","arguments":{"command":"echo again"}}`)
	if r := s.next(); string(r.ID) != "6" || parseCall(t, r).IsError {
		t.Errorf("call after the cancel: %+v", r)
	}
	// End of stdin: the other run is cancelled too, and Serve returns.
	_ = s.in.Close()
	select {
	case err := <-s.done:
		if err != nil {
			t.Errorf("Serve = %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Serve did not return after EOF")
	}
	// The daemon sees the second call end too (a moment later: the
	// client side returns first).
	waitFor(t, func() bool { _, cancelled, running := s.fake.stats(); return cancelled == 2 && running == 0 })
	for line := range s.lines {
		t.Errorf("output after EOF: %q", line)
	}
}

func TestNoDaemonStillAnswersAndStdoutStaysPure(t *testing.T) {
	s := newSession(t, false)
	s.initialize(LatestVersion)
	s.request(2, "tools/list", "")
	if r := s.next(); r.Error != nil {
		t.Errorf("tools/list without a daemon: %+v", r)
	}
	s.request(3, "tools/call", `{"name":"sandbox_run","arguments":{"command":"true"}}`)
	if c := parseCall(t, s.next()); !c.IsError || !strings.Contains(c.Content[0].Text, "could not carry out") {
		t.Errorf("sandbox_run without a daemon: %+v", c)
	}
	s.request(4, "tools/call", `{"name":"sandbox_info","arguments":{}}`)
	if c := parseCall(t, s.next()); !c.IsError {
		t.Errorf("sandbox_info without a daemon: %+v", c)
	}
	// (next checked every line above: JSON-RPC only.)
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// brokenWriter fails every write, as stdout does once the client is gone.
type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, errors.New("write |1: broken pipe") }

func TestABrokenStdoutEndsTheSession(t *testing.T) {
	inR, inW := io.Pipe()
	defer inW.Close() //nolint:errcheck // test
	srv := &Server{Runner: &sandboxrun.Runner{}, Version: "test"}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(t.Context(), inR, brokenWriter{}) }()
	// stdin stays open: the failed write alone must end the session.
	go func() { _, _ = io.WriteString(inW, `{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n") }()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Serve = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve went on after stdout broke")
	}
}

func TestAHangingDaemonDoesNotHoldUpTheReadLoop(t *testing.T) {
	s := newSessionWith(t, true, &fakeDaemon{hangInfo: true})
	s.initialize(LatestVersion)
	start := time.Now()
	s.request(2, "tools/list", "")
	s.request(3, "ping", "")
	if r := s.next(); string(r.ID) != "3" || time.Since(start) > time.Second {
		t.Fatalf("ping answered %+v after %v; want it first, within 1 s", r, time.Since(start))
	}
	// tools/list still answers, once Info gives up, without the mode.
	r := s.next()
	if string(r.ID) != "2" || r.Error != nil || !strings.Contains(string(r.Result), "sandbox_run") ||
		strings.Contains(string(r.Result), "rootless mode") {
		t.Errorf("tools/list with a hanging daemon: %+v", r)
	}
}

// TestToolsListOneAtATime: while a hanging daemon holds up one tools/list,
// more of them wait for its answer instead of each asking the daemon in a
// goroutine of its own; past maxListWaiting they are refused at once.
func TestToolsListOneAtATime(t *testing.T) {
	s := newSessionWith(t, true, &fakeDaemon{hangInfo: true})
	s.initialize(LatestVersion)
	for id := 10; id < 10+maxListWaiting+3; id++ {
		s.request(id, "tools/list", "")
	}
	s.request(99, "ping", "")
	// The three over the limit are refused, and ping answers, at once.
	busy := map[string]bool{}
	for range 4 {
		r := s.next()
		switch {
		case string(r.ID) == "99":
		case r.Error != nil && r.Error.Code == codeBusy:
			busy[string(r.ID)] = true
		default:
			t.Fatalf("before the daemon gave up: %+v", r)
		}
	}
	if len(busy) != 3 || !busy[fmt.Sprint(10+maxListWaiting)] || !busy[fmt.Sprint(12+maxListWaiting)] {
		t.Errorf("refused: %v; want the last three", busy)
	}
	// Then every waiting one gets the answer, under its own ID.
	got := map[string]bool{}
	for range maxListWaiting {
		r := s.next()
		if r.Error != nil || !strings.Contains(string(r.Result), "sandbox_run") {
			t.Errorf("tools/list %s: %+v", r.ID, r)
		}
		got[string(r.ID)] = true
	}
	for id := 10; id < 10+maxListWaiting; id++ {
		if !got[fmt.Sprint(id)] {
			t.Errorf("tools/list %d got no answer", id)
		}
	}
	s.fake.mu.Lock()
	calls := s.fake.infoCalls
	s.fake.mu.Unlock()
	if calls != 1 {
		t.Errorf("the daemon was asked %d times; want once", calls)
	}
}

// TestAnUnreachableDaemonIsSaidPlainly: with no daemon behind the socket
// (as sandboxctl mcp connects, lazily), the model reads "sandboxd is not
// running", never gRPC's message with the host's socket path.
func TestAnUnreachableDaemonIsSaidPlainly(t *testing.T) {
	dir, err := os.MkdirTemp("", "mcp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "nobody-here.sock")
	client, closeConn, err := sandboxrun.Connect(sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = closeConn() })
	s := startSession(t, &sandboxrun.Runner{Client: client}, &fakeDaemon{})
	s.initialize(LatestVersion)
	s.request(2, "tools/call", `{"name":"sandbox_run","arguments":{"command":"true"}}`)
	c := parseCall(t, s.next())
	if !c.IsError || !strings.Contains(c.Content[0].Text, "sandboxd is not running") || strings.Contains(c.Content[0].Text, dir) {
		t.Errorf("sandbox_run: %+v", c)
	}
	s.request(3, "tools/call", `{"name":"sandbox_info","arguments":{}}`)
	c = parseCall(t, s.next())
	if !c.IsError || !strings.Contains(c.Content[0].Text, "sandboxd is not running") || strings.Contains(c.Content[0].Text, dir) {
		t.Errorf("sandbox_info: %+v", c)
	}
	// The raw errors, socket path included, are in the server's own log
	// (written before each response, so they are there by now).
	if log := s.stderr.String(); strings.Count(log, sock) < 2 {
		t.Errorf("the server's log lacks the raw errors with the socket path:\n%s", log)
	}
}

// TestTheLargestValidInputPassesTheLineLimit: a tools/call carrying the
// largest valid sandbox_run input, written the longest way JSON allows,
// is read as one line, parsed and run, not skipped as too long.
func TestTheLargestValidInputPassesTheLineLimit(t *testing.T) {
	s := newSession(t, true)
	s.initialize(LatestVersion)
	params := `{"name":"sandbox_run","arguments":` + string(agenttool.MaximalInput()) + `}`
	line := `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":` + params + `}`
	if len(line) > MaxMessage {
		t.Fatalf("the line is %d bytes; MaxMessage is %d", len(line), MaxMessage)
	}
	s.write(line)
	c := parseCall(t, s.next())
	if c.IsError || !strings.HasPrefix(c.Content[0].Text, "sandbox_run: EXITED") {
		t.Errorf("the largest valid input: %+v", c)
	}
}
