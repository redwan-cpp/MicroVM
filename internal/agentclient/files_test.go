package agentclient

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/redwan-cpp/MicroVM/internal/agent"
	agentv1 "github.com/redwan-cpp/MicroVM/internal/gen/sandbox/agent/v1"
)

// filesAgent is a fake agent whose PutFiles and GetFiles each test
// scripts: what a guest that replaced the agent could send.
type filesAgent struct {
	agentv1.UnimplementedAgentServiceServer
	put func(*agentv1.PutFilesRequest) error
	get func(*agentv1.GetFilesRequest, agentv1.AgentService_GetFilesServer) error
}

func (f *filesAgent) PutFiles(_ context.Context, req *agentv1.PutFilesRequest) (*agentv1.PutFilesResponse, error) {
	if err := f.put(req); err != nil {
		return nil, err
	}
	return &agentv1.PutFilesResponse{}, nil
}

func (f *filesAgent) GetFiles(req *agentv1.GetFilesRequest, stream agentv1.AgentService_GetFilesServer) error {
	return f.get(req, stream)
}

func hdr(path string, st agentv1.FileStatus, size uint64) *agentv1.GetFilesResponse {
	return &agentv1.GetFilesResponse{Event: &agentv1.GetFilesResponse_Header{Header: &agentv1.FileHeader{Path: path, Status: st, Size: size}}}
}

func dat(p []byte) *agentv1.GetFilesResponse {
	return &agentv1.GetFilesResponse{Event: &agentv1.GetFilesResponse_Data{Data: p}}
}

const ok = agentv1.FileStatus_FILE_STATUS_OK

// script returns a GetFiles that sends evs and ends.
func script(evs ...*agentv1.GetFilesResponse) func(*agentv1.GetFilesRequest, agentv1.AgentService_GetFilesServer) error {
	return func(_ *agentv1.GetFilesRequest, stream agentv1.AgentService_GetFilesServer) error {
		for _, ev := range evs {
			if err := stream.Send(ev); err != nil {
				return err
			}
		}
		return nil
	}
}

// collect runs GetFiles and records what onFile got.
func collect(ctx context.Context, t *testing.T, c *Client, paths []string, maxFile, maxTotal uint64) ([]File, map[int][]byte, error) {
	t.Helper()
	got := map[int][]byte{}
	files, err := c.GetFiles(ctx, paths, maxFile, maxTotal, func(i int, data []byte) {
		if _, dup := got[i]; dup {
			t.Errorf("onFile called twice for %d", i)
		}
		got[i] = bytes.Clone(data)
	})
	if len(files) != len(paths) && err == nil {
		t.Fatalf("%d files for %d paths", len(files), len(paths))
	}
	return files, got, err
}

func sum(p []byte) string {
	s := sha256.Sum256(p)
	return hex.EncodeToString(s[:])
}

func TestGetFilesNormal(t *testing.T) {
	c := serve(t, &filesAgent{get: script(
		hdr("a.json", ok, 5), dat([]byte("he")), dat([]byte("llo")),
		hdr("gone", agentv1.FileStatus_FILE_STATUS_MISSING, 0),
		hdr("dir", agentv1.FileStatus_FILE_STATUS_NOT_REGULAR, 0),
		&agentv1.GetFilesResponse{Event: &agentv1.GetFilesResponse_Header{Header: &agentv1.FileHeader{
			Path: "bad", Status: agentv1.FileStatus_FILE_STATUS_ERROR, Error: "EIO \x1b[31m" + strings.Repeat("x", 5000)}}},
		hdr("cut", ok, 100), dat([]byte("0123456789")),
	)})
	files, got, err := collect(t.Context(), t, c, []string{"a.json", "gone", "dir", "bad", "cut"}, 0, 0)
	if err != nil {
		t.Fatalf("GetFiles: %v", err)
	}
	want := []FileStatus{FileReturned, FileMissing, FileNotRegular, FileError, FileTruncated}
	for i, f := range files {
		if f.Status != want[i] {
			t.Errorf("%s: %v, want %v", f.Path, f.Status, want[i])
		}
	}
	if string(got[0]) != "hello" || files[0].Size != 5 || files[0].SHA256 != sum([]byte("hello")) {
		t.Errorf("a.json: %q, %+v", got[0], files[0])
	}
	if len(files[3].AgentError) > maxAgentError || files[3].Detail == "" {
		t.Errorf("bad: agent error of %d bytes, detail %q", len(files[3].AgentError), files[3].Detail)
	}
	if files[4].Size != 10 || files[4].ReportedSize != 100 || string(got[4]) != "0123456789" {
		t.Errorf("cut: %+v", files[4])
	}
	if _, ok := got[1]; ok {
		t.Error("onFile called for a missing file")
	}
}

// TestGetFilesHostileAgents: none of these may pass on bytes it should
// not, exceed a cap, or leave a path without a status.
func TestGetFilesHostileAgents(t *testing.T) {
	big := bytes.Repeat([]byte("A"), agent.MaxChunk)
	for name, tc := range map[string]struct {
		get      func(*agentv1.GetFilesRequest, agentv1.AgentService_GetFilesServer) error
		maxFile  uint64
		passedOn map[int]int // index → bytes onFile got
	}{
		"more bytes than the header's size": {
			get: script(hdr("a", ok, 2), dat([]byte("abc"))),
		},
		"more bytes than the per-file cap": {
			get:     script(hdr("a", ok, 1<<20), dat(big), dat(big)),
			maxFile: agent.MaxChunk + 10,
		},
		"a huge claimed size and a flood": {
			get: func(_ *agentv1.GetFilesRequest, s agentv1.AgentService_GetFilesServer) error {
				if err := s.Send(hdr("a", ok, math.MaxUint64)); err != nil {
					return err
				}
				for {
					if err := s.Send(dat(big)); err != nil {
						return err
					}
				}
			},
		},
		"a path nobody asked for": {
			get:      script(hdr("a", ok, 1), dat([]byte("1")), hdr("../../etc/shadow", ok, 1), dat([]byte("2"))),
			passedOn: map[int]int{0: 1},
		},
		"the same path twice": {
			get:      script(hdr("a", ok, 1), dat([]byte("1")), hdr("a", ok, 1), dat([]byte("2"))),
			passedOn: map[int]int{0: 1},
		},
		"out of order": {
			get: script(hdr("b", ok, 1), dat([]byte("1"))),
		},
		"data before a header": {
			get: script(dat([]byte("x"))),
		},
		"data after a missing file": {
			get:      script(hdr("a", agentv1.FileStatus_FILE_STATUS_MISSING, 0), dat([]byte("x"))),
			passedOn: map[int]int{0: 0}, // a keeps its answer, MISSING
		},
		"an unknown status": {
			get: script(hdr("a", agentv1.FileStatus(99), 0)),
		},
		"an empty event": {
			get: script(&agentv1.GetFilesResponse{}),
		},
		"a header after the last path": {
			get:      script(hdr("a", ok, 0), hdr("b", ok, 0), hdr("c", ok, 0)),
			passedOn: map[int]int{0: 0, 1: 0},
		},
		"the stream ends early": {
			get:      script(hdr("a", ok, 1), dat([]byte("1"))),
			passedOn: map[int]int{0: 1},
		},
		"an error status": {
			get: func(*agentv1.GetFilesRequest, agentv1.AgentService_GetFilesServer) error {
				return status.Error(codes.Internal, "/host/path \x1b]0;pwned\x07")
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := serve(t, &filesAgent{get: tc.get})
			files, got, err := collect(t.Context(), t, c, []string{"a", "b"}, tc.maxFile, 0)
			if err == nil {
				t.Fatal("GetFiles succeeded")
			}
			if len(files) != 2 {
				t.Fatalf("%d files, want 2", len(files))
			}
			for i, f := range files {
				if f.Status == 0 {
					t.Errorf("%s has no status", f.Path)
				}
				if want, ok := tc.passedOn[i]; ok {
					if len(got[i]) != want {
						t.Errorf("%s: %d bytes passed on, want %d", f.Path, len(got[i]), want)
					}
				} else if f.Status != FileError {
					t.Errorf("%s: %v, want ERROR", f.Path, f.Status)
				} else if _, passed := got[i]; passed {
					t.Errorf("%s: bytes of a failed file were passed on", f.Path)
				}
				if strings.ContainsAny(f.Detail, "\x1b\x07") {
					t.Errorf("%s: the host's detail quotes the agent: %q", f.Path, f.Detail)
				}
			}
		})
	}
}

func TestGetFilesOversizedMessageIsRefused(t *testing.T) {
	c := serve(t, &filesAgent{get: script(hdr("a", ok, 1<<20), dat(make([]byte, 100<<10)))})
	files, got, err := collect(t.Context(), t, c, []string{"a"}, 0, 0)
	if status.Code(err) != codes.ResourceExhausted || files[0].Status != FileError || len(got) != 0 {
		t.Errorf("a 100 KiB message: %v, %+v; want ResourceExhausted and an ERROR file", err, files[0])
	}
}

func TestGetFilesTotalCapIsTheHosts(t *testing.T) {
	// The agent ignores the total cap of 6 bytes: 4 + 4 is refused at the
	// second file, which never reaches onFile.
	c := serve(t, &filesAgent{get: script(hdr("a", ok, 4), dat([]byte("1234")), hdr("b", ok, 4), dat([]byte("5678")))})
	files, got, err := collect(t.Context(), t, c, []string{"a", "b"}, 0, 6)
	var pe *ProtocolError
	if !errors.As(err, &pe) || files[0].Status != FileReturned || files[1].Status != FileError || len(got) != 1 {
		t.Errorf("err %v, files %+v, passed on %d; want a protocol error at b", err, files, len(got))
	}
}

// TestGetFilesHangingAgentHitsTheDeadline: an agent that never answers
// is stopped by the caller's deadline (FilesTimeout is the same kind of
// bound, 10 s); every path gets ERROR. Nothing here measures time.
func TestGetFilesHangingAgentHitsTheDeadline(t *testing.T) {
	c := serve(t, &filesAgent{get: func(_ *agentv1.GetFilesRequest, s agentv1.AgentService_GetFilesServer) error {
		<-s.Context().Done()
		return s.Context().Err()
	}})
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	files, _, err := collect(ctx, t, c, []string{"a"}, 0, 0)
	if !errors.Is(err, context.DeadlineExceeded) || files[0].Status != FileError || !strings.Contains(files[0].Detail, "deadline") {
		t.Errorf("err %v, file %+v; want the deadline and ERROR", err, files[0])
	}
}

// TestGetFilesCancelledMidway: the caller cancels while a file is half
// sent; that file and the rest are ERROR and none of their bytes are
// passed on.
func TestGetFilesCancelledMidway(t *testing.T) {
	c := serve(t, &filesAgent{get: func(_ *agentv1.GetFilesRequest, s agentv1.AgentService_GetFilesServer) error {
		for _, ev := range []*agentv1.GetFilesResponse{hdr("a", ok, 1), dat([]byte("1")), hdr("b", ok, 10), dat([]byte("half"))} {
			if err := s.Send(ev); err != nil {
				return err
			}
		}
		<-s.Context().Done()
		return nil
	}})
	ctx, cancel := context.WithCancelCause(t.Context())
	got := map[int][]byte{}
	files, err := c.GetFiles(ctx, []string{"a", "b", "c"}, 0, 0, func(i int, data []byte) {
		got[i] = bytes.Clone(data)
		cancel(errors.New("the caller went away")) // b's header is in: b is half sent
	})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want Canceled", err)
	}
	if files[0].Status != FileReturned || files[1].Status != FileError || files[2].Status != FileError {
		t.Errorf("files = %+v", files)
	}
	if len(got) != 1 || string(got[0]) != "1" {
		t.Errorf("passed on %v; want only a", got)
	}
}

func TestPutFilesChecksOnTheHost(t *testing.T) {
	called := false
	c := serve(t, &filesAgent{put: func(*agentv1.PutFilesRequest) error { called = true; return nil }})
	err := c.PutFiles(t.Context(), []*agentv1.InputFile{{Path: "../x"}})
	if err == nil || called {
		t.Errorf("err %v, called %v; want a refusal before the agent", err, called)
	}
	if err := c.PutFiles(t.Context(), []*agentv1.InputFile{{Path: "x", Content: []byte("1")}}); err != nil || !called {
		t.Errorf("a valid PutFiles: %v", err)
	}
}

func TestOldAgentIsUnimplemented(t *testing.T) {
	c := serve(t, &fakeAgent{}) // knows neither call
	if err := c.PutFiles(t.Context(), []*agentv1.InputFile{{Path: "x"}}); status.Code(err) != codes.Unimplemented {
		t.Errorf("PutFiles on an old agent: %v, want Unimplemented", err)
	}
	files, _, err := collect(t.Context(), t, c, []string{"x"}, 0, 0)
	if status.Code(err) != codes.Unimplemented || files[0].Status != FileError {
		t.Errorf("GetFiles on an old agent: %v, %+v", err, files[0])
	}
}

func TestFilesWithTheRealAgent(t *testing.T) {
	dir := t.TempDir()
	c := serve(t, agent.NewServer(agent.Config{Scratch: dirScratch(dir)}))
	if err := c.MountScratch(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	content := bytes.Repeat([]byte("data "), 20000) // 100 KB: several chunks
	if err := c.PutFiles(t.Context(), []*agentv1.InputFile{{Path: "in/data.txt", Content: content}}); err != nil {
		t.Fatal(err)
	}
	files, got, err := collect(t.Context(), t, c, []string{"in/data.txt", "nope"}, 0, 0)
	if err != nil || files[0].Status != FileReturned || !bytes.Equal(got[0], content) || files[1].Status != FileMissing {
		t.Errorf("err %v, files %+v", err, files)
	}
}

// dirScratch is an agent.Scratch that "mounts" nothing and uses dir.
type dirScratch string

func (dirScratch) Mount(uint64) error { return nil }
func (d dirScratch) Dir() string      { return string(d) }
