# scripts/macos/lib.sh: what spike.sh and setup.sh share, on the Mac.
# Source it (`. scripts/macos/lib.sh`); it only sets a few names and
# defines functions. The caller defines say TEXT (print a line, and maybe
# log it) and sets VM (the Lima VM's name) and TEMPLATE (the Lima file).
#
# It runs on macOS's own /bin/bash 3.2 with the BSD tools: no bash 4
# features, no GNU-only options.

MICROVM_REPO_URL="https://github.com/redwan-cpp/MicroVM.git"
# The first Lima with nestedVirtualization for vz (contrib/lima/microvm.yaml
# says so too, as minimumLimaVersion).
MICROVM_MIN_LIMA="1.0.0"

# version_ge A B: is version A (like 2.3.0, v1.0.0-rc.1) at least B?
version_ge() {
  local a="${1#v}" b="${2#v}" i x y
  a="${a%%[!0-9.]*}"
  b="${b%%[!0-9.]*}"
  for i in 1 2 3; do
    x="$(echo "${a}" | cut -d. -f"${i}")"
    y="$(echo "${b}" | cut -d. -f"${i}")"
    x="${x:-0}" y="${y:-0}"
    if [[ "${x}" -gt "${y}" ]]; then return 0; fi
    if [[ "${x}" -lt "${y}" ]]; then return 1; fi
  done
  return 0
}

# mac_checks: is this Mac one that can run MicroVM in a Linux VM? An Apple
# M3 or newer (not a shell under Rosetta), macOS 15 or newer, and Lima
# ${MICROVM_MIN_LIMA} or newer. Prints PASS or FAIL for each (through say)
# and sets MACOS, CHIP and LIMA_VERSION. Status 1 if anything fails.
# Nothing is installed or changed: without Lima it prints how to get it.
mac_checks() {
  local ok=1 brand generation macos_major
  if [[ "$(uname -s)" != "Darwin" ]]; then
    say "  FAIL: this is not macOS ($(uname -s)). On Linux, use scripts/linux/setup.sh and make e2e instead."
    return 1
  fi
  MACOS="$(sw_vers -productVersion) ($(sw_vers -buildVersion))"
  CHIP="$(sysctl -n machdep.cpu.brand_string 2>/dev/null || echo unknown) ($(sysctl -n hw.model 2>/dev/null || echo unknown))"
  say "  macOS ${MACOS}, ${CHIP}, /bin/bash ${BASH_VERSION}"

  # Apple Silicon, M3 or newer, and not an Intel shell under Rosetta.
  if [[ "$(sysctl -n hw.optional.arm64 2>/dev/null || echo 0)" != "1" ]]; then
    say "  FAIL: this is not an Apple Silicon Mac; nested virtualization needs an M3 or newer"
    ok=0
  elif [[ "$(uname -m)" != "arm64" ]]; then
    say "  FAIL: this shell runs as $(uname -m) (Rosetta); open a Terminal that runs natively"
    ok=0
  else
    brand="$(sysctl -n machdep.cpu.brand_string 2>/dev/null || true)"
    generation=""
    case "${brand}" in
      "Apple M"[0-9]*)
        generation="${brand#Apple M}"
        generation="${generation%%[!0-9]*}"
        ;;
    esac
    if [[ -z "${generation}" ]]; then
      say "  FAIL: cannot tell the chip generation from '${brand}'; this needs an Apple M3 or newer"
      ok=0
    elif [[ "${generation}" -lt 3 ]]; then
      say "  FAIL: an M${generation} has no nested virtualization; it needs an Apple M3 or newer"
      ok=0
    else
      say "  PASS: Apple M${generation} (M3 or newer)"
    fi
  fi

  macos_major="$(sw_vers -productVersion | cut -d. -f1)"
  if [[ "${macos_major}" -lt 15 ]]; then
    say "  FAIL: macOS ${macos_major} is too old: nested virtualization needs macOS 15 or newer"
    ok=0
  else
    say "  PASS: macOS ${macos_major} (15 or newer)"
  fi

  if ! command -v limactl >/dev/null 2>&1; then
    LIMA_VERSION="not installed"
    say "  FAIL: Lima is not installed. Install it with Homebrew, then run this again:"
    say ""
    say "      brew install lima"
    say ""
    say "  (No Homebrew yet? See https://brew.sh. These scripts never install anything on macOS.)"
    ok=0
  else
    LIMA_VERSION="$(limactl --version 2>/dev/null | awk '{print $NF}')"
    if [[ ! "${LIMA_VERSION#v}" =~ ^[0-9]+\.[0-9]+ ]]; then
      say "  NOTE: cannot read Lima's version ('${LIMA_VERSION}'); limactl validate will check it"
    elif version_ge "${LIMA_VERSION}" "${MICROVM_MIN_LIMA}"; then
      say "  PASS: Lima ${LIMA_VERSION} (${MICROVM_MIN_LIMA} or newer)"
    else
      say "  FAIL: Lima ${LIMA_VERSION} is too old: nestedVirtualization needs ${MICROVM_MIN_LIMA} or newer (brew upgrade lima)"
      ok=0
    fi
  fi
  ((ok))
}

# vm_status: the Lima VM's status (Running, Stopped, ...), empty if there
# is no such VM.
vm_status() {
  limactl list --format '{{.Name}} {{.Status}}' 2>/dev/null | awk -v name="${VM}" '$1 == name {print $2}'
}

# vm_up: check the template (limactl validate), then create the VM from it,
# start it, or leave it running as it is.
vm_up() {
  limactl validate "${TEMPLATE}" || return 1
  case "$(vm_status)" in
    "")
      echo "Creating the Lima VM ${VM} from ${TEMPLATE}."
      echo "The first start downloads Debian 13 (about 340 MB) and takes a few minutes."
      limactl start --name="${VM}" --tty=false "${TEMPLATE}"
      ;;
    Running)
      echo "The Lima VM ${VM} is already running; it is used as it is."
      echo "(To start from scratch: limactl delete --force ${VM})"
      ;;
    Stopped)
      echo "Starting the existing Lima VM ${VM}."
      limactl start --tty=false "${VM}"
      ;;
    *)
      echo "The Lima VM ${VM} is $(vm_status): see limactl list. To start from scratch: limactl delete --force ${VM}"
      return 1
      ;;
  esac
}

# in_vm SCRIPT [ARG...]: run a bash script in the VM, in the VM user's
# home folder (scripts/macos/vm.sh is for commands in the repository).
in_vm() {
  local script="$1"
  shift
  limactl shell --workdir / "${VM}" /bin/bash -c "cd && ${script}" microvm "$@"
}

# CLONE_SCRIPT, for in_vm with the arguments REF URL: clone the repository
# into ~/MicroVM on the VM's own disk (once), check out REF (a branch, tag
# or full commit) and print "commit: <hash> <date> <subject>".
# shellcheck disable=SC2016 # expanded in the VM
CLONE_SCRIPT='set -euo pipefail
ref="$1" url="$2" repo="${HOME}/MicroVM"
if [ ! -d "${repo}/.git" ]; then
  echo "Cloning ${url} into ${repo} (the VM'"'"'s own disk)"
  git clone --quiet "${url}" "${repo}"
fi
cd "${repo}"
git fetch --quiet origin "${ref}"
git checkout --quiet --detach FETCH_HEAD
echo "commit: $(git log -1 --format="%h %cs %s")"'
