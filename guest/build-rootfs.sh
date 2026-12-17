#!/usr/bin/env bash
# build-rootfs.sh: build the guest's root disk image, guest/out/rootfs.ext4.
# Run it with `make guest`, which also fetches the kernel.
#
# The root disk is a file on the host that holds an ext4 filesystem. Firecracker
# shows it to the guest as /dev/vda. We fill it with Alpine Linux's
# "minirootfs": a 3.7 MB tarball with a shell and basic tools, and nothing
# that starts on its own. On top go Python 3 and bash (the Alpine packages
# that guest/packages-ARCH.lock names, with their SHA-256), our init script
# and sandbox-agent (bin/sandbox-agent from `make build`; `make guest`
# builds it first), and the empty folder /work, where each clone's scratch
# disk is mounted.
#
# The packages are only unpacked, never "installed": no package manager,
# no chroot, no install script, nothing from the image runs. The lockfile
# is made by scripts/lock-guest-packages.sh, which checks Alpine's
# signatures; this build checks each file's SHA-256 and size against it,
# every time (ADR-0004).
#
# Rootless: no sudo. Files in a Linux root filesystem must belong to root
# (uid 0). We get that without being root by running the build inside a
# *user namespace* (`unshare --map-root-user --map-auto`), where our own user
# shows up as uid 0. mmdebstrap's unshare mode uses the same trick.
#
# It builds the disk for this machine's architecture (x86_64 or aarch64).
# Another architecture's disk can be built here too: nothing in it runs
# during the build. Name the architecture, a separate folder, and an agent
# built for it (the build checks the agent's architecture either way):
#
#   CGO_ENABLED=0 GOARCH=arm64 go build -trimpath -o /tmp/arm64/sandbox-agent ./cmd/sandbox-agent
#   ARCH=aarch64 OUT_DIR=/tmp/guest-aarch64 AGENT=/tmp/arm64/sandbox-agent guest/build-rootfs.sh
set -euo pipefail
export PATH="${PATH}:/usr/sbin:/sbin" # mkfs.ext4 lives in sbin

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
# shellcheck source=../scripts/lib/arch.sh
. "${REPO_ROOT}/scripts/lib/arch.sh"
# shellcheck source=../scripts/lib/alpine.sh
. "${REPO_ROOT}/scripts/lib/alpine.sh"
# shellcheck source=../scripts/lib/guest-packages.sh
. "${REPO_ROOT}/scripts/lib/guest-packages.sh"

ARCH="$(microvm_arch "${ARCH:-}")" # this machine's, unless ARCH= names another
LOCK="${REPO_ROOT}/guest/packages-${ARCH}.lock"
# The minirootfs takes about 8 MiB, Python, bash and their libraries about
# 50 MiB, sandbox-agent about 11 MiB. The build fails if less than 20% of
# what is used is left free, so a bigger package set must raise this.
IMAGE_SIZE="112M"

HOST_ARCH="$(microvm_arch)"
if [[ -z "${OUT_DIR:-}" && "${ARCH}" != "${HOST_ARCH}" ]]; then
  echo "error: ARCH=${ARCH} is not this machine (${HOST_ARCH}): set OUT_DIR to a separate folder," >&2
  echo "       so an ${ARCH} disk never replaces guest/out/rootfs.ext4" >&2
  exit 2
fi
OUT="${OUT_DIR:-${REPO_ROOT}/guest/out}"
CACHE="${OUT}/cache"
INIT="${REPO_ROOT}/guest/init/demo-init"
AGENT="${AGENT:-${REPO_ROOT}/bin/sandbox-agent}"
DEST="${OUT}/rootfs.ext4"

[[ -x "${AGENT}" ]] || { echo "error: no ${AGENT}. Run: make build (or make guest)" >&2; exit 1; }
# An agent for another architecture would only fail inside the VM, at its
# first start, with a puzzling error. Catch it here (microvm_file_arch
# reads the program's ELF header).
agent_arch="$(microvm_file_arch "${AGENT}")"
if [[ "${agent_arch}" != "${ARCH}" ]]; then
  echo "error: ${AGENT} is built for ${agent_arch}, but this disk is for ${ARCH}." >&2
  echo "       Build one with GOARCH=$(microvm_goarch "${ARCH}") and pass it as AGENT=..." >&2
  exit 1
fi
mkdir -p "${CACHE}"

# 1. Download the tarball once, and check it every time.
TARBALL_PATH="$(alpine_fetch_minirootfs "${ARCH}" "${CACHE}")"
TARBALL="$(basename "${TARBALL_PATH}")"
# Alpine's one program, busybox (the shell and the basic tools), must be
# built for ${ARCH} too: read its header straight out of the tarball.
# (The whole file, about 1 MB: `| head -c 64` would cut tar off mid-write.)
tar -xzOf "${CACHE}/${TARBALL}" ./bin/busybox >"${OUT}/.busybox"
busybox_arch="$(microvm_file_arch "${OUT}/.busybox")" || busybox_arch="unknown"
rm -f "${OUT}/.busybox"
if [[ "${busybox_arch}" != "${ARCH}" ]]; then
  echo "error: ${TARBALL} holds a busybox built for ${busybox_arch}, not ${ARCH}" >&2
  exit 1
fi

# 2. The packages: download what the lockfile names once, and check every
#    file's size and SHA-256 every time. A file the mirror no longer has
#    stops the build with the command that re-locks; the cache is kept.
PKG_CACHE="${CACHE}/apk/${ARCH}"
echo "==> Checking the packages in $(basename "${LOCK}")"
guest_lock_fetch "${LOCK}" "${ARCH}" "${PKG_CACHE}"
guest_lock_check "${LOCK}" "${ARCH}" "${PKG_CACHE}"
PACKAGES=()
while read -r _ _ file _; do
  PACKAGES+=("${PKG_CACHE}/${file}")
done < <(guest_lock_entries "${LOCK}")
# Each locked package must be new to the minirootfs: unpacking one over a
# package the minirootfs already has would silently replace its files.
INSTALLED="$(tar -xzOf "${TARBALL_PATH}" ./lib/apk/db/installed)"
for pkg in "${PACKAGES[@]}"; do
  name="$(basename "${pkg}" .apk)"
  name="${name%-*-r[0-9]*}" # python3-3.14.11-r0 -> python3
  if grep -qx "P:${name}" <<<"${INSTALLED}"; then
    echo "error: ${name} is already in ${TARBALL}; re-run scripts/lock-guest-packages.sh ${ARCH}" >&2
    exit 1
  fi
done

# 3. Unpack it and the packages, add our init and the agent, and pack it
#    into an ext4 image, all inside the user namespace. `mkfs.ext4 -d DIR`
#    copies DIR into the new filesystem (with each file's owner, mode and
#    modification time), so no mounting (and no root) is needed.
STAGE="$(mktemp -d "${OUT}/rootfs-stage.XXXXXX")"
cleanup() {
  # Files in STAGE belong to "root" in the namespace, so delete them there too.
  unshare --map-root-user --map-auto rm -rf "${STAGE}" 2>/dev/null || rm -rf "${STAGE}"
  rm -f "${DEST}.tmp"
}
trap cleanup EXIT

echo "==> Building ${DEST} (Alpine ${ALPINE_VERSION} ${ARCH} with ${#PACKAGES[@]} packages, ${IMAGE_SIZE})"
unshare --map-root-user --map-auto -- bash -euo pipefail -c '
  lib="$1" tarball="$2" stage="$3" init="$4" agent="$5"
  shift 5
  . "${lib}"
  tar -xzf "${tarball}" -C "${stage}" --numeric-owner
  for pkg in "$@"; do
    guest_unpack_apk "${pkg}" "${stage}"
  done
  install -m 0755 -o 0 -g 0 "${init}" "${stage}/sbin/demo-init"
  install -D -m 0755 -o 0 -g 0 "${agent}" "${stage}/usr/local/bin/sandbox-agent"
  # The mount point of each clone'"'"'s own scratch disk (the agent mounts it;
  # the root disk itself is read-only).
  install -d -m 0755 -o 0 -g 0 "${stage}/work"
  echo microvm > "${stage}/etc/hostname"
' _ "${REPO_ROOT}/scripts/lib/guest-packages.sh" "${TARBALL_PATH}" "${STAGE}" "${INIT}" "${AGENT}" "${PACKAGES[@]}"

# 4. Check the result before it becomes an image: python3 and bash are
#    programs for ${ARCH}, no package control file got in, and the Python
#    sources kept their modification times (so the .pyc files stay valid).
echo "==> Checking the image's contents"
guest_check_programs "${STAGE}" "${ARCH}"
guest_check_no_control_files "${STAGE}"
PYTHON_APK="$(printf '%s\n' "${PACKAGES[@]}" | grep '/python3-[0-9][^/]*\.apk$')"
guest_check_mtimes "${STAGE}" "${PYTHON_APK}"

unshare --map-root-user --map-auto -- \
  mkfs.ext4 -q -F -L rootfs -d "${STAGE}" "${DEST}.tmp" "${IMAGE_SIZE}"
# The modification times must survive mkfs.ext4 -d too.
guest_check_mtimes "${STAGE}" "${PYTHON_APK}" "${DEST}.tmp"

# How much room is left on the disk? (dumpe2fs reads the image file; no
# root needed.) The root disk is read-only in the VM, so this is only room
# for future additions to the image; keep at least 20% of what is used.
read -r free_mib used_mib < <(dumpe2fs -h "${DEST}.tmp" 2>/dev/null | awk -F: '
  /^Free blocks:/ {free = $2} /^Block count:/ {count = $2} /^Block size:/ {size = $2}
  END {printf "%d %d\n", free * size / 1048576, (count - free) * size / 1048576}')
if ((free_mib * 5 < used_mib)); then
  echo "error: less than 20% headroom (${free_mib} MiB free for ${used_mib} MiB used): raise IMAGE_SIZE" >&2
  exit 1
fi

# -f: the snapshot store hard-links the old disk and makes it 0444, and mv
# would otherwise stop to ask before replacing a read-only file.
mv -f "${DEST}.tmp" "${DEST}"
echo "${ALPINE_VERSION}" > "${OUT}/rootfs.VERSION"
echo "==> Built ${DEST} (${IMAGE_SIZE}, ${used_mib} MiB used, ${free_mib} MiB free)"
