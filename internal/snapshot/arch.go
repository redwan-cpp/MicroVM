package snapshot

import (
	"fmt"
	"runtime"

	"github.com/redwan-cpp/MicroVM/internal/arch"
)

// The CPU architectures MicroVM Sandbox knows, named as Firecracker and the
// Linux kernel name them (Go calls them amd64 and arm64). They are
// internal/arch's names, the one place the Go code maps architectures, as
// plain strings for the manifest.
const (
	// ArchX86_64 is 64-bit Intel and AMD.
	ArchX86_64 = string(arch.X86_64)
	// ArchAarch64 is 64-bit ARM, for example Apple Silicon.
	ArchAarch64 = string(arch.AArch64)
)

// HostArch returns the architecture this program runs on, "x86_64" or
// "aarch64". A snapshot holds the vCPU registers of the machine it was
// made on, so it only restores on the same architecture: the manifest
// records it (Manifest.Arch), and Open refuses a store made on another
// one. Any other architecture is an error, never a guess.
func HostArch() (string, error) { return archOf(runtime.GOARCH) }

// archOf maps a Go architecture name (runtime.GOARCH) to ours, through
// internal/arch.
func archOf(goarch string) (string, error) {
	a, err := arch.Parse(goarch)
	if err != nil {
		return "", fmt.Errorf("snapshot: %w", err)
	}
	return string(a), nil
}
