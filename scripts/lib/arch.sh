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

# microvm_file_arch FILE prints the architecture FILE is built for (x86_64
# or aarch64), read from the file's own first 64 bytes, so a script can
# check that what it downloaded or built fits the machine it is meant for.
# It knows the two kinds of file we use:
#
#   - a 64-bit little-endian ELF file: our programs (firecracker, jailer,
#     sandbox-agent) and the x86_64 guest kernel (vmlinux);
#   - an arm64 Linux boot "Image": the aarch64 guest kernel, which is not
#     an ELF file (Firecracker boots only that format on aarch64).
#
# Anything else (another architecture, a 32-bit or big-endian ELF file, a
# text file, a missing file): an error on stderr and status 1.
#
# The bytes are read with od, as decimal numbers, which works the same with
# GNU and BSD od (and on bash 3.2).
microvm_file_arch() {
  local file="$1" header machine
  header="$(od -An -tu1 -N64 -v "${file}" 2>/dev/null | tr -s ' \n' '  ')" || header=""
  # shellcheck disable=SC2086 # split the numbers into $1..$64 on purpose
  set -- ${header}
  if [[ $# -lt 64 ]]; then
    echo "error: ${file} is neither an ELF file nor an arm64 kernel Image (missing or under 64 bytes)" >&2
    return 1
  fi
  # ELF: "\x7fELF" (127 69 76 70) at offset 0; at offset 4 the class (2 =
  # 64-bit) and at offset 5 the byte order (1 = little-endian, as on both
  # of ours); at offsets 18-19 the machine, little-endian: 62 is x86-64,
  # 183 is AArch64.
  if [[ "$1 $2 $3 $4" == "127 69 76 70" ]]; then
    if [[ "$5 $6" != "2 1" ]]; then
      echo "error: ${file} is an ELF file, but not a 64-bit little-endian one" >&2
      return 1
    fi
    machine=$((${19} + 256 * ${20}))
    case "${machine}" in
      62) echo "x86_64" ;;
      183) echo "aarch64" ;;
      *)
        echo "error: ${file} is built for ELF machine ${machine}, neither x86_64 (62) nor aarch64 (183)" >&2
        return 1
        ;;
    esac
    return 0
  fi
  # arm64 boot Image (the kernel's Documentation/arch/arm64/booting.rst):
  # the magic "ARM\x64" (65 82 77 100) at offset 56.
  if [[ "${57} ${58} ${59} ${60}" == "65 82 77 100" ]]; then
    echo "aarch64"
    return 0
  fi
  echo "error: ${file} is neither an ELF file nor an arm64 kernel Image" >&2
  return 1
}
