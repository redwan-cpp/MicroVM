// Package mcp is a Model Context Protocol server over stdio for the
// sandbox: `sandboxctl mcp`. An MCP client (Claude Code, for example)
// starts it as a subprocess and talks JSON-RPC 2.0 with it, one message
// per line, on its stdin and stdout (ADR-0009). It offers two tools,
// sandbox_run (internal/agenttool) and sandbox_info, and nothing else.
//
// It is hand-rolled on the standard library (no new Go modules), and
// strict about what it reads and writes:
//
//   - stdin is read with a size-bounded line reader: a message over
//     MaxMessage is skipped up to its newline and answered with a parse
//     error (id null), and the server keeps serving;
//   - stdout carries only JSON-RPC, one message per line, written under
//     one lock; logs go to stderr only;
//   - the read loop never waits for a run: every tools/call runs in its
//     own goroutine (with recover), so ping and notifications/cancelled
//     always get through; at most MaxInFlight calls run at once, and one
//     more gets an immediate "busy" result instead of a queue;
//   - notifications/cancelled cancels that call's run (the daemon then
//     destroys its clone) and its response is not sent; at the end of
//     stdin every run is cancelled and waited for, within a bound.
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
	"runtime/debug"
	"sync"
	"time"

	"github.com/redwan-cpp/MicroVM/internal/agenttool"
	"github.com/redwan-cpp/MicroVM/internal/sandboxrun"
	"github.com/redwan-cpp/MicroVM/internal/textsafe"
)

const (
	// MaxMessage is the largest message read from stdin: the largest
	// sandbox_run input (agenttool.MaxInput, every long field at the
	// worst JSON escaping, about 3.8 MiB) plus 64 KiB for the JSON-RPC
	// envelope around it. A longer line is skipped unread.
	MaxMessage = agenttool.MaxInput + 64<<10
	// MaxInFlight is how many tools/call requests may run at once.
	MaxInFlight = 2
	// DrainTimeout bounds the wait for cancelled runs at the end of stdin.
	DrainTimeout = 15 * time.Second
	// LatestVersion is the newest protocol version this server speaks.
	LatestVersion = "2025-06-18"
)

// Versions are the protocol versions this server speaks, newest first.
var Versions = []string{LatestVersion, "2025-03-26", "2024-11-05"}

// JSON-RPC 2.0 error codes.
const (
	codeParse          = -32700
	codeInvalidRequest = -32600
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
	codeInternal       = -32603
	// codeBusy is in the range JSON-RPC leaves to the server.
	codeBusy = -32000
)

// maxListWaiting is how many tools/list requests may wait for the one in
// flight (itself included); more are refused at once.
const maxListWaiting = 16

// Server is one MCP session. Set its fields, then call Serve once.
type Server struct {
	// Runner runs the commands. Its Label is replaced with
	// "mcp:<clientInfo.name>" once the client has said its name.
	Runner *sandboxrun.Runner
	// Version is the server's version, for serverInfo.
	Version string
	// Log gets diagnostics; it must not write to stdout. nil discards
	// them.
	Log *log.Logger

	out    io.Writer
	outMu  sync.Mutex
	outErr bool               // a write to out failed: the client is gone
	end    context.CancelFunc // ends the session

	mu       sync.Mutex
	label    string                        // the client label, from initialize
	mode     string                        // the daemon's mode, once Info answered
	inFlight map[string]context.CancelFunc // tools/call by request ID
	// listWaiting holds the IDs of the tools/list requests that the one
	// tools/list in flight answers; nil when none is in flight.
	listWaiting []json.RawMessage
	wg          sync.WaitGroup
}

// message is any incoming JSON-RPC message. A request has a method and
// an id, a notification a method and no id, a response no method.
type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   json.RawMessage `json:"error,omitempty"`
}

// response is an outgoing response.
type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// nullID is the id of a response to a message whose id is unknown.
var nullID = json.RawMessage("null")

// Serve reads messages from in and writes responses to out until in ends
// or ctx is cancelled. It then cancels every run, waits for them (at most
// DrainTimeout) and returns nil; an error only if reading failed.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	if s.Log == nil {
		s.Log = log.New(io.Discard, "", 0)
	}
	s.out = out
	s.inFlight = make(map[string]context.CancelFunc)
	if s.label == "" {
		s.label = sandboxrun.Label("mcp", "")
	}
	ctx, cancelAll := context.WithCancel(ctx)
	defer cancelAll()
	s.end = cancelAll

	lines := make(chan []byte)
	readErr := make(chan error, 1)
	go func() {
		readErr <- readLines(ctx, in, lines, func() {
			s.send(response{JSONRPC: "2.0", ID: nullID, Error: &rpcError{codeParse, fmt.Sprintf("message longer than %d bytes, skipped", MaxMessage)}})
		})
		close(lines)
	}()

	var err error
loop:
	for {
		select {
		case line, ok := <-lines:
			if !ok {
				err = <-readErr
				break loop
			}
			s.handle(ctx, line)
		case <-ctx.Done():
			break loop
		}
	}
	cancelAll()
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(DrainTimeout):
		s.Log.Printf("mcp: runs still stopping after %v; exiting anyway (the daemon destroys their clones)", DrainTimeout)
	}
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

// readLines sends each line of in (without its newline) to lines, until
// in ends (io.EOF) or ctx does. A line longer than MaxMessage is skipped
// up to its newline, and tooLong is called. It never holds more than one
// line in memory.
func readLines(ctx context.Context, in io.Reader, lines chan<- []byte, tooLong func()) error {
	br := bufio.NewReaderSize(in, 64<<10)
	for {
		var line []byte
		skipping := false
		for {
			chunk, err := br.ReadSlice('\n')
			if !skipping {
				if len(line)+len(chunk) > MaxMessage+1 { // +1: the newline
					skipping, line = true, nil
				} else {
					line = append(line, chunk...)
				}
			}
			if errors.Is(err, bufio.ErrBufferFull) {
				continue
			}
			if err != nil && !errors.Is(err, io.EOF) {
				return err
			}
			if skipping {
				tooLong()
			} else if l := bytes.TrimSpace(line); len(l) > 0 {
				select {
				case lines <- l:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			if err != nil {
				return err // io.EOF
			}
			break
		}
	}
}

// send writes one message as one line. Writes are serialized.
func (s *Server) send(v any) {
	data, err := json.Marshal(v)
	if err != nil {
		s.Log.Printf("mcp: encode a response: %v", err)
		return
	}
	s.outMu.Lock()
	defer s.outMu.Unlock()
	if s.outErr {
		return
	}
	if _, err := s.out.Write(append(data, '\n')); err != nil {
		// The client is gone (EPIPE, say): nobody reads the answers,
		// so end the session and cancel its runs. (A failed log write
		// to stderr is ignored: log.Logger drops its errors.)
		s.outErr = true
		s.Log.Printf("mcp: write to stdout failed, ending the session: %v", err)
		s.end()
	}
}

func (s *Server) reply(id json.RawMessage, result any) {
	s.send(response{JSONRPC: "2.0", ID: id, Result: result})
}

func (s *Server) fail(id json.RawMessage, code int, msg string) {
	s.send(response{JSONRPC: "2.0", ID: id, Error: &rpcError{code, msg}})
}

// handle dispatches one line.
func (s *Server) handle(ctx context.Context, line []byte) {
	if line[0] == '[' {
		s.fail(nullID, codeInvalidRequest, "JSON-RPC batches are not supported")
		return
	}
	var m message
	if err := json.Unmarshal(line, &m); err != nil {
		if json.Valid(line) {
			s.fail(nullID, codeInvalidRequest, "not a JSON-RPC message (an object)")
		} else {
			s.fail(nullID, codeParse, "not valid JSON")
		}
		return
	}
	isRequest := len(m.ID) > 0 && !bytes.Equal(m.ID, nullID)
	if m.Method == "" {
		if m.Result != nil || m.Error != nil {
			return // a response to something we never asked: ignore it
		}
		s.fail(idOrNull(m.ID), codeInvalidRequest, "no method")
		return
	}
	if m.JSONRPC != "2.0" || (isRequest && !validID(m.ID)) {
		if isRequest || len(m.ID) > 0 {
			s.fail(idOrNull(m.ID), codeInvalidRequest, `not a JSON-RPC 2.0 request ("jsonrpc":"2.0" and a string or number id)`)
		}
		return
	}
	if !isRequest {
		s.notification(m)
		return
	}
	switch m.Method {
	case "initialize":
		s.initialize(m)
	case "ping":
		s.reply(m.ID, struct{}{})
	case "tools/list":
		s.list(ctx, m.ID)
	case "tools/call":
		s.call(ctx, m)
	default:
		s.fail(m.ID, codeMethodNotFound, "method not found: "+clip(m.Method))
	}
}

// list answers tools/list off the read loop: the description asks the
// daemon for its mode, and a daemon that hangs must not hold up ping or a
// cancel. One answer is worked out at a time: a tools/list that arrives
// while one is in flight waits for its answer (at most maxListWaiting of
// them; more get an error), so a hanging daemon costs one goroutine, not
// one per request.
func (s *Server) list(ctx context.Context, id json.RawMessage) {
	s.mu.Lock()
	if s.listWaiting != nil {
		if len(s.listWaiting) >= maxListWaiting {
			s.mu.Unlock()
			s.fail(id, codeBusy, "too many tools/list requests are waiting for the sandbox daemon; try again later")
			return
		}
		s.listWaiting = append(s.listWaiting, id)
		s.mu.Unlock()
		return
	}
	s.listWaiting = []json.RawMessage{id}
	s.mu.Unlock()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		var tools []tool
		func() {
			defer s.recoverTo(nil) // logged here; each waiting request gets the error below
			tools = s.tools(ctx)
		}()
		s.mu.Lock()
		ids := s.listWaiting
		s.listWaiting = nil
		s.mu.Unlock()
		for _, id := range ids {
			if tools == nil {
				s.fail(id, codeInternal, "internal error")
			} else {
				s.reply(id, map[string]any{"tools": tools})
			}
		}
	}()
}

// notification handles a message without an id.
func (s *Server) notification(m message) {
	switch m.Method {
	case "notifications/cancelled":
		var p struct {
			RequestID json.RawMessage `json:"requestId"`
		}
		if json.Unmarshal(m.Params, &p) != nil || !validID(p.RequestID) {
			return
		}
		s.mu.Lock()
		cancel := s.inFlight[idKey(p.RequestID)]
		s.mu.Unlock()
		if cancel != nil {
			cancel() // an unknown or finished id is ignored
		}
	default:
		// notifications/initialized and anything else: nothing to do.
	}
}

// initialize negotiates the version and learns the client's name.
func (s *Server) initialize(m message) {
	var p struct {
		ProtocolVersion string `json:"protocolVersion"`
		ClientInfo      struct {
			Name string `json:"name"`
		} `json:"clientInfo"`
	}
	if err := json.Unmarshal(m.Params, &p); err != nil {
		s.fail(m.ID, codeInvalidParams, "initialize: bad params: "+clip(err.Error()))
		return
	}
	version := LatestVersion
	for _, v := range Versions {
		if p.ProtocolVersion == v {
			version = v
		}
	}
	s.mu.Lock()
	s.label = sandboxrun.Label("mcp", p.ClientInfo.Name)
	label := s.label
	s.mu.Unlock()
	s.Log.Printf("mcp: initialize: protocol %s, runs labelled %q (self-reported)", version, label)
	s.reply(m.ID, map[string]any{
		"protocolVersion": version,
		"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
		"serverInfo":      map[string]any{"name": "microvm-sandbox", "version": s.Version},
		"instructions": "sandbox_run runs a shell command in a fresh, disposable Firecracker microVM with no network; " +
			"use it for any code you write and want to run. Each call starts from a clean VM. sandbox_info describes the sandbox.",
	})
}

// tool is one entry of tools/list.
type tool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
	Annotations map[string]any  `json:"annotations,omitempty"`
}

// tools lists the two tools. sandbox_run's description names the
// daemon's mode once Info has answered.
func (s *Server) tools(ctx context.Context) []tool {
	return []tool{
		{Name: agenttool.Name, Description: agenttool.Description(s.daemonMode(ctx)), InputSchema: agenttool.InputSchema,
			Annotations: map[string]any{"title": "Run in a sandbox microVM", "readOnlyHint": false, "destructiveHint": false,
				"idempotentHint": false, "openWorldHint": false}},
		{Name: agenttool.InfoName, Description: agenttool.InfoDescription, InputSchema: agenttool.InfoInputSchema,
			Annotations: map[string]any{"title": "Describe the sandbox", "readOnlyHint": true, "openWorldHint": false}},
	}
}

// daemonMode is the daemon's mode, asked once (it never changes while
// the daemon runs); "" if the daemon does not answer.
func (s *Server) daemonMode(ctx context.Context) string {
	s.mu.Lock()
	mode := s.mode
	s.mu.Unlock()
	if mode != "" {
		return mode
	}
	info, err := s.Runner.Info(ctx)
	if err != nil {
		s.Log.Printf("mcp: the daemon's Info: %v", err)
		return ""
	}
	mode = sandboxrun.ModeName(info.GetMode())
	s.mu.Lock()
	s.mode = mode
	s.mu.Unlock()
	return mode
}

// callResult is a tools/call result.
type callResult struct {
	Content []content `json:"content"`
	IsError bool      `json:"isError"`
}

type content struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

func textResult(text string, isError bool) callResult {
	return callResult{Content: []content{{Type: "text", Text: text}}, IsError: isError}
}

// call starts a tools/call in its own goroutine, or answers "busy" at
// once when MaxInFlight already run.
func (s *Server) call(ctx context.Context, m message) {
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(m.Params, &p); err != nil {
		s.fail(m.ID, codeInvalidParams, "tools/call: bad params: "+clip(err.Error()))
		return
	}
	if p.Name != agenttool.Name && p.Name != agenttool.InfoName {
		s.fail(m.ID, codeInvalidParams, "unknown tool: "+clip(p.Name))
		return
	}
	key := idKey(m.ID)
	s.mu.Lock()
	if _, dup := s.inFlight[key]; dup {
		s.mu.Unlock()
		s.fail(m.ID, codeInvalidRequest, "a request with this id is still running")
		return
	}
	if len(s.inFlight) >= MaxInFlight {
		s.mu.Unlock()
		s.reply(m.ID, textResult(fmt.Sprintf("busy: %d sandbox calls are already running in this session; "+
			"wait for one to finish, then try again (nothing was run)", MaxInFlight), true))
		return
	}
	callCtx, cancel := context.WithCancel(ctx)
	s.inFlight[key] = cancel
	label := s.label
	s.mu.Unlock()

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer func() {
			s.mu.Lock()
			delete(s.inFlight, key)
			s.mu.Unlock()
			cancel()
		}()
		defer s.recoverTo(m.ID)
		var res callResult
		switch p.Name {
		case agenttool.Name:
			runner := *s.Runner
			runner.Label = label
			out := agenttool.Run(callCtx, &runner, p.Arguments)
			res = textResult(out.Text, out.IsError)
			if out.Err != nil {
				// The raw error, host paths and all: for this log only.
				s.Log.Printf("mcp: sandbox_run: run %s, isError %v: %v", out.RunID, out.IsError, out.Err)
			} else {
				s.Log.Printf("mcp: sandbox_run: run %s, isError %v", out.RunID, out.IsError)
			}
		case agenttool.InfoName:
			res = s.info(callCtx, p.Arguments)
		}
		if callCtx.Err() != nil && ctx.Err() == nil {
			return // cancelled by the client: no response (MCP cancellation)
		}
		if ctx.Err() != nil {
			return // the session is ending
		}
		s.reply(m.ID, res)
	}()
}

// recoverTo turns a panic in a request's goroutine into an internal
// error for that request (none for a nil id), and a log line; the server
// goes on. Use it deferred.
func (s *Server) recoverTo(id json.RawMessage) {
	if v := recover(); v != nil {
		s.Log.Printf("mcp: a request panicked: %v\n%s", v, debug.Stack())
		if id != nil {
			s.fail(id, codeInternal, "internal error")
		}
	}
}

// info is sandbox_info.
func (s *Server) info(ctx context.Context, args json.RawMessage) callResult {
	if a := bytes.TrimSpace(args); len(a) > 0 && !bytes.Equal(a, []byte("null")) {
		var m map[string]json.RawMessage
		if json.Unmarshal(a, &m) != nil || len(m) > 0 {
			return textResult("sandbox_info takes no arguments", true)
		}
	}
	info, err := s.Runner.Info(ctx)
	if err != nil {
		s.Log.Printf("mcp: sandbox_info: %v", err) // the raw error, for this log only
		return textResult("sandbox_info: the sandbox daemon did not answer: "+agenttool.DaemonError(err), true)
	}
	return textResult(agenttool.FormatInfo(info), false)
}

// validID reports a JSON-RPC request id: a string or a number.
func validID(id json.RawMessage) bool {
	if len(id) == 0 {
		return false
	}
	var v any
	if json.Unmarshal(id, &v) != nil {
		return false
	}
	switch v.(type) {
	case string, float64:
		return true
	}
	return false
}

// idKey is a request id in one canonical form ("7" and 7.0 differ,
// 7 and 7.0 do not), for matching a cancellation to its request.
func idKey(id json.RawMessage) string {
	var v any
	if json.Unmarshal(id, &v) != nil {
		return string(id)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func idOrNull(id json.RawMessage) json.RawMessage {
	if validID(id) {
		return id
	}
	return nullID
}

// clip makes a text that may come from the client safe and short for
// an error message.
func clip(s string) string { return textsafe.Clean(s, 200) }
