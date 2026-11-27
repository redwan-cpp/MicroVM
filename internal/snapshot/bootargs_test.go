package snapshot

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/redwan-cpp/MicroVM/internal/arch"
)

func TestBootArgs(t *testing.T) {
	// x86_64 is exactly the command line every snapshot so far was built
	// with: it must not change.
	x86, err := BootArgs(arch.X86_64)
	if want := "console=ttyS0 reboot=k panic=1 pci=off nomodule init=/sbin/demo-init" +
		" i8042.noaux i8042.nomux i8042.nopnp i8042.dumbkbd quiet loglevel=1" +
		" sandbox_mode=agent"; x86 != want || err != nil {
		t.Errorf("BootArgs(x86_64) = %q, %v; want %q", x86, err, want)
	}

	a64, err := BootArgs(arch.AArch64)
	if err != nil {
		t.Fatalf("BootArgs(aarch64): %v", err)
	}
	words := strings.Fields(a64)
	for _, want := range []string{"console=ttyS0", "keep_bootcon", "panic=1", "nomodule", "init=/sbin/demo-init", "quiet", "loglevel=1", "sandbox_mode=agent"} {
		if !slices.Contains(words, want) {
			t.Errorf("BootArgs(aarch64) = %q, want it to contain %q", a64, want)
		}
	}
	// No x86-only words: there is no keyboard controller (reboot goes
	// through PSCI), and pci=off is an unknown option on arm64.
	for _, w := range words {
		if strings.HasPrefix(w, "i8042.") || strings.HasPrefix(w, "reboot=") || strings.HasPrefix(w, "pci=") {
			t.Errorf("BootArgs(aarch64) = %q contains the x86-only %q", a64, w)
		}
	}

	for _, a := range []arch.Arch{"", "riscv64", "amd64"} {
		if got, err := BootArgs(a); err == nil || got != "" {
			t.Errorf("BootArgs(%q) = %q, %v; want an error", a, got, err)
		}
	}
}

// TestBootVMScriptArgs checks that scripts/boot-vm.sh's own copy of the
// kernel command line is BootArgs, for every architecture. It may differ
// only where it means to: `quiet loglevel=1` goes away with --kernel-log,
// a command adds sandbox_cmd_b64=..., and BootArgs adds sandbox_mode=agent.
func TestBootVMScriptArgs(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skipf("no bash (%v): scripts/boot-vm.sh cannot be checked here", err)
	}
	script, err := filepath.Abs(filepath.Join("..", "..", "scripts", "boot-vm.sh"))
	if err != nil {
		t.Fatal(err)
	}
	printArgs := func(a arch.Arch, args ...string) string {
		t.Helper()
		cmd := exec.Command(bash, append([]string{script, "--print-boot-args"}, args...)...) //nolint:gosec // G204: our own script
		cmd.Env = append(os.Environ(), "ARCH="+string(a))
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("ARCH=%s %s --print-boot-args %v: %v", a, script, args, err)
		}
		return strings.TrimSuffix(string(out), "\n")
	}

	for _, a := range []arch.Arch{arch.X86_64, arch.AArch64} {
		want, err := BootArgs(a)
		if err != nil {
			t.Fatal(err)
		}
		if got := printArgs(a) + " sandbox_mode=agent"; got != want {
			t.Errorf("%s: boot-vm.sh's command line + sandbox_mode=agent = %q, BootArgs = %q", a, got, want)
		}
		if got := printArgs(a, "--kernel-log") + " quiet loglevel=1 sandbox_mode=agent"; got != want {
			t.Errorf("%s: boot-vm.sh --kernel-log's command line + quiet loglevel=1 sandbox_mode=agent = %q, BootArgs = %q", a, got, want)
		}
		// echo hi is ZWNobyBoaQ== in base64.
		if got := printArgs(a, "--", "echo", "hi"); got != strings.TrimSuffix(want, " sandbox_mode=agent")+" sandbox_cmd_b64=ZWNobyBoaQ==" {
			t.Errorf("%s: boot-vm.sh -- echo hi's command line = %q, want BootArgs with the command instead of the agent", a, got)
		}
	}
}
