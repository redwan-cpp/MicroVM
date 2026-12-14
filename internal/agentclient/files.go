package agentclient

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"time"

	"google.golang.org/grpc/status"

	"github.com/redwan-cpp/MicroVM/internal/agent"
	agentv1 "github.com/redwan-cpp/MicroVM/internal/gen/sandbox/agent/v1"
)

// FilesTimeout bounds PutFiles and GetFiles each (less if the caller's
// context ends sooner). It is separate from the command's timeout.
const FilesTimeout = 10 * time.Second

// maxAgentError is the most of an agent's error text that is kept.
const maxAgentError = 1 << 10

// FileStatus is the host's word for what became of one requested output
// path. The vocabulary is fixed here, on the host: the agent's own status
// only picks one of these words, and an agent that sends anything else
// breaks the protocol. Every status except NotCollected rests on what the
// agent reported, so it is guest-reported: a hostile guest can make any
// path look missing, or any bytes look like a file.
type FileStatus int

// The statuses.
const (
	// FileReturned: the bytes came back in full.
	FileReturned FileStatus = iota + 1
	// FileTruncated: fewer bytes came back than the agent said the file
	// has (a cap was reached, or the file shrank while it was read).
	FileTruncated
	// FileMissing: nothing is at that path.
	FileMissing
	// FileNotRegular: a folder, a symbolic link or a FIFO. Any other
	// special file (a device node, a UNIX socket) cannot be opened and
	// comes back as FileError with the open error.
	FileNotRegular
	// FileNotCollected: the host did not ask for it (Detail says why;
	// sandboxd uses it when the command did not exit by itself).
	FileNotCollected
	// FileError: it could not be read or received (Detail says why, and
	// AgentError holds what the agent said, if anything).
	FileError
)

var fileStatusNames = map[FileStatus]string{
	FileReturned:     "RETURNED",
	FileTruncated:    "TRUNCATED",
	FileMissing:      "MISSING",
	FileNotRegular:   "NOT_REGULAR",
	FileNotCollected: "NOT_COLLECTED",
	FileError:        "ERROR",
}

// String returns the status's name, for example "RETURNED", as in the
// daemon API and the audit log.
func (s FileStatus) String() string {
	if n, ok := fileStatusNames[s]; ok {
		return n
	}
	return fmt.Sprintf("FileStatus(%d)", int(s))
}

// File is what became of one requested output path.
type File struct {
	// Path is the requested path (the host's copy, never the agent's).
	Path string
	// Status is the host's word for it.
	Status FileStatus
	// Size is how many bytes the host received and passed on.
	Size uint64
	// ReportedSize is the file's size as the agent claims it (for
	// FileReturned and FileTruncated): information only.
	ReportedSize uint64
	// SHA256 is the hex SHA-256 of the bytes received, computed by the
	// host; empty when no bytes were passed on.
	SHA256 string
	// Detail is the host's own explanation, for FileNotCollected and
	// FileError.
	Detail string
	// AgentError is the agent's error text for a file it could not read:
	// untrusted, at most 1 KiB, not cleaned (clean it before showing it).
	AgentError string
}

// PutFiles writes the run's input files under /work (see agent.proto).
// The files are checked first with the agent's own rules, so a request
// the host would refuse never reaches the agent.
func (c *Client) PutFiles(ctx context.Context, files []*agentv1.InputFile) error {
	if err := agent.CheckInputFiles(files); err != nil {
		return fmt.Errorf("agentclient: put files: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, FilesTimeout)
	defer cancel()
	if _, err := c.api.PutFiles(ctx, &agentv1.PutFilesRequest{Files: files}); err != nil {
		return fmt.Errorf("agentclient: put files: %w", err)
	}
	return nil
}

// GetFiles reads paths back from /work. maxFile and maxTotal are the
// caps (0 means the default; agent.OutputLimits). For each file that
// comes back whole and in order, onFile gets its index in paths and its
// bytes, before the next file is read; bytes of a file whose transfer
// breaks off are never passed on.
//
// The result has one File per path, always, in the order of paths. The
// error is set when the call itself failed: the deadline (FilesTimeout),
// the caller's cancel, a gRPC error (Unimplemented from an old agent) or
// a *ProtocolError. The paths it left without an answer are then
// FileError, with the reason in Detail.
//
// Nothing from the agent is trusted: each header must name the next
// requested path, no more bytes than the caps and the header's own size
// are accepted, and the stream must answer every path before it ends.
func (c *Client) GetFiles(ctx context.Context, paths []string, maxFile, maxTotal uint64,
	onFile func(index int, data []byte)) ([]File, error) {
	req := &agentv1.GetFilesRequest{Paths: paths, MaxFileBytes: maxFile, MaxTotalBytes: maxTotal}
	perFile, total, err := agent.CheckGetFiles(req)
	if err != nil {
		return nil, fmt.Errorf("agentclient: get files: %w", err)
	}
	out := make([]File, len(paths))
	for i, p := range paths {
		out[i].Path = p
	}
	g := &getter{out: out, onFile: onFile, perFile: perFile, left: total}
	err = g.run(ctx, c.api, req)
	if err != nil {
		g.abandon(err)
	}
	return out, err
}

// getter is one GetFiles call's bookkeeping.
type getter struct {
	out     []File
	onFile  func(int, []byte)
	perFile uint64
	left    uint64 // of the total cap

	next    int    // the index of the next header expected
	open    bool   // a file's bytes are being received (index next-1)
	room    uint64 // how many more bytes the open file may have
	claimed uint64 // the open file's size, as the agent claims it
	data    []byte // the open file's bytes so far
}

func (g *getter) run(ctx context.Context, api agentv1.AgentServiceClient, req *agentv1.GetFilesRequest) error {
	ctx, cancel := context.WithTimeout(ctx, FilesTimeout)
	defer cancel()
	stream, err := api.GetFiles(ctx, req)
	if err != nil {
		return fmt.Errorf("agentclient: get files: %w", err)
	}
	for {
		msg, err := stream.Recv()
		if err != nil {
			switch {
			case errors.Is(err, io.EOF):
				g.close()
				if g.next < len(g.out) {
					return &ProtocolError{Reason: fmt.Sprintf("get files: the stream ended after %d of %d paths", g.next, len(g.out))}
				}
				return nil
			case ctx.Err() != nil:
				if cause := context.Cause(ctx); !errors.Is(cause, ctx.Err()) {
					return fmt.Errorf("agentclient: get files: %w: %w", ctx.Err(), cause)
				}
				return fmt.Errorf("agentclient: get files: %w", ctx.Err())
			default:
				return fmt.Errorf("agentclient: get files: %w", err)
			}
		}
		switch ev := msg.GetEvent().(type) {
		case *agentv1.GetFilesResponse_Header:
			err = g.header(ev.Header)
		case *agentv1.GetFilesResponse_Data:
			err = g.chunk(ev.Data)
		default:
			err = &ProtocolError{Reason: "get files: an empty event"}
		}
		if err != nil {
			return err // cancel() ends the stream
		}
	}
}

// header handles the next path's header.
func (g *getter) header(h *agentv1.FileHeader) error {
	if h == nil {
		h = &agentv1.FileHeader{}
	}
	g.close()
	if g.next >= len(g.out) {
		return &ProtocolError{Reason: "get files: a header after every path was answered"}
	}
	f := &g.out[g.next]
	if h.GetPath() != f.Path {
		return &ProtocolError{Reason: fmt.Sprintf("get files: header %d is not for the path asked for there", g.next)}
	}
	g.next++
	switch h.GetStatus() {
	case agentv1.FileStatus_FILE_STATUS_OK:
		g.open, g.claimed, g.data = true, h.GetSize(), nil
		g.room = min(g.perFile, g.left, h.GetSize())
		f.ReportedSize = h.GetSize()
	case agentv1.FileStatus_FILE_STATUS_MISSING:
		f.Status = FileMissing
	case agentv1.FileStatus_FILE_STATUS_NOT_REGULAR:
		f.Status = FileNotRegular
	case agentv1.FileStatus_FILE_STATUS_ERROR:
		f.Status, f.Detail = FileError, "the agent could not read it"
		f.AgentError = cutString(h.GetError(), maxAgentError)
	default:
		g.next-- // leave it for abandon
		return &ProtocolError{Reason: fmt.Sprintf("get files: unknown file status %d", int32(h.GetStatus()))}
	}
	return nil
}

// chunk handles the next piece of the open file.
func (g *getter) chunk(p []byte) error {
	if !g.open {
		return &ProtocolError{Reason: "get files: file bytes without a file"}
	}
	if uint64(len(p)) > g.room {
		g.open = false
		g.next-- // the open file is not answered: abandon marks it
		return &ProtocolError{Reason: "get files: more bytes than the caps and the file's size allow"}
	}
	g.data = append(g.data, p...)
	g.room -= uint64(len(p))
	return nil
}

// close finishes the open file, if there is one, and passes it on.
func (g *getter) close() {
	if !g.open {
		return
	}
	g.open = false
	i := g.next - 1
	f := &g.out[i]
	n := uint64(len(g.data))
	g.left -= n
	f.Size = n
	f.Status = FileReturned
	if n < g.claimed {
		f.Status = FileTruncated
	}
	if n > 0 {
		sum := sha256.Sum256(g.data)
		f.SHA256 = hex.EncodeToString(sum[:])
	}
	if g.onFile != nil {
		g.onFile(i, g.data)
	}
	g.data = nil
}

// abandon marks every path still without an answer as FileError because
// of err. Detail is in the host's own words; the gRPC error's message
// (which an agent can write) goes to AgentError, as untrusted text.
func (g *getter) abandon(err error) {
	if g.open { // the file being received is not answered
		g.open, g.data = false, nil
		g.next--
	}
	detail, agentText := "the transfer failed", ""
	var pe *ProtocolError
	var se interface{ GRPCStatus() *status.Status }
	switch {
	case errors.As(err, &pe):
		detail = "the transfer was stopped: the agent broke the protocol (" + pe.Reason + ")"
	case errors.Is(err, context.DeadlineExceeded):
		detail = fmt.Sprintf("the transfer did not finish within its deadline (at most %v)", FilesTimeout)
	case errors.Is(err, context.Canceled):
		detail = "the transfer was cancelled"
	case errors.As(err, &se):
		st := se.GRPCStatus()
		detail = fmt.Sprintf("the call to the agent failed (%s)", st.Code())
		agentText = cutString(st.Message(), maxAgentError)
	}
	for i := g.next; i < len(g.out); i++ {
		g.out[i] = File{Path: g.out[i].Path, Status: FileError, Detail: detail, AgentError: agentText}
	}
}

// cutString cuts s to at most n bytes (the caller cleans it for display).
func cutString(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
