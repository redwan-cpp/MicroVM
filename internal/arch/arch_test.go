package arch

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	for _, tc := range []struct {
		name string
		want Arch
	}{
		{"x86_64", X86_64},
		{"amd64", X86_64},
		{"aarch64", AArch64},
		{"arm64", AArch64},
	} {
		if got, err := Parse(tc.name); got != tc.want || err != nil {
			t.Errorf("Parse(%q) = %q, %v; want %q", tc.name, got, err, tc.want)
		}
	}
	for _, name := range []string{"", "riscv64", "x86", "i386", "arm", "AARCH64", " x86_64"} {
		got, err := Parse(name)
		if err == nil || got != "" {
			t.Errorf("Parse(%q) = %q, %v; want an error", name, got, err)
		} else if !strings.Contains(err.Error(), "x86_64 (amd64) and aarch64 (arm64)") {
			t.Errorf("Parse(%q): %v; want the error to list what is supported", name, err)
		}
	}
}

func TestHost(t *testing.T) {
	got, err := Host()
	switch runtime.GOARCH {
	case "amd64", "arm64":
		if want, _ := Parse(runtime.GOARCH); got != want || err != nil {
			t.Errorf("Host() = %q, %v; want %q", got, err, want)
		}
	default:
		if err == nil {
			t.Errorf("Host() on %s = %q, want an error", runtime.GOARCH, got)
		}
	}
}

// shellArch runs one function of scripts/lib/arch.sh with bash, with one
// argument.
func shellArch(t *testing.T, fn, name string) (string, error) {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skipf("no bash (%v): the shell helper cannot be checked here", err)
	}
	lib, err := filepath.Abs(filepath.Join("..", "..", "scripts", "lib", "arch.sh"))
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(bash, "-c", `. "$1" && "$2" "$3"`, "bash", lib, fn, name).Output() //nolint:gosec // G204: our own script, fixed arguments
	return strings.TrimSpace(string(out)), err
}

// TestShellAgrees checks that scripts/lib/arch.sh maps every name exactly
// as Parse does, so the scripts and the Go code can never disagree about
// which architecture a name means.
func TestShellAgrees(t *testing.T) {
	for _, name := range []string{"x86_64", "amd64", "aarch64", "arm64", "riscv64", "x86", "arm", "AARCH64"} {
		want, wantErr := Parse(name)
		got, err := shellArch(t, "microvm_arch", name)
		switch {
		case wantErr != nil && err == nil:
			t.Errorf("microvm_arch %q printed %q; Parse fails, so it must fail too", name, got)
		case wantErr != nil:
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || !strings.Contains(string(exitErr.Stderr), "x86_64 (amd64) and aarch64 (arm64)") {
				t.Errorf("microvm_arch %q: %v; want status 1 and an error listing what is supported", name, err)
			}
		case err != nil || got != string(want):
			t.Errorf("microvm_arch %q = %q, %v; Parse says %q", name, got, err, want)
		}

		// Go's name for it must map back to the same architecture.
		goarch, err := shellArch(t, "microvm_goarch", name)
		if wantErr != nil {
			if err == nil {
				t.Errorf("microvm_goarch %q printed %q, want an error", name, goarch)
			}
			continue
		}
		if back, perr := Parse(goarch); err != nil || perr != nil || back != want || (goarch != "amd64" && goarch != "arm64") {
			t.Errorf("microvm_goarch %q = %q, %v; want Go's name for %q", name, goarch, err, want)
		}
	}

	// No name means this machine, as Host does for the Go code.
	if host, err := Host(); err == nil {
		if got, err := shellArch(t, "microvm_arch", ""); err != nil || got != string(host) {
			t.Errorf("microvm_arch with no name = %q, %v; want this machine, %q", got, err, host)
		}
	}
}

// TestShellELFArch checks microvm_elf_arch, which the scripts use to make
// sure a program fits the architecture it is meant for: the test binary
// itself is a program for this machine, and a text file is no program.
func TestShellELFArch(t *testing.T) {
	host, err := Host()
	if err != nil {
		t.Skip(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := shellArch(t, "microvm_elf_arch", self); err != nil || got != string(host) {
		t.Errorf("microvm_elf_arch on the test binary = %q, %v; want %q", got, err, host)
	}
	for _, path := range []string{"arch.go", filepath.Join(t.TempDir(), "missing")} {
		if got, err := shellArch(t, "microvm_elf_arch", path); err == nil {
			t.Errorf("microvm_elf_arch %s = %q, want an error", path, got)
		}
	}
}
