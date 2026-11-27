// Package arch names the CPU architectures MicroVM runs on, the one place
// the Go code does so. scripts/lib/arch.sh is the same mapping for the
// shell scripts; a test checks that the two agree.
//
// Each architecture has several names. We use the kernel's (`uname -m`),
// which Firecracker, its CI bucket and Alpine also use in their download
// URLs:
//
//	ours      Go (GOARCH), Debian, macOS
//	x86_64    amd64
//	aarch64   arm64
//
// Anything else is an error: the code never guesses an architecture.
package arch

import (
	"fmt"
	"runtime"
)

// Arch is a CPU architecture, by our name for it.
type Arch string

// The architectures MicroVM runs on.
const (
	// X86_64 is 64-bit Intel and AMD (Go: amd64).
	X86_64 Arch = "x86_64" //nolint:revive // named as uname -m and Firecracker name it
	// AArch64 is 64-bit Arm, Apple Silicon included (Go: arm64).
	AArch64 Arch = "aarch64"
)

// Parse returns the architecture called name: our name or Go's (x86_64 or
// amd64, aarch64 or arm64). Any other name is an error.
func Parse(name string) (Arch, error) {
	switch name {
	case "x86_64", "amd64":
		return X86_64, nil
	case "aarch64", "arm64":
		return AArch64, nil
	}
	return "", fmt.Errorf("arch: unknown CPU architecture %q: MicroVM supports x86_64 (amd64) and aarch64 (arm64)", name)
}

// Host returns the architecture this program was built for, which is the
// machine it runs on: KVM only runs guests of the host's own architecture.
func Host() (Arch, error) {
	return Parse(runtime.GOARCH)
}
