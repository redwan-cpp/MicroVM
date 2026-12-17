// Package guest holds no Go code: these tests check the shell functions
// guest/build-rootfs.sh uses (scripts/lib/guest-packages.sh) and the
// committed lockfiles, without building an image or going online.
package guest

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// shell runs one function of scripts/lib/guest-packages.sh with bash and
// returns its stdout, its stderr and its error.
func shell(t *testing.T, fn string, args ...string) (string, string, error) {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skipf("no bash (%v): the shell functions cannot be checked here", err)
	}
	lib, err := filepath.Abs(filepath.Join("..", "scripts", "lib"))
	if err != nil {
		t.Fatal(err)
	}
	script := `set -euo pipefail; d="$1"; shift; . "$d/arch.sh"; . "$d/alpine.sh"; . "$d/guest-packages.sh"; "$@"`
	cmd := exec.Command(bash, append([]string{"-c", script, "bash", lib, fn}, args...)...) //nolint:gosec // G204: our own script
	cmd.Env = append(os.Environ(), "PATH="+os.Getenv("PATH")+":/usr/sbin:/sbin")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err = cmd.Run()
	return stdout.String(), stderr.String(), err
}

func writeFile(t *testing.T, path string, data []byte, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { //nolint:gosec // G301: an image stage wants the usual folder modes
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatal(err)
	}
}

func sha(data []byte) string {
	s := sha256.Sum256(data)
	return hex.EncodeToString(s[:])
}

const lockHeader = "# a test lockfile\n#\n# sha256 size file repository\n"

func TestLockEntries(t *testing.T) {
	dir := t.TempDir()
	good := lockHeader + sha([]byte("a")) + " 1 a-1.0-r0.apk main\n\n" + sha([]byte("bb")) + " 2 libstdc++-15.2.0-r5.apk community\n"
	writeFile(t, filepath.Join(dir, "good.lock"), []byte(good), 0o644)
	out, stderr, err := shell(t, "guest_lock_entries", filepath.Join(dir, "good.lock"))
	if err != nil {
		t.Fatalf("a good lockfile: %v\n%s", err, stderr)
	}
	if want := sha([]byte("a")) + " 1 a-1.0-r0.apk main\n" + sha([]byte("bb")) + " 2 libstdc++-15.2.0-r5.apk community\n"; out != want {
		t.Errorf("entries:\n%s\nwant:\n%s", out, want)
	}

	h := sha([]byte("x"))
	for name, line := range map[string]string{
		"short hash":       h[:63] + " 1 a-1-r0.apk main",
		"upper-case hash":  strings.ToUpper(h) + " 1 a-1-r0.apk main",
		"no size":          h + " a-1-r0.apk main",
		"size zero":        h + " 0 a-1-r0.apk main",
		"negative size":    h + " -1 a-1-r0.apk main",
		"a path":           h + " 1 ../a-1-r0.apk main",
		"a folder":         h + " 1 x/a-1-r0.apk main",
		"not an apk":       h + " 1 a-1-r0.tar main",
		"other repository": h + " 1 a-1-r0.apk testing",
		"no repository":    h + " 1 a-1-r0.apk",
		"an extra field":   h + " 1 a-1-r0.apk main extra",
		"listed twice":     h + " 1 a-1-r0.apk main\n" + h + " 1 a-1-r0.apk main",
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "bad.lock")
			writeFile(t, path, []byte(lockHeader+line+"\n"), 0o644)
			if out, stderr, err := shell(t, "guest_lock_entries", path); err == nil || !strings.Contains(stderr, "bad.lock:") {
				t.Errorf("%q: %v, stdout %q, stderr %q; want an error naming the line", line, err, out, stderr)
			}
		})
	}
	empty := filepath.Join(dir, "empty.lock")
	writeFile(t, empty, []byte(lockHeader), 0o644)
	if _, stderr, err := shell(t, "guest_lock_entries", empty); err == nil || !strings.Contains(stderr, "lists no packages") {
		t.Errorf("an empty lockfile: %v, %q", err, stderr)
	}
	if _, stderr, err := shell(t, "guest_lock_entries", filepath.Join(dir, "missing.lock")); err == nil || !strings.Contains(stderr, "no lockfile") {
		t.Errorf("a missing lockfile: %v, %q", err, stderr)
	}
}

// TestLockCheck: every file must be there with its locked size and
// SHA-256; a missing one names the script that re-locks.
func TestLockCheck(t *testing.T) {
	cache := t.TempDir()
	files := map[string][]byte{"a-1-r0.apk": []byte("package a"), "b-2-r1.apk": []byte("package b, longer")}
	lock := lockHeader
	for _, name := range []string{"a-1-r0.apk", "b-2-r1.apk"} {
		writeFile(t, filepath.Join(cache, name), files[name], 0o644)
		lock += fmt.Sprintf("%s %d %s main\n", sha(files[name]), len(files[name]), name)
	}
	lockPath := filepath.Join(t.TempDir(), "packages-x86_64.lock")
	writeFile(t, lockPath, []byte(lock), 0o644)
	if _, stderr, err := shell(t, "guest_lock_check", lockPath, "x86_64", cache); err != nil {
		t.Fatalf("matching files: %v\n%s", err, stderr)
	}

	// Same size, one byte different: the hash catches it.
	writeFile(t, filepath.Join(cache, "b-2-r1.apk"), []byte("package B, longer"), 0o644)
	if _, stderr, err := shell(t, "guest_lock_check", lockPath, "x86_64", cache); err == nil ||
		!strings.Contains(stderr, "b-2-r1.apk: FAILED") || !strings.Contains(stderr, "does not match its SHA-256") {
		t.Errorf("a wrong hash: %v\n%s", err, stderr)
	}
	// A different size.
	writeFile(t, filepath.Join(cache, "b-2-r1.apk"), []byte("short"), 0o644)
	if _, stderr, err := shell(t, "guest_lock_check", lockPath, "x86_64", cache); err == nil || !strings.Contains(stderr, "is 5 bytes") {
		t.Errorf("a wrong size: %v\n%s", err, stderr)
	}
	// A missing file: the re-run hint, and nothing else is deleted.
	if err := os.Remove(filepath.Join(cache, "b-2-r1.apk")); err != nil {
		t.Fatal(err)
	}
	_, stderr, err := shell(t, "guest_lock_check", lockPath, "x86_64", cache)
	if err == nil || !strings.Contains(stderr, "b-2-r1.apk is missing") || !strings.Contains(stderr, "scripts/lock-guest-packages.sh x86_64") {
		t.Errorf("a missing file: %v\n%s", err, stderr)
	}
	if _, err := os.Stat(filepath.Join(cache, "a-1-r0.apk")); err != nil {
		t.Errorf("the cache lost a good file: %v", err)
	}
}

// TestCommittedLockfiles: both lockfiles parse, hold Python with its
// precompiled standard library and bash, and lock the same packages.
func TestCommittedLockfiles(t *testing.T) {
	names := map[string][]string{}
	for _, arch := range []string{"x86_64", "aarch64"} {
		path := filepath.Join("packages-" + arch + ".lock")
		out, stderr, err := shell(t, "guest_lock_entries", path)
		if err != nil {
			t.Fatalf("%s: %v\n%s", path, err, stderr)
		}
		for line := range strings.Lines(out) {
			f := strings.Fields(line)
			names[arch] = append(names[arch], f[2])
		}
		for _, want := range []string{"python3-3.", "python3-pyc-", "python3-pycache-pyc0-", "bash-"} {
			if !slices.ContainsFunc(names[arch], func(n string) bool { return strings.HasPrefix(n, want) }) {
				t.Errorf("%s has no %s package", path, want)
			}
		}
		data, err := os.ReadFile(path) //nolint:gosec // G304: our own file
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"# arch:      " + arch, "# command:   scripts/lock-guest-packages.sh " + arch, "# branch:    v3.24"} {
			if !strings.Contains(string(data), want+"\n") {
				t.Errorf("%s's header lacks %q", path, want)
			}
		}
	}
	if !slices.Equal(names["x86_64"], names["aarch64"]) {
		t.Errorf("the lockfiles lock different packages:\nx86_64:  %v\naarch64: %v", names["x86_64"], names["aarch64"])
	}
}

// elf returns the first 64 bytes of a 64-bit little-endian ELF file for
// the machine (62 x86-64, 183 AArch64).
func elf(machine uint16) []byte {
	b := make([]byte, 64)
	copy(b, "\x7fELF\x02\x01\x01")
	binary.LittleEndian.PutUint16(b[18:], machine)
	return b
}

func TestCheckPrograms(t *testing.T) {
	stage := t.TempDir()
	writeFile(t, filepath.Join(stage, "usr/bin/python3.14"), elf(62), 0o755)
	if err := os.Symlink("python3.14", filepath.Join(stage, "usr/bin/python3")); err != nil {
		t.Fatal(err)
	}
	// An absolute link must resolve inside the stage, not on the host.
	writeFile(t, filepath.Join(stage, "usr/libexec/bash-real"), elf(62), 0o755)
	writeFile(t, filepath.Join(stage, "bin/.keep"), nil, 0o644)
	if err := os.Symlink("/usr/libexec/bash-real", filepath.Join(stage, "bin/bash")); err != nil {
		t.Fatal(err)
	}
	if _, stderr, err := shell(t, "guest_check_programs", stage, "x86_64"); err != nil {
		t.Errorf("x86_64 programs for x86_64: %v\n%s", err, stderr)
	}
	if _, stderr, err := shell(t, "guest_check_programs", stage, "aarch64"); err == nil || !strings.Contains(stderr, "built for x86_64, not aarch64") {
		t.Errorf("x86_64 programs for aarch64: %v\n%s", err, stderr)
	}
	writeFile(t, filepath.Join(stage, "usr/libexec/bash-real"), elf(183), 0o755)
	if _, stderr, err := shell(t, "guest_check_programs", stage, "x86_64"); err == nil || !strings.Contains(stderr, "/bin/bash in the image is built for aarch64") {
		t.Errorf("an aarch64 bash: %v\n%s", err, stderr)
	}
	if err := os.Remove(filepath.Join(stage, "usr/libexec/bash-real")); err != nil {
		t.Fatal(err)
	}
	if _, stderr, err := shell(t, "guest_check_programs", stage, "x86_64"); err == nil || !strings.Contains(stderr, "no /bin/bash") {
		t.Errorf("no bash: %v\n%s", err, stderr)
	}
	// A link loop ends.
	if err := os.Remove(filepath.Join(stage, "bin/bash")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("bash", filepath.Join(stage, "bin/bash")); err != nil {
		t.Fatal(err)
	}
	if _, stderr, err := shell(t, "guest_check_programs", stage, "x86_64"); err == nil || !strings.Contains(stderr, "too many symbolic links") {
		t.Errorf("a link loop: %v\n%s", err, stderr)
	}
}

func TestCheckNoControlFiles(t *testing.T) {
	for name, path := range map[string]string{
		"": "", ".PKGINFO": ".PKGINFO", "a signature": ".SIGN.RSA.key.rsa.pub", "an install script": ".post-install",
		"a trigger": ".trigger", "any dot file at the top": ".hidden", "a nested signature": "usr/lib/.SIGN.RSA.x",
	} {
		t.Run(name, func(t *testing.T) {
			stage := t.TempDir()
			writeFile(t, filepath.Join(stage, "usr/bin/x"), []byte("x"), 0o755)
			writeFile(t, filepath.Join(stage, "usr/lib/.keep-me-not-a-control-file"), nil, 0o644)
			if path != "" {
				writeFile(t, filepath.Join(stage, path), []byte("x"), 0o644)
			}
			_, stderr, err := shell(t, "guest_check_no_control_files", stage)
			switch {
			case path == "" && err != nil:
				t.Errorf("a clean stage: %v\n%s", err, stderr)
			case path != "" && (err == nil || !strings.Contains(stderr, path)):
				t.Errorf("%s: %v\n%s", path, err, stderr)
			}
		})
	}
}

// entry is one file in a fake .apk.
type entry struct {
	name string
	data []byte
}

// apk writes a classic .apk as Alpine builds one: three gzip streams, the
// signature and the control data without a tar end marker, then the files.
func apk(t *testing.T, path string, mtime time.Time, control, files []entry) {
	t.Helper()
	var out bytes.Buffer
	segment := func(entries []entry, end bool) {
		zw := gzip.NewWriter(&out)
		tw := tar.NewWriter(zw)
		for _, e := range entries {
			mode := int64(0o644)
			if strings.HasSuffix(e.name, "/") {
				mode = 0o755
			}
			typ := byte(tar.TypeReg)
			if strings.HasSuffix(e.name, "/") {
				typ = tar.TypeDir
			}
			if err := tw.WriteHeader(&tar.Header{Name: e.name, Mode: mode, Size: int64(len(e.data)), ModTime: mtime, Typeflag: typ, Format: tar.FormatPAX}); err != nil {
				t.Fatal(err)
			}
			if _, err := tw.Write(e.data); err != nil {
				t.Fatal(err)
			}
		}
		var err error
		if end {
			err = tw.Close()
		} else {
			err = tw.Flush()
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
	}
	segment([]entry{{".SIGN.RSA.alpine-devel@lists.alpinelinux.org-6165ee59.rsa.pub", []byte("sig")}}, false)
	segment(control, false)
	segment(files, true)
	writeFile(t, path, out.Bytes(), 0o644)
}

// pyc returns a .pyc header (16 bytes) with flags, mtime and size, then a
// body.
func pyc(flags, mtime, size uint32) []byte {
	b := make([]byte, 20)
	copy(b, "\x2b\x0e\x0d\x0a")
	binary.LittleEndian.PutUint32(b[4:], flags)
	binary.LittleEndian.PutUint32(b[8:], mtime)
	binary.LittleEndian.PutUint32(b[12:], size)
	return b
}

// pythonPackage makes a fake python3 .apk with the checked modules'
// sources and an install script, and returns its path and the sources'
// modification time.
func pythonPackage(t *testing.T) (string, time.Time) {
	t.Helper()
	mtime := time.Date(2026, 12, 9, 12, 40, 55, 0, time.UTC)
	out, _, err := shell(t, "guest_python_modules")
	if err != nil {
		t.Fatal(err)
	}
	files := []entry{{"usr/", nil}, {"usr/lib/", nil}, {"usr/lib/python3.14/", nil}}
	for rel := range strings.Lines(out) {
		rel = strings.TrimSpace(rel)
		files = append(files, entry{"usr/lib/python3.14/" + rel, []byte("# " + rel + "\n")})
	}
	path := filepath.Join(t.TempDir(), "python3-3.14.11-r0.apk")
	apk(t, path, mtime, []entry{{".PKGINFO", []byte("pkgname = python3\n")}, {".post-install", []byte("#!/bin/sh\nexit 1\n")}}, files)
	return path, mtime
}

// addPycs writes a .pyc for each module into stage, all with flags, and
// with the source's real mtime and size when match is set.
func addPycs(t *testing.T, stage string, flags uint32, mtime time.Time, match bool) {
	t.Helper()
	out, _, err := shell(t, "guest_python_modules")
	if err != nil {
		t.Fatal(err)
	}
	for rel := range strings.Lines(out) {
		rel = strings.TrimSpace(rel)
		src := filepath.Join(stage, "usr/lib/python3.14", rel)
		info, err := os.Stat(src)
		if err != nil {
			t.Fatal(err)
		}
		m, size := uint32(mtime.Unix()), uint32(info.Size()) //nolint:gosec // G115: a 2026 time and a tiny file
		if !match {
			m++
		}
		dst := filepath.Join(filepath.Dir(src), "__pycache__", strings.TrimSuffix(filepath.Base(rel), ".py")+".cpython-314.pyc")
		writeFile(t, dst, pyc(flags, m, size), 0o644)
	}
}

// TestUnpackAndMtimes: an unpacked .apk leaves its control files out and
// keeps its modification times, which guest_check_mtimes checks against
// the package, the .pyc headers and an ext4 image.
func TestUnpackAndMtimes(t *testing.T) {
	pkg, mtime := pythonPackage(t)
	stage := t.TempDir()
	if _, stderr, err := shell(t, "guest_unpack_apk", pkg, stage); err != nil {
		t.Fatalf("guest_unpack_apk: %v\n%s", err, stderr)
	}
	if _, stderr, err := shell(t, "guest_check_no_control_files", stage); err != nil {
		t.Errorf("control files were unpacked: %v\n%s", err, stderr)
	}
	info, err := os.Stat(filepath.Join(stage, "usr/lib/python3.14/csv.py"))
	if err != nil || !info.ModTime().Equal(mtime) {
		t.Fatalf("csv.py: %v, %v; want modification time %v", info, err, mtime)
	}

	// Timestamp-based .pyc files that match, then ones that do not.
	addPycs(t, stage, 0, mtime, true)
	if _, stderr, err := shell(t, "guest_check_mtimes", stage, pkg); err != nil {
		t.Errorf("matching .pyc files: %v\n%s", err, stderr)
	}
	addPycs(t, stage, 0, mtime, false)
	if _, stderr, err := shell(t, "guest_check_mtimes", stage, pkg); err == nil || !strings.Contains(stderr, "does not match its source") {
		t.Errorf("stale .pyc files: %v\n%s", err, stderr)
	}
	// Hash-based ones (Alpine's) do not depend on the time.
	addPycs(t, stage, 3, mtime, false)
	if _, stderr, err := shell(t, "guest_check_mtimes", stage, pkg); err != nil {
		t.Errorf("hash-based .pyc files: %v\n%s", err, stderr)
	}

	// A source whose time changed fails, whatever the .pyc says.
	src := filepath.Join(stage, "usr/lib/python3.14/re/__init__.py")
	if err := os.Chtimes(src, mtime, mtime.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, stderr, err := shell(t, "guest_check_mtimes", stage, pkg); err == nil || !strings.Contains(stderr, "re/__init__.py lost its modification time") {
		t.Errorf("a changed time: %v\n%s", err, stderr)
	}
	if err := os.Chtimes(src, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	// A missing .pyc fails.
	if err := os.Remove(filepath.Join(stage, "usr/lib/python3.14/__pycache__/csv.cpython-314.pyc")); err != nil {
		t.Fatal(err)
	}
	if _, stderr, err := shell(t, "guest_check_mtimes", stage, pkg); err == nil || !strings.Contains(stderr, "csv.cpython-314.pyc") {
		t.Errorf("a missing .pyc: %v\n%s", err, stderr)
	}
	addPycs(t, stage, 3, mtime, true)

	// Through mkfs.ext4 -d, read back with debugfs (both need no root).
	mkfs, err1 := exec.LookPath("mkfs.ext4")
	_, err2 := exec.LookPath("debugfs")
	for _, dir := range []string{"/usr/sbin", "/sbin"} {
		if err1 != nil {
			mkfs, err1 = exec.LookPath(filepath.Join(dir, "mkfs.ext4"))
		}
		if err2 != nil {
			_, err2 = exec.LookPath(filepath.Join(dir, "debugfs"))
		}
	}
	if err := errors.Join(err1, err2); err != nil {
		t.Skipf("no mkfs.ext4 or debugfs (%v): the image check is not tested here", err)
	}
	image := filepath.Join(t.TempDir(), "rootfs.ext4")
	if out, err := exec.Command(mkfs, "-q", "-F", "-d", stage, image, "8M").CombinedOutput(); err != nil { //nolint:gosec // G204: a test's own files
		t.Fatalf("mkfs.ext4: %v\n%s", err, out)
	}
	if _, stderr, err := shell(t, "guest_check_mtimes", stage, pkg, image); err != nil {
		t.Errorf("the image: %v\n%s", err, stderr)
	}
	// An image made after a source's time changed fails the image check
	// (the stage is put back first, so only the image differs).
	if err := os.Chtimes(src, mtime, mtime.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(mkfs, "-q", "-F", "-d", stage, image, "8M").CombinedOutput(); err != nil { //nolint:gosec // G204: a test's own files
		t.Fatalf("mkfs.ext4: %v\n%s", err, out)
	}
	if err := os.Chtimes(src, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	if _, stderr, err := shell(t, "guest_check_mtimes", stage, pkg, image); err == nil || !strings.Contains(stderr, "re/__init__.py in") {
		t.Errorf("an image with a changed time: %v\n%s", err, stderr)
	}
}

// TestUnpackRefusesLinksInTheWay: a package cannot write through a
// symbolic link that is already in the stage, such as the minirootfs's
// etc/ssl1.1/certs -> /etc/ssl/certs, which on the host leads out of the
// stage. With or without a folder entry of its own, it is refused, and
// nothing lands outside.
func TestUnpackRefusesLinksInTheWay(t *testing.T) {
	mtime := time.Date(2026, 12, 9, 12, 40, 55, 0, time.UTC)
	for name, files := range map[string][]entry{
		"only the file":         {{"etc/ssl1.1/certs/evil.pem", []byte("x")}},
		"with its folder":       {{"etc/", nil}, {"etc/ssl1.1/", nil}, {"etc/ssl1.1/certs/", nil}, {"etc/ssl1.1/certs/evil.pem", []byte("x")}},
		"through a deeper link": {{"etc/ssl1.1/certs/sub/evil.pem", []byte("x")}},
	} {
		t.Run(name, func(t *testing.T) {
			stage, outside := t.TempDir(), t.TempDir()
			writeFile(t, filepath.Join(stage, "etc/ssl1.1/.keep"), nil, 0o644)
			if err := os.Symlink(outside, filepath.Join(stage, "etc/ssl1.1/certs")); err != nil {
				t.Fatal(err)
			}
			pkg := filepath.Join(t.TempDir(), "evil-1-r0.apk")
			apk(t, pkg, mtime, []entry{{".PKGINFO", []byte("pkgname = evil\n")}}, files)
			_, stderr, err := shell(t, "guest_unpack_apk", pkg, stage)
			if err == nil || !strings.Contains(stderr, "etc/ssl1.1/certs, which is a symbolic link") {
				t.Errorf("unpack: %v\n%s", err, stderr)
			}
			if entries, _ := os.ReadDir(outside); len(entries) != 0 {
				t.Errorf("the package wrote outside the stage: %v", entries)
			}
			if fi, err := os.Lstat(filepath.Join(stage, "etc/ssl1.1/certs")); err != nil || fi.Mode()&os.ModeSymlink == 0 {
				t.Errorf("the stage's link was replaced: %v, %v", fi, err)
			}
		})
	}
	// A package that only goes through real folders unpacks.
	stage := t.TempDir()
	if err := os.Symlink("/elsewhere", filepath.Join(stage, "lnk")); err != nil {
		t.Fatal(err)
	}
	pkg := filepath.Join(t.TempDir(), "good-1-r0.apk")
	apk(t, pkg, mtime, []entry{{".PKGINFO", []byte("pkgname = good\n")}}, []entry{{"usr/", nil}, {"usr/bin/", nil}, {"usr/bin/x", []byte("x")}, {"top", []byte("y")}})
	if _, stderr, err := shell(t, "guest_unpack_apk", pkg, stage); err != nil {
		t.Fatalf("a clean package: %v\n%s", err, stderr)
	}
	if _, err := os.Stat(filepath.Join(stage, "usr/bin/x")); err != nil {
		t.Error(err)
	}
}
