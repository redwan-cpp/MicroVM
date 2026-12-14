// Package sandboxrun runs one command in the sandbox through sandboxd and
// collects what happened: the shared core of the agent front ends
// (`sandboxctl mcp`, `sandboxctl ask`). It is an ordinary client of the
// daemon's socket, like `sandboxctl run`: every daemon limit applies, and
// the daemon records the caller's real UID with every run.
//
// What it returns is the daemon's own verdict (the outcome, the exit
// code, the timings, measured and judged on the host), never anything the
// guest claims. The output is collected up to a cap per stream, as bytes:
// cleaning it for display is the caller's job (internal/agenttool does it
// with internal/textsafe).
package sandboxrun

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/redwan-cpp/MicroVM/internal/agent"
	daemonv1 "github.com/redwan-cpp/MicroVM/internal/gen/sandbox/daemon/v1"
)

const (
	// SocketEnv names the environment variable that picks the socket
	// (the same one sandboxctl reads).
	SocketEnv = "SANDBOXD_SOCKET"
	// JailerSocket is the jailer-mode daemon's socket (ADR-0006).
	JailerSocket = "/run/sandboxd/sandboxd.sock"

	// DefaultStreamCap is how much of each stream (stdout, stderr) a
	// Result keeps when Runner.StreamCap is 0: 16 KiB, which is what an
	// agent gets back. The daemon still keeps up to 1 MiB for
	// `sandboxctl logs`.
	DefaultStreamCap = 16 << 10
	// DefaultSlack is how much longer than the command's own timeout a
	// whole run may take when Runner.Slack is 0: waiting for a slot,
	// restoring, mounting and destroying the clone.
	DefaultSlack = 60 * time.Second
	// InfoTimeout bounds the Info call.
	InfoTimeout = 5 * time.Second
	// MaxLabel is the longest client label the daemon accepts (its
	// RunRequest.client rule: printable ASCII, at most 64 bytes).
	MaxLabel = 64
)

// The outcomes, as the daemon judges them (Outcome in the daemon API).
const (
	Exited          = "EXITED"
	TimedOut        = "TIMED_OUT"
	OutputTruncated = "OUTPUT_TRUNCATED"
	Failed          = "FAILED"
)

// Request is one command to run.
type Request struct {
	// Argv is the program and its arguments; there is no shell unless
	// Argv asks for one (["sh", "-c", "..."]).
	Argv []string
	// Stdin is given to the command as its standard input.
	Stdin []byte
	// SizeClass is "small" or "medium"; empty means "small".
	SizeClass string
	// Timeout is the command's wall-clock limit; 0 means the daemon's
	// default (30 s).
	Timeout time.Duration
	// MaxOutputBytes is the daemon's cap on stdout and stderr together;
	// 0 means its default (1 MiB). At the cap the command is stopped
	// (OUTPUT_TRUNCATED).
	MaxOutputBytes uint64

	// Files are written under /work before the command (the daemon's
	// RunRequest.input_files and its limits: at most 16, 128 KiB each,
	// 512 KiB in all, and with Stdin at most 960 KiB).
	Files []File
	// Outputs are read back from /work after the command, if it exited
	// (RunRequest.output_paths, at most 16).
	Outputs []string
	// MaxFileBytes and MaxFilesBytes cap each returned file and all of
	// them; 0 means the daemon's defaults (1 MiB and 4 MiB, also the
	// maximum).
	MaxFileBytes, MaxFilesBytes uint64
}

// File is one input file.
type File struct {
	// Path is relative to /work, for example "data/in.csv".
	Path string
	// Content is its bytes.
	Content []byte
	// Executable makes it mode 0755 instead of 0644.
	Executable bool
}

// The statuses of an output path (FileStatus in the daemon API). All
// but NotCollected are reported by the guest: untrusted.
const (
	FileReturned     = "RETURNED"
	FileTruncated    = "TRUNCATED"
	FileMissing      = "MISSING"
	FileNotRegular   = "NOT_REGULAR"
	FileNotCollected = "NOT_COLLECTED"
	FileError        = "ERROR"
)

// OutputFile is what became of one output path.
type OutputFile struct {
	// Path is the requested path (this Request's copy).
	Path string
	// Status is one of the File* statuses.
	Status string
	// Size is how many bytes came back; ReportedSize the file's size as
	// the guest claims it (for RETURNED and TRUNCATED).
	Size, ReportedSize uint64
	// SHA256 is the daemon's hex SHA-256 of the bytes it passed on.
	SHA256 string
	// Detail is the daemon's reason for NOT_COLLECTED and ERROR; it may
	// quote the guest, so clean it before showing it.
	Detail string
	// AgentError is what the guest's agent said about an ERROR:
	// untrusted text.
	AgentError string
	// Data is the file's bytes, for RETURNED and TRUNCATED only (not
	// cleaned: they are the guest's).
	Data []byte
}

// Timings are the phases of a run that matter to its reader, measured by
// the daemon on the host.
type Timings struct {
	Queued   time.Duration // waiting for a free slot
	Restore  time.Duration // a fresh clone from the snapshot
	PutFiles time.Duration // writing the input files
	Exec     time.Duration // the command itself
	GetFiles time.Duration // reading the output files back
	Destroy  time.Duration // destroying the clone
	Total    time.Duration // from the request's arrival to the end
}

// Result is how one run ended, as the daemon judged it, with the start of
// its output.
type Result struct {
	// RunID names the run (sandboxctl ps RUN_ID, sandboxctl logs RUN_ID).
	RunID string
	// Outcome is Exited, TimedOut, OutputTruncated or Failed.
	Outcome string
	// Exited is true only for Exited; only then do ExitCode and Signal
	// mean anything (ExitCode -1 with Signal set: killed by a signal).
	Exited   bool
	ExitCode int32
	Signal   int32
	// OutputBytes is how much stdout and stderr the host passed on in
	// all (the daemon's count).
	OutputBytes uint64
	// Mode is "rootless" or "jailer": how the clone was confined.
	Mode string
	// Timings are the run's phases.
	Timings Timings
	// Error is the daemon's explanation when Outcome is Failed (it may
	// quote the guest: clean it before showing it).
	Error string

	// Stdout and Stderr are the first StreamCap bytes of each stream, as
	// the command wrote them (not cleaned).
	Stdout, Stderr []byte
	// StdoutBytes and StderrBytes are how many bytes of each arrived in
	// all; more than len(Stdout) means Stdout was cut.
	StdoutBytes, StderrBytes uint64

	// Files has one entry per Request.Outputs, in that order.
	Files []OutputFile
}

// StdoutCut reports whether Stdout holds less than the command wrote.
func (r *Result) StdoutCut() bool { return r.StdoutBytes > uint64(len(r.Stdout)) }

// StderrCut reports whether Stderr holds less than the command wrote.
func (r *Result) StderrCut() bool { return r.StderrBytes > uint64(len(r.Stderr)) }

// Runner runs commands through one daemon connection. Its fields are set
// once, before the first Run; it is then safe for concurrent use.
type Runner struct {
	// Client is the daemon's API (from Dial, or a fake in tests).
	Client daemonv1.SandboxServiceClient
	// Label is sent as RunRequest.client: a self-reported name for
	// `sandboxctl ps` and the audit log, for example "mcp:claude-code"
	// (build it with Label). It must pass the daemon's rule (printable
	// ASCII, at most 64 bytes), or every Run is refused.
	Label string
	// StreamCap is how much of each stream a Result keeps; 0 means
	// DefaultStreamCap.
	StreamCap int
	// Slack is added to a request's timeout to bound the whole call; 0
	// means DefaultSlack.
	Slack time.Duration
}

// Error is Run's error: the run could not be carried out to a result
// (the daemon could not be reached, refused the request, or the call was
// cancelled). RunID is set if the daemon had already named the run.
type Error struct {
	RunID string
	Err   error
}

func (e *Error) Error() string {
	msg := e.Err.Error()
	if st, ok := Status(e.Err); ok {
		msg = fmt.Sprintf("%s (%s)", st.Message(), st.Code())
		if cause := causeOf(e.Err); cause != "" && !strings.Contains(msg, cause) {
			msg = cause + ": " + msg
		}
	}
	if e.RunID != "" {
		return fmt.Sprintf("sandboxrun: run %s: %s", e.RunID, msg)
	}
	return "sandboxrun: " + msg
}

// Unwrap returns the underlying error (a gRPC status, or a context error).
func (e *Error) Unwrap() error { return e.Err }

// Status finds the gRPC status in err, however deeply it is wrapped. It
// differs from status.FromError, which for a wrapped status returns one
// whose message is the whole wrapped text (so a prefix test on it fails,
// and the text can carry what was wrapped around it).
func Status(err error) (*status.Status, bool) {
	var se interface{ GRPCStatus() *status.Status }
	if errors.As(err, &se) {
		if st := se.GRPCStatus(); st != nil {
			return st, true
		}
	}
	return nil, false
}

// causeError marks the reason Run's context ended, wrapped around the
// stream's error.
type causeError struct{ cause, err error }

func (c *causeError) Error() string   { return fmt.Sprintf("%v (%v)", c.cause, c.err) }
func (c *causeError) Unwrap() []error { return []error{c.cause, c.err} }

// causeOf is the context's cause that Run wrapped around err, or "".
func causeOf(err error) string {
	var c *causeError
	if errors.As(err, &c) {
		return c.cause.Error()
	}
	return ""
}

// Run runs req in a fresh clone and waits for its result. A command that
// exits non-zero, times out or fills its output cap is a normal Result,
// and so is a run the daemon reports as FAILED (Outcome Failed, with
// Error). Run returns an *Error only when there is no result at all.
//
// The whole call is bounded by req's timeout (or the daemon's 30 s
// default) plus the Runner's slack, and by ctx: cancelling ctx ends the
// call, and the daemon then stops the run and destroys its clone.
func (r *Runner) Run(ctx context.Context, req Request) (*Result, error) {
	if r.Client == nil {
		return nil, &Error{Err: errors.New("no daemon client")}
	}
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	slack := r.Slack
	if slack <= 0 {
		slack = DefaultSlack
	}
	ctx, cancel := context.WithTimeout(ctx, timeout+slack)
	defer cancel()

	timeoutMS := req.Timeout.Milliseconds()
	if timeoutMS > math.MaxUint32 || timeoutMS < 0 {
		return nil, &Error{Err: fmt.Errorf("timeout %v is out of range", req.Timeout)}
	}
	perFile, allFiles, err := agent.OutputLimits(req.MaxFileBytes, req.MaxFilesBytes)
	if err != nil {
		return nil, &Error{Err: err}
	}
	rr := &daemonv1.RunRequest{
		Argv:                req.Argv,
		Stdin:               req.Stdin,
		SizeClass:           req.SizeClass,
		TimeoutMs:           uint32(timeoutMS),
		MaxOutputBytes:      req.MaxOutputBytes,
		Client:              r.Label,
		OutputPaths:         req.Outputs,
		MaxOutputFileBytes:  req.MaxFileBytes,
		MaxOutputFilesBytes: req.MaxFilesBytes,
	}
	for _, f := range req.Files {
		rr.InputFiles = append(rr.InputFiles, &daemonv1.InputFile{Path: f.Path, Content: f.Content, Executable: f.Executable})
	}
	stream, err := r.Client.Run(ctx, rr)
	if err != nil {
		return nil, &Error{Err: err}
	}
	// The returned files' bytes, by index, kept within the caps asked
	// for (the daemon enforces them; this keeps a Result bounded anyway).
	data := make([][]byte, len(req.Outputs))
	allLeft := allFiles
	capacity := r.StreamCap
	if capacity <= 0 {
		capacity = DefaultStreamCap
	}
	res := &Result{}
	for {
		msg, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return nil, &Error{RunID: res.RunID, Err: errors.New("the daemon ended the run without a result")}
		}
		if err != nil {
			if cause := context.Cause(ctx); cause != nil {
				err = &causeError{cause: cause, err: err}
			}
			return nil, &Error{RunID: res.RunID, Err: err}
		}
		switch ev := msg.GetEvent().(type) {
		case *daemonv1.RunResponse_State:
			if res.RunID == "" {
				res.RunID = ev.State.GetRunId()
			}
		case *daemonv1.RunResponse_Stdout:
			res.Stdout = keep(res.Stdout, ev.Stdout, capacity)
			res.StdoutBytes += uint64(len(ev.Stdout))
		case *daemonv1.RunResponse_Stderr:
			res.Stderr = keep(res.Stderr, ev.Stderr, capacity)
			res.StderrBytes += uint64(len(ev.Stderr))
		case *daemonv1.RunResponse_File:
			i := int(ev.File.GetIndex())
			if i < len(data) {
				room := min(perFile-uint64(len(data[i])), allLeft)
				p := ev.File.GetData()
				p = p[:min(uint64(len(p)), room)]
				data[i] = append(data[i], p...)
				allLeft -= uint64(len(p))
			}
		case *daemonv1.RunResponse_Result:
			fill(res, ev.Result)
			fillFiles(res, req.Outputs, ev.Result.GetFiles(), data)
			return res, nil
		}
	}
}

// keep appends what fits of p to b, up to capacity bytes.
func keep(b, p []byte, capacity int) []byte {
	if room := capacity - len(b); room > 0 {
		b = append(b, p[:min(room, len(p))]...)
	}
	return b
}

// fill copies the daemon's verdict into res.
func fill(res *Result, r *daemonv1.RunResult) {
	if id := r.GetRunId(); id != "" {
		res.RunID = id
	}
	res.Outcome = OutcomeName(r.GetOutcome())
	res.Exited = r.GetOutcome() == daemonv1.Outcome_OUTCOME_EXITED && r.GetExited()
	if res.Exited {
		res.ExitCode, res.Signal = r.GetExitCode(), r.GetSignal()
	}
	res.OutputBytes = r.GetOutputBytes()
	res.Mode = ModeName(r.GetMode())
	res.Error = r.GetError()
	t := r.GetTimings()
	res.Timings = Timings{
		Queued:   micros(t.GetQueuedUs()),
		Restore:  micros(t.GetRestoreUs()),
		PutFiles: micros(t.GetPutFilesUs()),
		Exec:     micros(t.GetExecUs()),
		GetFiles: micros(t.GetGetFilesUs()),
		Destroy:  micros(t.GetDestroyUs()),
		Total:    micros(t.GetTotalUs()),
	}
}

// fillFiles puts the daemon's per-path statuses into res, with the bytes
// that came for each path that was RETURNED or TRUNCATED.
func fillFiles(res *Result, outputs []string, files []*daemonv1.OutputFile, data [][]byte) {
	for i, p := range outputs {
		f := OutputFile{Path: p, Status: FileError, Detail: "the daemon gave no status for it"}
		if i < len(files) {
			g := files[i]
			f = OutputFile{
				Path: p, Status: strings.TrimPrefix(g.GetStatus().String(), "FILE_STATUS_"),
				Size: g.GetSizeBytes(), ReportedSize: g.GetReportedSizeBytes(), SHA256: g.GetSha256(),
				Detail: g.GetDetail(), AgentError: g.GetAgentError(),
			}
			if f.Status == FileReturned || f.Status == FileTruncated {
				f.Data = data[i]
				if f.Data == nil {
					f.Data = []byte{}
				}
			}
		}
		res.Files = append(res.Files, f)
	}
}

// Info asks the daemon to describe itself (its mode, architecture,
// classes and limits), within InfoTimeout.
func (r *Runner) Info(ctx context.Context) (*daemonv1.InfoResponse, error) {
	if r.Client == nil {
		return nil, &Error{Err: errors.New("no daemon client")}
	}
	ctx, cancel := context.WithTimeout(ctx, InfoTimeout)
	defer cancel()
	info, err := r.Client.Info(ctx, &daemonv1.InfoRequest{})
	if err != nil {
		return nil, &Error{Err: err}
	}
	return info, nil
}

// OutcomeName is an outcome's name without its prefix, for example
// "EXITED"; "" for an unspecified one.
func OutcomeName(o daemonv1.Outcome) string {
	if o == daemonv1.Outcome_OUTCOME_UNSPECIFIED {
		return ""
	}
	return strings.TrimPrefix(o.String(), "OUTCOME_")
}

// ModeName is "rootless" or "jailer" ("unspecified" if the daemon did
// not say).
func ModeName(m daemonv1.Mode) string {
	return strings.ToLower(strings.TrimPrefix(m.String(), "MODE_"))
}

// micros turns a count of microseconds into a Duration, capped instead
// of overflowing.
func micros(us uint64) time.Duration {
	const maxUs = uint64(math.MaxInt64 / int64(time.Microsecond))
	return time.Duration(min(us, maxUs)) * time.Microsecond //nolint:gosec // G115: capped to fit in an int64 above
}

// Label builds a client label from a prefix (such as "mcp" or "ask") and
// a free-form name that came from elsewhere (an MCP client's
// clientInfo.name, a model ID): "prefix:name", with every character
// outside [A-Za-z0-9._:-] in either part turned into "-" (runs of them
// into one), and the whole cut to MaxLabel bytes. An empty name becomes
// "unknown". The result always passes the daemon's rule for
// RunRequest.client. It is still only a claim: nothing checks that the
// name is true.
func Label(prefix, name string) string {
	p := reduce(prefix)
	n := reduce(name)
	if n == "" {
		n = "unknown"
	}
	if p == "" {
		return cutLabel(n)
	}
	return cutLabel(p + ":" + n)
}

// reduce keeps [A-Za-z0-9._:-] and turns every other run of characters
// into one "-", trimming "-" at both ends.
func reduce(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range s {
		ok := r < 0x80 && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._:-", r))
		switch {
		case ok:
			b.WriteRune(r)
			dash = r == '-'
		case !dash:
			b.WriteByte('-')
			dash = true
		}
		if b.Len() > MaxLabel { // enough: the rest would be cut anyway
			break
		}
	}
	return strings.Trim(b.String(), "-")
}

// cutLabel cuts s (ASCII only) to MaxLabel bytes.
func cutLabel(s string) string {
	if len(s) > MaxLabel {
		s = strings.TrimRight(s[:MaxLabel], "-")
	}
	return s
}

// SocketPath picks the daemon's socket, as every sandboxctl command
// does: flagValue if set, else $SANDBOXD_SOCKET, else the rootless
// daemon's $XDG_RUNTIME_DIR/sandboxd/sandboxd.sock if it exists, else
// the jailer-mode JailerSocket.
func SocketPath(flagValue string, getenv func(string) string) string {
	if flagValue != "" {
		return flagValue
	}
	if s := getenv(SocketEnv); s != "" {
		return s
	}
	if dir := getenv("XDG_RUNTIME_DIR"); dir != "" {
		rootless := filepath.Join(dir, "sandboxd", "sandboxd.sock")
		if _, err := os.Stat(rootless); err == nil {
			return rootless
		}
	}
	return JailerSocket
}

// Dial opens a connection to the daemon at socket (a Unix socket path).
// It does not wait for the daemon: the first call fails if nobody
// answers. close closes the connection.
func Dial(socket string) (client daemonv1.SandboxServiceClient, closeConn func() error, err error) {
	if _, err := os.Stat(socket); err != nil {
		return nil, nil, fmt.Errorf("sandboxd is not running: no socket at %s (%w)", socket, err)
	}
	cc, err := grpc.NewClient("unix://"+socket,
		grpc.WithTransportCredentials(insecure.NewCredentials()), // a local socket: see ADR-0006
		grpc.WithDisableRetry(),                                  // a retried Run could run a command twice
	)
	if err != nil {
		return nil, nil, fmt.Errorf("sandboxrun: %w", err)
	}
	return daemonv1.NewSandboxServiceClient(cc), cc.Close, nil
}

// Connect is Dial for a daemon that may not run yet: it does not look
// for the socket first. Each call tries to reach the daemon and fails at
// once (Unavailable) while nobody answers; once the daemon is up, the
// next call gets through. Reconnection attempts back off from 100 ms to
// at most 1 s, so a daemon that starts late is found within about a
// second, and a missing one never makes a call wait.
func Connect(socket string) (client daemonv1.SandboxServiceClient, closeConn func() error, err error) {
	cc, err := grpc.NewClient("unix://"+socket,
		grpc.WithTransportCredentials(insecure.NewCredentials()), // a local socket: see ADR-0006
		grpc.WithDisableRetry(),                                  // a retried Run could run a command twice
		grpc.WithConnectParams(grpc.ConnectParams{
			Backoff:           backoff.Config{BaseDelay: 100 * time.Millisecond, Multiplier: 1.6, Jitter: 0.2, MaxDelay: time.Second},
			MinConnectTimeout: 2 * time.Second,
		}),
	)
	if err != nil {
		return nil, nil, fmt.Errorf("sandboxrun: %w", err)
	}
	return daemonv1.NewSandboxServiceClient(cc), cc.Close, nil
}
