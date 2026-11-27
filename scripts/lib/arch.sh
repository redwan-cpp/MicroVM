# scripts/lib/arch.sh: the one place our shell scripts name a CPU
# architecture. Source it (`. scripts/lib/arch.sh`); it only defines two
# functions. internal/arch is the same mapping in Go, and a Go test checks
# that the two agree.
#
# MicroVM runs on two architectures. Each has several names:
#
#   ours (and the kernel's, `uname -m`)   Go, Debian, macOS
#   x86_64                                amd64
#   aarch64                               arm64
#
# Our names are the ones Firecracker, its CI bucket and Alpine use in their
# download URLs, so the scripts use them everywhere. Anything else fails
# with a clear error: a script must never guess.
#
# It runs on bash 3.2 too (macOS's /bin/bash), so no bash 4 features.

# microvm_arch [NAME] prints our name for NAME, or for this machine
# (`uname -m`) if NAME is empty. Unknown names: an error on stderr and
# status 1.
microvm_arch() {
  local name="${1:-}"
  [[ -n "${name}" ]] || name="$(uname -m)"
  case "${name}" in
    x86_64 | amd64) echo "x86_64" ;;
    aarch64 | arm64) echo "aarch64" ;;
    *)
      echo "error: unknown CPU architecture '${name}': MicroVM supports x86_64 (amd64) and aarch64 (arm64)" >&2
      return 1
      ;;
  esac
}

# microvm_goarch [NAME] prints Go's name, amd64 or arm64, for NAME (any
# name microvm_arch accepts; empty means this machine). For GOARCH= and for
# the names of Go's downloads.
microvm_goarch() {
  local arch
  arch="$(microvm_arch "${1:-}")" || return 1
  case "${arch}" in
    x86_64) echo "amd64" ;;
    aarch64) echo "arm64" ;;
  esac
}
