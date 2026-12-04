#!/usr/bin/env bash
# check-kvm.sh: can this Linux machine run Firecracker microVMs? It checks
# /dev/kvm, the memory page size and the CPU architecture, and prints what
# it finds, one "name: value" line each. No sudo, nothing is changed.
#
# Exit status:
#   0  yes
#   1  no (the last lines say why)
#   3  /dev/kvm is there and you are in its group, but this login started
#      before you joined it: log in again (in the Mac's Linux VM: restart
#      the VM, `limactl stop microvm && limactl start microvm`)
#
# In a VM, such as the Mac's Linux VM, /dev/kvm only exists when the
# hypervisor around it offers nested virtualization: then the VM's kernel
# can start KVM itself.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
# shellcheck source=../lib/arch.sh
. "${REPO_ROOT}/scripts/lib/arch.sh"

problems=0
fail() {
  echo "problem: $*"
  problems=$((problems + 1))
}

arch="$(microvm_arch 2>&1)" || { fail "${arch}"; arch="$(uname -m)"; }
echo "arch: ${arch}"
echo "kernel: $(uname -r)"
# "none" on bare metal (with exit status 1, which is fine), in the Mac's
# Linux VM probably "apple". Only for the record.
virt="$(systemd-detect-virt 2>/dev/null)" || true
echo "virtualization: ${virt:-unknown}"

# Firecracker and our snapshots assume 4 KiB memory pages (arm64 kernels
# can also be built for 16 or 64 KiB).
page_size="$(getconf PAGESIZE)"
echo "page size: ${page_size}"
[[ "${page_size}" == "4096" ]] || fail "the page size is ${page_size} bytes, not 4096"

if [[ ! -e /dev/kvm ]]; then
  fail "there is no /dev/kvm: this kernel did not start KVM. In a VM that means nested virtualization is off" \
    "(on a Mac it needs an M3 or newer, macOS 15 or newer, and nestedVirtualization: true)"
  echo "kvm: missing"
  exit 1
fi
# The owner, group and mode, from ls (stat's options differ between systems).
read -r mode _ owner group _ < <(ls -l /dev/kvm)
echo "kvm: /dev/kvm ${mode} ${owner} ${group}"

if [[ -r /dev/kvm && -w /dev/kvm ]]; then
  echo "kvm access: read-write"
else
  me="$(id -un)"
  # `id -nG NAME` reads the group list from /etc/group; plain `id -nG` is
  # the groups this process really has, fixed when the login started.
  if id -nG "${me}" | tr ' ' '\n' | grep -qx "${group}" && ! id -nG | tr ' ' '\n' | grep -qx "${group}"; then
    echo "kvm access: denied: ${me} is in group ${group}, but this login started before joining it"
    exit 3
  fi
  echo "kvm access: denied"
  fail "${me} cannot open /dev/kvm: join its group (sudo usermod -aG ${group} ${me}), then log in again"
fi

if ((problems)); then
  exit 1
fi
echo "result: this machine can run Firecracker microVMs"
