#!/bin/bash
# vm.sh: run one command inside the Mac's Linux VM, in the MicroVM
# repository there (~/MicroVM, which scripts/macos/spike.sh clones), with a
# PATH that has the pinned Go. Run it on the Mac:
#
#   scripts/macos/vm.sh make boot
#   scripts/macos/vm.sh go version
#   MICROVM_VM=other scripts/macos/vm.sh make e2e    another Lima VM
#
# Why not just `limactl shell microvm make boot`? That starts in the Mac's
# current folder, which does not exist in the VM (no Mac folder is shared
# with it), and with a PATH that has no Go in it: Debian's ~/.bashrc stops
# early when the shell is not interactive. So vm.sh sets both itself.
#
# It runs on macOS's own /bin/bash (3.2) and needs nothing but Lima.
set -euo pipefail

if [[ $# -eq 0 || "$1" == "-h" || "$1" == "--help" ]]; then
  sed -n '2,14p' "$0" | sed 's/^# \{0,1\}//'
  exit 2
fi
command -v limactl >/dev/null 2>&1 || {
  echo "error: Lima is not installed. Install it with: brew install lima" >&2
  exit 1
}
VM="${MICROVM_VM:-microvm}"

# This little script runs in the VM, where $HOME is the VM user's home, and
# "$@" is the command. Single quotes: nothing in it is expanded on the Mac.
# shellcheck disable=SC2016
in_vm='repo="${HOME}/MicroVM"
cd "${repo}" 2>/dev/null || {
  echo "vm.sh: there is no ${repo} in the VM yet (scripts/macos/spike.sh clones it)" >&2
  exit 1
}
export PATH="${HOME}/.local/go/bin:${HOME}/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
exec "$@"'

# --workdir /: start somewhere that exists in the VM; the script above then
# changes to the repository.
exec limactl shell --workdir / "${VM}" /bin/bash -c "${in_vm}" vm.sh "$@"
