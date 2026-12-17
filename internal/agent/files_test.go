package agent_test

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/redwan-cpp/MicroVM/internal/agent"
	agentv1 "github.com/redwan-cpp/MicroVM/internal/gen/sandbox/agent/v1"
)

func TestCheckPath(t *testing.T) {
	long := strings.Repeat("a", agent.MaxComponentLen)
	for _, ok := range []string{
		"a", "data.csv", "A-b_c.9", "x/y/z", "...a", "a..b", long,
		"1/2/3/4/5/6", strings.Repeat("a/", 5) + strings.Repeat("b", 64), ".hidden",
	} {
		if err := agent.CheckPath(ok); err != nil {
			t.Errorf("CheckPath(%q) = %v, want nil", ok, err)
		}
	}
	for name, bad := range map[string]string{
		"empty":            "",
		"absolute":         "/etc/passwd",
		"traversal":        "../x",
		"inner traversal":  "a/../../x",
		"dot":              "./a",
		"dot only":         ".",
		"trailing slash":   "a/",
		"double slash":     "a//b",
		"backslash":        `a\b`,
		"NUL":              "a\x00b",
		"newline":          "a\nb",
		"escape":           "a\x1b[31m",
		"space":            "a b",
		"colon":            "a:b",
		"non-ASCII":        "café",
		"long component":   long + "a",
		"too deep":         "1/2/3/4/5/6/7",
		"too long":         strings.Repeat("abcdefghi/", 20) + "x",
		"tilde":            "~/x",
		"star":             "*.csv",
		"percent encoding": "a%2fb",
	} {
		if err := agent.CheckPath(bad); err == nil {
			t.Errorf("%s: CheckPath(%q) = nil, want an error", name, bad)
		} else if strings.ContainsAny(err.Error(), "\x00\x1b\n") {
			t.Errorf("%s: the error echoes control characters: %q", name, err)
		}
	}
}

func TestCheckPaths(t *testing.T) {
	for name, tc := range map[string]struct {
		paths []string
		ok    bool
	}{
		"distinct":          {[]string{"a", "b", "c/d", "c/e"}, true},
		"case variants":     {[]string{"a", "A"}, true}, // ext4 is case-sensitive: two files
		"duplicate":         {[]string{"a", "b", "a"}, false},
		"prefix conflict":   {[]string{"a", "a/b"}, false},
		"deep conflict":     {[]string{"x/y/z/w", "x/y"}, false},
		"name prefix is ok": {[]string{"ab", "a/b", "abc/d"}, true},
	} {
		err := agent.CheckPaths(tc.paths, "path")
		if (err == nil) != tc.ok {
			t.Errorf("%s: CheckPaths(%q) = %v, want ok=%v", name, tc.paths, err, tc.ok)
		}
	}
}

func files(n, size int) []*agentv1.InputFile {
	var out []*agentv1.InputFile
	for i := range n {
		out = append(out, &agentv1.InputFile{Path: "f" + strings.Repeat("x", i), Content: bytes.Repeat([]byte("y"), size)})
	}
	return out
}

func TestCheckInputFilesLimits(t *testing.T) {
	for name, tc := range map[string]struct {
		files []*agentv1.InputFile
		ok    bool
	}{
		"none":                {nil, true},
		"16 files":            {files(agent.MaxInputFiles, 1), true},
		"17 files":            {files(agent.MaxInputFiles+1, 1), false},
		"one at 128 KiB":      {files(1, agent.MaxInputFileSize), true},
		"one over 128 KiB":    {files(1, agent.MaxInputFileSize+1), false},
		"512 KiB in all":      {files(4, agent.MaxInputFileSize), true},
		"over 512 KiB in all": {append(files(4, agent.MaxInputFileSize), &agentv1.InputFile{Path: "z", Content: []byte("1")}), false},
		"empty file":          {[]*agentv1.InputFile{{Path: "empty"}}, true},
		"bad name":            {[]*agentv1.InputFile{{Path: "../x"}}, false},
		"prefix conflict":     {[]*agentv1.InputFile{{Path: "a"}, {Path: "a/b"}}, false},
	} {
		if err := agent.CheckInputFiles(tc.files); (err == nil) != tc.ok {
			t.Errorf("%s: CheckInputFiles = %v, want ok=%v", name, err, tc.ok)
		}
	}
}

func TestOutputLimits(t *testing.T) {
	for _, tc := range []struct {
		file, total       uint64
		wantFile, wantTot uint64
		ok                bool
	}{
		{0, 0, agent.DefaultOutputFileLimit, agent.DefaultOutputTotalLimit, true}, // 0 is the default, never "no limit"
		{1, 1, 1, 1, true},
		{agent.MaxOutputFileLimit, agent.MaxOutputTotalLimit, agent.MaxOutputFileLimit, agent.MaxOutputTotalLimit, true},
		{agent.MaxOutputFileLimit + 1, 0, 0, 0, false},
		{0, agent.MaxOutputTotalLimit + 1, 0, 0, false},
		{16 << 10, 8 << 10, 8 << 10, 8 << 10, true}, // a file never gets more than all of them
	} {
		f, tot, err := agent.OutputLimits(tc.file, tc.total)
		if (err == nil) != tc.ok || f != tc.wantFile || tot != tc.wantTot {
			t.Errorf("OutputLimits(%d, %d) = %d, %d, %v; want %d, %d, ok=%v", tc.file, tc.total, f, tot, err, tc.wantFile, tc.wantTot, tc.ok)
		}
	}
	if _, _, err := agent.CheckGetFiles(&agentv1.GetFilesRequest{Paths: make([]string, agent.MaxOutputPaths+1)}); err == nil {
		t.Error("17 output paths accepted")
	}
}

// TestPutFilesRequestFitsTheMessageLimit: the largest valid PutFiles
// request (16 files of the longest name, 512 KiB of content) fits the
// agent's 1 MiB message limit with room to spare.
func TestPutFilesRequestFitsTheMessageLimit(t *testing.T) {
	req := &agentv1.PutFilesRequest{}
	for i := range agent.MaxInputFiles {
		name := strings.Repeat("n", 60) + "/" + strings.Repeat("m", 60) + "/" + strings.Repeat("o", 60) + "/" + string(rune('a'+i)) + strings.Repeat("p", 16)
		size := 0
		if i < agent.MaxInputTotal/agent.MaxInputFileSize {
			size = agent.MaxInputFileSize
		}
		req.Files = append(req.Files, &agentv1.InputFile{Path: name, Content: make([]byte, size), Executable: true})
	}
	if err := agent.CheckInputFiles(req.GetFiles()); err != nil {
		t.Fatalf("the largest request is invalid: %v", err)
	}
	if n := proto.Size(req); n > agent.MaxRequestSize-64<<10 {
		t.Errorf("the largest PutFiles request is %d bytes; it must stay well under %d", n, agent.MaxRequestSize)
	}
}

// newFileAgent returns an agent whose scratch folder is a test folder,
// already "mounted", and that folder.
func newFileAgent(t *testing.T) (agentv1.AgentServiceClient, string) {
	t.Helper()
	scratch := &fakeScratch{dir: t.TempDir()}
	client := newClient(t, agent.NewServer(agent.Config{Clock: &fakeClock{}, Entropy: &fakeEntropy{}, Scratch: scratch}))
	if _, err := client.MountScratch(t.Context(), &agentv1.MountScratchRequest{SizeBytes: 64 << 20}); err != nil {
		t.Fatal(err)
	}
	return client, scratch.dir
}

func TestPutFilesWritesWithTheRightModes(t *testing.T) {
	client, dir := newFileAgent(t)
	_, err := client.PutFiles(t.Context(), &agentv1.PutFilesRequest{Files: []*agentv1.InputFile{
		{Path: "data.csv", Content: []byte("a,b\n1,2\n")},
		{Path: "bin/run.sh", Content: []byte("#!/bin/sh\necho hi\n"), Executable: true},
		{Path: "deep/er/still/x.txt", Content: nil},
	}})
	if err != nil {
		t.Fatalf("PutFiles: %v", err)
	}
	for path, want := range map[string]os.FileMode{"data.csv": 0o644, "bin/run.sh": 0o755, "deep/er/still/x.txt": 0o644,
		"bin": os.ModeDir | 0o755, "deep/er": os.ModeDir | 0o755} {
		info, err := os.Lstat(filepath.Join(dir, path))
		if err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		if got := info.Mode() & (os.ModeType | os.ModePerm); got != want {
			t.Errorf("%s: mode %v, want %v", path, got, want)
		}
	}
	//nolint:gosec // G304: a test folder
	if got, _ := os.ReadFile(filepath.Join(dir, "data.csv")); string(got) != "a,b\n1,2\n" {
		t.Errorf("data.csv = %q", got)
	}
	// The executable one runs.
	if got := mustExecute(t, client, &agentv1.ExecRequest{Argv: []string{"./bin/run.sh"}}).stdout.String(); got != "hi\n" {
		t.Errorf("./bin/run.sh printed %q", got)
	}
}

func TestPutFilesIsRefusedOutOfOrder(t *testing.T) {
	// Before MountScratch.
	scratch := &fakeScratch{dir: t.TempDir()}
	client := newClient(t, agent.NewServer(agent.Config{Scratch: scratch}))
	one := &agentv1.PutFilesRequest{Files: []*agentv1.InputFile{{Path: "a", Content: []byte("1")}}}
	if _, err := client.PutFiles(t.Context(), one); status.Code(err) != codes.FailedPrecondition {
		t.Errorf("PutFiles before MountScratch: %v, want FailedPrecondition", err)
	}
	if _, err := client.MountScratch(t.Context(), &agentv1.MountScratchRequest{SizeBytes: 1 << 20}); err != nil {
		t.Fatal(err)
	}
	// Once is fine; a second time is not.
	if _, err := client.PutFiles(t.Context(), one); err != nil {
		t.Fatalf("PutFiles: %v", err)
	}
	two := &agentv1.PutFilesRequest{Files: []*agentv1.InputFile{{Path: "b"}}}
	if _, err := client.PutFiles(t.Context(), two); status.Code(err) != codes.FailedPrecondition {
		t.Errorf("a second PutFiles: %v, want FailedPrecondition", err)
	}

	// An Exec before MountScratch (as in the VM a snapshot is made
	// from) does not count; one after it does.
	scratch3 := &fakeScratch{dir: t.TempDir()}
	client3 := newClient(t, agent.NewServer(agent.Config{Scratch: scratch3}))
	mustExecute(t, client3, &agentv1.ExecRequest{Argv: []string{"true"}})
	if _, err := client3.MountScratch(t.Context(), &agentv1.MountScratchRequest{SizeBytes: 1 << 20}); err != nil {
		t.Fatal(err)
	}
	if _, err := client3.PutFiles(t.Context(), one); err != nil {
		t.Errorf("PutFiles after an Exec before MountScratch: %v", err)
	}

	// After an Exec.
	client2, _ := newFileAgent(t)
	mustExecute(t, client2, &agentv1.ExecRequest{Argv: []string{"true"}})
	if _, err := client2.PutFiles(t.Context(), one); status.Code(err) != codes.FailedPrecondition {
		t.Errorf("PutFiles after Exec: %v, want FailedPrecondition", err)
	}
}

func TestPutFilesRefusesBadRequests(t *testing.T) {
	client, dir := newFileAgent(t)
	for name, files := range map[string][]*agentv1.InputFile{
		"traversal":       {{Path: "../escape"}},
		"absolute":        {{Path: "/etc/x"}},
		"too big":         {{Path: "big", Content: make([]byte, agent.MaxInputFileSize+1)}},
		"prefix conflict": {{Path: "a"}, {Path: "a/b"}},
	} {
		_, err := client.PutFiles(t.Context(), &agentv1.PutFilesRequest{Files: files})
		if status.Code(err) != codes.InvalidArgument {
			t.Errorf("%s: %v, want InvalidArgument", name, err)
		}
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Errorf("refused requests left %d entries in /work", len(entries))
	}
}

func TestPutFilesNeverFollowsALink(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	// Something (not the agent) left a link in /work: PutFiles must not
	// write through it, as a folder or as a file.
	if err := os.Symlink(outside, filepath.Join(dir, "sub")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "f"), filepath.Join(dir, "f")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"sub/x", "f"} {
		srv := agent.NewServer(agent.Config{Scratch: &fakeScratch{dir: dir}})
		c := newClient(t, srv)
		if _, err := c.MountScratch(t.Context(), &agentv1.MountScratchRequest{SizeBytes: 1}); err != nil {
			t.Fatal(err)
		}
		if _, err := c.PutFiles(t.Context(), &agentv1.PutFilesRequest{Files: []*agentv1.InputFile{{Path: p, Content: []byte("x")}}}); err == nil {
			t.Errorf("PutFiles(%s) through a link succeeded", p)
		}
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Errorf("a file was written outside /work: %v", entries)
	}
}

// getFiles runs GetFiles to its end and returns the headers and each
// path's bytes.
func getFiles(t *testing.T, client agentv1.AgentServiceClient, req *agentv1.GetFilesRequest) ([]*agentv1.FileHeader, [][]byte, error) {
	t.Helper()
	stream, err := client.GetFiles(t.Context(), req)
	if err != nil {
		return nil, nil, err
	}
	var headers []*agentv1.FileHeader
	var data [][]byte
	for {
		msg, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return headers, data, nil
		}
		if err != nil {
			return headers, data, err
		}
		switch ev := msg.GetEvent().(type) {
		case *agentv1.GetFilesResponse_Header:
			headers = append(headers, ev.Header)
			data = append(data, nil)
		case *agentv1.GetFilesResponse_Data:
			if len(ev.Data) > agent.MaxChunk {
				t.Errorf("a chunk of %d bytes", len(ev.Data))
			}
			data[len(data)-1] = append(data[len(data)-1], ev.Data...)
		}
	}
}

func TestGetFilesStatuses(t *testing.T) {
	client, dir := newFileAgent(t)
	big := bytes.Repeat([]byte("0123456789abcdef"), 10<<10) // 160 KiB: several chunks
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(filepath.Join(dir, "out.json"), []byte(`{"ok":true}`), 0o600))
	must(os.WriteFile(filepath.Join(dir, "big.bin"), big, 0o600))
	must(os.Mkdir(filepath.Join(dir, "adir"), 0o700))
	must(os.Symlink("out.json", filepath.Join(dir, "link")))
	must(os.Symlink("/etc", filepath.Join(dir, "etclink")))
	must(os.WriteFile(filepath.Join(dir, "big.bin2"), nil, 0o600)) // a file, so big.bin2/x is "not a folder"
	must(unix.Mkfifo(filepath.Join(dir, "fifo"), 0o600))           // nobody writes: opening must not hang

	headers, data, err := getFiles(t, client, &agentv1.GetFilesRequest{
		Paths: []string{"out.json", "big.bin", "missing", "adir", "link", "fifo", "etclink/passwd", "big.bin2/x"},
	})
	if err != nil {
		t.Fatalf("GetFiles: %v", err)
	}
	want := []agentv1.FileStatus{
		agentv1.FileStatus_FILE_STATUS_OK, agentv1.FileStatus_FILE_STATUS_OK, agentv1.FileStatus_FILE_STATUS_MISSING,
		agentv1.FileStatus_FILE_STATUS_NOT_REGULAR, agentv1.FileStatus_FILE_STATUS_NOT_REGULAR,
		agentv1.FileStatus_FILE_STATUS_NOT_REGULAR, agentv1.FileStatus_FILE_STATUS_NOT_REGULAR,
		agentv1.FileStatus_FILE_STATUS_MISSING,
	}
	if len(headers) != len(want) {
		t.Fatalf("%d headers, want %d", len(headers), len(want))
	}
	for i, h := range headers {
		if h.GetStatus() != want[i] {
			t.Errorf("%s: %v, want %v", h.GetPath(), h.GetStatus(), want[i])
		}
	}
	if string(data[0]) != `{"ok":true}` || headers[0].GetSize() != 11 {
		t.Errorf("out.json: %q, size %d", data[0], headers[0].GetSize())
	}
	if !bytes.Equal(data[1], big) {
		t.Errorf("big.bin: %d bytes back, want %d", len(data[1]), len(big))
	}
	for i := 2; i < len(data); i++ {
		if len(data[i]) != 0 {
			t.Errorf("%s: %d bytes sent for a file that was not read", headers[i].GetPath(), len(data[i]))
		}
	}
}

func TestGetFilesCaps(t *testing.T) {
	client, dir := newFileAgent(t)
	for _, name := range []string{"a", "b", "c"} {
		if err := os.WriteFile(filepath.Join(dir, name), bytes.Repeat([]byte(name), 100), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	headers, data, err := getFiles(t, client, &agentv1.GetFilesRequest{Paths: []string{"a", "b", "c"}, MaxFileBytes: 60, MaxTotalBytes: 100})
	if err != nil {
		t.Fatal(err)
	}
	// a: 60 of 100 (per-file cap); b: 40 (what the total leaves); c: none.
	for i, want := range []int{60, 40, 0} {
		if len(data[i]) != want || headers[i].GetSize() != 100 {
			t.Errorf("%s: %d bytes of %d, want %d of 100", headers[i].GetPath(), len(data[i]), headers[i].GetSize(), want)
		}
	}
	if _, _, err := getFiles(t, client, &agentv1.GetFilesRequest{Paths: []string{"../x"}}); status.Code(err) != codes.InvalidArgument {
		t.Errorf("GetFiles(../x): %v, want InvalidArgument", err)
	}
	if _, _, err := getFiles(t, client, &agentv1.GetFilesRequest{Paths: []string{"a"}, MaxFileBytes: agent.MaxOutputFileLimit + 1}); status.Code(err) != codes.InvalidArgument {
		t.Errorf("GetFiles over the cap ceiling: %v, want InvalidArgument", err)
	}
}

func TestGetFilesBeforeMountScratch(t *testing.T) {
	client := newClient(t, agent.NewServer(agent.Config{Scratch: &fakeScratch{dir: t.TempDir()}}))
	if _, _, err := getFiles(t, client, &agentv1.GetFilesRequest{Paths: []string{"a"}}); status.Code(err) != codes.FailedPrecondition {
		t.Errorf("GetFiles before MountScratch: %v, want FailedPrecondition", err)
	}
}
