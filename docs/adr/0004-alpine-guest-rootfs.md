# ADR-0004: Alpine minirootfs for the guest root disk

- **Status:** Accepted; amended 2026-12-13 (week 4d): Python 3 and bash from Alpine packages pinned in a lockfile ([below](#amendment-2026-12-13-python-3-and-bash-through-a-lockfile))
- **Date:** 2026-11-18

## Context

Every microVM boots from the same read-only root disk, `guest/out/rootfs.ext4`. The week-0 plan was to build it with **mmdebstrap** (a minimal Debian). In week 1 it turned out that mmdebstrap is not installed on the development machine, and installing it needs sudo.

What the guest needs:
- **A shell and basic tools**: the init script (`guest/init/demo-init`) is a shell script, and commands like `sh`, `ps`, `head` and `setsid` are used by the demo and the tests.
- **sandbox-agent**: a static Go binary ([ADR-0001](0001-go-for-all-components.md)), so the guest's C library does not matter to it.
- **Small and quick to build**: the disk is rebuilt often and copied into every snapshot class later.
- **Rootless**: files in a root filesystem must belong to uid 0, but the build must not need sudo.
- **Pinned and checked**, like every other download (Firecracker, the kernel).

## Decision

Build the root disk from **Alpine Linux's minirootfs** (3.24.4, a 3.7 MB tarball), pinned by SHA-256 from Alpine's own release list. `guest/build-rootfs.sh` unpacks it inside a **user namespace** (`unshare --map-root-user --map-auto`, where our user appears as uid 0), adds the init script and `bin/sandbox-agent`, and packs everything with `mkfs.ext4 -d`, which needs no mounting. The image is 64 MiB with about 35 MiB free. The VM mounts it read-only.

## Consequences

**Good:**
- No sudo and no extra packages on the host: `unshare`, `mkfs.ext4` and `curl` are enough.
- Tiny and fast: the whole build takes a few seconds; the guest reaches PID 1 about 70 ms after InstanceStart.
- busybox provides the tools the demo and the tests use (`sh`, `ps -o`, `setsid`, `head`).
- Nothing in the minirootfs starts on its own, so the guest runs only what we start.

**Bad:**
- Alpine uses musl, not glibc. Programs built for Debian or Ubuntu may not run in the guest. Our agent is static, so it is not affected, but user workloads could be.
- busybox tools differ in small ways from GNU ones (options, output formats).
- There is no package manager step yet. Adding Python (the README's planned example) means pinning Alpine packages (`.apk` files) with checksums too. Revisit this decision when the guest first needs packages. *(Done: see the amendment below.)*

**Alternatives rejected:**
- *mmdebstrap (Debian):* the original plan; needs sudo to install. Still a good choice if the guest needs Debian packages later.
- *Export a Docker image:* needs Docker on the host and its daemon running as root.
- *Firecracker's CI Ubuntu image:* much bigger, and not something we build or check ourselves.
- *Buildroot:* a fully custom minimal system, but long to learn and slow to build for this budget.

## Amendment 2026-12-13: Python 3 and bash through a lockfile

An agent that can only run BusyBox shell does little real work, so the guest gets Python 3 and bash (week 4d, Part A). Planned in `.claude/plans/pr2-python-and-files.md`, approved by the architect.

### Decision

- **What:** `python3`, `python3-pyc` (the precompiled standard library; Alpine ships the `.pyc` files in separate packages, and without them every `import` would compile from source on every run, because the root disk is read-only and each run is a fresh VM) and `bash`, with their dependency closure: 19 packages per architecture, all from Alpine v3.24 **`main`** (`community` is not needed). No pip, no third-party Python packages (there is no network; a curated set could come later through the same lockfile).
- **Lockfiles**, one per architecture, reviewed like code: `guest/packages-x86_64.lock` and `guest/packages-aarch64.lock`. A header (date, command, mirror, branch, architecture, the base minirootfs, the packages asked for, the resolver), then one line per package: SHA-256, size, file name, repository.
- **`scripts/lock-guest-packages.sh`** writes them. Alpine's own package manager resolves the closure (no hand-written resolver): `apk-tools-static` 3.0.12-r0 from `v3.24/main/x86_64`, one static program pinned by a literal SHA-256 in the script. apk starts from the package database of the pinned minirootfs, so it lists only what that lacks, and the script fails if apk would upgrade or replace anything in the minirootfs. It runs on an x86_64 Linux host only (it locks aarch64 from there; nothing it fetches is run).
- **The build** (`guest/build-rootfs.sh`) downloads each locked file once into `guest/out/cache/apk/<arch>/`, checks its size and SHA-256 **on every build** (`sha256sum --check --strict`), and unpacks it with `tar` into the stage folder inside the existing user namespace. Because `tar` follows a symbolic link already in the stage, and the minirootfs has absolute ones (`etc/ssl1.1/certs -> /etc/ssl/certs`, which on the host lead out of the stage), a package whose files would go through any link in the stage is refused before it is unpacked. No chroot, no package manager, no install script, nothing from the image runs, no network after the downloads. A file the mirror no longer has (a stable branch replaces a package when it gets a fix) stops the build with the command that re-locks; the cache is kept.
- **Build checks** that fail the build: `python3` and `bash` are ELF programs for the target architecture (read from their headers, following links inside the stage only); no package control file (`.PKGINFO`, `.SIGN.*`, install scripts, triggers) is in the image; the Python sources keep the modification time they have in the package, in the stage and in the finished ext4 image (read back with `debugfs`), and each checked module's `.pyc` matches its source (see below). The image is 112 MiB (from 64 MiB): about 72 MiB is used on x86_64, 76 MiB on aarch64, and the build fails if less than 20% of what is used is left free.
- **Commands get two more variables** (`internal/agent`, `buildEnv`): `PYTHONUNBUFFERED=1`, so a script stopped by its timeout has already shown what it printed (`make e2e` shows the output is lost without it), and `PYTHONDONTWRITEBYTECODE=1`. A request may override them, as it may `HOME` and `LANG`; `PATH` stays fixed.
- **The `sandbox_run` tool runs `bash -c`** instead of `sh -c` (ADR-0009, decision 2), and its description says what is installed: Python 3.14 with most of its standard library (no time-zone database, so `zoneinfo` fails; `datetime.timezone` works), no pip, bash, the BusyBox tools.
- **`/dev/shm`** is a 16 MiB tmpfs (`guest/init/demo-init`), as `/tmp` is: Python's `multiprocessing` (locks, pools) needs POSIX shared memory there.
- **`ManifestFormat` goes from 3 to 4.** A new image does not make an old snapshot store stale: the store checks its own hard-linked root disk, so after `make guest` an old store would still open and keep serving the old image and agent. The format is what refuses it, with "run make snapshots".

### What `.apk` files are in Alpine 3.24 (checked 2026-12-13)

apk-tools itself is version 3 in Alpine 3.24, but the **packages are still the classic format**: three gzip streams one after the other (a signature, the control data with `.PKGINFO` and any install scripts, the files), which plain `tar -xz` reads as one archive. Checked with `file` and `tar -tzvf` on the index (`APKINDEX.tar.gz`) and on `apk-tools-static-3.0.12-r0.apk` itself. So the build unpacks packages with `tar` and leaves out every top-level name that starts with a dot; the first static `apk` is unpacked with `tar` too. The newer apk v3 package format (which `tar` cannot open) would have needed a different unpacker and, for the build in the aarch64 Lima VM, an aarch64 static apk; neither is needed.

Only `bash` has an install script (`.post-install` adds `/bin/bash` to `/etc/shells`); nothing in the guest reads `/etc/shells`, so skipping it changes nothing. The guest's `/lib/apk/db/installed` still lists only the minirootfs's packages: there is no package manager in the guest to care.

### Precompiled modules

Alpine builds its `.pyc` files as **checked hash-based** ones (PEP 552, flags 3): Python checks them against a hash of the source, not against its modification time. So a `.pyc` stays valid whatever the times, but Python reads and hashes the `.py` on each import. The build check still compares modification times (and would compare a timestamp-based `.pyc`'s recorded time and size, should Alpine change), and `make e2e` runs `python3 -v` and fails if any module is compiled from source instead of loaded from its `.pyc`.

### Trust

What the guest's packages rest on, exactly:

1. **The minirootfs SHA-256** pinned in `scripts/lib/alpine.sh` (from Alpine's release list). Its `usr/share/apk/keys/<arch>/` gives the signing keys.
2. **The literal SHA-256 of `apk-tools-static`** in the lock script, recorded on 2026-12-13. Its own detached signature (`sbin/apk.static.SIGN.RSA.sha256.…`) is checked with `openssl` and the key from (1), when it was pinned and on every run of the script.
3. **Alpine's signatures:** the lock script points apk at the keys from (1), never uses `--allow-untrusted`, lets apk check the index's signature when it reads the repository, and runs `apk verify` on every fetched package before it writes its hash. (Checked: with no keys, `apk update` and `apk verify` both refuse, "UNTRUSTED signature".)

HTTPS protects the downloads too, but nothing relies on it alone. **The build itself does not check signatures again**: it checks each file's SHA-256 and size against the committed lockfile, every time. The lockfile is therefore as trustworthy as the review of its diff and the machine that ran the lock script.

### Consequences

**Good:** real work in the guest (data with `csv`, `json`, `sqlite3`, `statistics`; scripts in bash), still rootless and still without running anything from the image during the build, so the aarch64 image builds on an x86_64 host (`make e2e` does it). Restores stay within 1 ms of PR 1. The overseer's A/B measurement (two snapshot builds per image, 60 interleaved restores each, small class, rootless): restore mean 19.5 ms before and 20.2 ms after, "agent ready" 5.56 against 6.29 ms, LoadSnapshot equal. That is a real but tiny +0.7 ms, which comes from the larger image, not from Python: the root disk is a file the clones share, not part of the memory snapshot.

**Bad:**
- The image is 112 MiB instead of 64 (a sparse file: about 66 MiB of it on disk), and the snapshot store about 42 MiB more per version (793 → 835 MiB for both classes: the root disk is one file hard-linked into both; the memory snapshots do not change).
- Python's start-up is not free: in a restored small clone, `python3 -c pass` takes about 25 ms, importing `json, csv, re, sqlite3, hashlib, zipfile, statistics` about 82 ms (of which about 8 ms is checking the `.pyc` files against their sources' hashes, see above; a 1-million-iteration loop about 95 ms). Warming those pages in the snapshot is on the "Later" list, only if it proves slow.
- **Lock rot:** a locked package can disappear from the mirror. The build fails loudly and names the script to re-run; before a demo, build the day before, not an hour before.
- The lock script needs an x86_64 Linux host. The Mac only consumes the lockfile.

**Alternatives rejected:**
- *`apk add` in a chroot or with `--root` during the build:* runs install scripts unless told not to, and needs apk on every build host (in the aarch64 Lima VM, an aarch64 static apk); unpacking with `tar` needs neither.
- *A hand-written `APKINDEX` resolver:* easy to get subtly wrong; apk is the reference.
- *`community` packages or pip:* not needed for the standard library (`tzdata`, for `zoneinfo`, is left out for now); `main` has the longer support window.
- *Dropping the `.pyc` packages:* every import would compile from source, on every run.

