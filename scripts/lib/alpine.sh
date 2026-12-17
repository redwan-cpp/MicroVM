# scripts/lib/alpine.sh: the Alpine Linux release the guest is built from,
# in one place for guest/build-rootfs.sh and scripts/lock-guest-packages.sh.
# Source it after scripts/lib/arch.sh; it only sets variables and defines
# functions.

# The release, its branch (the package repositories) and the mirror.
ALPINE_VERSION="3.24.4"
ALPINE_BRANCH="v3.24"
ALPINE_MIRROR="https://dl-cdn.alpinelinux.org/alpine"

# alpine_minirootfs_name ARCH prints the minirootfs tarball's file name.
alpine_minirootfs_name() {
  echo "alpine-minirootfs-${ALPINE_VERSION}-$1.tar.gz"
}

# alpine_minirootfs_sha256 ARCH prints the tarball's pinned SHA-256: from
# Alpine's own release list (latest-releases.yaml and the .sha256 file next
# to the tarball), one per architecture, checked when we pinned it: x86_64
# on 2026-11-18, aarch64 on 2026-11-27.
alpine_minirootfs_sha256() {
  case "$1" in
    x86_64) echo "cdaa38cb8de3537967ee5b6c9b6cd00cc962da2b018e6eea48696bb274923012" ;;
    aarch64) echo "4b14c18f7e90a063b61462ea1462a5732c154bf6adad594974fe6487cd98a8de" ;;
    *)
      echo "error: no minirootfs pinned for '$1'" >&2
      return 1
      ;;
  esac
}

# alpine_fetch_minirootfs ARCH CACHE downloads the tarball into CACHE once,
# checks its SHA-256 every time, and prints its path.
alpine_fetch_minirootfs() {
  local arch="$1" cache="$2" name sha url
  name="$(alpine_minirootfs_name "${arch}")"
  sha="$(alpine_minirootfs_sha256 "${arch}")" || return 1
  url="${ALPINE_MIRROR}/${ALPINE_BRANCH}/releases/${arch}/${name}"
  mkdir -p "${cache}"
  if [[ ! -f "${cache}/${name}" ]]; then
    echo "==> Downloading ${url}" >&2
    curl -fL --proto '=https' --tlsv1.2 -o "${cache}/${name}.part" "${url}" >&2 || return 1
    mv "${cache}/${name}.part" "${cache}/${name}"
  fi
  echo "==> Checking the SHA-256 fingerprint of ${name}" >&2
  echo "${sha}  ${cache}/${name}" | sha256sum --check --strict - >&2 || return 1
  echo "${cache}/${name}"
}
