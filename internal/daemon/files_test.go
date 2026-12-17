package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/redwan-cpp/MicroVM/internal/agent"
	daemonv1 "github.com/redwan-cpp/MicroVM/internal/gen/sandbox/daemon/v1"
)

var filesPath = []daemonv1.RunState{
	daemonv1.RunState_RUN_STATE_PENDING, daemonv1.RunState_RUN_STATE_RESTORING, daemonv1.RunState_RUN_STATE_MOUNTING,
	daemonv1.RunState_RUN_STATE_PUTTING_FILES, daemonv1.RunState_RUN_STATE_RUNNING, daemonv1.RunState_RUN_STATE_GETTING_FILES,
	daemonv1.RunState_RUN_STATE_STOPPING, daemonv1.RunState_RUN_STATE_DONE,
}

func hexSum(p []byte) string {
	s := sha256.Sum256(p)
	return hex.EncodeToString(s[:])
}

func inputs(n, size int) []*daemonv1.InputFile {
	var out []*daemonv1.InputFile
	for i := range n {
		out = append(out, &daemonv1.InputFile{Path: fmt.Sprintf("in/f%02d", i), Content: bytes.Repeat([]byte("z"), size)})
	}
	return out
}

func TestRunRejectsBadFiles(t *testing.T) {
	h := newHarness(t, 1, 1)
	for name, req := range map[string]*daemonv1.RunRequest{
		"traversal":           {InputFiles: []*daemonv1.InputFile{{Path: "../x"}}},
		"absolute":            {InputFiles: []*daemonv1.InputFile{{Path: "/etc/passwd"}}},
		"backslash":           {InputFiles: []*daemonv1.InputFile{{Path: `a\b`}}},
		"control character":   {InputFiles: []*daemonv1.InputFile{{Path: "a\x1bb"}}},
		"duplicate":           {InputFiles: []*daemonv1.InputFile{{Path: "a"}, {Path: "a"}}},
		"prefix conflict":     {InputFiles: []*daemonv1.InputFile{{Path: "a"}, {Path: "a/b"}}},
		"17 files":            {InputFiles: inputs(agent.MaxInputFiles+1, 1)},
		"one over 128 KiB":    {InputFiles: inputs(1, agent.MaxInputFileSize+1)},
		"over 512 KiB":        {InputFiles: append(inputs(4, agent.MaxInputFileSize), &daemonv1.InputFile{Path: "x", Content: []byte("1")})},
		"stdin and files":     {InputFiles: inputs(4, agent.MaxInputFileSize), Stdin: make([]byte, agent.MaxRunInput-agent.MaxInputTotal+1)},
		"17 output paths":     {OutputPaths: strings.Split("a b c d e f g h i j k l m n o p q", " ")},
		"bad output path":     {OutputPaths: []string{"a/../../b"}},
		"output conflict":     {OutputPaths: []string{"r", "r/s"}},
		"per-file cap > max":  {OutputPaths: []string{"a"}, MaxOutputFileBytes: agent.MaxOutputFileLimit + 1},
		"total cap > max":     {OutputPaths: []string{"a"}, MaxOutputFilesBytes: agent.MaxOutputTotalLimit + 1},
		"deep output path":    {OutputPaths: []string{"1/2/3/4/5/6/7"}},
		"overlong input name": {InputFiles: []*daemonv1.InputFile{{Path: strings.Repeat("a", 65)}}},
	} {
		req.Argv = []string{"echo", "x"}
		_, err := runToEnd(t, h.client, req)
		if status.Code(err) != codes.InvalidArgument {
			t.Errorf("%s: %v, want InvalidArgument", name, err)
		} else if strings.ContainsRune(err.Error(), 0x1b) {
			t.Errorf("%s: the error echoes a control character", name)
		}
	}
	if _, _, restores, _ := h.cloner.stats(); restores != 0 {
		t.Errorf("%d restores for refused requests", restores)
	}
}

// TestRunInputBudget: the largest valid request (stdin and files filling
// their shared budget, the longest names, 16 output paths) fits the
// daemon's 1 MiB message limit, and is accepted.
func TestRunInputBudget(t *testing.T) {
	req := &daemonv1.RunRequest{Argv: []string{"echo", "ok"}, Env: map[string]string{"A": "b"}, Client: strings.Repeat("c", MaxClientLen)}
	long := func(i int) string {
		return strings.Repeat("d", 60) + "/" + strings.Repeat("e", 60) + "/" + strings.Repeat("f", 60) + fmt.Sprintf("/%02d", i) + strings.Repeat("g", 13)
	}
	for i := range agent.MaxInputFiles {
		size := 0
		if i < agent.MaxInputTotal/agent.MaxInputFileSize {
			size = agent.MaxInputFileSize
		}
		req.InputFiles = append(req.InputFiles, &daemonv1.InputFile{Path: long(i), Content: make([]byte, size), Executable: true})
	}
	req.Stdin = make([]byte, agent.MaxRunInput-agent.MaxInputTotal)
	for i := range agent.MaxOutputPaths {
		req.OutputPaths = append(req.OutputPaths, "o"+long(i))
	}
	if n := proto.Size(req); n > MaxRecvMsgSize {
		t.Fatalf("the largest valid request is %d bytes, over the %d-byte message limit", n, MaxRecvMsgSize)
	}
	t.Logf("the largest valid files and stdin leave %d bytes of the message for a longer argv and env", MaxRecvMsgSize-proto.Size(req))
	h := newHarness(t, 1, 1)
	got, err := runToEnd(t, h.client, req)
	if err != nil || got.result.GetOutcome() != daemonv1.Outcome_OUTCOME_EXITED {
		t.Errorf("the largest valid request: %v, %v", err, got.result)
	}
}

func TestRunWithFiles(t *testing.T) {
	h := newHarness(t, 2, 4)
	csv := []byte("a,b\n1,2\n")
	got, err := runToEnd(t, h.client, &daemonv1.RunRequest{
		Argv:        []string{"write", "report.json", `{"rows":1}`},
		InputFiles:  []*daemonv1.InputFile{{Path: "data/in.csv", Content: csv}, {Path: "run.sh", Content: []byte("#!/bin/sh\n"), Executable: true}},
		OutputPaths: []string{"report.json", "missing.txt", "dir", "data/in.csv"},
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if !equalStates(got.states, filesPath) {
		t.Errorf("states %v, want %v", got.states, filesPath)
	}
	res := got.result
	if res.GetOutcome() != daemonv1.Outcome_OUTCOME_EXITED {
		t.Fatalf("result %v", res)
	}
	want := []daemonv1.FileStatus{daemonv1.FileStatus_FILE_STATUS_RETURNED, daemonv1.FileStatus_FILE_STATUS_MISSING,
		daemonv1.FileStatus_FILE_STATUS_NOT_REGULAR, daemonv1.FileStatus_FILE_STATUS_RETURNED}
	if len(res.GetFiles()) != len(want) {
		t.Fatalf("%d files in the result, want %d", len(res.GetFiles()), len(want))
	}
	for i, f := range res.GetFiles() {
		if f.GetStatus() != want[i] {
			t.Errorf("%s: %v, want %v", f.GetPath(), f.GetStatus(), want[i])
		}
	}
	if string(got.files[0]) != `{"rows":1}` || !bytes.Equal(got.files[3], csv) || len(got.files) != 2 {
		t.Errorf("file events %v", got.files)
	}
	if f := res.GetFiles()[0]; f.GetSha256() != hexSum([]byte(`{"rows":1}`)) || f.GetSizeBytes() != 10 {
		t.Errorf("report.json: %v", f)
	}

	// The bytes went only into the Run stream: not into Logs, and the
	// registry's result holds names, sizes and statuses only.
	logs, err := h.client.Logs(t.Context(), &daemonv1.LogsRequest{RunId: res.GetRunId()})
	if err != nil || len(logs.GetChunks()) != 0 || logs.GetOutputBytes() != 0 {
		t.Errorf("Logs = %v, %v; want no output", logs, err)
	}
	info, err := h.client.Get(t.Context(), &daemonv1.GetRequest{RunId: res.GetRunId()})
	if err != nil {
		t.Fatal(err)
	}
	// (report.json's text is in argv, so look for the input file's.)
	if b, _ := proto.Marshal(info); bytes.Contains(b, csv) {
		t.Error("the registry kept a file's bytes")
	}
	if len(info.GetRun().GetResult().GetFiles()) != 4 {
		t.Errorf("Get's result lists %d files", len(info.GetRun().GetResult().GetFiles()))
	}

	// The audit record: the host's hashes, the requested paths and their
	// statuses, and no contents.
	a := auditRuns(t, h.audit)[0]
	if len(a.FilesIn) != 2 || a.FilesIn[0].SHA256 != hexSum(csv) || a.FilesIn[0].Size != len(csv) || !a.FilesIn[1].Executable {
		t.Errorf("files_in = %+v", a.FilesIn)
	}
	if len(a.FilesOut) != 4 || a.FilesOut[0].Status != "RETURNED" || a.FilesOut[0].SHA256 != hexSum([]byte(`{"rows":1}`)) ||
		a.FilesOut[1].Status != "MISSING" || a.FilesOut[2].Status != "NOT_REGULAR" {
		t.Errorf("files_out = %+v", a.FilesOut)
	}
}

func TestRunWithoutFilesMakesNoFileCalls(t *testing.T) {
	h := newHarness(t, 1, 1)
	got, err := runToEnd(t, h.client, &daemonv1.RunRequest{Argv: []string{"echo", "hi"}})
	if err != nil || !equalStates(got.states, happyPath) || got.result.GetFiles() != nil {
		t.Errorf("%v, %v, files %v", err, got.states, got.result.GetFiles())
	}
	h.cloner.mu.Lock()
	defer h.cloner.mu.Unlock()
	if h.cloner.puts != 0 || h.cloner.gets != 0 {
		t.Errorf("%d PutFiles, %d GetFiles for a run without files", h.cloner.puts, h.cloner.gets)
	}
	if a := auditRuns(t, h.audit)[0]; a.FilesIn != nil || a.FilesOut != nil {
		t.Errorf("a run without files records %+v and %+v", a.FilesIn, a.FilesOut)
	}
}

func TestRunReturnsBigFilesInChunks(t *testing.T) {
	h := newHarness(t, 1, 1)
	got, err := runToEnd(t, h.client, &daemonv1.RunRequest{Argv: []string{"big", "out.bin", "200000"}, OutputPaths: []string{"out.bin"},
		MaxOutputFileBytes: 150000})
	if err != nil {
		t.Fatal(err)
	}
	f := got.result.GetFiles()[0]
	if f.GetStatus() != daemonv1.FileStatus_FILE_STATUS_TRUNCATED || f.GetSizeBytes() != 150000 || f.GetReportedSizeBytes() != 200000 {
		t.Errorf("out.bin: %v", f)
	}
	if len(got.files[0]) != 150000 || got.maxFileChunk > agent.MaxChunk || got.fileChunks < 5 {
		t.Errorf("%d bytes in %d chunks (largest %d)", len(got.files[0]), got.fileChunks, got.maxFileChunk)
	}
	if got.result.GetExitCode() != 7 {
		t.Errorf("exit code %d, want 7", got.result.GetExitCode())
	}
}

func TestOutputsAreCollectedOnlyAfterAnExit(t *testing.T) {
	h := newHarness(t, 1, 1)
	for _, tc := range []struct {
		argv []string
		why  string
	}{
		{[]string{"timeout"}, "timed out"},
		{[]string{"flood", "2048"}, "output reached its cap"},
	} {
		req := &daemonv1.RunRequest{Argv: tc.argv, OutputPaths: []string{"a", "b"}, MaxOutputBytes: 1024}
		got, err := runToEnd(t, h.client, req)
		if err != nil {
			t.Fatal(err)
		}
		for _, st := range got.states {
			if st == daemonv1.RunState_RUN_STATE_GETTING_FILES {
				t.Errorf("%s: GETTING_FILES after a run that did not exit", tc.argv[0])
			}
		}
		for _, f := range got.result.GetFiles() {
			if f.GetStatus() != daemonv1.FileStatus_FILE_STATUS_NOT_COLLECTED || !strings.Contains(f.GetDetail(), tc.why) {
				t.Errorf("%s: %v, want NOT_COLLECTED because it %s", tc.argv[0], f, tc.why)
			}
		}
	}
	h.cloner.mu.Lock()
	defer h.cloner.mu.Unlock()
	if h.cloner.gets != 0 {
		t.Errorf("%d GetFiles calls", h.cloner.gets)
	}
}

func TestFailedPutFilesFailsTheRunBeforeTheCommand(t *testing.T) {
	h := newHarness(t, 1, 1)
	h.cloner.putErr = status.Error(codes.ResourceExhausted, `input file "big": no space left on device`)
	got, err := runToEnd(t, h.client, &daemonv1.RunRequest{Argv: []string{"write", "x", "y"},
		InputFiles: []*daemonv1.InputFile{{Path: "big"}}, OutputPaths: []string{"x"}})
	if err != nil {
		t.Fatal(err)
	}
	res := got.result
	if res.GetOutcome() != daemonv1.Outcome_OUTCOME_FAILED || !strings.Contains(res.GetError(), `input file "big"`) {
		t.Errorf("result %v, want FAILED naming the file", res)
	}
	for _, st := range got.states {
		if st == daemonv1.RunState_RUN_STATE_RUNNING {
			t.Error("the command ran after PutFiles failed")
		}
	}
	if f := res.GetFiles()[0]; f.GetStatus() != daemonv1.FileStatus_FILE_STATUS_NOT_COLLECTED || !strings.Contains(f.GetDetail(), "before the command ran") {
		t.Errorf("x: %v", f)
	}
	if active, _, _, d := h.cloner.stats(); active != 0 || d[res.GetRunId()] != 1 {
		t.Error("the clone was not destroyed once")
	}
}

func TestOldAgentIsTooOldForFiles(t *testing.T) {
	h := newHarness(t, 1, 1)
	h.cloner.putErr = fmt.Errorf("clone: agentclient: put files: %w", status.Error(codes.Unimplemented, "unknown method PutFiles"))
	// Output paths alone still probe with PutFiles, before the command.
	got, err := runToEnd(t, h.client, &daemonv1.RunRequest{Argv: []string{"echo", "x"}, OutputPaths: []string{"x"}})
	if err != nil {
		t.Fatal(err)
	}
	if e := got.result.GetError(); got.result.GetOutcome() != daemonv1.Outcome_OUTCOME_FAILED ||
		!strings.Contains(e, "this snapshot's agent is too old for files; run make snapshots") {
		t.Errorf("result %v, want the old-agent error", got.result)
	}
	if got.stdout.Len() != 0 {
		t.Error("the command ran")
	}
}

func TestFailedGetFilesKeepsTheExitCode(t *testing.T) {
	h := newHarness(t, 1, 1)
	h.cloner.getErr = errors.New("agentclient: agent broke the exec protocol: get files: a header for a path that was not asked for")
	got, err := runToEnd(t, h.client, &daemonv1.RunRequest{Argv: []string{"big", "a", "100"}, OutputPaths: []string{"a", "b"}})
	if err != nil {
		t.Fatal(err)
	}
	res := got.result
	if res.GetOutcome() != daemonv1.Outcome_OUTCOME_EXITED || res.GetExitCode() != 7 || res.GetError() != "" {
		t.Errorf("result %v; want EXITED 7 with no run error", res)
	}
	if res.GetFiles()[0].GetStatus() != daemonv1.FileStatus_FILE_STATUS_RETURNED || res.GetFiles()[1].GetStatus() != daemonv1.FileStatus_FILE_STATUS_ERROR {
		t.Errorf("files %v", res.GetFiles())
	}
	if !equalStates(got.states, filesPath) {
		t.Errorf("states %v", got.states)
	}
}

// TestCallerGoneDuringGetFiles: the caller goes away while the files are
// being read back; the run still ends, its clone is destroyed once and
// its record written.
func TestCallerGoneDuringGetFiles(t *testing.T) {
	h := newHarness(t, 1, 1)
	h.cloner.getBlock = true
	ctx, cancel := context.WithCancel(t.Context())
	stream, err := h.client.Run(ctx, &daemonv1.RunRequest{Argv: []string{"echo", "x"}, OutputPaths: []string{"a"}})
	if err != nil {
		t.Fatal(err)
	}
	for {
		msg, err := stream.Recv()
		if err != nil {
			t.Fatal(err)
		}
		if msg.GetState().GetState() == daemonv1.RunState_RUN_STATE_GETTING_FILES {
			break
		}
	}
	cancel()
	waitFor(t, "the run to end", func() bool { return len(auditRuns(t, h.audit)) == 1 })
	a := auditRuns(t, h.audit)[0]
	if a.Outcome != "EXITED" || len(a.FilesOut) != 1 || a.FilesOut[0].Status != "ERROR" {
		t.Errorf("record %+v; want EXITED with the file as ERROR", a)
	}
	if active, _, _, d := h.cloner.stats(); active != 0 || d[a.RunID] != 1 {
		t.Error("the clone was not destroyed once")
	}
}

// TestFilesNeverLeakBetweenRuns: concurrent runs each get only their own
// files back.
func TestFilesNeverLeakBetweenRuns(t *testing.T) {
	h := newHarness(t, 4, 8)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			own := fmt.Sprintf("run-%d", i)
			got, err := runToEnd(t, h.client, &daemonv1.RunRequest{Argv: []string{"echo", "x"},
				InputFiles: []*daemonv1.InputFile{{Path: "mine", Content: []byte(own)}}, OutputPaths: []string{"mine"}})
			if err != nil {
				t.Error(err)
				return
			}
			if string(got.files[0]) != own {
				t.Errorf("run %d got %q", i, got.files[0])
			}
		}()
	}
	wg.Wait()
}
