//go:build e2e

package e2e

import (
	"context"
	"debug/elf"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/redwan-cpp/MicroVM/internal/daemon"
	daemonv1 "github.com/redwan-cpp/MicroVM/internal/gen/sandbox/daemon/v1"
)

// Python and bash in the guest (week 4d): what the sandbox_run tool's
// description promises, checked in real clones through the daemon, run
// the way the tool runs them (bash -c in /work).

// stdlibImports are the standard-library modules the description names.
var stdlibImports = []string{"json", "csv", "re", "sqlite3", "hashlib", "zipfile", "statistics"}

// bashRun runs bash -c command to its end on the small class.
func bashRun(ctx context.Context, t *testing.T, client daemonv1.SandboxServiceClient, command string, timeout time.Duration, env map[string]string) *runResult {
	t.Helper()
	r, err := runOne(ctx, client, &daemonv1.RunRequest{Argv: []string{"bash", "-c", command}, Env: env,
		TimeoutMs: uint32(timeout / time.Millisecond)}) //nolint:gosec // G115: a few seconds
	if err != nil {
		t.Fatalf("bash -c %q: %v", command, err)
	}
	return r
}

// exitedZero fails the test unless r exited 0.
func exitedZero(t *testing.T, what string, r *runResult) {
	t.Helper()
	if res := r.result; res.GetOutcome() != daemonv1.Outcome_OUTCOME_EXITED || res.GetExitCode() != 0 {
		t.Errorf("%s: %v\nstdout: %s\nstderr: %s", what, res, r.stdout, r.stderr)
	}
}

func TestPythonAndBash(t *testing.T) {
	a := findArtifacts(t)
	root := newStateRoot(t, a)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	version := buildSmall(ctx, t, a, root)
	_, client := startDaemon(t, daemon.Options{
		StateDir: root.Dir(), Socket: filepath.Join(root.Dir(), "d.sock"), Firecracker: a.firecracker, MaxConcurrent: 4,
	})

	t.Run("Versions", func(t *testing.T) {
		r := bashRun(ctx, t, client, "python3 --version; bash --version | head -n 1", 30*time.Second, nil)
		exitedZero(t, "versions", r)
		if !regexp.MustCompile(`^Python 3\.14\.\d+\nGNU bash, version 5\.`).MatchString(r.stdout) {
			t.Errorf("versions: %q", r.stdout)
		}
	})

	t.Run("StandardLibrary", func(t *testing.T) {
		r := bashRun(ctx, t, client, `python3 - <<'EOF'
import `+strings.Join(stdlibImports, ", ")+`
con = sqlite3.connect(":memory:")
con.execute("create table t (x)")
con.executemany("insert into t values (?)", [(i,) for i in range(10)])
total = con.execute("select sum(x) from t").fetchone()[0]
print("sum", total, "mean", statistics.mean(range(10)), json.dumps({"ok": True}), hashlib.sha256(b"abc").hexdigest()[:12])
EOF`, 30*time.Second, nil)
		exitedZero(t, "the standard library", r)
		if r.stdout != "sum 45 mean 4.5 {\"ok\": true} ba7816bf8f01\n" {
			t.Errorf("the standard library: %q", r.stdout)
		}
	})

	// The precompiled standard library is used as it is: every module
	// comes from its .pyc, none is compiled from its source.
	t.Run("PrecompiledModules", func(t *testing.T) {
		r := bashRun(ctx, t, client, "python3 -v -c 'import "+strings.Join(stdlibImports, ", ")+"'", 30*time.Second, nil)
		exitedZero(t, "python3 -v", r)
		for _, m := range stdlibImports {
			re := regexp.MustCompile(`code object from '/usr/lib/python3\.\d+/(` + m + `/__pycache__/__init__|__pycache__/` + m + `)\.cpython-\d+\.pyc'`)
			if !re.MatchString(r.stderr) {
				t.Errorf("%s was not loaded from its .pyc", m)
			}
		}
		if compiled := regexp.MustCompile(`code object from '[^']*\.py'`).FindAllString(r.stderr, -1); len(compiled) != 0 {
			t.Errorf("compiled from source: %v", compiled)
		}
		if strings.Contains(r.stderr, "bytecode is stale") {
			t.Error("python3 -v reports stale bytecode")
		}
	})

	// multiprocessing needs POSIX shared memory (/dev/shm, a tmpfs the
	// init script mounts); zoneinfo has no time-zone database, as the
	// tool's description says, and datetime.timezone works.
	t.Run("MultiprocessingAndTimeZones", func(t *testing.T) {
		// A script file, as the tool's description shows: Python 3.14's
		// default start method (forkserver) re-imports the main module
		// from its file, which a script read from stdin has not.
		r := bashRun(ctx, t, client, `cat > mp.py <<'EOF'
import multiprocessing, datetime
from concurrent.futures import ProcessPoolExecutor
def sq(x): return x * x
if __name__ == "__main__":
    lock = multiprocessing.Lock()
    with lock:
        pass
    with multiprocessing.Pool(2) as p:
        print("pool", sum(p.map(sq, range(10))))
    with ProcessPoolExecutor(2) as ex:
        print("executor", sum(ex.map(sq, range(4))))
    print("utc", datetime.datetime(2026, 1, 1, tzinfo=datetime.timezone.utc).isoformat())
    try:
        import zoneinfo
        zoneinfo.ZoneInfo("Europe/Berlin")
        print("zoneinfo works")
    except Exception as e:
        print("zoneinfo fails:", type(e).__name__)
EOF
python3 mp.py`, 30*time.Second, nil)
		exitedZero(t, "multiprocessing", r)
		if r.stdout != "pool 285\nexecutor 14\nutc 2026-01-01T00:00:00+00:00\nzoneinfo fails: ZoneInfoNotFoundError\n" {
			t.Errorf("multiprocessing and time zones: %q\nstderr: %s", r.stdout, r.stderr)
		}
	})

	t.Run("Environment", func(t *testing.T) {
		r := bashRun(ctx, t, client, `env | grep '^PYTHON' | sort
printf 'X = 41\n' > mod.py
python3 -c 'import mod; print(mod.X + 1)'
ls -A /work`, 30*time.Second, nil)
		exitedZero(t, "the environment", r)
		// No __pycache__ in /work: PYTHONDONTWRITEBYTECODE.
		if r.stdout != "PYTHONDONTWRITEBYTECODE=1\nPYTHONUNBUFFERED=1\n42\nlost+found\nmod.py\n" {
			t.Errorf("the environment: %q", r.stdout)
		}
	})

	// A script stopped by its timeout has already shown what it printed
	// (PYTHONUNBUFFERED). With the variable emptied, Python buffers its
	// output to the pipe, and it is lost with the VM.
	t.Run("TimeoutKeepsOutput", func(t *testing.T) {
		script := `python3 -c 'import time
for i in range(3): print("line", i)
time.sleep(60)'`
		r := bashRun(ctx, t, client, script, 2*time.Second, nil)
		if r.result.GetOutcome() != daemonv1.Outcome_OUTCOME_TIMED_OUT || r.stdout != "line 0\nline 1\nline 2\n" {
			t.Errorf("unbuffered: %v, stdout %q", r.result.GetOutcome(), r.stdout)
		}
		r = bashRun(ctx, t, client, script, 2*time.Second, map[string]string{"PYTHONUNBUFFERED": ""})
		if r.result.GetOutcome() != daemonv1.Outcome_OUTCOME_TIMED_OUT || r.stdout != "" {
			t.Errorf("buffered: %v, stdout %q; want the output lost", r.result.GetOutcome(), r.stdout)
		}
	})

	t.Run("Bash", func(t *testing.T) {
		r := bashRun(ctx, t, client, `a=(x "y z" w); declare -A m=([k]=v)
if [[ ${#a[@]} -eq 3 && "${a[1]}" == "y z" && "${m[k]}" == v && abc =~ ^a.c$ ]]; then echo ok; fi
echo "$(( ${#a[1]} * 2 ))" "${BASH_VERSINFO[0]}"`, 30*time.Second, nil)
		exitedZero(t, "bash", r)
		if r.stdout != "ok\n6 5\n" {
			t.Errorf("bash: %q", r.stdout)
		}
	})

	// The measurements the build plan records: the command's own time in
	// a restored clone (exec), next to the restore before it.
	t.Run("Timings", func(t *testing.T) {
		for _, job := range []struct{ name, command string }{
			{"true", "true"},
			{"python3 -c pass", "python3 -c pass"},
			{"the imports", "python3 -c 'import " + strings.Join(stdlibImports, ", ") + "'"},
			{"a 1-million-iteration loop", "python3 -c 's = 0\nfor i in range(1000000): s += i\nprint(s)'"},
		} {
			var line []string
			for range 3 {
				r := bashRun(ctx, t, client, job.command, 30*time.Second, nil)
				exitedZero(t, job.name, r)
				tm := r.result.GetTimings()
				line = append(line, fmt.Sprintf("restore %.1f ms, exec %.1f ms", float64(tm.GetRestoreUs())/1000, float64(tm.GetExecUs())/1000))
			}
			t.Logf("%-28s %s", job.name+":", strings.Join(line, "; "))
		}
	})

	checkNothingLeft(t, root, version)
}

// TestAArch64ImageBuildsHere: guest/build-rootfs.sh builds the aarch64
// image on this x86_64 machine, Python and bash included, without running
// anything from it (nothing here could run an aarch64 program unless
// binfmt_misc hands them to an emulator, which the test reports).
func TestAArch64ImageBuildsHere(t *testing.T) {
	if runtime.GOARCH != "amd64" {
		t.Skip("checks the cross build from an x86_64 host")
	}
	repo := repoRoot(t)
	cache := filepath.Join(repo, "guest", "out", "cache")
	// Next to the cache, on the same file system, for the hard links.
	out, err := os.MkdirTemp(filepath.Join(repo, "guest", "out"), "e2e-aarch64-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(out); err != nil {
			t.Errorf("delete %s: %v", out, err)
		}
	})
	// Reuse what the lock script and earlier builds downloaded (hard
	// links, so nothing is fetched again); without it, the test would go
	// online, so it does not run.
	mini := "alpine-minirootfs-3.24.4-aarch64.tar.gz"
	if _, err := os.Stat(filepath.Join(cache, mini)); err != nil {
		t.Skipf("no %s in %s: run scripts/lock-guest-packages.sh aarch64 or the cross build once (it downloads)", mini, cache)
	}
	if err := os.MkdirAll(filepath.Join(out, "cache", "apk", "aarch64"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(cache, mini), filepath.Join(out, "cache", mini)); err != nil {
		t.Fatal(err)
	}
	pkgs, _ := filepath.Glob(filepath.Join(cache, "apk", "aarch64", "*.apk"))
	for _, p := range pkgs {
		if err := os.Link(p, filepath.Join(out, "cache", "apk", "aarch64", filepath.Base(p))); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat("/proc/sys/fs/binfmt_misc/qemu-aarch64"); err == nil {
		t.Log("note: binfmt_misc has qemu-aarch64 here, so aarch64 programs could run; the build still runs none")
	}

	agent := filepath.Join(t.TempDir(), "sandbox-agent")
	build := exec.CommandContext(t.Context(), "go", "build", "-trimpath", "-o", agent, "./cmd/sandbox-agent") //nolint:gosec // G204: fixed arguments
	build.Dir, build.Env = repo, append(os.Environ(), "CGO_ENABLED=0", "GOARCH=arm64")
	if b, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build an arm64 agent: %v\n%s", err, b)
	}
	cmd := exec.CommandContext(t.Context(), filepath.Join(repo, "guest", "build-rootfs.sh")) //nolint:gosec // G204: our own script
	cmd.Env = append(os.Environ(), "ARCH=aarch64", "OUT_DIR="+out, "AGENT="+agent)
	b, err := cmd.CombinedOutput()
	t.Logf("ARCH=aarch64 guest/build-rootfs.sh:\n%s", b)
	if err != nil {
		t.Fatalf("the aarch64 build: %v", err)
	}
	image := filepath.Join(out, "rootfs.ext4")

	// Read python3 and bash back out of the image and check their ELF
	// headers (debugfs reads the image file; no mount, no root).
	debugfs := "debugfs"
	for _, p := range []string{"/usr/sbin/debugfs", "/sbin/debugfs"} {
		if _, err := os.Stat(p); err == nil {
			debugfs = p
		}
	}
	ls, err := exec.CommandContext(t.Context(), debugfs, "-R", "ls /usr/bin", image).Output() //nolint:gosec // G204: a test's own image
	if err != nil {
		t.Fatalf("debugfs ls: %v", err)
	}
	py := regexp.MustCompile(`\bpython3\.\d+\b`).FindString(string(ls))
	if py == "" {
		t.Fatalf("no /usr/bin/python3.N in the image:\n%s", ls)
	}
	for _, path := range []string{"/usr/bin/" + py, "/bin/bash"} {
		dst := filepath.Join(t.TempDir(), filepath.Base(path))
		if b, err := exec.CommandContext(t.Context(), debugfs, "-R", "dump "+path+" "+dst, image).CombinedOutput(); err != nil { //nolint:gosec // G204: a test's own image
			t.Fatalf("debugfs dump %s: %v\n%s", path, err, b)
		}
		f, err := elf.Open(dst)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if f.Machine != elf.EM_AARCH64 {
			t.Errorf("%s in the aarch64 image is built for %v", path, f.Machine)
		}
		_ = f.Close()
	}
}
