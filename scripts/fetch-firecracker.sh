#!/usr/bin/env bash
# fetch-firecracker.sh: download the pinned Firecracker + jailer release,
# check that it's exactly the file we expect, and put the two programs in
# third_party/firecracker/. Run it with `make firecracker`.
#
# It fetches the build for this machine's architecture (x86_64 or aarch64).
# To fetch (and check) another architecture's, name it and a separate
# folder, so this machine's programs are never replaced by ones that
# cannot run here:
#
#   ARCH=aarch64 OUT_DIR=/tmp/fc-aarch64 scripts/fetch-firecracker.sh
#
# Why a checksum? A SHA-256 checksum is a fingerprint of a file. If even one
# byte changes (a broken download, or someone tampering with the file), the
# fingerprint changes completely. We wrote the expected fingerprint below
# when we chose this version, so any other file is rejected.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
# shellcheck source=lib/arch.sh
. "${REPO_ROOT}/scripts/lib/arch.sh"

VERSION="v1.17.0"
ARCH="$(microvm_arch "${ARCH:-}")" # this machine's, unless ARCH= names another
# SHA-256 of firecracker-${VERSION}-${ARCH}.tgz, one per architecture,
# copied from the official release page when we pinned it: x86_64 on
# 2026-11-04; aarch64 on 2026-11-27, also checked against the .sha256.txt
# file published next to the tarball and by downloading it.
case "${ARCH}" in
  x86_64) EXPECTED_SHA256="06094a1108ae9e82aa4c23a775aa92758f53f1175d422270d9d6162cb9ade558" ;;
  aarch64) EXPECTED_SHA256="e351ebe4f7a16b5873bbd51005d2e6767103cff4d5ebc829df2d3f95a93e2256" ;;
esac

HOST_ARCH="$(microvm_arch)"
if [[ -z "${OUT_DIR:-}" && "${ARCH}" != "${HOST_ARCH}" ]]; then
  echo "error: ARCH=${ARCH} is not this machine (${HOST_ARCH}): set OUT_DIR to a separate folder," >&2
  echo "       so ${ARCH} programs never replace the ones in third_party/firecracker" >&2
  exit 2
fi
DEST="${OUT_DIR:-${REPO_ROOT}/third_party/firecracker}"
TARBALL="firecracker-${VERSION}-${ARCH}.tgz"
URL="https://github.com/firecracker-microvm/firecracker/releases/download/${VERSION}/${TARBALL}"

# Already installed at this version, for this architecture? Then there's
# nothing to do. (The architecture is read from the program itself, by
# microvm_file_arch in scripts/lib/arch.sh.)
if [[ -x "${DEST}/firecracker" ]] && [[ "$(cat "${DEST}/VERSION" 2>/dev/null)" == "${VERSION}" ]] &&
  [[ "$(microvm_file_arch "${DEST}/firecracker" 2>/dev/null)" == "${ARCH}" ]]; then
  echo "firecracker ${VERSION} (${ARCH}) is already installed in ${DEST}"
  exit 0
fi

WORK="$(mktemp -d)"
trap 'rm -rf "${WORK}"' EXIT # always clean up the temporary folder

echo "==> Downloading ${URL}"
curl -fL --proto '=https' --tlsv1.2 -o "${WORK}/${TARBALL}" "${URL}"

echo "==> Checking the SHA-256 fingerprint"
echo "${EXPECTED_SHA256}  ${WORK}/${TARBALL}" | sha256sum --check --strict -

echo "==> Unpacking"
tar -xzf "${WORK}/${TARBALL}" -C "${WORK}"
RELEASE_DIR="${WORK}/release-${VERSION}-${ARCH}"

# The archive also carries its own fingerprint list (SHA256SUMS) for every
# file inside. Check the three files we keep against it too. Lines in that
# list look like "<hash>  ./firecracker-v1.17.0-x86_64".
KEEP_PATTERN="\./((firecracker|jailer)-${VERSION}-${ARCH}|firecracker_spec-${VERSION}\.yaml)$"
(cd "${RELEASE_DIR}" && grep -E "  ${KEEP_PATTERN}" SHA256SUMS | sha256sum --check --strict -)
if [[ "$(grep -cE "  ${KEEP_PATTERN}" "${RELEASE_DIR}/SHA256SUMS")" -ne 3 ]]; then
  echo "error: expected 3 entries in SHA256SUMS for the files we keep" >&2
  exit 1
fi

# The fingerprints say these are the files we pinned; their own headers say
# they are built for ${ARCH}. A wrong pin can then never install programs
# that fail only when they first run.
for prog in firecracker jailer; do
  prog_arch="$(microvm_file_arch "${RELEASE_DIR}/${prog}-${VERSION}-${ARCH}")"
  if [[ "${prog_arch}" != "${ARCH}" ]]; then
    echo "error: ${prog}-${VERSION}-${ARCH} is built for ${prog_arch}, not ${ARCH}" >&2
    exit 1
  fi
done
echo "==> Both programs are built for ${ARCH} (read from their ELF headers)"

mkdir -p "${DEST}"
install -m 0755 "${RELEASE_DIR}/firecracker-${VERSION}-${ARCH}" "${DEST}/firecracker"
install -m 0755 "${RELEASE_DIR}/jailer-${VERSION}-${ARCH}" "${DEST}/jailer"
# The official description of Firecracker's API: every request it accepts.
install -m 0644 "${RELEASE_DIR}/firecracker_spec-${VERSION}.yaml" "${DEST}/firecracker_spec.yaml"
echo "${VERSION}" > "${DEST}/VERSION"

echo "==> Installed into ${DEST}:"
if [[ "${ARCH}" == "${HOST_ARCH}" ]]; then
  "${DEST}/firecracker" --version | head -1
  "${DEST}/jailer" --version | head -1
else
  # They cannot run here; say what they are instead.
  echo "firecracker ${VERSION} and jailer ${VERSION}, for ${ARCH} (they do not run on this ${HOST_ARCH} machine)"
fi
