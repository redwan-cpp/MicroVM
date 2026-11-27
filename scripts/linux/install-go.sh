#!/usr/bin/env bash
# install-go.sh: install the pinned Go into ~/.local/go, checked by its
# SHA-256 fingerprint. For a Linux machine that has no Go yet, such as the
# Linux VM on a Mac (scripts/macos/spike.sh runs it there). No sudo.
#
#   scripts/linux/install-go.sh                 Go for this machine
#   GO_DIR=/elsewhere scripts/linux/install-go.sh
#   ARCH=aarch64 GO_DIR=/tmp/go-arm64 scripts/linux/install-go.sh
#                                               another architecture's Go
#                                               (only to check its pin)
#
# It never replaces a Go it finds there: if GO_DIR holds another version,
# or anything else, it stops and says so. Then add GO_DIR's bin folder to
# your PATH (export PATH="$HOME/.local/go/bin:$PATH").
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
# shellcheck source=../lib/arch.sh
. "${REPO_ROOT}/scripts/lib/arch.sh"

GO_VERSION="go1.27.4"
ARCH="$(microvm_arch "${ARCH:-}")"
GOARCH="$(microvm_goarch "${ARCH}")"
TARBALL="${GO_VERSION}.linux-${GOARCH}.tar.gz"
URL="https://go.dev/dl/${TARBALL}"
# SHA-256 of each tarball, from go.dev's own list
# (https://go.dev/dl/?mode=json&include=all), pinned on 2026-11-27 and
# checked by downloading both. go.mod asks for Go 1.27.3 or newer; 1.27.4
# is what the dev machine runs.
case "${GOARCH}" in
  amd64) EXPECTED_SHA256="7226736c2339719cda28fbf3a54d71aa63bcefe376e98cef00034268dab24840" ;;
  arm64) EXPECTED_SHA256="3392582988a273a87ab5043ee1b2c9c17a2c3c00580bf9326c47a2e0aaaeac92" ;;
esac

HOST_ARCH="$(microvm_arch)"
if [[ -z "${GO_DIR:-}" && "${ARCH}" != "${HOST_ARCH}" ]]; then
  echo "error: ARCH=${ARCH} is not this machine (${HOST_ARCH}): set GO_DIR to a separate folder," >&2
  echo "       so a Go that cannot run here never lands in ~/.local/go" >&2
  exit 2
fi
DEST="${GO_DIR:-${HOME}/.local/go}"

# Already there? Only our exact version counts; anything else is left alone.
if [[ -e "${DEST}" ]]; then
  have="$(head -n 1 "${DEST}/VERSION" 2>/dev/null || true)"
  if [[ "${have}" == "${GO_VERSION}" && -x "${DEST}/bin/go" ]]; then
    echo "${GO_VERSION} is already installed in ${DEST}"
    if [[ "${ARCH}" == "${HOST_ARCH}" ]]; then "${DEST}/bin/go" version; fi
    exit 0
  fi
  echo "error: ${DEST} already exists and is not ${GO_VERSION} (it holds: ${have:-no Go at all})." >&2
  echo "       It is left alone. Remove it yourself, or set GO_DIR to another folder." >&2
  exit 1
fi

WORK="$(mktemp -d)"
STAGE=""
cleanup() {
  rm -rf "${WORK}"
  [[ -z "${STAGE}" ]] || rm -rf "${STAGE}"
}
trap cleanup EXIT

echo "==> Downloading ${URL}"
curl -fL --proto '=https' --tlsv1.2 -o "${WORK}/${TARBALL}" "${URL}"

echo "==> Checking the SHA-256 fingerprint"
echo "${EXPECTED_SHA256}  ${WORK}/${TARBALL}" | sha256sum --check --strict -

# Unpack next to DEST (same filesystem), then move it into place in one
# step: an interrupted install never leaves half a Go behind.
mkdir -p "$(dirname "${DEST}")"
STAGE="$(mktemp -d "$(dirname "${DEST}")/.go-install.XXXXXX")"
echo "==> Unpacking into ${DEST}"
tar -xzf "${WORK}/${TARBALL}" -C "${STAGE}"
[[ "$(head -n 1 "${STAGE}/go/VERSION")" == "${GO_VERSION}" ]] || {
  echo "error: the tarball does not hold ${GO_VERSION}" >&2
  exit 1
}
mv -T "${STAGE}/go" "${DEST}"

echo "==> Installed ${GO_VERSION} (linux/${GOARCH}) into ${DEST}"
if [[ "${ARCH}" == "${HOST_ARCH}" ]]; then
  "${DEST}/bin/go" version
  echo "    Add it to your PATH: export PATH=\"${DEST}/bin:\$PATH\""
fi
