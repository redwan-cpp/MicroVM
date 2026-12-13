# scripts/lib/guest-packages.sh: the guest image's Alpine packages, as
# guest/build-rootfs.sh uses them: read a lockfile, download what it names,
# check every file against it, unpack the packages, and check the result.
# Source it after scripts/lib/arch.sh and scripts/lib/alpine.sh; it only
# defines functions. guest/build_test.go runs each one.
#
# A lockfile (guest/packages-ARCH.lock, written by
# scripts/lock-guest-packages.sh) has comment lines starting with "#" and
# one line per package: SHA-256, size in bytes, file name, repository.

# guest_lock_entries LOCK prints LOCK's package lines, checked: exactly
# four fields, a 64-digit lower-case hex SHA-256, a size, a plain .apk file
# name, the repository main or community, and no file twice. Anything else
# (or no package at all) is an error naming the line.
guest_lock_entries() {
  local lock="$1" n=0 count=0 line sha size file repo extra seen=" "
  [[ -f "${lock}" ]] || { echo "error: no lockfile ${lock}" >&2; return 1; }
  while IFS= read -r line || [[ -n "${line}" ]]; do
    n=$((n + 1))
    [[ -z "${line}" || "${line}" == \#* ]] && continue
    read -r sha size file repo extra <<<"${line}"
    if [[ ! "${sha}" =~ ^[0-9a-f]{64}$ || ! "${size}" =~ ^[1-9][0-9]*$ || -n "${extra}" ||
      ! "${file}" =~ ^[A-Za-z0-9][A-Za-z0-9._+-]*\.apk$ || ! "${repo}" =~ ^(main|community)$ ]]; then
      echo "error: ${lock}:${n}: not a package line (want: sha256 size file.apk main|community): ${line}" >&2
      return 1
    fi
    if [[ "${seen}" == *" ${file} "* ]]; then
      echo "error: ${lock}:${n}: ${file} is listed twice" >&2
      return 1
    fi
    seen="${seen}${file} "
    echo "${sha} ${size} ${file} ${repo}"
    count=$((count + 1))
  done <"${lock}"
  if [[ ${count} -eq 0 ]]; then
    echo "error: ${lock} lists no packages" >&2
    return 1
  fi
}

# guest_lock_hint ARCH prints what to do when a locked file cannot be had.
guest_lock_hint() {
  echo "       Alpine replaces a package on a stable branch when it gets a fix, and the old file can" >&2
  echo "       disappear from the mirror. Re-run scripts/lock-guest-packages.sh $1 (on an x86_64" >&2
  echo "       Linux host), review the lockfile's diff and commit it." >&2
}

# guest_lock_fetch LOCK ARCH CACHE downloads every file LOCK names that is
# not in CACHE yet, from the mirror over HTTPS. It checks nothing (that is
# guest_lock_check, every time); a file it cannot get is an error with the
# re-run hint. CACHE is kept either way.
guest_lock_fetch() {
  local lock="$1" arch="$2" cache="$3" entries sha size file repo url
  entries="$(guest_lock_entries "${lock}")" || return 1
  mkdir -p "${cache}"
  while read -r sha size file repo; do
    [[ -f "${cache}/${file}" ]] && continue
    url="${ALPINE_MIRROR}/${ALPINE_BRANCH}/${repo}/${arch}/${file}"
    echo "==> Downloading ${url}" >&2
    if ! curl -fsSL --proto '=https' --tlsv1.2 -o "${cache}/${file}.part" "${url}"; then
      rm -f "${cache}/${file}.part"
      echo "error: could not download ${file}, which ${lock} names." >&2
      guest_lock_hint "${arch}"
      return 1
    fi
    mv "${cache}/${file}.part" "${cache}/${file}"
  done <<<"${entries}"
}

# guest_lock_check LOCK ARCH CACHE checks every file LOCK names, in CACHE:
# it must be there, have the locked size, and the locked SHA-256
# (sha256sum --check --strict). Run it on every build, not only after a
# download. A missing file is an error with the re-run hint; a different
# one stops the build and is left in CACHE for a look.
guest_lock_check() {
  local lock="$1" arch="$2" cache="$3" entries sha size file repo actual sums=""
  entries="$(guest_lock_entries "${lock}")" || return 1
  while read -r sha size file repo; do
    if [[ ! -f "${cache}/${file}" ]]; then
      echo "error: ${cache}/${file} is missing; ${lock} names it." >&2
      guest_lock_hint "${arch}"
      return 1
    fi
    actual="$(wc -c <"${cache}/${file}" | tr -d ' ')"
    if [[ "${actual}" != "${size}" ]]; then
      echo "error: ${cache}/${file} is ${actual} bytes; ${lock} says ${size}." >&2
      echo "       Delete it to download it again. If the mirror's file really changed, re-run" >&2
      echo "       scripts/lock-guest-packages.sh ${arch} and review the diff." >&2
      return 1
    fi
    sums="${sums}${sha}  ${cache}/${file}"$'\n'
  done <<<"${entries}"
  if ! printf '%s' "${sums}" | sha256sum --check --strict --quiet - >&2; then
    echo "error: a package in ${cache} does not match its SHA-256 in ${lock} (named above)." >&2
    echo "       Delete it to download it again. If the mirror's file really changed, re-run" >&2
    echo "       scripts/lock-guest-packages.sh ${arch} and review the diff." >&2
    return 1
  fi
}

# guest_unpack_apk APK STAGE unpacks one classic .apk (gzip tar streams: a
# signature, the control data, the files) into STAGE, keeping owners,
# modes and modification times. Everything at the top level whose name
# starts with "." is left out: .SIGN.*, .PKGINFO and the install scripts
# (.pre-install, .post-install, ...), none of which may run or land in the
# image. A package's own files never start there with a "." (they are
# under usr/, etc/, bin/, ...).
#
# tar follows a symbolic link that is already in STAGE when a member's
# folder goes through it, and the minirootfs has absolute ones
# (etc/ssl1.1/certs -> /etc/ssl/certs), which on the host lead out of
# STAGE. So first, every folder a member lands in must not be a link in
# STAGE (guest_check_no_links_in_the_way); a package that needs one is
# refused, not unpacked.
guest_unpack_apk() {
  guest_check_no_links_in_the_way "$1" "$2" || return 1
  tar -xzf "$1" -C "$2" --numeric-owner --warning=no-unknown-keyword --anchored --exclude='.*'
}

# guest_check_no_links_in_the_way APK STAGE fails if a folder that one of
# APK's files would be written in (or any folder above it) is a symbolic
# link in STAGE.
guest_check_no_links_in_the_way() {
  local apk="$1" stage="$2" dir prefix members
  members="$(tar -tzf "${apk}" --warning=no-unknown-keyword --anchored --exclude='.*')" || return 1
  while IFS= read -r dir; do
    prefix=""
    while IFS= read -r part; do
      [[ -n "${part}" ]] || continue
      prefix="${prefix}/${part}"
      if [[ -L "${stage}${prefix}" ]]; then
        echo "error: $(basename "${apk}") writes into ${prefix#/}, which is a symbolic link in the image ($(readlink "${stage}${prefix}")); refused" >&2
        return 1
      fi
    done <<<"${dir//\//$'\n'}"
  done < <(printf '%s\n' "${members}" | sed -e 's|/*$||' -e 's|/[^/]*$||' | sort -u)
}

# guest_stage_path STAGE PATH prints where PATH (absolute, as the guest
# sees it) is in STAGE, following symbolic links as the guest would: an
# absolute link target starts again at STAGE, never at the host's /. Only
# the last component's links are followed (the folders we look up are
# real folders in Alpine). At most 16 links.
guest_stage_path() {
  local stage="$1" path="$2" target i
  for ((i = 0; i < 16; i++)); do
    if [[ ! -L "${stage}${path}" ]]; then
      echo "${stage}${path}"
      return 0
    fi
    target="$(readlink "${stage}${path}")"
    if [[ "${target}" == /* ]]; then
      path="${target}"
    else
      path="$(dirname "${path}")/${target}"
    fi
  done
  echo "error: ${path} in ${stage}: too many symbolic links" >&2
  return 1
}

# guest_check_programs STAGE ARCH: python3 and bash must be in STAGE and
# be programs built for ARCH (read from their ELF headers), so a package
# for the wrong architecture fails here, not at the first run in a VM.
guest_check_programs() {
  local stage="$1" arch="$2" prog file got
  for prog in /usr/bin/python3 /bin/bash; do
    file="$(guest_stage_path "${stage}" "${prog}")" || return 1
    if [[ ! -f "${file}" ]]; then
      echo "error: the image has no ${prog}" >&2
      return 1
    fi
    got="$(microvm_file_arch "${file}")" || return 1
    if [[ "${got}" != "${arch}" ]]; then
      echo "error: ${prog} in the image is built for ${got}, not ${arch}" >&2
      return 1
    fi
  done
}

# guest_check_no_control_files STAGE: none of a package's control files
# may be in the image: no .PKGINFO, .SIGN.*, install script or trigger,
# at the top or anywhere else.
guest_check_no_control_files() {
  local stage="$1" found
  found="$(find "${stage}" \( -name .PKGINFO -o -name '.SIGN.*' -o -name '.pre-*' -o -name '.post-*' \
    -o -name .trigger \) -print 2>/dev/null; find "${stage}" -mindepth 1 -maxdepth 1 -name '.*' -print)"
  if [[ -n "${found}" ]]; then
    echo "error: package control files are in the image:" >&2
    echo "${found}" | sed "s|^${stage}|  |" >&2
    return 1
  fi
}

# guest_python_modules prints the standard-library sources the build
# checks, relative to the Python folder: the modules the tests import.
guest_python_modules() {
  printf '%s\n' json/__init__.py csv.py re/__init__.py sqlite3/__init__.py hashlib.py \
    zipfile/__init__.py statistics.py
}

# guest_le32 FILE OFFSET prints the little-endian 32-bit number at OFFSET.
guest_le32() {
  local b
  b="$(od -An -tu1 -j "$2" -N4 -v "$1" | tr -s ' \n' '  ')"
  # shellcheck disable=SC2086 # split into four numbers on purpose
  set -- ${b}
  [[ $# -eq 4 ]] || { echo "error: cannot read 4 bytes" >&2; return 1; }
  echo $(($1 + 256 * $2 + 65536 * $3 + 16777216 * $4))
}

# guest_check_mtimes STAGE PYTHON_APK [IMAGE]: the Python sources keep the
# modification time they have in the package, in STAGE and (if given) in
# the ext4 IMAGE that mkfs.ext4 -d made of it, and each one's precompiled
# .pyc still matches it. A .pyc records how it is checked: by a hash of
# the source (Alpine's are, flags 1 or 3) or by the source's modification
# time and size (flags 0), which must then be equal. Either way a .pyc that
# does not match is compiled again, from the read-only disk, on every run.
guest_check_mtimes() (
  # A subshell, so the EXIT trap removes the temporary folder.
  local stage="$1" apk="$2" image="${3:-}" pydir rel src pyc tmp want got flags pyver
  pydir="$(cd "${stage}" && echo usr/lib/python3.*)"
  if [[ ! -d "${stage}/${pydir}" || "${pydir}" == *" "* ]]; then
    echo "error: no single usr/lib/python3.N folder in the image" >&2
    return 1
  fi
  pyver="${pydir#usr/lib/python}"
  tmp="$(mktemp -d)"
  trap 'rm -rf "${tmp}"' EXIT
  while read -r rel; do
    src="${pydir}/${rel}"
    pyc="$(dirname "${src}")/__pycache__/$(basename "${rel}" .py).cpython-${pyver//./}.pyc"
    tar -xzf "${apk}" -C "${tmp}" --warning=no-unknown-keyword "${src}" || {
      echo "error: ${apk} has no ${src}" >&2
      return 1
    }
    want="$(stat -c %Y "${tmp}/${src}")"
    got="$(stat -c %Y "${stage}/${src}")"
    if [[ "${got}" != "${want}" ]]; then
      echo "error: /${src} lost its modification time in the unpack (${got}, the package says ${want})" >&2
      return 1
    fi
    if [[ -n "${image}" ]]; then
      got="$(debugfs -R "stat /${src}" "${image}" 2>/dev/null | sed -n 's/^ *mtime: *0x\([0-9a-f]*\).*/\1/p')"
      if [[ -z "${got}" || $((16#${got})) != "${want}" ]]; then
        echo "error: /${src} in ${image} has modification time ${got:-unknown} (hex), want ${want}" >&2
        return 1
      fi
    fi
    if [[ ! -f "${stage}/${pyc}" ]]; then
      echo "error: the image has no /${pyc}: the .pyc package is missing" >&2
      return 1
    fi
    flags="$(guest_le32 "${stage}/${pyc}" 4)" || return 1
    if ((flags & 1)); then
      continue # checked by the source's hash
    fi
    if [[ "$(guest_le32 "${stage}/${pyc}" 8)" != "${want}" ||
      "$(guest_le32 "${stage}/${pyc}" 12)" != "$(stat -c %s "${stage}/${src}")" ]]; then
      echo "error: /${pyc} does not match its source's modification time and size" >&2
      return 1
    fi
  done < <(guest_python_modules)
)
