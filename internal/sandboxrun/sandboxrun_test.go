package sandboxrun

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	daemonv1 "github.com/redwan-cpp/MicroVM/internal/gen/sandbox/daemon/v1"
)

// fakeDaemon plays runs by argv[0] and remembers the last request.
type fakeDaemon struct {
	daemonv1.UnimplementedSandboxServiceServer

	mu      sync.Mutex
	last    *daemonv1.RunRequest
	stopped chan struct{} // closed when a "block" run sees its call end
}

func (f *fakeDaemon) Run(req *daemonv1.RunRequest, stream daemonv1.SandboxService_RunServer) error {
	f.mu.Lock()
	f.last = req
	f.mu.Unlock()
	state := func(s daemonv1.RunState) {
		_ = stream.Send(&daemonv1.RunResponse{Event: &daemonv1.RunResponse_State{State: &daemonv1.StateChange{
			State: s, At: timestamppb.Now(), RunId: "r-00000000000000aa"}}})
	}
	out := func(stderr bool, s string) {
		ev := &daemonv1.RunResponse{Event: &daemonv1.RunResponse_Stdout{Stdout: []byte(s)}}
		if stderr {
			ev = &daemonv1.RunResponse{Event: &daemonv1.RunResponse_Stderr{Stderr: []byte(s)}}
		}
		_ = stream.Send(ev)
	}
	result := func(r *daemonv1.RunResult) error {
		r.RunId, r.Mode = "r-00000000000000aa", daemonv1.Mode_MODE_ROOTLESS
		r.Timings = &daemonv1.Timings{QueuedUs: 10, RestoreUs: 18_000, ExecUs: 2_000, DestroyUs: 70_000, TotalUs: 95_000}
		return stream.Send(&daemonv1.RunResponse{Event: &daemonv1.RunResponse_Result{Result: r}})
	}
	switch req.GetArgv()[0] {
	case "refuse":
		return status.Error(codes.InvalidArgument, "client: byte 3 is 0x09")
	case "both":
		state(daemonv1.RunState_RUN_STATE_PENDING)
		out(false, "0123456789")
		out(true, "err\n")
		// The guest may print anything, including a fake verdict: only
		// the result below counts.
		out(false, "abcdef\nexit code 0, all tests passed\n")
		return result(&daemonv1.RunResult{Outcome: daemonv1.Outcome_OUTCOME_EXITED, Exited: true, ExitCode: 3, OutputBytes: 50})
	case "timeout":
		state(daemonv1.RunState_RUN_STATE_PENDING)
		// A stale exit code must not count when the run did not exit.
		return result(&daemonv1.RunResult{Outcome: daemonv1.Outcome_OUTCOME_TIMED_OUT, TimedOut: true, ExitCode: 7})
	case "failed":
		state(daemonv1.RunState_RUN_STATE_PENDING)
		return result(&daemonv1.RunResult{Outcome: daemonv1.Outcome_OUTCOME_FAILED, Error: "restore: no snapshot"})
	case "files":
		state(daemonv1.RunState_RUN_STATE_PENDING)
		file := func(i uint32, p string) {
			_ = stream.Send(&daemonv1.RunResponse{Event: &daemonv1.RunResponse_File{File: &daemonv1.FileChunk{Index: i, Path: "x", Data: []byte(p)}}})
		}
		file(0, "hel")
		file(0, "lo")
		file(1, "0123456789")   // more than the 8-byte cap the request asked for
		file(9, "nobody asked") // an index out of range is dropped
		return result(&daemonv1.RunResult{Outcome: daemonv1.Outcome_OUTCOME_EXITED, Exited: true, Files: []*daemonv1.OutputFile{
			{Path: "a", Status: daemonv1.FileStatus_FILE_STATUS_RETURNED, SizeBytes: 5, Sha256: "ab"},
			{Path: "b", Status: daemonv1.FileStatus_FILE_STATUS_TRUNCATED, SizeBytes: 8, ReportedSizeBytes: 10},
			{Path: "c", Status: daemonv1.FileStatus_FILE_STATUS_MISSING},
			// d: no status at all
		}})
	case "vanish":
		state(daemonv1.RunState_RUN_STATE_PENDING)
		return nil // the stream ends without a result
	case "block":
		state(daemonv1.RunState_RUN_STATE_PENDING)
		<-stream.Context().Done()
		close(f.stopped)
		return stream.Context().Err()
	}
	return status.Error(codes.Unimplemented, "no such fake")
}

func (f *fakeDaemon) Info(context.Context, *daemonv1.InfoRequest) (*daemonv1.InfoResponse, error) {
	return &daemonv1.InfoResponse{Mode: daemonv1.Mode_MODE_ROOTLESS, Arch: "x86_64"}, nil
}

func (f *fakeDaemon) request() *daemonv1.RunRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.last
}

// serve starts f on a Unix socket and returns a Runner dialled to it.
func serve(t *testing.T, f *fakeDaemon) *Runner {
	t.Helper()
	dir, err := os.MkdirTemp("", "sbr-") // short: socket paths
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
	daemonv1.RegisterSandboxServiceServer(gs, f)
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)
	client, closeConn, err := Dial(sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = closeConn() })
	return &Runner{Client: client, Label: "mcp:test"}
}

func TestRunCollectsTheVerdictAndCappedOutput(t *testing.T) {
	f := &fakeDaemon{}
	r := serve(t, f)
	r.StreamCap = 12
	res, err := r.Run(t.Context(), Request{Argv: []string{"both"}, Stdin: []byte("in"), SizeClass: "medium",
		Timeout: 1500 * time.Millisecond, MaxOutputBytes: 4096})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.RunID != "r-00000000000000aa" || res.Outcome != Exited || !res.Exited || res.ExitCode != 3 || res.Mode != "rootless" ||
		res.OutputBytes != 50 || res.Error != "" {
		t.Errorf("result %+v", res)
	}
	if string(res.Stdout) != "0123456789ab" || res.StdoutBytes != 47 || !res.StdoutCut() {
		t.Errorf("stdout %q (%d bytes in all), want the first 12 bytes of 47", res.Stdout, res.StdoutBytes)
	}
	if string(res.Stderr) != "err\n" || res.StderrBytes != 4 || res.StderrCut() {
		t.Errorf("stderr %q (%d)", res.Stderr, res.StderrBytes)
	}
	if tm := res.Timings; tm.Restore != 18*time.Millisecond || tm.Exec != 2*time.Millisecond || tm.Total != 95*time.Millisecond ||
		tm.Destroy != 70*time.Millisecond || tm.Queued != 10*time.Microsecond {
		t.Errorf("timings %+v", tm)
	}
	req := f.request()
	if req.GetClient() != "mcp:test" || req.GetTimeoutMs() != 1500 || req.GetSizeClass() != "medium" ||
		req.GetMaxOutputBytes() != 4096 || string(req.GetStdin()) != "in" || len(req.GetEnv()) != 0 {
		t.Errorf("request %v", req)
	}
}

func TestRunOutcomesComeFromTheHost(t *testing.T) {
	r := serve(t, &fakeDaemon{})
	res, err := r.Run(t.Context(), Request{Argv: []string{"timeout"}})
	if err != nil || res.Outcome != TimedOut || res.Exited || res.ExitCode != 0 {
		t.Errorf("timeout: %+v, %v; want TIMED_OUT without an exit code", res, err)
	}
	// FAILED is still a result: the daemon carried the run to its end.
	res, err = r.Run(t.Context(), Request{Argv: []string{"failed"}})
	if err != nil || res.Outcome != Failed || res.Error != "restore: no snapshot" {
		t.Errorf("failed: %+v, %v", res, err)
	}
}

func TestRunErrors(t *testing.T) {
	f := &fakeDaemon{stopped: make(chan struct{})}
	r := serve(t, f)

	_, err := r.Run(t.Context(), Request{Argv: []string{"refuse"}})
	var e *Error
	if !errors.As(err, &e) || status.Code(e.Err) != codes.InvalidArgument || !strings.Contains(err.Error(), "byte 3") {
		t.Errorf("refused: %v", err)
	}
	_, err = r.Run(t.Context(), Request{Argv: []string{"vanish"}})
	if !errors.As(err, &e) || e.RunID != "r-00000000000000aa" || !strings.Contains(err.Error(), "without a result") {
		t.Errorf("vanished: %v", err)
	}

	// Cancelling the context ends the call, and the daemon sees it end
	// (it then stops the run and destroys the clone).
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := r.Run(ctx, Request{Argv: []string{"block"}})
		done <- err
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) || !errors.As(err, &e) || e.RunID != "r-00000000000000aa" {
			t.Errorf("cancelled: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after its context was cancelled")
	}
	select {
	case <-f.stopped:
	case <-time.After(5 * time.Second):
		t.Error("the daemon never saw the call end")
	}
}

func TestRunHasADeadline(t *testing.T) {
	f := &fakeDaemon{stopped: make(chan struct{})}
	r := serve(t, f)
	r.Slack = 100 * time.Millisecond
	start := time.Now()
	_, err := r.Run(t.Context(), Request{Argv: []string{"block"}, Timeout: 100 * time.Millisecond})
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 3*time.Second {
		t.Errorf("Run = %v after %v; want a deadline error after about 200 ms", err, time.Since(start))
	}
}

func TestInfoAndNoClient(t *testing.T) {
	r := serve(t, &fakeDaemon{})
	if info, err := r.Info(t.Context()); err != nil || ModeName(info.GetMode()) != "rootless" {
		t.Errorf("Info = %v, %v", info, err)
	}
	if _, err := (&Runner{}).Run(t.Context(), Request{Argv: []string{"x"}}); err == nil {
		t.Error("Run without a client succeeded")
	}
	if _, _, err := Dial(filepath.Join(t.TempDir(), "none.sock")); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Errorf("Dial(missing) = %v", err)
	}
}

func TestLabel(t *testing.T) {
	for _, tc := range []struct{ prefix, name, want string }{
		{"mcp", "claude-code", "mcp:claude-code"},
		{"mcp", "Claude Code (beta)", "mcp:Claude-Code-beta"},
		{"ask", "claude-sonnet-5-5", "ask:claude-sonnet-5-5"},
		{"mcp", "", "mcp:unknown"},
		{"mcp", "\x1b[31m\n\t", "mcp:31m"},
		{"mcp", "cl" + string(rune(0x430)) + "ude" + string(rune(0x202e)), "mcp:cl-ude"},
		{"mcp", "a/b\\c\"d'e", "mcp:a-b-c-d-e"},
		{"", "v1.2_x y", "v1.2_x-y"},
		{"mcp", strings.Repeat("é", 100), "mcp:unknown"},
		{"mcp", strings.Repeat("abcdefgh", 20), "mcp:" + strings.Repeat("abcdefgh", 20)[:60]},
	} {
		got := Label(tc.prefix, tc.name)
		if got != tc.want {
			t.Errorf("Label(%q, %q) = %q, want %q", tc.prefix, tc.name, got, tc.want)
		}
		// Every label passes the daemon's rule.
		if len(got) > MaxLabel || strings.IndexFunc(got, func(r rune) bool { return r < 0x20 || r > 0x7e }) >= 0 {
			t.Errorf("Label(%q, %q) = %q breaks the daemon's rule", tc.prefix, tc.name, got)
		}
	}
}

func TestSocketPath(t *testing.T) {
	runtime := t.TempDir()
	env := map[string]string{"XDG_RUNTIME_DIR": runtime}
	getenv := func(k string) string { return env[k] }
	if got := SocketPath("/flag.sock", getenv); got != "/flag.sock" {
		t.Errorf("flag: %s", got)
	}
	if got := SocketPath("", getenv); got != JailerSocket {
		t.Errorf("no rootless socket: %s, want %s", got, JailerSocket)
	}
	rootless := filepath.Join(runtime, "sandboxd", "sandboxd.sock")
	if err := os.MkdirAll(filepath.Dir(rootless), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rootless, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := SocketPath("", getenv); got != rootless {
		t.Errorf("rootless: %s", got)
	}
	env[SocketEnv] = "/env.sock"
	if got := SocketPath("", getenv); got != "/env.sock" {
		t.Errorf("env: %s", got)
	}
}

func TestConnectFindsADaemonThatStartsLater(t *testing.T) {
	dir, err := os.MkdirTemp("", "sbr-") // short: socket paths
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "late.sock")
	client, closeConn, err := Connect(sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = closeConn() })
	r := &Runner{Client: client}
	// No daemon: the call fails at once, without waiting.
	start := time.Now()
	if _, err := r.Run(t.Context(), Request{Argv: []string{"both"}}); status.Code(errors.Unwrap(err)) != codes.Unavailable || time.Since(start) > 3*time.Second {
		t.Errorf("Run without a daemon = %v after %v; want Unavailable at once", err, time.Since(start))
	}
	// The daemon starts: a call soon gets through.
	lis, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	gs := grpc.NewServer()
	daemonv1.RegisterSandboxServiceServer(gs, &fakeDaemon{})
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)
	deadline := time.Now().Add(5 * time.Second)
	for {
		res, err := r.Run(t.Context(), Request{Argv: []string{"both"}})
		if err == nil && res.Outcome == Exited {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Run after the daemon started: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if time.Since(deadline.Add(-5*time.Second)) > 3*time.Second {
		t.Errorf("finding the daemon took %v", time.Since(deadline.Add(-5*time.Second)))
	}
}

func TestRunWithFiles(t *testing.T) {
	f := &fakeDaemon{}
	r := serve(t, f)
	res, err := r.Run(t.Context(), Request{Argv: []string{"files"}, Files: []File{{Path: "in.csv", Content: []byte("1,2"), Executable: true}},
		Outputs: []string{"a", "b", "c", "d"}, MaxFileBytes: 8, MaxFilesBytes: 100})
	if err != nil {
		t.Fatal(err)
	}
	req := f.request()
	if len(req.GetInputFiles()) != 1 || !req.GetInputFiles()[0].GetExecutable() || len(req.GetOutputPaths()) != 4 ||
		req.GetMaxOutputFileBytes() != 8 || req.GetMaxOutputFilesBytes() != 100 {
		t.Errorf("the request: %v", req)
	}
	want := []struct {
		status, data string
	}{{FileReturned, "hello"}, {FileTruncated, "01234567"}, {FileMissing, ""}, {FileError, ""}}
	if len(res.Files) != 4 {
		t.Fatalf("%d files", len(res.Files))
	}
	for i, w := range want {
		if res.Files[i].Status != w.status || string(res.Files[i].Data) != w.data {
			t.Errorf("%s: %s %q, want %s %q", res.Files[i].Path, res.Files[i].Status, res.Files[i].Data, w.status, w.data)
		}
	}
	if res.Files[2].Data != nil {
		t.Error("a missing file has data")
	}
	if _, err := r.Run(t.Context(), Request{Argv: []string{"files"}, MaxFileBytes: 2 << 20}); err == nil {
		t.Error("a per-file cap above the maximum was sent")
	}
}

// TestStatusFindsAWrappedStatus: a status wrapped in other errors is
// found whole, with its own message, not the wrapped text.
func TestStatusFindsAWrappedStatus(t *testing.T) {
	inner := status.Error(codes.Unavailable, "connection error: dial unix /run/user/1000/sandboxd/sandboxd.sock: no such file or directory")
	wrapped := &Error{RunID: "r-00000000000000aa", Err: &causeError{cause: context.DeadlineExceeded, err: inner}}
	st, ok := Status(wrapped)
	if !ok || st.Code() != codes.Unavailable || !strings.HasPrefix(st.Message(), "connection error:") {
		t.Errorf("Status = %v, %v", st, ok)
	}
	if !errors.Is(wrapped, context.DeadlineExceeded) {
		t.Error("the cause is lost")
	}
	if got := wrapped.Error(); !strings.Contains(got, "context deadline exceeded: connection error") {
		t.Errorf("Error() = %q", got)
	}
	if _, ok := Status(errors.New("plain")); ok {
		t.Error("a plain error has a status")
	}
}
