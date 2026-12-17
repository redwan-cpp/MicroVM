//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/redwan-cpp/MicroVM/internal/agent"
	"github.com/redwan-cpp/MicroVM/internal/audit"
	"github.com/redwan-cpp/MicroVM/internal/daemon"
	daemonv1 "github.com/redwan-cpp/MicroVM/internal/gen/sandbox/daemon/v1"
)

// Files into and out of a run (week 4d, part B), in real clones through
// the daemon: PutFiles before the command, GetFiles after it.

// analyzeScript reads a CSV and writes a JSON report: the data-analysis
// example of docs/agents.md.
const analyzeScript = `import csv, json, statistics, sys
rows = list(csv.DictReader(open(sys.argv[1])))
amounts = [float(r["amount"]) for r in rows]
by_region = {}
for r in rows:
    by_region[r["region"]] = by_region.get(r["region"], 0) + float(r["amount"])
json.dump({"rows": len(rows), "total": sum(amounts), "mean": statistics.mean(amounts),
           "by_region": by_region}, open("out/report.json", "w"), sort_keys=True)
print("wrote out/report.json")
`

const salesCSV = "region,amount\nnorth,10\nsouth,20\nnorth,5\neast,15\n"

func sha(p []byte) string {
	s := sha256.Sum256(p)
	return hex.EncodeToString(s[:])
}

func fileRun(ctx context.Context, t *testing.T, client daemonv1.SandboxServiceClient, req *daemonv1.RunRequest) *runResult {
	t.Helper()
	if req.GetTimeoutMs() == 0 {
		req.TimeoutMs = 30000
	}
	r, err := runOne(ctx, client, req)
	if err != nil {
		t.Fatalf("run %q: %v", req.GetArgv(), err)
	}
	return r
}

func statusOf(r *runResult, i int) daemonv1.FileStatus {
	if i >= len(r.result.GetFiles()) {
		return daemonv1.FileStatus_FILE_STATUS_UNSPECIFIED
	}
	return r.result.GetFiles()[i].GetStatus()
}

func TestFilesInAndOut(t *testing.T) {
	a := findArtifacts(t)
	root := newStateRoot(t, a)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	version := buildSmall(ctx, t, a, root)
	_, client := startDaemon(t, daemon.Options{
		StateDir: root.Dir(), Socket: filepath.Join(root.Dir(), "d.sock"), Firecracker: a.firecracker, MaxConcurrent: 4,
	})
	var analysisID string

	// A Python script and a CSV go in, a JSON report comes out.
	t.Run("DataAnalysis", func(t *testing.T) {
		r := fileRun(ctx, t, client, &daemonv1.RunRequest{
			Argv: []string{"bash", "-c", "mkdir -p out && python3 analyze.py sales.csv"},
			InputFiles: []*daemonv1.InputFile{
				{Path: "analyze.py", Content: []byte(analyzeScript)},
				{Path: "sales.csv", Content: []byte(salesCSV)},
			},
			OutputPaths: []string{"out/report.json"},
		})
		exitedZero(t, "the analysis", r)
		analysisID = r.result.GetRunId()
		if statusOf(r, 0) != daemonv1.FileStatus_FILE_STATUS_RETURNED {
			t.Fatalf("report.json: %v", r.result.GetFiles())
		}
		var report struct {
			Rows     int                `json:"rows"`
			Total    float64            `json:"total"`
			Mean     float64            `json:"mean"`
			ByRegion map[string]float64 `json:"by_region"`
		}
		if err := json.Unmarshal(r.files[0], &report); err != nil {
			t.Fatalf("report.json %q: %v", r.files[0], err)
		}
		if report.Rows != 4 || report.Total != 50 || report.Mean != 12.5 || report.ByRegion["north"] != 15 {
			t.Errorf("report %+v", report)
		}
		if f := r.result.GetFiles()[0]; f.GetSha256() != sha(r.files[0]) || f.GetSizeBytes() != uint64(len(r.files[0])) {
			t.Errorf("report.json's status %v does not match its bytes", f)
		}
		var states []string
		for _, s := range r.states {
			states = append(states, strings.TrimPrefix(s.GetState().String(), "RUN_STATE_"))
		}
		if got := strings.Join(states, ","); got != "PENDING,RESTORING,MOUNTING,PUTTING_FILES,RUNNING,GETTING_FILES,STOPPING,DONE" {
			t.Errorf("states %s", got)
		}
		tm := r.result.GetTimings()
		t.Logf("put files %d us, get files %d us, total %d us", tm.GetPutFilesUs(), tm.GetGetFilesUs(), tm.GetTotalUs())
		if tm.GetPutFilesUs() == 0 || tm.GetGetFilesUs() == 0 {
			t.Errorf("timings %v: the file phases are not measured", tm)
		}
	})

	// A file at each limit goes in whole; one at the output cap comes
	// out whole, one byte more comes out truncated.
	t.Run("AtTheLimits", func(t *testing.T) {
		in := bytes.Repeat([]byte("0123456789abcdef"), agent.MaxInputFileSize/16)
		r := fileRun(ctx, t, client, &daemonv1.RunRequest{
			Argv:        []string{"bash", "-c", "sha256sum big.in | cut -d' ' -f1; head -c 1048576 /dev/urandom > exact.bin; head -c 1048577 /dev/urandom > over.bin"},
			InputFiles:  []*daemonv1.InputFile{{Path: "big.in", Content: in}},
			OutputPaths: []string{"exact.bin", "over.bin"},
		})
		exitedZero(t, "the limits", r)
		if strings.TrimSpace(r.stdout) != sha(in) {
			t.Errorf("the guest's sha256 of the 128 KiB input is %q, want %s", r.stdout, sha(in))
		}
		if statusOf(r, 0) != daemonv1.FileStatus_FILE_STATUS_RETURNED || len(r.files[0]) != 1<<20 {
			t.Errorf("exact.bin: %v, %d bytes", r.result.GetFiles()[0], len(r.files[0]))
		}
		if f := r.result.GetFiles()[1]; f.GetStatus() != daemonv1.FileStatus_FILE_STATUS_TRUNCATED || len(r.files[1]) != 1<<20 ||
			f.GetReportedSizeBytes() != 1<<20+1 {
			t.Errorf("over.bin: %v, %d bytes", f, len(r.files[1]))
		}
	})

	// An executable file in a nested folder runs; a nested output comes
	// back; links, FIFOs and folders are reported, not read.
	t.Run("ExecutableNestedAndOddFiles", func(t *testing.T) {
		r := fileRun(ctx, t, client, &daemonv1.RunRequest{
			Argv: []string{"bash", "-c", `stat -c '%a %n' tools/bin/hello.sh data/a/b/c/d.txt; ./tools/bin/hello.sh;
mkdir -p x/y && cp data/a/b/c/d.txt x/y/z.txt; ln -s /etc/passwd link; mkfifo fifo; mkdir adir`},
			InputFiles: []*daemonv1.InputFile{
				{Path: "tools/bin/hello.sh", Content: []byte("#!/bin/bash\necho \"hello from $0\"\n"), Executable: true},
				{Path: "data/a/b/c/d.txt", Content: []byte("deep\n")},
			},
			OutputPaths: []string{"x/y/z.txt", "link", "fifo", "adir", "nothing-here"},
		})
		exitedZero(t, "executable and nested", r)
		if r.stdout != "755 tools/bin/hello.sh\n644 data/a/b/c/d.txt\nhello from ./tools/bin/hello.sh\n" {
			t.Errorf("stdout %q", r.stdout)
		}
		want := []daemonv1.FileStatus{daemonv1.FileStatus_FILE_STATUS_RETURNED, daemonv1.FileStatus_FILE_STATUS_NOT_REGULAR,
			daemonv1.FileStatus_FILE_STATUS_NOT_REGULAR, daemonv1.FileStatus_FILE_STATUS_NOT_REGULAR, daemonv1.FileStatus_FILE_STATUS_MISSING}
		for i, w := range want {
			if statusOf(r, i) != w {
				t.Errorf("%s: %v, want %v", r.result.GetFiles()[i].GetPath(), statusOf(r, i), w)
			}
		}
		if string(r.files[0]) != "deep\n" {
			t.Errorf("x/y/z.txt = %q", r.files[0])
		}
	})

	// A run that times out collects nothing, and says why.
	t.Run("TimeoutCollectsNothing", func(t *testing.T) {
		r := fileRun(ctx, t, client, &daemonv1.RunRequest{
			Argv: []string{"bash", "-c", "echo partial > out.txt; sleep 30"}, TimeoutMs: 1000, OutputPaths: []string{"out.txt"},
		})
		if r.result.GetOutcome() != daemonv1.Outcome_OUTCOME_TIMED_OUT {
			t.Fatalf("result %v", r.result)
		}
		if f := r.result.GetFiles()[0]; f.GetStatus() != daemonv1.FileStatus_FILE_STATUS_NOT_COLLECTED || !strings.Contains(f.GetDetail(), "timed out") ||
			len(r.files) != 0 {
			t.Errorf("out.txt: %v, %d files", f, len(r.files))
		}
	})

	// GetFiles fails after the command EXITED: the guest kills its own
	// agent the moment it opens the first output file. The run keeps
	// EXITED and its exit code; the paths are ERROR.
	t.Run("GetFilesFailureKeepsTheExitCode", func(t *testing.T) {
		killer := `import ctypes, os, signal
libc = ctypes.CDLL(None, use_errno=True)
fd = libc.inotify_init()
if fd < 0 or libc.inotify_add_watch(fd, b"/work/t1", 0x20) < 0:  # IN_OPEN
    raise SystemExit("inotify: %d" % ctypes.get_errno())
def is_agent(p):
    try:
        with open("/proc/%s/comm" % p) as f:
            return f.read().strip() == "sandbox-agent"
    except OSError:  # the process ended between listdir and open
        return False
agent = [int(p) for p in os.listdir("/proc") if p.isdigit() and is_agent(p)][0]
open("/work/ready", "w").close()
os.read(fd, 4096)
os.kill(agent, signal.SIGKILL)
`
		r := fileRun(ctx, t, client, &daemonv1.RunRequest{
			Argv: []string{"bash", "-c", `for f in t1 t2 t3; do head -c 1000000 /dev/urandom > $f; done
setsid python3 killer.py </dev/null >/dev/null 2>&1 &
for i in $(seq 100); do [ -e ready ] && break; sleep 0.05; done
[ -e ready ] || { echo "the killer did not start" >&2; exit 99; }
exit 3`},
			InputFiles:  []*daemonv1.InputFile{{Path: "killer.py", Content: []byte(killer)}},
			OutputPaths: []string{"t1", "t2", "t3"},
		})
		res := r.result
		if res.GetOutcome() != daemonv1.Outcome_OUTCOME_EXITED || res.GetExitCode() != 3 {
			t.Fatalf("result %v\nstderr %s", res, r.stderr)
		}
		errs := 0
		for _, f := range res.GetFiles() {
			if f.GetStatus() == daemonv1.FileStatus_FILE_STATUS_ERROR {
				errs++
			}
		}
		if errs == 0 || statusOf(r, 2) != daemonv1.FileStatus_FILE_STATUS_ERROR {
			t.Errorf("files %v: want the transfer to fail", res.GetFiles())
		}
		t.Logf("after the agent was killed: %v", res.GetFiles())
	})

	// The audit record holds the host's hashes and the statuses, and the
	// chain verifies; nothing of any clone is left.
	t.Run("AuditAndCleanup", func(t *testing.T) {
		if _, err := audit.Verify(filepath.Join(root.AuditDir(), audit.FileName)); err != nil {
			t.Errorf("audit verify: %v", err)
		}
		data, err := os.ReadFile(filepath.Join(root.AuditDir(), audit.FileName))
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
			var env struct {
				Record audit.Record `json:"record"`
			}
			if err := json.Unmarshal(line, &env); err != nil || env.Record.Run == nil || env.Record.Run.RunID != analysisID {
				continue
			}
			found = true
			run := env.Record.Run
			if len(run.FilesIn) != 2 || run.FilesIn[0].SHA256 != sha([]byte(analyzeScript)) || run.FilesIn[1].SHA256 != sha([]byte(salesCSV)) {
				t.Errorf("files_in %+v", run.FilesIn)
			}
			if len(run.FilesOut) != 1 || run.FilesOut[0].Path != "out/report.json" || run.FilesOut[0].Status != "RETURNED" || run.FilesOut[0].SHA256 == "" {
				t.Errorf("files_out %+v", run.FilesOut)
			}
			if bytes.Contains(line, []byte("north,10")) || bytes.Contains(line, []byte("statistics.mean")) {
				t.Error("the audit record holds a file's contents")
			}
		}
		if !found {
			t.Errorf("no audit record for run %s", analysisID)
		}
		checkNothingLeft(t, root, version)
	})
}
