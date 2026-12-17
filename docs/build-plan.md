# Build plan

Week-by-week plan for the semester. Week 0 is the week of **2026-11-04**. Budget: about 12 h/week, about 156 h in total.
Tick items as they land. Each week ends with a commit, this file updated, and a learning doc in [`learn/`](learn/). The [learning guide](learn/README.md) gives the reading order.

> Weeks 0–1 include the **foundation docs (00–04)**, which assume zero background. Plan a few extra study hours in those weeks.

> **Feature freeze after week 4 (Demo 1).** New ideas go to the "Later" list at the bottom, not into the current week.

> **Scope change 2026-11-24, approved by the user:** Parts A and B only (demo GUI; macOS on Apple Silicon M3+), to present the project from the user's M4 MacBook. They are [week 4b](#week-4b-demo-page-and-macos-scope-change) below; nothing else enters 4b.

> **Scope change 2026-12-09, requested by the user:** an AI agent that runs the code it writes in the sandbox, for a demo to the instructor. It is [week 4c](#week-4c-ai-agents-in-the-sandbox-scope-change) below, in two PRs; it comes before week 5, with its hours logged.

> **Scope change 2026-12-10, requested by the user:** Python and files for the agent ([week 4d](#week-4d-python-and-files) below, two PRs), before week 5; `sandboxctl ask` moves to a later PR.

> **Scope change 2026-12-16, requested by the user:** the release-gate demonstration from the user's [development plan](development-plan.md) (Dec 13 to 27, freeze Dec 23), "a local security review before software ships". It is [week 4e](#week-4e-the-release-gate-demonstration-scope-change) below, on branch `release-gate` (from `agent-integration`), with its hours logged.

## Milestones

| Week | Milestone | Done when | Tag |
|------|-----------|-----------|-----|
| 4 | **Demo 1** | Three clones run at once from one snapshot, each with its own writes, and everything is cleaned up afterwards | `v0.1.0` |
| 8 | **Demo 2** | Networking is off by default and the policy changes the limits | `v0.2.0` |
| 9 | **Escape suite** | Every escape test is blocked or logged ([criteria](threat-model.md#escape-test-pass-criterion)) | `v0.3.0` |
| 10 | **Benchmarks** | p50/p99 restore table with a per-phase breakdown, plus clones per GB | `v0.4.0` |
| 13 | **Final** | Report and live demo | `v1.0.0` |

## Week by week

### Week 0: foundations
- [x] Check the host: KVM, nested virtualization, vhost-vsock, cgroup v2 (all present)
- [x] `git init`, repository skeleton, `.gitignore`
- [x] Build plan, ADR-0001 (Go), ADR-0002 (gRPC), ADR-0003 (snapshot constraints)
- [x] Threat model v0
- [x] Learning guide and foundation docs 00–04 (big picture, inside a computer, operating system, terminal, containers vs VMs)
- [x] Toolchain: Go 1.27, build-essential, python3-venv, golangci-lint v2.15.0 (pinned in the Makefile). mmdebstrap was planned but is not installed (installing it needs sudo), so week 1 builds the guest from Alpine instead
- [x] `go.mod` (`github.com/redwan-cpp/MicroVM`), three program stubs, Makefile, CI workflow, LICENSE, CHANGELOG
- [x] Pinned Firecracker + jailer v1.17.0 with a two-level SHA-256 check (`make firecracker`)

### Week 1: boot a microVM by hand
- [x] `guest/fetch-kernel.sh`: pinned guest kernel (Firecracker CI 6.1.155), SHA-256 pinned on first download
- [x] `guest/build-rootfs.sh`: Alpine minirootfs (SHA-256 checked) → `mkfs.ext4 -d` inside a user namespace (rootless). Alpine instead of mmdebstrap for now: mmdebstrap isn't installed on the dev machine and installing it needs sudo. Revisit if the guest needs Debian packages.
- [x] Boot the guest with `curl` on the Firecracker API socket: `scripts/boot-vm.sh` (`make boot`) prints every call
- [x] Write those calls up in learning doc 06 (done in week 2: [`learn/06-firecracker-api.md`](learn/06-firecracker-api.md))
- [x] `make demo`: step-by-step live demo for presentations (`scripts/demo.sh`)
- [ ] Learning docs 05 (KVM) and 07 (reading Go code): moved to a separate docs pass, not tied to a code week (06 is done, see above)

### Week 2: guest agent and VMM client
- [x] buf, protoc-gen-go and protoc-gen-go-grpc pinned in the Makefile (`make generate`; CI runs `make generate-check`)
- [x] `proto/sandbox/agent/v1/agent.proto`: Exec (streams stdout/stderr, then the exit code), Health, SyncTime, Reseed
- [x] `cmd/sandbox-agent` + `internal/agent`: static binary, gRPC over vsock port 1024, started by the guest's init (`sandbox_mode=agent`)
- [x] `internal/vsockconn`: host-side `CONNECT <port>` dialer
- [x] `internal/agentclient`: host-side client that enforces deadlines and output caps itself and trusts nothing the agent reports
- [x] `internal/vmm`: Firecracker REST client over a Unix socket, plus the Firecracker process (run folder, console ring buffer, cleanup)
- [x] Go integration test: cold boot → exec `echo hi` → shut down (`test/e2e`, `make e2e`; agent ready about 85 ms after InstanceStart)
- [x] Learning doc 08 (booting a guest, vsock and the agent); [ADR-0004](adr/0004-alpine-guest-rootfs.md) (Alpine guest root disk)
- [x] Week-1 review follow-ups: `scripts/boot-vm.sh` cleans guest console output, private `mktemp -d` run folder, curl timeouts

### Week 3: snapshots and the jailer
- [x] Spike (`test/e2e/spike_test.go`): Firecracker v1.17 keeps relative paths in snapshots, restores from 0444 store files, and VMGenID reseeds the guest kernel on restore
- [x] One state folder on one filesystem (`internal/state`, `MICROVM_STATE_DIR`, default `guest/out/state`): `snapshots/`, `runs/`, `jail/`, checked for hard links, socket-path length and (jailer mode) nodev
- [x] `internal/snapshot`: build a base snapshot per size class (small, medium), versioned store with a `current` symlink, files 0444, `manifest.json` with hashes checked once when the store is opened; `make snapshots`
- [x] Restore a single clone and measure it (`internal/clone`): hard links, LoadSnapshot, agent, de-twin (SyncTime + Reseed); about 15–20 ms in rootless mode against an 80 ms cold boot (InstanceStart → agent ready)
- [x] Jailer integration (`internal/jailer`, jailer mode in `internal/clone`): chroot per clone, UID drop (70000), cgroup v2 limits per size class, hard-linked read-only memory file, `cgroup.kill` cleanup. Two modes, one snapshot: [ADR-0005](adr/0005-rootless-and-jailer-modes.md)
  - Verified by **one manual root run** on the dev machine on 2026-11-18 (`sudo bin/e2e-jailer.test -test.run Jailer -test.v`, built from 1eb5fd7): `TestJailerRestore` and all four subtests passed, and no jail folder, `microvm` cgroup or root-owned file was left afterwards. Jailer-mode restore: prepare 0.4 ms, process start 36.6 ms, LoadSnapshot 7.2 ms, agent ready 6.0 ms, de-twin 1.2 ms, total 51.4 ms (rootless, same machine: process start about 1.4 ms, total about 15–20 ms; the jailer's own start is the difference).
  - The root run is manual and never in CI. Repeated after the review fixes (5c248e3, be7943e) on 2026-11-24, several times, with the week-4 binaries (built from 9245d10): `TestJailerRestore` passed every time with all subtests, the `Groups:` check included; jailed restore totals 28.6–60.5 ms across the runs (latest, in `guest/out/jailer-test.log`: 37.6 ms, of which process start 22.6 ms).
- [x] `buf breaking` in `make lint` and CI against `origin/main` (`.git#branch=origin/main`, checkout with `fetch-depth: 0`)
- [x] Learning docs 09 (snapshots and copy-on-write) and 10 (the jailer); threat model: T9 counted in jailer mode only
- [x] Week-2 review follow-ups: CI tools cache keyed on `go.mod` too, exit code (-1..255) and signal (0..64) checks in `agentclient`, Firecracker's log in the run folder under the state folder, a `LockOSThread` warning on `vmm.Start`

### Week 4: **Demo 1**
- [x] `proto/sandbox/daemon/v1/sandbox.proto` (Run streams state changes, output and one result; List, Logs, Get) + `sandboxd serve` (`internal/daemon`) on `$XDG_RUNTIME_DIR/sandboxd/sandboxd.sock` rootless, `/run/sandboxd/sandboxd.sock` in jailer mode ([ADR-0006](adr/0006-daemon-socket-and-state-ownership.md)); caller UID from `SO_PEERCRED`; one daemon per state folder (`<state>/lock`); at most `--max-concurrent` clones (default 4, at most 32) and 64 waiting runs; graceful shutdown within 10 s
- [x] Run state machine with timestamped transitions (`internal/run`): PENDING → RESTORING → MOUNTING → RUNNING → STOPPING → DONE/FAILED; every run ends with STOPPING, its clone destroyed exactly once; outcomes judged by the host only
- [x] `sandboxctl run | ps | logs | audit verify` (exit codes: the command's own, 124 timeout, 123 output cap, 125 failure)
- [x] Per-clone sparse scratch disk mounted at `/work`: a formatted ext4 template per class in the store (`make snapshots`, rootless `mkfs.ext4 -d`), copied per clone keeping holes (about 0.3 ms); the agent drops cached placeholder blocks (`BLKFLSBUF`) and mounts it `nodev,nosuid` (MountScratch, additive to agent/v1)
- [x] Destroy and cleanup; audit log v1 (`internal/audit`): hash-chained JSONL, verified at start, fails closed (a broken chain stops the start, a failed write stops admissions; `sandboxd rotate-audit` is the way out)
- [x] Firecracker's log bounded: a FIFO drained into a 64 KiB ring buffer (week-3 risk); one jailed UID per clone, 70000 + slot (ADR-0005)
- [x] Demo script (`make demo1`, `scripts/demo1.sh [--jailer]`) and Demo 1 as a test (`make e2e`; jailer mode in `make e2e-jailer`). On the dev machine, rootless: three clones at once in about 0.65 s wall time, each restore about 18–23 ms, mount about 4 ms, destroy 50–140 ms (Firecracker's own exit, three at once)
- [x] The root run of `make e2e-jailer` (now also Demo 1 through a jailer-mode daemon), by the user on 2026-11-24, several times, binaries built from 9245d10: `TestJailerRestore` (all subtests) and `TestJailerDemo1` passed every time: three jailed clones as UIDs 70000-70002, each in its own cgroup, all exit 0, about 2.2 s wall time for three 2 s commands, per-clone restores 40–48 ms (latest log: 46.7–47.4 ms, destroy 59–127 ms), no jail, cgroup or root-owned file left
- [x] `scripts/demo1.sh --jailer`, run by the user on 2026-11-25 (it cannot run here; its follow-ups are the next item); week 4 merged into main and tagged `v0.1.0` (8f86c70)
- [x] Follow-ups from the user's first `scripts/demo1.sh --jailer` run (2026-11-25): the jailer's empty shared parents (`jail/firecracker/` and the cgroup `microvm/`) no longer remain after a clean run, since the jailer-mode daemon removes them on shutdown once they are empty; step 9 lists only clone cgroups (`find … -mindepth 1 -maxdepth 1 -type d`, "no clone cgroups left"), not the parent's control files; `make guest` replaces the read-only (0444) root disk without asking (`mv -f`)
- [x] **Freeze the feature list**: new ideas go to "Later" below
- [x] Learning doc 11 (the daemon and the life of one run)

### Week 4b: demo page and macOS (scope change)

The scope change above, in two parts, two branches and two pull requests, **merged in this order: A, then B** (B's Mac checklist uses `make demo-ui`; B takes A in by merging `main`, so its history stays as reviewed). Cost: about 12 h for A and 10–14 h for B, roughly two plan-weeks of budget. On 2026-11-25 the calendar is in week 3 while weeks 0–4 are built, so 4b uses that slack and **no later week moves**. If 4b overruns, the week-11 items (Prometheus metrics, policy-parser fuzzing) go to "Later" first. `v0.1.0` was tagged from week 4, not after 4b.

**Part A: the demo page, `sandboxctl ui` (branch `demo-gui`), built and tested on the Linux desktop**
- [x] Snapshot manifest format 3: the architecture (a store made on another one is refused), the guest kernel's release, and the cold boot measured by `make snapshots`; a format-2 store asks for `make snapshots`
- [x] sandboxd: `Info` (mode, versions, architecture, limits, whether the host is a VM, each class with its cold boot) and `HostStats` (each clone's PID, RSS and PSS; processes, run folders, jails, cgroups), additive; `run_id` in every state change, `jailed_uid` in `RunInfo`
- [x] `sandboxctl ui` ([ADR-0007](adr/0007-local-demo-ui-over-http-and-sse.md)): scenario buttons (Demo 1, hostile code, a fork bomb, an output flood, a custom `sh -c` line), one lane per clone, host, audit, timing and history panels; HTTP + SSE, loopback only, token cookie, Host and Origin checks, strict CSP; guest output as text only (threat model T13)
- [x] `--record`, `--replay` and `sandboxctl ui export` (one self-contained HTML file with a hash CSP); replay always says RECORDING
- [x] `make demo-ui` (`scripts/demo-ui.sh [--jailer] [--record FILE]`); the UI flow in `make e2e` (`TestDemoUI`); CI on x86_64 and arm64
- [x] ADR-0007, threat model (boundary 5, T13), the UI section in learning doc 11, README "Showing the demo", CHANGELOG
- [ ] `scripts/demo-ui.sh --jailer`, by the user (it needs sudo; here only its build-and-explain path without root was checked)
- Found while building it, on the "Later" list: an output flood that never ends runs until its timeout (the honest agent stops sending at the cap and keeps the command running, and the host waits); a fork bomb can take the guest agent down with it within a second (out of memory, or unable to start a thread; about 1 run in 10 at a 1 s or a 0.5 s timeout): the run FAILED instead of TIMED_OUT, still contained in the clone. The page's flood writes 50 MB and ends; its fork bomb has a 1 s timeout and is captioned for both outcomes

**Part B: macOS on Apple Silicon (branch `macos-apple-silicon`)**

Built from `main` at 8f86c70, before part A merged; it took part A in later by merging `main` (40e8460). It starts with **B0, a feasibility spike on the user's M4**: does Firecracker run at all inside a Linux VM on Apple Silicon? The rest of B is built only if B0 passes. If it fails, ADR-0008 records the negative result with the failing step, the Mac uses the demo page's recordings only, live demos stay on the Linux desktop, and the rest of B goes to "Later".

**B0: the spike**, built and checked on the x86_64 desktop (no aarch64 VM can run there; see each commit for what was checked):
- [x] One architecture mapping, in shell (`scripts/lib/arch.sh`) and Go (`internal/arch`), with a test that they agree; an unknown architecture fails clearly. `microvm_file_arch` reads a file's architecture from its own header (ELF, or the arm64 kernel Image), and the fetch and build scripts check every download with it
- [x] The aarch64 pins, each a literal SHA-256 next to the x86_64 one: Firecracker + jailer v1.17.0 (also checked against the release's SHA256SUMS), guest kernel 6.1.155 from Firecracker CI `v1.15/aarch64/` (an arm64 Image; trust on first use), Alpine 3.24.4 minirootfs; Go 1.27.4 for amd64 and arm64 (`scripts/linux/install-go.sh`); the Debian 13 arm64 image by SHA-512 (in the Lima template)
- [x] `snapshot.BootArgs(arch)`, the one source of the kernel command line; `scripts/boot-vm.sh` keeps a copy that a test checks. aarch64: `keep_bootcon console=ttyS0 panic=1 nomodule init=/sbin/demo-init` (Firecracker's aarch64 guide; PSCI reboot, no i8042, no `pci=off`); x86_64 unchanged
- [x] `contrib/lima/microvm.yaml` (vz, nested virtualization, Debian 13 arm64, 4 CPUs, 8 GiB, 30 GiB, no mounts, only 127.0.0.1:8090 forwarded); `limactl validate` passes with Lima 2.3.0 on Linux
- [x] `scripts/macos/spike.sh` (bash 3.2, BSD tools, installs nothing on macOS), `scripts/macos/vm.sh`, `scripts/macos/setup.sh`, `scripts/linux/setup.sh` and `scripts/linux/check-kvm.sh` (no sudo); [docs/macos.md](macos.md), "Running the Mac spike". Tried here with stand-ins for the Mac's commands and for Lima, the "VM" being this desktop: all three checks pass
- [ ] **The user runs `scripts/macos/spike.sh` on the M4** and pastes back its results file. **It ran on the M4 and worked, as the user reported** (by 2026-12-05); the results file is not back yet, so its numbers are pending and this stays open until they are recorded here: commit, macOS version, chip, Lima version, the VM's kernel, Firecracker version, timings ([docs/macos.md](macos.md), "Checklist results")
- [ ] ADR-0008 with the spike's result. Drafted: [ADR-0008](adr/0008-macos-apple-silicon-through-lima.md), status "Proposed (B0 result pending)", with the decision, the rejected alternatives, what the desktop verified, and a marked placeholder for every Mac number; finalized from the results file

**After B0**, built on the desktop while the results file is pending (nothing here has run on a Mac):
- [x] `main` merged in (part A: the demo page, manifest format 3); the architecture is mapped in one place again (`snapshot.HostArch` goes through `internal/arch`)
- [x] The live demo page on the Mac, `scripts/macos/demo-ui.sh` (bash 3.2, BSD tools): starts the VM if needed, runs `scripts/demo-ui.sh` in it (rootless by default, `--jailer` passed on) on `127.0.0.1:8090`, which the Lima template forwards to the Mac's `127.0.0.1:8090` and nothing else; prints the address to open on the Mac (the token rules unchanged); Ctrl-C or `--stop` stops the page and the daemon in the VM. Checked on the desktop with stand-ins for the Mac and Lima; [docs/macos.md](macos.md), "Showing it live"
- [ ] **The live demo page confirmed on the Mac** (opened in a browser on the M4, a scenario run, Ctrl-C leaving nothing): built, not yet confirmed
- [ ] The Mac checklist, by the user ([docs/macos.md](macos.md)): `scripts/macos/setup.sh`, then `scripts/macos/vm.sh make e2e`, `… make demo1`, `… make e2e-jailer` (required), `scripts/macos/demo-ui.sh`; results into "Checklist results" there and here
- [ ] README platform matrix says "verified on M4, macOS <version>" for macOS, once the checklist passes (today: unverified)

### Week 4c: AI agents in the sandbox (scope change)

Planned in `.claude/plans/agent-integration.md` (revision 2, approved by the architect with eight required changes), in two PRs. **PR 1, branch `agent-integration`** (the demo; the guest image stays BusyBox only), built on the Linux desktop:
- [x] The shared core: `internal/textsafe` (the scrubber, moved from `internal/ui` unchanged), `internal/sandboxrun` (one run through sandboxd, the host's verdict, 16 KiB per stream, deadlines), `internal/agenttool` (`sandbox_run`: schema, truthful description, strict input checks, results cleaned and fenced by random-tag markers)
- [x] `RunRequest.client`, a self-reported label: printable ASCII, at most 64 bytes, refused otherwise; `client_claimed` in the audit record and `RunInfo`; shown after the real UID in `sandboxctl ps` (and `ps -h` says it is self-reported) and the page's history; `run` sends `cli`, the page `ui`
- [x] The front end the user chose: `sandboxctl mcp` for Claude Code (MCP over stdio, hand-rolled JSON-RPC 2.0; `sandbox_run` and `sandbox_info`; at most 2 runs at once, cancellation, bounded reader, stdout purity; `--autostart`)
- [x] `scripts/macos/mcp.sh` (with `--check`) for the Mac, on the demo page's socket; the page uses a daemon that already runs, so the start order does not matter. Not run on a Mac: checked by hand during development and review with stand-ins for Lima and ssh (the "VM" being the Linux desktop); those checks are not part of the repository's tests
- [x] Unit tests (JSON-RPC conformance with a scripted client, every tool limit, result formatting with forged markers, `sandboxrun` against a fake daemon, the label rule) and `make e2e` (`TestMCPWithARealDaemon`, `TestMCPAutostart`)
- [x] [docs/agents.md](agents.md), [ADR-0009](adr/0009-agent-integration.md), threat model boundary 6 and T14, README, CHANGELOG
- [ ] **On the user's Mac:** `scripts/macos/mcp.sh --check`, then a Claude Code session with the page open (not yet run; needs the user's Mac and Claude Code)

**PR 2, `agent-integration-2` (after the demo):** superseded on 2026-12-10 by [week 4d](#week-4d-python-and-files): Python and files come first; `sandboxctl ask` (our own agent with an API key), `scripts/macos/ask.sh`, `make demo-agent` and `ask --dry-run` move to a later PR 3.

### Week 4d: Python and files

Requested by the user on 2026-12-10 ("Python + files") after the Mac demo of PR 1: an agent that can only run BusyBox shell does little real work. Planned in `.claude/plans/pr2-python-and-files.md` (revision 2, approved by the architect on 2026-12-13), in two PRs, each stacked on the one before.

**Part A, branch `guest-python`** (from `agent-integration`), built on the Linux desktop:
- [x] Python 3.14 (most of the standard library, precompiled modules; `/dev/shm` for `multiprocessing`; no time-zone database, so not `zoneinfo`) and bash 5 in the guest from 19 Alpine v3.24 `main` packages per architecture, pinned in `guest/packages-x86_64.lock` and `guest/packages-aarch64.lock` by `scripts/lock-guest-packages.sh` (pinned `apk-tools-static`, Alpine's signatures checked against the minirootfs's keys); Alpine 3.24's `.apk` files are still the classic format, so `tar` unpacks them
- [x] `guest/build-rootfs.sh`: download once, size and SHA-256 checked on every build, unpacked without install scripts; build checks (`python3` and `bash` for the target architecture, no package control files, modification times kept through `mkfs.ext4 -d`); image 112 MiB with at least 20% free; the aarch64 image still builds on x86_64
- [x] `PYTHONUNBUFFERED=1` and `PYTHONDONTWRITEBYTECODE=1` for every command; `sandbox_run` runs `bash -c` and its description says what is installed
- [x] `ManifestFormat` 3 → 4 (an old store says "run make snapshots"); the "newer format" test uses `ManifestFormat + 1`
- [x] Tests: the lockfile and the build checks (`guest/build_test.go`); `make e2e` (`TestPythonAndBash`: versions, the standard library, modules loaded from their `.pyc`, the environment, output kept past a timeout, bash arrays and `[[ ]]`, timings; `TestAArch64ImageBuildsHere`; Python and bash through the MCP tool)
- [x] PR 1 review follow-ups: the `Pdeathsig` comment; the autostart log capped during a session; one `tools/list` answer worked out at a time while the daemon hangs; "sandboxd is not running" for the model instead of gRPC's message with the socket path. (The Mac scripts' default `--ref` waits until PR 1 is merged.)
- [x] ADR-0004 amendment (the decision, the trust statement, the `.apk` format), [docs/agents.md](agents.md), README, CHANGELOG, [docs/macos.md](macos.md)
- [ ] **Jailer mode with Python** (the user's root run of `make e2e-jailer`, after Part A and again after Part B): Python's file reads go through the host page cache, charged to the clone's cgroup
- [ ] **On the Mac:** `scripts/macos/setup.sh --ref guest-python` (the aarch64 packages downloaded and checked in the Lima VM), `scripts/macos/vm.sh make e2e`; Python on aarch64 in the nested VM: `python3 -c pass`, the standard-library imports and a 1-million-iteration loop in a restored small clone; the image's size and free space there

**Part B, branch `run-files`** (from `guest-python`): files into and out of a run, built on the Linux desktop.
- [x] `PutFiles` (unary, once, after `MountScratch`, before the first command after it) and `GetFiles` (server-streamed, 32 KiB pieces) in the agent, through `openat2` beneath `/work`, never through a link, never blocking on a FIFO, never across a mount; `agentclient` checks every header and byte against its own caps (hostile-guest tests: extra bytes, unasked paths, duplicates, huge sizes, a hang, an oversized message, cancellation)
- [x] The daemon: `input_files`, `output_paths` and the output caps on `RunRequest` (one 960 KiB budget with stdin, the same limits at every layer); states `PUTTING_FILES` and `GETTING_FILES` (additive); `FileChunk` events in the `Run` stream only (never in `Logs` or the registry); per-path statuses from a fixed host vocabulary, labelled guest-reported; `put_files_us` and `get_files_us`; `files_in` and `files_out` in the audit record with the host's SHA-256; "this snapshot's agent is too old for files" for an old agent; `ManifestFormat` 4 → 5
- [x] `sandboxrun` and the MCP tool's `files` and `outputs` (the result within 64 KiB, the MCP line limit derived from the largest input, about 3.8 MiB, with a test that sends it); the Part A review's wrapped-status fix (`sandboxrun.Status`); `sandboxctl run --put/--get/--force`; `sandboxctl ps RUN_ID` lists the files; the demo page knows the two states
- [x] `make e2e` (`TestFilesInAndOut`: a Python script and a CSV in, a JSON report out; files at the limits; an executable in a nested folder; links, FIFOs and folders; a timeout collects nothing; a GetFiles failure keeps the exit code; the audit record and its chain; nothing left; and the same round trip through `sandboxctl mcp` in `TestMCPWithARealDaemon`)
- [x] [ADR-0010](adr/0010-files-into-and-out-of-a-run.md) (amends ADR-0009 decisions 2 and 4 and T14), the threat model, [learning doc 12](learn/12-files-in-and-out.md), [docs/agents.md](agents.md) with two worked examples, README, CHANGELOG, [docs/macos.md](macos.md)
- [ ] **Jailer mode with files** (the user's root run of `make e2e-jailer`)
- [ ] **On the Mac:** `scripts/macos/setup.sh --ref run-files` (the store's format is now 5), then a round trip with files through `scripts/macos/mcp.sh` and a Claude Code session

Upgrading to Part B: run `make guest snapshots` once (on a Mac, `scripts/macos/setup.sh`); a store built before says "run make snapshots".

### Week 4e: the release-gate demonstration (scope change)

Requested by the user on 2026-12-16 ("Build it from the plan"). The specification is the user's plan, copied verbatim as [docs/development-plan.md](development-plan.md); the build plan is `.claude/plans/release-gate.md` (revision 2, approved by the architect). The plan describes a prototype as existing; it did not exist, so this builds it. Branch `release-gate`, from `agent-integration`: **merge `agent-integration` first, then `release-gate`.** Python, standard library, 3.9 ([ADR-0012](adr/0012-release-gate-driver-in-python.md)); threat model T15. No Go changes.
- [x] Four reviewed billing candidates (`research/billing/`), the policy and its digest, the strict evidence parser, the decision rules
- [x] The MCP client, the single review (`make review`), the redacted report, `--json`, exit codes 0/1/2/64/130
- [x] The walkthrough with scripted advice (`make review-demo`), the comparison page (`make review-page`), the simulated release step (`make release`)
- [x] Optional live advice through Claude Code (`--agent`): no tools, no MCP servers, `--safe-mode` (no CLAUDE.md, hooks or plugins), a scripted fallback on any failure; Claude Code's own request context still goes along; unverified with a real account
- [x] Offline tests (`make review-test`, also in Python 3.9) and the live failure rehearsal on Linux ([docs/security-demo.md](security-demo.md))
- [ ] **On the user's Mac:** `scripts/macos/mcp.sh --check`, the four single reviews, the walkthrough, the page in a Mac browser, the release step, `MICROVM_LIVE=1 make review-test` (pending; the commands are in [docs/security-demo.md](security-demo.md))
- [ ] **On the user's Mac, with their Claude account:** one `--agent` walkthrough (pending; may consume account usage)
- [ ] The presentation to one person who does not code, and the recording (Dec 24 to 25, the user's)

### Week 5: policy
- [ ] Policy schema v1 (YAML, deny by default), validation with clear errors
- [ ] Size classes, cgroup CPU and memory limits, timeout, output cap, pid limit
- [ ] Learning doc 13 (policies; was 12 before week 4d took that number)

### Week 6: networking, part 1
- [ ] Network namespace per clone, `tap0`, veth pair
- [ ] Default: no route, plus an nftables drop
- [ ] Learning docs 14 (networking from zero) and 15 (Linux networking: tap, netns, veth, nftables)

### Week 7: networking, part 2, and robustness
- [ ] Egress allowlist: hostnames resolved on the host and pinned to IPs
- [ ] Reconciler: remove orphaned chroots, taps, cgroups and rules when the daemon starts
- [ ] `sandboxd.toml` config and systemd unit
- [ ] Learning doc 16 (crash recovery and cleanup)

### Week 8: **Demo 2**
- [ ] Demo script: network off by default, allowlist policy, limits visible in the guest
- [ ] Tag `v0.2.0`

### Week 9: **Escape suite**
- [ ] `tests/escape/` pytest suite covering every category in the threat model
- [ ] Fix what it finds; threat model v1
- [ ] Tag `v0.3.0`; learning doc 17 (threat models and escape tests)

### Week 10: **Benchmarks**
- [ ] `bench/restore.py`: p50/p99 with a per-phase breakdown, cold boot vs restore
- [ ] Clones per GB from PSS (`/proc/<pid>/smaps_rollup`); concurrency sweep
- [ ] `docs/benchmarks.md` table and charts; tag `v0.4.0`; learning doc 18 (benchmarks)

### Week 11: hardening
- [ ] Prometheus metrics, Go fuzzing of the policy parser, graceful shutdown, lint-clean
- [ ] Learning doc 19 (production-quality Go)

### Week 12: design and presentation
- [ ] `docs/design/multi-host.md`: Stage 2 on paper (worker registry, memory-aware scheduler)
- [ ] README: diagrams, quickstart, recorded demo, benchmark table (the export tool was delivered in 4b; re-record in week 12 with the final system)

### Week 13: **Final**
- [ ] Final report and demo; tag `v1.0.0`

## Risk register

| Risk | Status | Fallback |
|------|--------|----------|
| KVM missing on the host | **Closed (wk 0):** KVM, nested virtualization and vhost-vsock all work | — |
| Snapshot restore is slow or fails | **Closed (wk 3):** a restore takes about 15–20 ms, rootless | Report cold-boot numbers only |
| Snapshot paths collide between clones | **Closed (wk 3):** relative paths in every snapshot, one folder per clone ([ADR-0005](adr/0005-rootless-and-jailer-modes.md)) | Restore clones one at a time |
| Jailer needs root on the demo machine | Open, mostly retired: the week-4 jailer code (per-clone UIDs, the log pipe, the scratch copy, the jailer-mode daemon) passed several manual root runs of `make e2e-jailer` on the dev machine on 2026-11-24 (restore 28.6–60.5 ms; Demo 1 with three jailed UIDs), and the user ran `scripts/demo1.sh --jailer` on 2026-11-25. It is not in CI | Rootless mode, said out loud: `scripts/demo1.sh` prints "rootless mode (fallback)" ([ADR-0005](adr/0005-rootless-and-jailer-modes.md)) |
| Nested Firecracker on Apple Silicon fails or is too slow (week 4b, part B) | Open, mostly retired if the numbers confirm it: the B0 spike (`scripts/macos/spike.sh`) ran on the M4 and worked, as the user reported; its results file (versions, timings) is pending, and the checklist after it has not run yet. Nested virtualization needs an M3 or newer and macOS 15 or newer; it may fail at vCPU creation, the vGIC, or LoadSnapshot (Apple's cores have no architectural PMU), and macOS or Lima updates may change it, so every run records their versions. Nested times are labelled as such | Accept a negative result without sinking hours into it: ADR-0008 records it, the Mac shows recordings only, live demos stay on the Linux desktop, and the rest of part B goes to "Later" |
| Networking takes too long | — | Keep networking off and say so in the report |
| Scope creep | Freeze after week 4. Three approved changes since: week 4b (2026-11-24, the demo page and macOS), with its own budget from the calendar's slack, week 4c (2026-12-09, AI agents in the sandbox, in two PRs), and week 4e (2026-12-16, the release-gate demonstration); anything new found during them goes to "Later" | "Later" list; if 4b overruns, the week-11 items move to "Later" first |
| Overclaiming security | [Threat model](threat-model.md), [SECURITY.md](../SECURITY.md) | State that it is not audited |

## Hour log

| Week | Hours | Notes |
|------|-------|-------|
| 0 | | |
| 4b-A | 1.0 | The demo page (`sandboxctl ui`), wall-clock time of the build in two sittings (2026-11-25 08:29–09:01, 2026-11-27 18:56–19:25), checks and the sample recording included; within the 12 h budget of part A, so the week-11 items stay |
| 4c (PR 1) | 0.7 | AI agents in the sandbox, PR 1 (the core, `sandboxctl mcp`, `scripts/macos/mcp.sh`, docs), wall-clock time of the build in one sitting (2026-12-09 21:54–22:35), checks, the KVM e2e runs and the hand checks of the Mac scripts with stand-ins included; the user's Mac run and a real Claude Code session are not in it |
| 4c (PR 1, review) | 0.3 | The overseer's findings on PR 1 (the claimed label escaping its quotes on the page, a dropped session dying of SIGPIPE, tools/list in the read loop, lazy connect, 30.0 as an integer, two docs fixes), wall-clock 2026-12-09 22:30–22:45, the full check list included |
| 4d (Part A) | 0.6 | Python and bash in the guest and the PR 1 follow-ups, wall-clock time of the build in one sitting (2026-12-13 18:18–18:55), the baseline and after measurements, the apk format check, checks and the KVM e2e runs included; the Mac and the root run are not in it |
| 4d (Part B) | 0.7 | Files into and out of a run, wall-clock time of the build in one sitting (2026-12-14 23:16–23:58), the KVM e2e runs, the docs' examples tried for real, and the full check list included; the Mac, the root run and a real Claude Code session are not in it |
| 4d (Part B, review) | 0.1 | The overseer's findings on Part B (the e2e killer racing /proc, the NOT_REGULAR wording, the input-budget wording, one buffer per GetFiles chunk), wall-clock 2026-12-15 00:15–00:22, the repeated e2e subtest and the full check list included |
| 4e | 1.3 | The release-gate demonstration (`research/release_gate.py`, the four candidates, the page, the release step, live advice, docs), wall-clock time of the build in two sittings (2026-12-16 16:52–17:50, 2026-12-17 00:40–01:00, UTC+6), the offline tests in Python 3.14 and 3.9, the live rehearsal on Linux and the Go checks included; the user's Mac rehearsal, a live `--agent` run and the presentation are not in it (the user's plan budgets 24 h for Dec 13 to 27) |
| 4e (review) | 0.2 | The overseer's findings: `--safe-mode` and a true disclosure for live advice, a reference split over two diagnostic lines, no release from a custom server, a bounded advice call when a descendant holds its output, docs fixes (ADR-0001 status, the cancelled run's ID, UTC dates, what the page trusts), wider static guards; wall-clock 2026-12-17 01:08–01:20 (UTC+6), the full check list and a live run included |

## Later (after the freeze)
- Anchor the audit log's newest hash outside the file (for example in a second file root keeps, or a remote log), so removing the newest records or rewriting the whole chain is detected too (threat model T11)
- Keep `sandboxctl ps` and `logs` history across daemon restarts (today: the last 100 runs, in memory)
- Shorter clone teardown: Firecracker's own exit takes about 60–100 ms per clone (kernel teardown of guest memory), which is most of a short run's STOPPING
- A `sandbox` group and the jailer-mode socket set up by an installer or the systemd unit (week 7); today `--socket-group` names one
- Rootless hardening: Landlock and a user namespace around Firecracker, so rootless mode gets some of jailer mode's confinement
- Jailer `--new-pid-ns`, with pidfd-based process handling (the jailer forks, so the PID changes)
- Lazy memory loading with userfaultfd (UFFD) for faster restores
- Our own minimal guest kernel config
- Stage 2 multi-host prototype (worker registry and scheduler)
- Stop a never-ending output flood at its cap: with an honest agent (which sends exactly the cap, then drops the rest and keeps the command running) the host keeps waiting, so the run ends only at its timeout (TIMED_OUT, `output_truncated` set) instead of OUTPUT_TRUNCATED; `agentclient` would stop the call once the cap is full (week 4b finding)
- Keep the guest agent alive under a fork bomb (out of the OOM killer's reach with `oom_score_adj`, and able to start its threads, or the command's processes limited), so the run ends TIMED_OUT, not with a dead agent (FAILED; still contained in the clone) (week 4b finding)
- Serve the demo page to other machines (`--allow-remote`), dropped from 4b: a remote audience gets an exported recording
- The demo page for runs started elsewhere in real time (today they appear in its history within a second, without their output)
