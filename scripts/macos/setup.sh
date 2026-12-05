#!/bin/bash
# setup.sh: get a Mac (Apple M3 or newer, macOS 15 or newer) ready to run
# MicroVM, inside a Linux VM. Run it on the Mac:
#
#   scripts/macos/setup.sh               check this Mac, then prepare the VM
#   scripts/macos/setup.sh --check       only check this Mac (chip, macOS, Lima)
#   scripts/macos/setup.sh --no-build    prepare the VM, but build nothing in it
#   scripts/macos/setup.sh --ref main    another branch, tag or full commit
#   scripts/macos/setup.sh --vm NAME     another Lima VM name (default microvm)
#
# On the Mac it only checks: an Apple M3 or newer, macOS 15 or newer, Lima
# 1.0.0 or newer. It installs nothing on macOS (if Lima is missing it says
# `brew install lima`) and never uses sudo there. Then it prepares the
# Linux VM: creates or starts it from contrib/lima/microvm.yaml (after
# limactl validate), clones this repository at --ref into the VM's own disk
# and prints the commit, installs the pinned Go (SHA-256 checked), runs
# scripts/linux/setup.sh there (the checks: tools, subordinate IDs, KVM)
# and builds: make firecracker build guest snapshots. If /dev/kvm is
# denied right after provisioning, it restarts the VM once and says so.
#
# scripts/macos/spike.sh is the first step on a new Mac (it finds out
# whether nested virtualization works at all); this is for afterwards.
#
# It runs on macOS's own /bin/bash 3.2 with the BSD tools: no bash 4
# features, no GNU-only options.
set -euo pipefail

usage() {
  sed -n '2,23p' "$0" | sed 's/^# \{0,1\}//'
}

REF="macos-apple-silicon" # Part B is not on main yet; then this becomes main
VM="${MICROVM_VM:-microvm}"
CHECK_ONLY=0
BUILD=1
while [[ $# -gt 0 ]]; do
  case "$1" in
    --ref) REF="${2:?--ref needs a branch, tag or full commit hash}"; shift 2 ;;
    --vm) VM="${2:?--vm needs a Lima VM name}"; shift 2 ;;
    --check) CHECK_ONLY=1; shift ;;
    --no-build) BUILD=0; shift ;;
    -h | --help) usage; exit 0 ;;
    *) echo "unknown option: $1" >&2; usage >&2; exit 2 ;;
  esac
done
export MICROVM_VM="${VM}" # for vm.sh

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
TEMPLATE="${REPO_ROOT}/contrib/lima/microvm.yaml"
VM_SH="${REPO_ROOT}/scripts/macos/vm.sh"

say() {
  printf '%s\n' "$*"
}
# shellcheck source=lib.sh
. "${REPO_ROOT}/scripts/macos/lib.sh"

# step TEXT: a heading.
step() {
  say ""
  say "==> $*"
}

step "Checking this Mac"
if ! mac_checks; then
  say "FAIL: this Mac cannot run MicroVM yet (see above)"
  exit 1
fi
say "PASS: this Mac (M3 or newer, macOS 15 or newer, Lima ${MICROVM_MIN_LIMA} or newer)"
if ((CHECK_ONLY)); then
  exit 0
fi

step "The Linux VM ${VM} (Lima, vz, nested virtualization)"
if ! vm_up </dev/null; then
  say "FAIL: the Linux VM did not start (see above)"
  exit 1
fi
say "PASS: the Linux VM ${VM} is running"

step "The repository at ${REF}, cloned into the VM's own disk"
if ! in_vm "${CLONE_SCRIPT}" "${REF}" "${MICROVM_REPO_URL}" </dev/null; then
  say "FAIL: could not clone or check out ${REF} in the VM (see above)"
  exit 1
fi
say "PASS: the repository is in ~/MicroVM in the VM"

step "The pinned Go in the VM (~/.local/go)"
if ! "${VM_SH}" scripts/linux/install-go.sh </dev/null; then
  say "FAIL: Go is not installed in the VM (see above)"
  exit 1
fi
say "PASS: Go is installed"

step "Checking the VM (scripts/linux/setup.sh)"
status=0
"${VM_SH}" scripts/linux/setup.sh </dev/null || status=$?
if [[ "${status}" -eq 3 ]]; then
  # Lima keeps one SSH connection open and reuses it for every shell. That
  # connection logged in before provisioning added the user to group kvm,
  # so its shells still have the old groups. A restart opens a new one.
  say ""
  say "/dev/kvm is denied although you are in group kvm: Lima's reused SSH connection"
  say "still has your groups from before provisioning. Restarting the VM once."
  limactl stop "${VM}"
  limactl start --tty=false "${VM}" </dev/null
  status=0
  "${VM_SH}" scripts/linux/setup.sh </dev/null || status=$?
fi
if [[ "${status}" -ne 0 ]]; then
  say "FAIL: the VM is not ready (the todo lines above say why)"
  exit 1
fi
say "PASS: the VM is ready"

if ((BUILD)); then
  step "Building in the VM: make firecracker build guest snapshots"
  if ! "${VM_SH}" make firecracker build guest snapshots </dev/null; then
    say "FAIL: the build in the VM failed (see above)"
    exit 1
  fi
  say "PASS: built"
fi

say ""
say "Done. Next, on this Mac:"
say "  scripts/macos/vm.sh make e2e           the end-to-end tests on real microVMs"
say "  scripts/macos/vm.sh make demo1         Demo 1"
say "  scripts/macos/vm.sh make e2e-jailer    jailer mode (sudo inside the VM, where it needs no password)"
say "  scripts/macos/demo-ui.sh               the live demo page, opened in a browser on this Mac"
say "  limactl shell ${VM}    a shell in the VM (the repository is ~/MicroVM)"
