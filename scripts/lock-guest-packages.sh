#!/usr/bin/env bash
# lock-guest-packages.sh: decide which Alpine packages go into the guest
# image, and write them down with their SHA-256: guest/packages-x86_64.lock
# and guest/packages-aarch64.lock. guest/build-rootfs.sh then downloads
# exactly those files and checks each one against its line, every build.
#
#   scripts/lock-guest-packages.sh             # both architectures
#   scripts/lock-guest-packages.sh aarch64     # one
#
# Run it when the package list changes, or when the build says a locked
# package is gone from the mirror (a stable branch replaces a package when
# it gets a security fix, and the old file can disappear). Review the
# lockfiles' diff like code, and commit them.
#
# How it decides, and what it trusts:
#
#   - Alpine's own package manager, apk, resolves the dependency closure:
#     no hand-written resolver. We use apk-tools-static, one static x86_64
#     program, pinned below by its SHA-256, so this script runs on an
#     x86_64 Linux host only (it can lock for aarch64 from there: nothing
#     it fetches is ever run). The guest build itself never runs apk.
#   - apk starts from the package database of the minirootfs the image is
#     built from (pinned by SHA-256 in scripts/lib/alpine.sh), so it adds
#     only what that does not already have, and fails if it would have to
#     upgrade or replace something in it.
#   - Signatures, not HTTPS alone: apk is pointed at the signing keys for
#     the architecture taken from that same minirootfs
#     (usr/share/apk/keys/ARCH), checks the repository index's signature
#     when it reads it, and `apk verify` checks every fetched package's
#     signature before its hash is written down. --allow-untrusted is
#     never used. The trust anchors are the minirootfs SHA-256 (its keys),
#     the static apk's SHA-256 below (its own detached signature is checked
#     too, with openssl and the same keys), and Alpine's signatures.
#   - Only the `main` repository is used: everything Python and bash need
#     is there, and `main` has the longer support window. If a package ever
#     needs `community`, apk fails here, and the ADR must say why.
#
# Needs: curl, tar, sha256sum, openssl. No root.
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
# shellcheck source=lib/arch.sh
. "${REPO_ROOT}/scripts/lib/arch.sh"
# shellcheck source=lib/alpine.sh
. "${REPO_ROOT}/scripts/lib/alpine.sh"

# What the guest gets on top of the minirootfs. python3-pyc carries the
# precompiled standard library (Alpine splits the .pyc files out of
# python3): without it every import compiles from source on every run,
# because the root disk is read-only and each run is a fresh VM.
PACKAGES=(python3 python3-pyc bash)
REPOSITORY="main"

# apk-tools-static, from v3.24/main/x86_64. Its SHA-256 was recorded on
# 2026-12-13, when we also checked its detached signature by hand (the
# check below repeats it on every run).
APK_STATIC_VERSION="3.0.12-r0"
APK_STATIC_SHA256="a29b3998d0c6e12203ec3dcb77c7341560ba378395c8d7b109273bd11a9d3ade"
APK_STATIC_FILE="apk-tools-static-${APK_STATIC_VERSION}.apk"
APK_STATIC_URL="${ALPINE_MIRROR}/${ALPINE_BRANCH}/main/x86_64/${APK_STATIC_FILE}"
APK_STATIC_KEY="alpine-devel@lists.alpinelinux.org-6165ee59.rsa.pub"

if [[ "$(microvm_arch)" != "x86_64" ]]; then
  echo "error: this script runs apk-tools-static for x86_64, and this machine is $(microvm_arch)." >&2
  echo "       Lock on an x86_64 Linux host (it locks aarch64 too); the build itself needs no apk." >&2
  exit 2
fi
for tool in curl tar sha256sum openssl; do
  command -v "${tool}" >/dev/null || { echo "error: ${tool} is not installed" >&2; exit 1; }
done

ARCHES=("$@")
[[ ${#ARCHES[@]} -gt 0 ]] || ARCHES=(x86_64 aarch64)
for i in "${!ARCHES[@]}"; do
  ARCHES[i]="$(microvm_arch "${ARCHES[i]}")"
done

CACHE="${REPO_ROOT}/guest/out/cache"
WORK="$(mktemp -d)"
trap 'rm -rf "${WORK}"' EXIT
mkdir -p "${CACHE}"

# 1. The static apk: download once, check the SHA-256 every time, unpack
#    the one program with tar (apk-tools-static is a classic .apk: gzip
#    tar streams), and check its detached signature with the key it names.
if [[ ! -f "${CACHE}/${APK_STATIC_FILE}" ]]; then
  echo "==> Downloading ${APK_STATIC_URL}"
  curl -fL --proto '=https' --tlsv1.2 -o "${CACHE}/${APK_STATIC_FILE}.part" "${APK_STATIC_URL}"
  mv "${CACHE}/${APK_STATIC_FILE}.part" "${CACHE}/${APK_STATIC_FILE}"
fi
echo "${APK_STATIC_SHA256}  ${CACHE}/${APK_STATIC_FILE}" | sha256sum --check --strict -
mkdir -p "${WORK}/apk-static"
tar -xzf "${CACHE}/${APK_STATIC_FILE}" -C "${WORK}/apk-static" --warning=no-unknown-keyword \
  sbin/apk.static "sbin/apk.static.SIGN.RSA.sha256.${APK_STATIC_KEY}"
APK="${WORK}/apk-static/sbin/apk.static"
x86_mini="$(alpine_fetch_minirootfs x86_64 "${CACHE}")"
tar -xzf "${x86_mini}" -C "${WORK}" "./usr/share/apk/keys/${APK_STATIC_KEY}"
openssl dgst -sha256 -verify "${WORK}/usr/share/apk/keys/${APK_STATIC_KEY}" \
  -signature "${APK}.SIGN.RSA.sha256.${APK_STATIC_KEY}" "${APK}" >/dev/null || {
  echo "error: the signature of apk.static in ${APK_STATIC_FILE} does not verify" >&2
  exit 1
}
echo "==> apk.static: $("${APK}" --version)"

# lock_arch ARCH writes guest/packages-ARCH.lock.
lock_arch() {
  local arch="$1" mini root lock line name version n
  local -a apk plan names files
  mini="$(alpine_fetch_minirootfs "${arch}" "${CACHE}")"
  root="${WORK}/root-${arch}"
  mkdir -p "${root}/etc/apk/keys" "${WORK}/mini-${arch}" "${WORK}/index-${arch}" "${WORK}/pkgs-${arch}"

  # 2. A root that holds only the minirootfs's package database (what is
  #    already installed) and the signing keys for this architecture.
  tar -xzf "${mini}" -C "${WORK}/mini-${arch}" ./lib/apk/db ./etc/apk/world ./usr/share/apk/keys
  mkdir -p "${root}/lib/apk"
  cp -R "${WORK}/mini-${arch}/lib/apk/db" "${root}/lib/apk/db"
  cp "${WORK}/mini-${arch}/etc/apk/world" "${root}/etc/apk/world"
  echo "${arch}" >"${root}/etc/apk/arch"
  # usr/share/apk/keys/ARCH holds links to the keys one directory up.
  cp -L "${WORK}/mini-${arch}/usr/share/apk/keys/${arch}/"*.rsa.pub "${root}/etc/apk/keys/"

  apk=("${APK}" --root "${root}" --arch "${arch}" --repositories-file /dev/null
    --repository "${ALPINE_MIRROR}/${ALPINE_BRANCH}/${REPOSITORY}"
    --cache-dir "${WORK}/index-${arch}" --no-interactive --no-progress)

  # 3. Read the index (apk checks its signature against the keys above),
  #    then ask what adding the packages would install.
  echo "==> ${arch}: reading the ${ALPINE_BRANCH}/${REPOSITORY} index"
  "${apk[@]}" update
  # Into a file first: apk's exit status must count (a process
  # substitution would drop it).
  if ! "${apk[@]}" add --simulate --no-scripts "${PACKAGES[@]}" >"${WORK}/plan-${arch}.txt" 2>&1; then
    cat "${WORK}/plan-${arch}.txt" >&2
    echo "error: ${arch}: apk could not resolve ${PACKAGES[*]} from ${ALPINE_BRANCH}/${REPOSITORY} (above)" >&2
    return 1
  fi
  mapfile -t plan <"${WORK}/plan-${arch}.txt"
  names=()
  for line in "${plan[@]}"; do
    if [[ "${line}" =~ ^\([[:space:]]*[0-9]+/[0-9]+\)[[:space:]]+Installing[[:space:]]+([^[:space:]]+)[[:space:]]+\(([^[:space:]]+)\)$ ]]; then
      names+=("${BASH_REMATCH[1]}=${BASH_REMATCH[2]}")
    elif [[ "${line}" =~ ^\([[:space:]]*[0-9]+/[0-9]+\) ]]; then
      # Upgrading, Replacing, Purging...: the minirootfs would change.
      echo "error: ${arch}: apk would change the minirootfs itself: ${line}" >&2
      return 1
    fi
  done
  if [[ ${#names[@]} -eq 0 ]]; then
    printf '%s\n' "${plan[@]}" >&2
    echo "error: ${arch}: apk planned no packages" >&2
    return 1
  fi
  echo "==> ${arch}: ${#names[@]} packages: ${names[*]}"

  # 4. Fetch exactly those versions, and check every signature.
  "${apk[@]}" fetch --output "${WORK}/pkgs-${arch}" "${names[@]}"
  files=()
  for n in "${names[@]}"; do
    name="${n%%=*}" version="${n#*=}"
    [[ -f "${WORK}/pkgs-${arch}/${name}-${version}.apk" ]] || {
      echo "error: ${arch}: apk fetch did not produce ${name}-${version}.apk" >&2
      return 1
    }
    files+=("${name}-${version}.apk")
  done
  (cd "${WORK}/pkgs-${arch}" && "${apk[@]}" verify "${files[@]}")

  # 5. Write the lockfile, in install order, and keep the packages in the
  #    build's cache so the next build need not download them again.
  lock="${REPO_ROOT}/guest/packages-${arch}.lock"
  {
    echo "# guest/packages-${arch}.lock: the Alpine packages added to the ${arch} guest image."
    echo "# Written by scripts/lock-guest-packages.sh; do not edit by hand. guest/build-rootfs.sh"
    echo "# downloads each file and checks its SHA-256 and size on every build."
    echo "#"
    echo "# generated: $(date -u +%Y-%m-%d)"
    echo "# command:   scripts/lock-guest-packages.sh ${arch}"
    echo "# mirror:    ${ALPINE_MIRROR}"
    echo "# branch:    ${ALPINE_BRANCH}"
    echo "# arch:      ${arch}"
    echo "# base:      $(alpine_minirootfs_name "${arch}") (packages it already has are not listed)"
    echo "# requested: ${PACKAGES[*]}"
    echo "# resolver:  apk-tools-static ${APK_STATIC_VERSION}; index and package signatures checked"
    echo "#"
    echo "# sha256 size file repository"
  } >"${lock}.tmp"
  mkdir -p "${CACHE}/apk/${arch}"
  for f in "${files[@]}"; do
    printf '%s %s %s %s\n' "$(sha256sum "${WORK}/pkgs-${arch}/${f}" | cut -d' ' -f1)" \
      "$(stat -c %s "${WORK}/pkgs-${arch}/${f}")" "${f}" "${REPOSITORY}" >>"${lock}.tmp"
    cp "${WORK}/pkgs-${arch}/${f}" "${CACHE}/apk/${arch}/${f}"
  done
  mv "${lock}.tmp" "${lock}"
  echo "==> Wrote ${lock}"
}

for arch in "${ARCHES[@]}"; do
  lock_arch "${arch}"
done
