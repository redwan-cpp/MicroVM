package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/redwan-cpp/MicroVM/internal/mcp"
	"github.com/redwan-cpp/MicroVM/internal/sandboxrun"
	"github.com/redwan-cpp/MicroVM/internal/state"
	"github.com/redwan-cpp/MicroVM/internal/version"
)

// mcpUsage is `sandboxctl mcp -h`.
const mcpUsage = `usage: sandboxctl mcp [--socket PATH] [--autostart [--state-dir DIR]]

An MCP server on stdin and stdout (JSON-RPC, one message per line) for an AI
agent such as Claude Code: it offers the tools sandbox_run (a shell command in
a fresh microVM) and sandbox_info. An MCP client starts it; it is not meant to
be typed into. Logs go to stderr; stdout carries only JSON-RPC. docs/agents.md
says how to connect a client.

Its runs carry the self-reported label "mcp:<the client's name>" in
sandboxctl ps and the audit log, after the real UID.

  --autostart   if no sandboxd answers on the socket, start one (rootless,
                bin/sandboxd from this program's folder, in the repository
                above it) and stop it again when the session ends
`

const (
	// autostartWait bounds the wait for an autostarted daemon: it hashes
	// the snapshot store before it opens its socket.
	autostartWait = 60 * time.Second
	// daemonStopWait bounds the wait for it to stop (it takes at most
	// 10 s, daemon.ShutdownTimeout).
	daemonStopWait = 15 * time.Second
)

// mcpCmd is `sandboxctl mcp`.
func (c *client) mcpCmd(args []string) int {
	flags := flag.NewFlagSet("sandboxctl mcp", flag.ContinueOnError)
	flags.SetOutput(c.env.stderr)
	flags.Usage = func() {
		c.env.errs(mcpUsage)
		flags.PrintDefaults()
	}
	c.socketFlag(flags)
	autostart := flags.Bool("autostart", false, "start sandboxd if none answers, and stop it at the end")
	stateDir := flags.String("state-dir", "", "--autostart: the daemon's state folder (default: $"+state.EnvVar+", else "+state.DefaultDir+" in the repository)")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return exitUsage
	}
	if flags.NArg() > 0 {
		flags.Usage()
		return exitUsage
	}
	logger := log.New(c.env.stderr, "sandboxctl mcp: ", log.LstdFlags)

	// When the client goes away (it ends, or the Mac wrapper's SSH
	// connection drops: with ssh -T there is no terminal, so no SIGHUP),
	// stdin ends and writes to stdout and stderr fail with EPIPE. A Go
	// program that writes to a broken fd 1 or 2 is killed by SIGPIPE,
	// which would skip the cleanup below (stopping a daemon we started).
	// Ignored, the writes just fail, and the session ends on EOF.
	signal.Ignore(syscall.SIGPIPE)
	// SIGHUP: a terminal that closes, when someone runs it by hand.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()

	socket := sandboxrun.SocketPath(c.socket, c.env.getenv)
	if *autostart {
		var err error
		if socket, err = autostartSocket(c.socket, c.env.getenv); err != nil {
			logger.Print(err)
			return 1
		}
		stopDaemon, err := ensureDaemon(ctx, socket, *stateDir, c.env.getenv, logger)
		if err != nil {
			logger.Print(err)
			return 1
		}
		defer stopDaemon()
	}

	// Connect, not Dial: if no daemon runs yet, serve anyway. Each call
	// then says what is wrong (as an error result) at once, and the first
	// call after the daemon starts gets through.
	if _, err := os.Stat(socket); err != nil {
		logger.Printf("no sandboxd at %s yet (%v); start it (bin/sandboxd serve, make demo-ui), or use --autostart", socket, err)
	}
	client, closeConn, err := sandboxrun.Connect(socket)
	if err != nil {
		logger.Print(err)
		return 1
	}
	defer closeConn() //nolint:errcheck // closing a local connection at exit
	runner := &sandboxrun.Runner{Client: client}
	logger.Printf("serving MCP on stdio; sandboxd at %s", socket)
	srv := &mcp.Server{Runner: runner, Version: version.String("sandboxctl"), Log: logger}
	if err := srv.Serve(ctx, c.env.stdin, c.env.stdout); err != nil {
		logger.Printf("reading stdin: %v", err)
		return 1
	}
	return 0
}

// autostartSocket is the socket an autostarted daemon listens on: the
// one chosen with --socket or $SANDBOXD_SOCKET, else the rootless
// default in $XDG_RUNTIME_DIR.
func autostartSocket(flagValue string, getenv func(string) string) (string, error) {
	if flagValue != "" {
		return flagValue, nil
	}
	if s := getenv(sandboxrun.SocketEnv); s != "" {
		return s, nil
	}
	if dir := getenv("XDG_RUNTIME_DIR"); dir != "" {
		return filepath.Join(dir, "sandboxd", "sandboxd.sock"), nil
	}
	return "", fmt.Errorf("--autostart: XDG_RUNTIME_DIR is not set; choose a socket with --socket or $%s", sandboxrun.SocketEnv)
}

// answers reports whether a daemon answers Info on socket.
func answers(ctx context.Context, socket string) bool {
	client, closeConn, err := sandboxrun.Dial(socket)
	if err != nil {
		return false
	}
	defer closeConn() //nolint:errcheck // a probe
	_, err = (&sandboxrun.Runner{Client: client}).Info(ctx)
	return err == nil
}

// ensureDaemon starts a rootless sandboxd on socket unless one answers
// there already, and waits until it answers. The returned stop function
// stops the daemon it started (and does nothing for one it found). If
// the new daemon exits at once (say, another daemon holds the state
// folder's lock) while a daemon answers on the socket after all, that
// one is used.
func ensureDaemon(ctx context.Context, socket, stateDir string, getenv func(string) string, logger *log.Logger) (func(), error) {
	nothing := func() {}
	if answers(ctx, socket) {
		logger.Printf("--autostart: sandboxd already answers at %s; using it", socket)
		return nothing, nil
	}
	self, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("--autostart: find this program: %w", err)
	}
	if self, err = filepath.EvalSymlinks(self); err != nil {
		return nil, fmt.Errorf("--autostart: %w", err)
	}
	binDir := filepath.Dir(self)
	sandboxd := filepath.Join(binDir, "sandboxd")
	if _, err := os.Stat(sandboxd); err != nil {
		return nil, fmt.Errorf("--autostart: no sandboxd next to sandboxctl (%w); run make build", err)
	}
	repo := filepath.Dir(binDir)
	if stateDir == "" {
		stateDir = getenv(state.EnvVar)
	}
	if stateDir == "" {
		stateDir = filepath.Join(repo, state.DefaultDir)
	}
	// The daemon runs in the repository, so a relative folder must be
	// made absolute against ours first.
	if stateDir, err = filepath.Abs(stateDir); err != nil {
		return nil, fmt.Errorf("--autostart: %w", err)
	}
	args := []string{"serve", "--max-concurrent", "8", "--state-dir", stateDir}
	if getenv("XDG_RUNTIME_DIR") == "" || socket != filepath.Join(getenv("XDG_RUNTIME_DIR"), "sandboxd", "sandboxd.sock") {
		args = append(args, "--socket", socket)
	}
	// Its log goes to a file of its own, not to our stderr: when the
	// client goes away, our stderr breaks, and the daemon must not die
	// on its next log line (it would leave its socket, or hold the state
	// folder's lock with nobody to stop it).
	logFile, logPath, err := openAutostartLog(stateDir)
	if err != nil {
		return nil, fmt.Errorf("--autostart: %w", err)
	}
	// The daemon's default paths (third_party/firecracker) are relative
	// to the repository, the folder above bin/.
	cmd := exec.Command(sandboxd, args...) //nolint:gosec // G204: our own binary, next to this one
	cmd.Dir = repo
	cmd.Stdout, cmd.Stderr = logFile, logFile
	cmd.Stdin = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{
		// Its own process group: a Ctrl-C meant for the client does not
		// reach it; we stop it ourselves, so its runs end cleanly.
		Setpgid: true,
		// If this process dies without stopping it (SIGKILL), the kernel
		// sends it SIGTERM, and it shuts down as usual. Strictly, the
		// kernel follows the OS thread that started the child, not the
		// process: this is safe because nothing here calls
		// runtime.LockOSThread without its UnlockOSThread, so the Go
		// runtime never ends that thread while the process lives.
		Pdeathsig: syscall.SIGTERM,
	}
	logger.Printf("--autostart: starting %s %v in %s; its log: %s", sandboxd, args, cmd.Dir, logPath)
	if err := cmd.Start(); err != nil {
		_ = logFile.Close()
		return nil, fmt.Errorf("--autostart: %w", err)
	}
	// The daemon has its own copy of the log file. Ours keeps the log
	// within its cap for as long as the session lasts, and is closed when
	// the session (or the daemon we started) ends.
	stopCap := make(chan struct{})
	daemonDone := make(chan struct{})
	go capLog(logFile, maxAutostartLog, autostartLogCheck, stopCap, daemonDone)
	stopCapping := sync.OnceFunc(func() { close(stopCap) })
	exited := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		close(daemonDone) // capLog leaves a dead daemon's last words alone
		exited <- err
	}()
	stopIt := func() {
		defer stopCapping()
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case err := <-exited:
			logger.Printf("--autostart: the sandboxd it started has stopped (%v)", err)
		case <-time.After(daemonStopWait):
			_ = cmd.Process.Kill()
			err := <-exited
			logger.Printf("--autostart: sandboxd did not stop within %v and was killed (%v)", daemonStopWait, err)
		}
	}

	deadline := time.Now().Add(autostartWait)
	for time.Now().Before(deadline) {
		if answers(ctx, socket) {
			select {
			case err := <-exited:
				// Ours ended, but a daemon answers: another one holds the
				// state folder and listens here. Use it.
				logger.Printf("--autostart: the new sandboxd ended (%v), but one already answers at %s; using it", err, socket)
				stopCapping()
				return nothing, nil
			default:
			}
			logger.Printf("--autostart: sandboxd answers at %s; it is stopped when this session ends", socket)
			return stopIt, nil
		}
		select {
		case err := <-exited:
			// Ours ended: maybe another daemon holds the lock and is
			// still opening the socket. Give it a few seconds.
			for range 50 {
				if answers(ctx, socket) {
					logger.Printf("--autostart: the new sandboxd ended (%v), but one answers at %s; using it", err, socket)
					stopCapping()
					return nothing, nil
				}
				time.Sleep(100 * time.Millisecond)
			}
			stopCapping()
			return nil, fmt.Errorf("--autostart: sandboxd ended before it answered (%w); see its log, %s (make snapshots first?)", err, logPath)
		case <-ctx.Done():
			stopIt()
			return nil, fmt.Errorf("--autostart: %w", ctx.Err())
		case <-time.After(200 * time.Millisecond):
		}
	}
	stopIt()
	return nil, fmt.Errorf("--autostart: sandboxd did not answer at %s within %v", socket, autostartWait)
}

// autostartLogName is the autostarted daemon's log, in its state folder.
const autostartLogName = "sandboxd-autostart.log"

// maxAutostartLog bounds that log: it starts empty again when it has
// grown past this, when it is opened and, while the session lasts, every
// autostartLogCheck.
const maxAutostartLog = 1 << 20

// autostartLogCheck is how often a session looks at the log's size. The
// daemon logs a line or two per run, so the log stays near its cap.
const autostartLogCheck = 30 * time.Second

// openAutostartLog opens the autostarted daemon's log in stateDir
// (created 0700 if missing): mode 0600, appended to, never through a
// symlink, and emptied first when it is over maxAutostartLog.
func openAutostartLog(stateDir string) (*os.File, string, error) {
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return nil, "", err
	}
	path := filepath.Join(stateDir, autostartLogName)
	flags := os.O_WRONLY | os.O_APPEND | os.O_CREATE | syscall.O_NOFOLLOW
	if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() && info.Size() > maxAutostartLog {
		flags |= os.O_TRUNC
	}
	f, err := os.OpenFile(path, flags, 0o600) //nolint:gosec // G304: a fixed name in the daemon's own state folder
	if err != nil {
		return nil, "", err
	}
	return f, path, nil
}

// capLog empties f, with a note, whenever it has grown past limit: it
// looks every interval until stop or daemonDone is closed, then closes f.
// Once the daemon has exited it never empties the log again, so what a
// crashing daemon wrote last stays there to be read. The daemon
// writes to its own copy of f with O_APPEND, so its next line lands at
// the new end of the file, not past a hole. (Renaming the file would not
// help: the daemon would keep writing to the renamed one.)
func capLog(f *os.File, limit int64, interval time.Duration, stop, daemonDone <-chan struct{}) {
	defer f.Close() //nolint:errcheck // nothing to do about it
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case <-stop:
			return
		case <-daemonDone:
			return
		case <-tick.C:
		}
		select {
		case <-daemonDone: // it may have ended while we waited
			return
		default:
		}
		info, err := f.Stat()
		if err != nil || info.Size() <= limit {
			continue
		}
		if err := f.Truncate(0); err == nil {
			_, _ = fmt.Fprintf(f, "sandboxctl: %s: the log reached %d bytes and was emptied\n", time.Now().Format(time.RFC3339), info.Size())
		}
	}
}
