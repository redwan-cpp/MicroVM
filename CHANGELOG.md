# Changelog

All notable changes to this project are listed here.
The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow [Semantic Versioning](https://semver.org/).

## [Unreleased]

### Added
- Project foundations: build plan, ADRs 0001–0003, threat model v0, `SECURITY.md`.
- Learning guide and beginner foundation docs 00–04.
- Go module `github.com/redwan-cpp/MicroVM` with stubs for `sandboxd`, `sandboxctl` and `sandbox-agent`. So far they only print their version.
- Makefile (`build`, `test`, `lint`, `fmt`), pinned golangci-lint, GitHub Actions CI, Apache-2.0 license.
- `make firecracker`: downloads Firecracker + jailer v1.17.0 and checks them against a pinned SHA-256 and against the release's own `SHA256SUMS`.
- `make guest`: pinned guest kernel 6.1.155 from Firecracker's CI (SHA-256 pinned on first download) and a rootless Alpine 3.24.4 root disk built with `mkfs.ext4 -d` inside a user namespace.
- `make boot`: boots one microVM through Firecracker's REST API with `curl`, runs one command, then destroys the VM and its run folder. Read-only root disk, no network card.
- `make demo`: step-by-step live demo for presentations.
- The host-agent API, `proto/sandbox/agent/v1/agent.proto` (Health, Exec, SyncTime, Reseed), with `make generate` (pinned buf v1.75.0, protoc-gen-go v1.36.12, protoc-gen-go-grpc v1.6.2) and `make generate-check` in CI.
- `sandbox-agent` (`internal/agent`): runs inside the guest and serves the API on vsock port 1024. Clean environment, fixed PATH, timeout and output cap, process-group kill, clock sync and RNG reseed.
- `internal/vsockconn`: the host side of Firecracker's vsock `CONNECT` handshake.
- `internal/agentclient`: the host-side client. It enforces deadlines, the output cap and the message size itself, and treats what the agent reports as untrusted.
- `internal/vmm`: Firecracker REST client and process manager (private run folder, console ring buffer, cleanup).
- `make e2e`: boots a real microVM, talks to the agent over vsock, and destroys the VM (needs KVM; not run in GitHub CI).
- Learning docs 06 (Firecracker and its API) and 08 (the guest agent and vsock); ADR-0004 (Alpine guest root disk).
- Snapshot spike (`test/e2e/spike_test.go`): Firecracker v1.17 keeps relative paths in snapshots, loads from 0444 store files, and VMGenID makes the guest kernel reseed itself on restore.
- `internal/state`: one state folder (`MICROVM_STATE_DIR`, default `guest/out/state`) with `snapshots/`, `runs/` and `jail/`, checked once for one filesystem (hard links), socket-path length and, in jailer mode, nodev.
- `internal/snapshot` and `make snapshots` (`sandboxd build-snapshots`): one base snapshot per size class (small: 1 vCPU, 256 MiB; medium: 2 vCPU, 512 MiB), built with relative paths only, in a versioned store with a `current` symlink and the last two versions kept; store files 0444; `manifest.json` with Firecracker version, kernel, rootfs, agent, `vm.snap` and `mem.snap` SHA-256 and VMGenID, checked once when the store is opened.
- `internal/clone`: restores one clone (hard links, LoadSnapshot, agent, SyncTime + Reseed) and times each phase, with the mode in every timing; about 15–20 ms rootless against an 80 ms cold boot. `Destroy` leaves nothing behind.
- Jailer mode (`internal/jailer`, `clone.Options.Jailer`): chroot per clone, UID drop to 70000, cgroup v2 `cpu.max`/`memory.max`/`pids.max` per size class, read-only hard-linked snapshot files, `cgroup.kill` cleanup. `make e2e-jailer` builds the test as you and runs only that binary with sudo. Verified by one manual root run on the dev machine on 2026-11-18 (all checks passed; restore 51.4 ms in jailer mode against about 15–20 ms rootless); the root run is manual, not in CI.
- `make e2e` restores real clones from a snapshot it builds; `make breaking` (part of `make lint` and CI) runs `buf breaking` against `origin/main`.
- ADR-0005 (rootless mode and jailer mode, one snapshot for both; amends ADR-0003); learning docs 09 (snapshots and copy-on-write) and 10 (the jailer).
- **Demo 1 (week 4).** The daemon API, `proto/sandbox/daemon/v1/sandbox.proto` (Run streams state changes, stdout/stderr and one result; List, Logs, Get), and `sandboxd serve` (`internal/daemon`): one run per request in a fresh clone, at most `--max-concurrent` at once (default 4, at most 32) and 64 waiting, the caller's UID from `SO_PEERCRED`, graceful shutdown within 10 s.
- The run state machine (`internal/run`): PENDING → RESTORING → MOUNTING → RUNNING → STOPPING → DONE/FAILED, timestamped; every run ends with its clone destroyed exactly once and its audit record written; outcomes (EXITED, TIMED_OUT, OUTPUT_TRUNCATED, FAILED) judged by the host only.
- `sandboxctl run | ps | logs | audit verify`; `run` exits with the command's code, 124 on timeout, 123 at the output cap, 125 on failure.
- A scratch disk per clone at `/work`: a formatted ext4 template per class in the snapshot store, copied per clone (keeping holes, about 0.3 ms), mounted `nodev,nosuid` by the agent's new MountScratch call after it drops cached placeholder blocks (`BLKFLSBUF`).
- The audit log v1 (`internal/audit`): hash-chained JSONL in `<state>/audit/`, verified when the daemon starts, failing closed; `sandboxd rotate-audit` moves a broken log aside and starts a new chain.
- ADR-0006 (daemon socket and state ownership; amends ADR-0002); learning doc 11 (the daemon and the life of one run); `make demo1` (`scripts/demo1.sh`, `--jailer` for jailer mode); Demo 1 as an e2e test, rootless (`make e2e`) and in jailer mode (`make e2e-jailer`).
- **The demo page (week 4b, part A).** `sandboxctl ui` (`internal/ui`): a web page on a loopback address for showing the project, with buttons for Demo 1, hostile code, a fork bomb, an output flood and a custom command; a lane per clone (phases, output as text only, outcome, audit hash) and panels for the host as sandboxd reports it (RSS vs PSS), the audit chain with a verify button, restore vs cold-boot timings and the recent runs. HTTP + Server-Sent Events, a token cookie, Host and Origin checks and a strict CSP (ADR-0007, threat model T13). `--record FILE`, `--replay FILE` and `sandboxctl ui export` (one self-contained HTML file) for recordings that always say they are recordings. `make demo-ui` (`scripts/demo-ui.sh [--jailer] [--record FILE]`); the whole flow in `make e2e`.
- The daemon API's `Info` (mode, versions, architecture, limits, whether the host is a VM, each class with its measured cold boot) and `HostStats` (each clone's Firecracker PID, RSS and PSS; processes, run folders, jails and cgroups), both additive; `run_id` on every state change and `jailed_uid` in `RunInfo` (also in `sandboxctl ps RUN_ID`).
- `internal/audit`'s `Tail`: the newest records of the log, read from its end.
- ADR-0007 (local demo UI over HTTP and SSE; amends ADR-0002); the demo page in learning doc 11; CI runs every check on x86_64 and arm64.
- **macOS on Apple Silicon (week 4b, part B), unverified on a Mac.** The aarch64 port: one architecture mapping (`internal/arch`, `scripts/lib/arch.sh`, checked against each other), `snapshot.BootArgs(arch)` as the one kernel command line, literal pins for the aarch64 Firecracker + jailer v1.17.0, guest kernel 6.1.155 and Alpine 3.24.4 next to the x86_64 ones, and Go 1.27.4 for both (`scripts/linux/install-go.sh`); every download's architecture read from its own header. The Lima template `contrib/lima/microvm.yaml` (vz, nested virtualization, Debian 13 arm64 pinned by SHA-512, no shared folders, only 127.0.0.1:8090 forwarded); `scripts/macos/spike.sh` (the B0 feasibility spike), `setup.sh`, `vm.sh` and `demo-ui.sh` (the live demo page in the VM, opened on the Mac), and `scripts/linux/setup.sh` and `check-kvm.sh` for any Linux host; `docs/macos.md`. ADR-0008 (macOS through a Linux VM) as a draft, Proposed until the spike's results file is in; the threat model's macOS scope; a platform matrix in the README.

### Changed
- The guest root disk (64 MiB) now contains `sandbox-agent`; `make guest` builds it first. The init script starts the agent when the kernel command line says `sandbox_mode=agent`.
- `scripts/boot-vm.sh` removes control characters from guest console lines, accepts only a 1-3 digit exit-code marker, uses a private `mktemp -d` run folder and gives every API call a 5 s timeout.
- `internal/vmm`: the run folder now comes from the state folder (no longer `/tmp`) and is Firecracker's working directory; every path given to Firecracker is relative. New calls: `Pause`, `Resume`, `CreateSnapshot`, `LoadSnapshot`.
- Threat model: T9 (VMM escape) is mitigated, and counted in the escape suite, in jailer mode only; rootless mode's exposure is spelled out.
- `internal/agentclient` refuses an exit code outside -1..255 or a signal outside 0..64 as a protocol error.
- CI's tools cache is keyed on `go.mod` as well as the Makefile.
- A failed restore reports a failed cleanup too; the jailer test cleans up and lists leftovers even when the restore itself fails, and checks that Firecracker keeps no supplementary groups.
- Jailer mode refuses a `noexec` state folder, checks chroot socket paths with the real Firecracker binary name, and refuses files named like those the jailer creates in the chroot.
- Week 4: Firecracker's log is a named pipe drained into a 64 KiB ring buffer instead of a file that could grow without a limit. In jailer mode every running clone has its own UID and GID (70000 + slot), the whole range checked unused at daemon start, and a slot whose clone could not be cleaned up is retired until restart.
- The snapshot manifest is format 2 (the scratch template); a week-3 store asks for `make snapshots`. e2fsprogs 1.47 or newer is needed.
- `sandboxd build-snapshots` (and its new `--state-dir` name for `--state`) prunes old versions only while it can take the state folder's lock, so it never prunes under a running daemon and never waits or fails because one runs.
- The agent's stdin ceiling is 1 MiB − 64 KiB (960 KiB), so a request with the largest stdin fits in the 1 MiB message limit; the daemon checks the same rules (`agent.CheckExecRequest`) before it restores a clone.
- Threat model: T11 mitigated (v1), with what the chain does and does not detect; T2, T3, T6 and T12 updated for the daemon.
- Jailer mode verified again by several manual root runs on the dev machine on 2026-11-24 (binaries built from 9245d10): `TestJailerRestore` (all subtests) and `TestJailerDemo1` (three jailed clones as UIDs 70000-70002, each in its own cgroup, all exit 0) passed every time; jailed restores 28.6–60.5 ms, Demo 1 per-clone restores 40–48 ms. Not in CI.
- The snapshot manifest is format 3: it records the architecture (a store made on another one is refused), the guest kernel's release and the cold boot measured by `make snapshots`, which the demo page compares restores with. A week-4 store asks for `make snapshots`.
- In jailer mode, sandboxd removes the jailer's empty shared parents (`jail/firecracker/`, the cgroup `microvm/`) on shutdown, so a clean run leaves nothing of root's behind; `scripts/demo1.sh` lists only clone cgroups; `make guest` replaces the read-only root disk without asking.
- Review fixes: a run waiting for a slot fails if the audit log broke meanwhile; the daemon refuses calls without peer credentials and sets its socket's mode through the umask (no chmod that could follow a symlink); `scripts/demo1.sh --jailer` can start, stop and check a daemon that runs as root.
