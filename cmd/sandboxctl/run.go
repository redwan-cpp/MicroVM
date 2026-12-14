package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/redwan-cpp/MicroVM/internal/agent"
	agentv1 "github.com/redwan-cpp/MicroVM/internal/gen/sandbox/agent/v1"
	daemonv1 "github.com/redwan-cpp/MicroVM/internal/gen/sandbox/daemon/v1"
	"github.com/redwan-cpp/MicroVM/internal/textsafe"
)

const (
	// maxTimeout is the longest --timeout (the agent's ceiling).
	maxTimeout = 10 * time.Minute
	// maxStdin is the most --stdin may send (the daemon's ceiling).
	maxStdin = 1<<20 - 64<<10
	// clientLabel is the label `sandboxctl run` gives its runs
	// (RunRequest.client): self-reported, shown after the caller's UID.
	clientLabel = "cli"
)

// runOptions are the parsed flags of `sandboxctl run`.
type runOptions struct {
	class     string
	timeout   time.Duration
	maxOutput uint64
	env       map[string]string
	stdin     bool
	verbose   bool
	argv      []string
	puts      []putSpec // --put
	gets      []getSpec // --get
	force     bool      // --force: --get may replace a local file
}

// putSpec is one --put LOCAL[:REMOTE].
type putSpec struct{ local, remote string }

// getSpec is one --get REMOTE[:LOCAL].
type getSpec struct{ remote, local string }

// listFlag collects a repeated flag's values.
type listFlag struct{ values *[]string }

func (f listFlag) String() string {
	if f.values == nil {
		return ""
	}
	return strings.Join(*f.values, ",")
}

func (f listFlag) Set(s string) error {
	*f.values = append(*f.values, s)
	return nil
}

// parsePut reads LOCAL[:REMOTE]. The remote name cannot hold a ':', so
// the last ':' splits; without one the remote name is LOCAL's base name.
func parsePut(s string) (putSpec, error) {
	p := putSpec{local: s, remote: filepath.Base(s)}
	if i := strings.LastIndexByte(s, ':'); i >= 0 {
		p.local, p.remote = s[:i], s[i+1:]
	}
	if p.local == "" {
		return p, fmt.Errorf("--put %q: no local file", s)
	}
	if err := agent.CheckPath(p.remote); err != nil {
		return p, fmt.Errorf("--put %q: %w (name it with LOCAL:REMOTE)", s, err)
	}
	return p, nil
}

// parseGet reads REMOTE[:LOCAL]. The remote name cannot hold a ':', so
// the first ':' splits; without one the local file is the remote name's
// base name, in the current folder.
func parseGet(s string) (getSpec, error) {
	g := getSpec{remote: s, local: path.Base(s)}
	if i := strings.IndexByte(s, ':'); i >= 0 {
		g.remote, g.local = s[:i], s[i+1:]
	}
	if err := agent.CheckPath(g.remote); err != nil {
		return g, fmt.Errorf("--get %q: %w", s, err)
	}
	if g.local == "" {
		return g, fmt.Errorf("--get %q: no local file", s)
	}
	return g, nil
}

// envFlag collects repeated --env NAME=VALUE flags.
type envFlag map[string]string

func (f envFlag) String() string { return fmt.Sprint(map[string]string(f)) }

func (f envFlag) Set(s string) error {
	name, value, ok := strings.Cut(s, "=")
	if !ok || name == "" {
		return fmt.Errorf("%q is not NAME=VALUE", s)
	}
	f[name] = value
	return nil
}

// sizeFlag is a byte count: a number with an optional unit, B, KiB, MiB
// or GiB (also K, M, G: always powers of 1024).
type sizeFlag struct{ n *uint64 }

func (f sizeFlag) String() string {
	if f.n == nil {
		return ""
	}
	return strconv.FormatUint(*f.n, 10)
}

func (f sizeFlag) Set(s string) error {
	n, err := parseSize(s)
	if err == nil {
		*f.n = n
	}
	return err
}

// parseSize reads a byte count such as "1MiB", "64KiB" or "4096".
func parseSize(s string) (uint64, error) {
	units := []struct {
		suffix string
		shift  uint
	}{{"GiB", 30}, {"MiB", 20}, {"KiB", 10}, {"G", 30}, {"M", 20}, {"K", 10}, {"B", 0}}
	num, shift := strings.TrimSpace(s), uint(0)
	for _, u := range units {
		if rest, ok := strings.CutSuffix(num, u.suffix); ok {
			num, shift = strings.TrimSpace(rest), u.shift
			break
		}
	}
	n, err := strconv.ParseUint(num, 10, 64)
	if err != nil || n > (1<<63)>>shift {
		return 0, fmt.Errorf("%q is not a size (use for example 4096, 64KiB or 1MiB)", s)
	}
	return n << shift, nil
}

// parseRunFlags reads `sandboxctl run`'s flags and command.
func (c *client) parseRunFlags(args []string) (*runOptions, error) {
	o := &runOptions{env: map[string]string{}}
	flags := flag.NewFlagSet("sandboxctl run", flag.ContinueOnError)
	flags.SetOutput(c.env.stderr)
	flags.Usage = func() {
		c.env.errln("usage: sandboxctl run [flags] -- CMD ARGS...")
		flags.PrintDefaults()
	}
	c.socketFlag(flags)
	flags.StringVar(&o.class, "class", "small", "the size class: small (1 vCPU, 256 MiB) or medium (2 vCPUs, 512 MiB)")
	flags.DurationVar(&o.timeout, "timeout", 30*time.Second, "the command's time limit (at most 10m)")
	o.maxOutput = 1 << 20
	flags.Var(sizeFlag{&o.maxOutput}, "max-output", "the cap on stdout and stderr together, for example 64KiB (at most 16MiB; default 1MiB)")
	flags.Var(envFlag(o.env), "env", "an extra environment variable, NAME=VALUE (repeat it for more)")
	flags.BoolVar(&o.stdin, "stdin", false, "send this program's standard input to the command (at most 960 KiB)")
	flags.BoolVar(&o.verbose, "v", false, "show every state change, the outcome and the timings on stderr")
	var puts, gets []string
	flags.Var(listFlag{&puts}, "put", "copy a local file into /work before the command, LOCAL[:REMOTE] (repeat it; at most 16 files, 128 KiB each, 512 KiB in all)")
	flags.Var(listFlag{&gets}, "get", "copy a file from /work after the command exits, REMOTE[:LOCAL] (repeat it; at most 16; 1 MiB each, 4 MiB in all)")
	flags.BoolVar(&o.force, "force", false, "let --get replace a local file that exists (never through a symbolic link)")
	if err := flags.Parse(args); err != nil {
		return nil, err
	}
	o.argv = flags.Args()
	for _, s := range puts {
		p, err := parsePut(s)
		if err != nil {
			return nil, err
		}
		o.puts = append(o.puts, p)
	}
	locals := map[string]bool{}
	for _, s := range gets {
		g, err := parseGet(s)
		if err != nil {
			return nil, err
		}
		abs, _ := filepath.Abs(g.local)
		if locals[abs] {
			return nil, fmt.Errorf("--get %q: %s is named twice", s, g.local)
		}
		locals[abs] = true
		o.gets = append(o.gets, g)
	}
	switch {
	case len(o.argv) == 0:
		return nil, errors.New("no command given: sandboxctl run [flags] -- CMD ARGS")
	case o.timeout <= 0 || o.timeout > maxTimeout:
		return nil, fmt.Errorf("--timeout %v: it must be more than 0 and at most %v", o.timeout, maxTimeout)
	case o.timeout%time.Millisecond != 0:
		return nil, fmt.Errorf("--timeout %v: use whole milliseconds", o.timeout)
	case o.maxOutput == 0:
		return nil, errors.New("--max-output must be more than 0")
	}
	return o, nil
}

// request turns the options into a RunRequest, reading stdin if asked.
func (o *runOptions) request(stdin io.Reader) (*daemonv1.RunRequest, error) {
	req := &daemonv1.RunRequest{
		Argv:           o.argv,
		Env:            o.env,
		SizeClass:      o.class,
		TimeoutMs:      uint32(o.timeout.Milliseconds()), //nolint:gosec // G115: at most 10 minutes, checked above
		MaxOutputBytes: o.maxOutput,
		Client:         clientLabel,
	}
	if o.stdin {
		data, err := io.ReadAll(io.LimitReader(stdin, maxStdin+1))
		if err != nil {
			return nil, fmt.Errorf("read stdin: %w", err)
		}
		if len(data) > maxStdin {
			return nil, fmt.Errorf("stdin is more than %d bytes (960 KiB), the most a run may get", maxStdin)
		}
		req.Stdin = data
	}
	for _, p := range o.puts {
		data, err := readLocal(p.local)
		if err != nil {
			return nil, err
		}
		req.InputFiles = append(req.InputFiles, &daemonv1.InputFile{Path: p.remote, Content: data})
	}
	for _, g := range o.gets {
		req.OutputPaths = append(req.OutputPaths, g.remote)
	}
	// The daemon's rules, checked here first so a mistake is clear and
	// nothing is sent.
	files := make([]*agentv1.InputFile, len(req.InputFiles))
	for i, f := range req.InputFiles {
		files[i] = &agentv1.InputFile{Path: f.GetPath(), Content: f.GetContent()}
	}
	if err := agent.CheckInputFiles(files); err != nil {
		return nil, fmt.Errorf("--put: %w", err)
	}
	if n := len(req.Stdin) + agent.InputBytes(files); n > agent.MaxRunInput {
		return nil, fmt.Errorf("stdin and the --put files are %d bytes together; a run may get at most %d (960 KiB)", n, agent.MaxRunInput)
	}
	if _, _, err := agent.CheckGetFiles(&agentv1.GetFilesRequest{Paths: req.OutputPaths}); err != nil {
		return nil, fmt.Errorf("--get: %w", err)
	}
	if !o.force {
		for _, g := range o.gets {
			if _, err := os.Lstat(g.local); err == nil {
				return nil, fmt.Errorf("--get: %s exists; use --force to replace it", g.local)
			}
		}
	}
	return req, nil
}

// readLocal reads a --put file: a regular file of at most 128 KiB.
func readLocal(name string) ([]byte, error) {
	f, err := os.Open(name) //nolint:gosec // G304: the user names the file to send
	if err != nil {
		return nil, fmt.Errorf("--put: %w", err)
	}
	defer f.Close() //nolint:errcheck // read only
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("--put: %s is not a regular file", name)
	}
	data, err := io.ReadAll(io.LimitReader(f, agent.MaxInputFileSize+1))
	if err != nil {
		return nil, fmt.Errorf("--put: %w", err)
	}
	if len(data) > agent.MaxInputFileSize {
		return nil, fmt.Errorf("--put: %s is more than %d bytes (128 KiB), the most one file may have", name, agent.MaxInputFileSize)
	}
	return data, nil
}

// received holds the bytes of the files a run returns, by index, within
// the daemon's caps (checked again here: 1 MiB each, 4 MiB in all).
type received struct {
	data [][]byte
	left uint64
}

func newReceived(n int) *received {
	return &received{data: make([][]byte, n), left: agent.DefaultOutputTotalLimit}
}

func (r *received) add(c *daemonv1.FileChunk) {
	i := int(c.GetIndex())
	if i >= len(r.data) {
		return
	}
	room := min(agent.DefaultOutputFileLimit-uint64(len(r.data[i])), r.left)
	p := c.GetData()[:min(uint64(len(c.GetData())), room)]
	r.data[i] = append(r.data[i], p...)
	r.left -= uint64(len(p))
}

// saveFiles writes the returned files to their local names and reports
// every path that did not come back whole on stderr. It returns false if
// a local file could not be written.
func (c *client) saveFiles(o *runOptions, files []*daemonv1.OutputFile, got *received) bool {
	ok := true
	for i, g := range o.gets {
		if i >= len(files) {
			c.env.errf("sandboxctl: --get %s: the daemon gave no status\n", g.remote)
			ok = false
			continue
		}
		f := files[i]
		st := f.GetStatus()
		if st != daemonv1.FileStatus_FILE_STATUS_RETURNED || o.verbose {
			c.env.errf("sandboxctl: --get %s\n", fileLine(f))
		}
		if st != daemonv1.FileStatus_FILE_STATUS_RETURNED && st != daemonv1.FileStatus_FILE_STATUS_TRUNCATED {
			continue
		}
		if err := writeLocal(g.local, got.data[i], o.force); err != nil {
			c.env.errf("sandboxctl: --get %s: %v\n", g.remote, err)
			ok = false
		} else if st == daemonv1.FileStatus_FILE_STATUS_TRUNCATED {
			c.env.errf("sandboxctl: --get %s: saved only the first %d bytes to %s\n", g.remote, len(got.data[i]), g.local)
		}
	}
	return ok
}

// writeLocal creates name with mode 0644 and writes data, never through
// a symbolic link; it replaces an existing file only with force.
func writeLocal(name string, data []byte, force bool) error {
	flags := os.O_WRONLY | os.O_CREATE | syscall.O_NOFOLLOW
	if force {
		flags |= os.O_TRUNC
	} else {
		flags |= os.O_EXCL
	}
	f, err := os.OpenFile(name, flags, 0o644) //nolint:gosec // G302,G304: the user names the file; 0644 as the plan says
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// run is `sandboxctl run`: it streams the command's output and exits with
// its exit code (see the package comment for the others).
func (c *client) run(args []string) int {
	o, err := c.parseRunFlags(args)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		c.env.errln("sandboxctl:", err)
		return exitUsage
	}
	req, err := o.request(c.env.stdin)
	if err != nil {
		c.env.errln("sandboxctl:", err)
		return exitUsage
	}
	api, closeConn, err := c.connect()
	if err != nil {
		c.env.errln(err)
		return exitFailed
	}
	defer closeConn()

	// Ctrl-C ends the call: the daemon then stops the run and destroys
	// its clone.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	stream, err := api.Run(ctx, req)
	if err != nil {
		return c.fail(exitFailed, err)
	}
	var start time.Time
	got := newReceived(len(o.gets))
	for {
		msg, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			c.env.errln("sandboxctl: the daemon ended the run without a result")
			return exitFailed
		}
		if err != nil {
			return c.fail(exitFailed, err)
		}
		switch ev := msg.GetEvent().(type) {
		case *daemonv1.RunResponse_Stdout:
			_, _ = c.env.stdout.Write(ev.Stdout)
		case *daemonv1.RunResponse_Stderr:
			_, _ = c.env.stderr.Write(ev.Stderr)
		case *daemonv1.RunResponse_File:
			got.add(ev.File)
		case *daemonv1.RunResponse_State:
			if start.IsZero() {
				start = ev.State.GetAt().AsTime()
			}
			if o.verbose {
				c.printState(ev.State, start)
			}
		case *daemonv1.RunResponse_Result:
			if o.verbose || ev.Result.GetOutcome() == daemonv1.Outcome_OUTCOME_FAILED {
				c.printResult(ev.Result)
			}
			if !c.saveFiles(o, ev.Result.GetFiles(), got) {
				return exitFailed
			}
			return exitCode(ev.Result)
		}
	}
}

// exitCode is what `sandboxctl run` exits with for a result.
func exitCode(r *daemonv1.RunResult) int {
	switch r.GetOutcome() {
	case daemonv1.Outcome_OUTCOME_EXITED:
		if sig := r.GetSignal(); r.GetExitCode() < 0 && sig > 0 {
			return 128 + int(sig) // as a shell reports a command killed by a signal
		}
		return int(r.GetExitCode())
	case daemonv1.Outcome_OUTCOME_TIMED_OUT:
		return exitTimedOut
	case daemonv1.Outcome_OUTCOME_OUTPUT_TRUNCATED:
		return exitTruncated
	}
	return exitFailed
}

// printState shows one state change on stderr (-v).
func (c *client) printState(s *daemonv1.StateChange, start time.Time) {
	line := fmt.Sprintf("sandboxctl: %-13s +%s", stateName(s.GetState()), ms(s.GetAt().AsTime().Sub(start)))
	if d := s.GetDetail(); d != "" {
		line += "  " + firstLine(d)
	}
	c.env.errln(line)
}

// printResult shows the outcome and the timings on stderr.
func (c *client) printResult(r *daemonv1.RunResult) {
	c.env.errf("sandboxctl: run %s: %s (%s mode)\n", r.GetRunId(), outcomeText(r), modeName(r.GetMode()))
	if e := r.GetError(); e != "" {
		c.env.errf("sandboxctl: error: %s\n", e)
	}
	t := r.GetTimings()
	us := func(v uint64) string { return ms(microseconds(v)) }
	c.env.errf("sandboxctl: timings: queued %s, restore %s (prepare %s, scratch %s, process start %s, "+
		"LoadSnapshot %s, agent ready %s, de-twin %s), mount %s, exec %s, destroy %s, total %s\n",
		us(t.GetQueuedUs()), us(t.GetRestoreUs()), us(t.GetPrepareUs()), us(t.GetScratchUs()), us(t.GetProcessStartUs()),
		us(t.GetLoadSnapshotUs()), us(t.GetAgentReadyUs()), us(t.GetDeTwinUs()), us(t.GetMountUs()), us(t.GetExecUs()),
		us(t.GetDestroyUs()), us(t.GetTotalUs()))
	if t.GetPutFilesUs() != 0 || t.GetGetFilesUs() != 0 {
		c.env.errf("sandboxctl: files: put %s, get %s\n", us(t.GetPutFilesUs()), us(t.GetGetFilesUs()))
	}
}

// outcomeText describes a result in a few words, for example "EXITED 0".
func outcomeText(r *daemonv1.RunResult) string {
	if r == nil {
		return "-"
	}
	name := strings.TrimPrefix(r.GetOutcome().String(), "OUTCOME_")
	if r.GetOutcome() == daemonv1.Outcome_OUTCOME_EXITED {
		if r.GetExitCode() < 0 {
			return fmt.Sprintf("%s by signal %d", name, r.GetSignal())
		}
		return fmt.Sprintf("%s %d", name, r.GetExitCode())
	}
	return name
}

// fileLine describes one output path's status in one line, for example
// `report.json: RETURNED, 1234 bytes (sha256 ab12...)`. The statuses
// other than NOT_COLLECTED come from the guest, and say so.
func fileLine(f *daemonv1.OutputFile) string {
	st := strings.TrimPrefix(f.GetStatus().String(), "FILE_STATUS_")
	line := fmt.Sprintf("%s: %s", textsafe.Clean(f.GetPath(), 256), st)
	switch f.GetStatus() {
	case daemonv1.FileStatus_FILE_STATUS_RETURNED:
		line += fmt.Sprintf(", %d bytes", f.GetSizeBytes())
	case daemonv1.FileStatus_FILE_STATUS_TRUNCATED:
		line += fmt.Sprintf(", %d of %d bytes", f.GetSizeBytes(), f.GetReportedSizeBytes())
	}
	if sum := f.GetSha256(); sum != "" {
		line += " (sha256 " + textsafe.Clean(sum, 64) + ")"
	}
	if d := f.GetDetail(); d != "" {
		line += "; " + textsafe.Clean(d, 512)
	}
	if e := f.GetAgentError(); e != "" {
		line += "; the agent said: " + strconv.Quote(textsafe.Clean(e, 512))
	}
	if f.GetStatus() != daemonv1.FileStatus_FILE_STATUS_NOT_COLLECTED {
		line += " [guest-reported]"
	}
	return line
}

func stateName(s daemonv1.RunState) string { return strings.TrimPrefix(s.String(), "RUN_STATE_") }

func modeName(m daemonv1.Mode) string {
	return strings.ToLower(strings.TrimPrefix(m.String(), "MODE_"))
}

// microseconds turns a count of microseconds from the daemon into a
// Duration, capped instead of overflowing.
func microseconds(us uint64) time.Duration {
	const maxUs = uint64(math.MaxInt64 / int64(time.Microsecond))
	return time.Duration(min(us, maxUs)) * time.Microsecond //nolint:gosec // G115: capped to fit in an int64 above
}

// ms formats d in milliseconds with one decimal.
func ms(d time.Duration) string { return fmt.Sprintf("%.1fms", float64(d)/float64(time.Millisecond)) }

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}
