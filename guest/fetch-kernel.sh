#!/usr/bin/env bash
# fetch-kernel.sh: download the pinned guest kernel and check its fingerprint.
# Run it with `make guest`, which also builds the root disk.
#
# A microVM needs its own Linux kernel: that is the whole point. The guest
# never uses the host's kernel, so a bug in the guest kernel stays inside the
# VM. We use the small kernel the Firecracker team builds for their own CI.
# It is configured for Firecracker's few virtual devices and nothing else.
#
# It fetches the kernel for this machine's architecture (x86_64 or aarch64)
# into guest/out/vmlinux. That name is kept on every architecture, so
# sandboxd, make boot and the tests always find the kernel in one place,
# although on aarch64 the file is an arm64 "Image", not an ELF vmlinux. To
# fetch (and check) another architecture's kernel, name it and a separate
# folder:
#
#   ARCH=aarch64 OUT_DIR=/tmp/guest-aarch64 guest/fetch-kernel.sh
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
# shellcheck source=../scripts/lib/arch.sh
. "${REPO_ROOT}/scripts/lib/arch.sh"

KERNEL_VERSION="6.1.155"
# The Firecracker CI folder the kernel comes from. Kernels from older CI
# folders boot fine on newer Firecracker releases.
CI_VERSION="v1.15"
ARCH="$(microvm_arch "${ARCH:-}")" # this machine's, unless ARCH= names another
URL="https://s3.amazonaws.com/spec.ccfc.min/firecracker-ci/${CI_VERSION}/${ARCH}/vmlinux-${KERNEL_VERSION}"

# SHA-256 of that file, one per architecture. Firecracker's CI bucket
# publishes no checksum list, so we recorded each fingerprint the first time
# we downloaded the file (x86_64 on 2026-11-18, aarch64 on 2026-11-27). It
# catches any later change to the file, but it cannot prove the file was
# right on that first day ("trust on first use").
#
# On aarch64 the file is not an ELF "vmlinux" despite its name, but an arm64
# boot "Image": the only format Firecracker boots there.
case "${ARCH}" in
  x86_64) EXPECTED_SHA256="e20e46d0c36c55c0d1014eb20576171b3f3d922260d9f792017aeff53af3d4f2" ;;
  aarch64) EXPECTED_SHA256="e3544b10603acbf3db492cb52e000d22ba202cb4b63b9add027565683e11c591" ;;
esac

HOST_ARCH="$(microvm_arch)"
if [[ -z "${OUT_DIR:-}" && "${ARCH}" != "${HOST_ARCH}" ]]; then
  echo "error: ARCH=${ARCH} is not this machine (${HOST_ARCH}): set OUT_DIR to a separate folder," >&2
  echo "       so an ${ARCH} kernel never replaces guest/out/vmlinux" >&2
  exit 2
fi
OUT="${OUT_DIR:-${REPO_ROOT}/guest/out}"
DEST="${OUT}/vmlinux"

# Already there and still the right file? Then there is nothing to do.
if [[ -f "${DEST}" ]] && echo "${EXPECTED_SHA256}  ${DEST}" | sha256sum --check --status --strict -; then
  echo "guest kernel ${KERNEL_VERSION} (${ARCH}) is already in ${DEST}"
  exit 0
fi

WORK="$(mktemp -d)"
trap 'rm -rf "${WORK}"' EXIT

echo "==> Downloading ${URL}"
curl -fL --proto '=https' --tlsv1.2 -o "${WORK}/vmlinux" "${URL}"

echo "==> Checking the SHA-256 fingerprint"
echo "${EXPECTED_SHA256}  ${WORK}/vmlinux" | sha256sum --check --strict -

# The kernel's own header must say ${ARCH} too: an ELF vmlinux on x86_64,
# an arm64 boot Image on aarch64.
kernel_arch="$(microvm_file_arch "${WORK}/vmlinux")"
if [[ "${kernel_arch}" != "${ARCH}" ]]; then
  echo "error: the downloaded kernel is built for ${kernel_arch}, not ${ARCH}" >&2
  exit 1
fi
echo "==> The kernel is built for ${ARCH} (read from its header)"

mkdir -p "${OUT}"
install -m 0644 "${WORK}/vmlinux" "${DEST}"
echo "${KERNEL_VERSION}" > "${OUT}/vmlinux.VERSION"
echo "==> Installed guest kernel ${KERNEL_VERSION} (${ARCH}) into ${DEST}"
