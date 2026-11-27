# scripts/lib/arch.sh: the one place our shell scripts name a CPU
# architecture. Source it (`. scripts/lib/arch.sh`); it only defines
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

# microvm_elf_arch FILE prints the architecture the program FILE is built
# for (x86_64 or aarch64), read from its ELF header, so a script can check
# that a program fits the machine it is meant for. Not an ELF file, or
# another architecture: an error on stderr and status 1.
microvm_elf_arch() {
  local file="$1" header
  # The first 20 bytes, as numbers: "\x7fELF" (127 69 76 70), then at
  # offset 5 the byte order (1 = little-endian, as on both of ours), and at
  # offsets 18-19 the machine: 62 is x86-64, 183 is AArch64.
  header="$(od -An -tu1 -N20 -v "${file}" 2>/dev/null | tr -s ' \n' '  ')" || header=""
  # shellcheck disable=SC2086 # split the numbers into $1..$20 on purpose
  set -- ${header}
  if [[ $# -lt 20 || "$1 $2 $3 $4" != "127 69 76 70" || "$6" != "1" ]]; then
    echo "error: ${file} is not a little-endian ELF program" >&2
    return 1
  fi
  case "$((${19} + 256 * ${20}))" in
    62) echo "x86_64" ;;
    183) echo "aarch64" ;;
    *)
      echo "error: ${file} is built for ELF machine $((${19} + 256 * ${20})), neither x86_64 nor aarch64" >&2
      return 1
      ;;
  esac
}
