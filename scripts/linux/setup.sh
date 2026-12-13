#!/usr/bin/env bash
# setup.sh: is this Linux machine ready to build and run MicroVM? It checks
# and prints, one "name: value" line each, and for anything missing the
# command that fixes it. It changes nothing and never calls sudo (on a
# desktop that would ask for a password). Run it in the repository:
#
#   scripts/linux/setup.sh
#
# It checks:
#   - the CPU architecture (x86_64 or aarch64);
#   - Go: at least the version go.mod asks for;
#   - the tools the build uses: git, make, curl, tar, unshare with
#     --map-auto, newuidmap and newgidmap (package uidmap), mkfs.ext4,
#     dumpe2fs and debugfs (package e2fsprogs);
#   - subordinate user and group IDs (/etc/subuid, /etc/subgid) for you,
#     which the rootless build of the guest disk needs;
#   - KVM: scripts/linux/check-kvm.sh (/dev/kvm, page size).
#
# Exit status: 0 ready; 1 something is missing (the "todo:" lines say
# what); 3 only that /dev/kvm needs a new login (see check-kvm.sh). On a
# Mac, scripts/macos/setup.sh runs this inside the Linux VM.
set -euo pipefail
export PATH="${PATH}:/usr/sbin:/sbin" # mkfs.ext4, dumpe2fs and debugfs live in sbin

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
# shellcheck source=../lib/arch.sh
. "${REPO_ROOT}/scripts/lib/arch.sh"
cd "${REPO_ROOT}"

todo=()
need() {
  todo+=("$*")
}

# --- Architecture ------------------------------------------------------------
if arch="$(microvm_arch 2>&1)"; then
  echo "arch: ${arch}"
else
  echo "arch: $(uname -m) (unsupported)"
  echo "${arch}" >&2
  exit 1
fi

# --- Go ------------------------------------------------------------------------
# go.mod's "go 1.27.3" line is the oldest Go that builds this repository.
want_go="$(awk '$1 == "go" {print $2; exit}' go.mod)"
go_bin="$(command -v go || true)"
[[ -n "${go_bin}" || ! -x "${HOME}/.local/go/bin/go" ]] || go_bin="${HOME}/.local/go/bin/go"
if [[ -z "${go_bin}" ]]; then
  echo "go: missing (go.mod asks for ${want_go} or newer)"
  need "install the pinned Go into ~/.local/go: scripts/linux/install-go.sh"
  need "then put it on your PATH: export PATH=\"\$HOME/.local/go/bin:\$HOME/go/bin:\$PATH\""
else
  have_go="$("${go_bin}" env GOVERSION 2>/dev/null || echo unknown)"
  have_go="${have_go#go}"
  # The lowest of the two, by version order (sort -V), must be the wanted one.
  if [[ "$(printf '%s\n%s\n' "${want_go}" "${have_go}" | sort -V | head -n 1)" == "${want_go}" ]]; then
    echo "go: ${have_go} (${go_bin}; go.mod asks for ${want_go} or newer)"
  else
    echo "go: ${have_go} is too old (${go_bin}; go.mod asks for ${want_go} or newer)"
    need "install the pinned Go: scripts/linux/install-go.sh (GO_DIR=... if ~/.local/go holds another one)"
  fi
  if [[ "${go_bin}" == "${HOME}/.local/go/bin/go" ]] && ! command -v go >/dev/null 2>&1; then
    need "put Go on your PATH: export PATH=\"\$HOME/.local/go/bin:\$HOME/go/bin:\$PATH\""
  fi
fi

# --- Tools ---------------------------------------------------------------------
# tool NAME PACKAGE: is NAME on the PATH? (PACKAGE: Debian's name for it.)
missing_packages=""
tool() {
  if command -v "$1" >/dev/null 2>&1; then
    echo "tool $1: $(command -v "$1")"
  else
    echo "tool $1: missing"
    case " ${missing_packages} " in *" $2 "*) ;; *) missing_packages="${missing_packages} $2" ;; esac
  fi
}
tool git git
tool make make
tool curl curl
tool tar tar
tool unshare util-linux
tool newuidmap uidmap
tool newgidmap uidmap
tool mkfs.ext4 e2fsprogs
tool dumpe2fs e2fsprogs
tool debugfs e2fsprogs
if command -v unshare >/dev/null 2>&1; then
  # --map-auto (util-linux 2.38 or newer) maps the subordinate IDs.
  if unshare --help 2>&1 | grep -q -- '--map-auto'; then
    echo "unshare --map-auto: yes ($(unshare --version 2>&1 | head -n 1))"
  else
    echo "unshare --map-auto: no ($(unshare --version 2>&1 | head -n 1); it needs util-linux 2.38 or newer)"
    need "a newer util-linux (2.38 or newer, for unshare --map-auto)"
  fi
fi
if [[ -n "${missing_packages}" ]]; then
  need "install the missing tools (as root, for example on Debian or Ubuntu):" \
    "sudo apt-get install${missing_packages}"
fi

# --- Subordinate IDs -----------------------------------------------------------
me="$(id -un)"
for f in /etc/subuid /etc/subgid; do
  if grep -q "^${me}:" "${f}" 2>/dev/null; then
    echo "${f}: $(grep "^${me}:" "${f}" | head -n 1)"
  else
    echo "${f}: no range for ${me}"
    need "give ${me} subordinate IDs (as root): sudo usermod --add-subuids 100000-165535 --add-subgids 100000-165535 ${me}"
  fi
done

# --- KVM -----------------------------------------------------------------------
echo "--- scripts/linux/check-kvm.sh"
kvm_status=0
scripts/linux/check-kvm.sh || kvm_status=$?
echo "---"
case "${kvm_status}" in
  0) ;;
  3) need "log in again (in the Mac's Linux VM: limactl stop microvm && limactl start microvm), so your group kvm applies" ;;
  *) need "make /dev/kvm usable: see the problem lines of check-kvm.sh above" ;;
esac

# --- Verdict -------------------------------------------------------------------
if ((${#todo[@]} == 0)); then
  echo "result: ready"
  echo
  echo "Next:"
  echo "  make firecracker             fetch the pinned Firecracker and jailer (once)"
  echo "  make build guest snapshots   build the programs, the guest kernel and disk, and the snapshots"
  echo "  make boot                    boot one microVM by hand"
  echo "  make e2e                     the end-to-end tests on real microVMs"
  echo "  make demo1                   Demo 1"
  exit 0
fi
echo "result: not ready"
echo
for item in "${todo[@]}"; do
  echo "todo: ${item}"
done
if ((kvm_status == 3 && ${#todo[@]} == 1)); then
  exit 3
fi
exit 1
