package agent

import (
	"errors"
	"fmt"
	"strings"

	agentv1 "github.com/redwan-cpp/MicroVM/internal/gen/sandbox/agent/v1"
)

// The limits of the files that go into and out of one run. Like the Exec
// limits, every layer checks the same numbers with the functions below:
// sandboxctl and the MCP tool before they send, sandboxd before it
// restores a clone, agentclient before it calls the agent, and the agent
// itself. A zero cap in a request means the default, never "no limit".
const (
	// MaxInputFiles is the most files one run may put in /work.
	MaxInputFiles = 16
	// MaxInputFileSize is the most bytes of one input file.
	MaxInputFileSize = 128 << 10 // 128 KiB
	// MaxInputTotal is the most bytes of all input files together.
	MaxInputTotal = 512 << 10 // 512 KiB

	// MaxRunInput is the most bytes of stdin and input files together in
	// one run request. A RunRequest is one message of at most 1 MiB
	// (daemon.MaxRecvMsgSize); the rest of it holds argv, env, the paths
	// and the framing. Nothing caps argv and env on their own: with the
	// longest names and 16 output paths about 57 KiB remain, and a request
	// past 1 MiB is refused by gRPC (ResourceExhausted) before the daemon
	// reads it. TestRunInputBudget checks the largest files and stdin, the
	// longest names, a small argv and one environment variable fit.
	MaxRunInput = MaxStdin // 960 KiB

	// MaxOutputPaths is the most paths one run may collect.
	MaxOutputPaths = 16
	// DefaultOutputFileLimit applies when a request's per-file cap is 0;
	// MaxOutputFileLimit is the largest it may ask for.
	DefaultOutputFileLimit uint64 = 1 << 20 // 1 MiB
	MaxOutputFileLimit     uint64 = 1 << 20
	// DefaultOutputTotalLimit applies when a request's total cap is 0;
	// MaxOutputTotalLimit is the largest it may ask for.
	DefaultOutputTotalLimit uint64 = 4 << 20 // 4 MiB
	MaxOutputTotalLimit     uint64 = 4 << 20

	// MaxPathLen is the longest path, in bytes; MaxPathDepth the most
	// components; MaxComponentLen the longest component.
	MaxPathLen      = 200
	MaxPathDepth    = 6
	MaxComponentLen = 64

	// FileMode and ExecutableMode are the only modes an input file gets;
	// DirMode is the mode of the folders made for them.
	FileMode       = 0o644
	ExecutableMode = 0o755
	DirMode        = 0o755
)

// CheckPath checks one file name against the rules of InputFile.path in
// agent.proto: relative to /work, "/"-separated, each component of
// [A-Za-z0-9._-] (at most MaxComponentLen bytes, not "." or ".."), at
// most MaxPathLen bytes and MaxPathDepth components. A name that breaks
// a rule is refused, never repaired; the error quotes it only when it is
// made of safe characters.
func CheckPath(p string) error {
	switch {
	case p == "":
		return errors.New("a path is empty")
	case len(p) > MaxPathLen:
		return fmt.Errorf("a path is %d bytes; at most %d are allowed", len(p), MaxPathLen)
	}
	for i := 0; i < len(p); i++ {
		if c := p[i]; !nameByte(c) && c != '/' {
			// Do not echo the name: it may hold control characters.
			return fmt.Errorf("path %s has byte 0x%02x at %d; only A-Z, a-z, 0-9, '.', '_', '-' and '/' are allowed", safePrefix(p, i), c, i)
		}
	}
	if strings.HasPrefix(p, "/") {
		return fmt.Errorf("path %q is absolute; paths are relative to /work", p)
	}
	parts := strings.Split(p, "/")
	if len(parts) > MaxPathDepth {
		return fmt.Errorf("path %q has %d components; at most %d are allowed", p, len(parts), MaxPathDepth)
	}
	for _, part := range parts {
		switch {
		case part == "":
			return fmt.Errorf("path %q has an empty component", p)
		case part == "." || part == "..":
			return fmt.Errorf("path %q has a %q component", p, part)
		case len(part) > MaxComponentLen:
			return fmt.Errorf("path %q has a component of %d bytes; at most %d are allowed", p, len(part), MaxComponentLen)
		}
	}
	return nil
}

func nameByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-'
}

// safePrefix quotes the part of p before byte i, which CheckPath has
// already found to be safe characters only.
func safePrefix(p string, i int) string { return fmt.Sprintf("%q...", p[:i]) }

// CheckPaths checks a list of names: each with CheckPath, no two equal,
// and none a folder of another ("a" and "a/b"), which could not both be
// files. what names the list in errors ("input file", "output path").
func CheckPaths(paths []string, what string) error {
	seen := make(map[string]bool, len(paths))
	for i, p := range paths {
		if err := CheckPath(p); err != nil {
			return fmt.Errorf("%s %d: %w", what, i, err)
		}
		if seen[p] {
			return fmt.Errorf("%s %d: %q is named twice", what, i, p)
		}
		seen[p] = true
	}
	for _, p := range paths {
		for dir := p; ; {
			j := strings.LastIndexByte(dir, '/')
			if j < 0 {
				break
			}
			dir = dir[:j]
			if seen[dir] {
				return fmt.Errorf("%s %q is inside %q, which is also named as a file", what, p, dir)
			}
		}
	}
	return nil
}

// CheckInputFiles checks the input files of a run: at most MaxInputFiles,
// each at most MaxInputFileSize bytes, at most MaxInputTotal in all, and
// their paths with CheckPaths. The error names the file.
func CheckInputFiles(files []*agentv1.InputFile) error {
	if len(files) > MaxInputFiles {
		return fmt.Errorf("%d input files; at most %d are allowed", len(files), MaxInputFiles)
	}
	paths := make([]string, len(files))
	total := 0
	for i, f := range files {
		paths[i] = f.GetPath()
		n := len(f.GetContent())
		if n > MaxInputFileSize {
			if CheckPath(f.GetPath()) == nil {
				return fmt.Errorf("input file %q is %d bytes; at most %d (128 KiB) are allowed", f.GetPath(), n, MaxInputFileSize)
			}
			return fmt.Errorf("input file %d is %d bytes; at most %d (128 KiB) are allowed", i, n, MaxInputFileSize)
		}
		total += n
	}
	if total > MaxInputTotal {
		return fmt.Errorf("the input files are %d bytes in all; at most %d (512 KiB) are allowed", total, MaxInputTotal)
	}
	return CheckPaths(paths, "input file")
}

// InputBytes is the number of content bytes in files.
func InputBytes(files []*agentv1.InputFile) int {
	n := 0
	for _, f := range files {
		n += len(f.GetContent())
	}
	return n
}

// OutputLimits turns a request's per-file and total caps into the caps
// that apply: 0 picks the default, a value above the ceiling is an error
// (never silently lowered). A per-file cap above the total is lowered to
// the total, since no file can get more than all of them.
func OutputLimits(maxFile, maxTotal uint64) (perFile, total uint64, err error) {
	perFile, total = DefaultOutputFileLimit, DefaultOutputTotalLimit
	if maxFile != 0 {
		perFile = maxFile
	}
	if maxTotal != 0 {
		total = maxTotal
	}
	if perFile > MaxOutputFileLimit {
		return 0, 0, fmt.Errorf("the per-file output cap %d is above the maximum of %d (1 MiB)", maxFile, MaxOutputFileLimit)
	}
	if total > MaxOutputTotalLimit {
		return 0, 0, fmt.Errorf("the total output file cap %d is above the maximum of %d (4 MiB)", maxTotal, MaxOutputTotalLimit)
	}
	return min(perFile, total), total, nil
}

// CheckGetFiles checks a GetFilesRequest: at most MaxOutputPaths paths,
// each valid (CheckPaths), and its caps (OutputLimits).
func CheckGetFiles(req *agentv1.GetFilesRequest) (perFile, total uint64, err error) {
	if n := len(req.GetPaths()); n > MaxOutputPaths {
		return 0, 0, fmt.Errorf("%d output paths; at most %d are allowed", n, MaxOutputPaths)
	}
	if err := CheckPaths(req.GetPaths(), "output path"); err != nil {
		return 0, 0, err
	}
	return OutputLimits(req.GetMaxFileBytes(), req.GetMaxTotalBytes())
}
