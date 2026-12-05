# ADR-0008: macOS on Apple Silicon through a Linux VM (Lima)

- **Status:** Proposed (B0 result pending). **This is a draft.** It is finalized, and its status changed to Accepted or Rejected, once the spike's results file from the Mac is in the repository's record; every `[pending: …]` below is filled from that file, never estimated.
- **Date:** 2026-12-05 (week 4b, part B; drafted before the results file came back)
- **Relates to:** [ADR-0005](0005-rootless-and-jailer-modes.md) (rootless and jailer modes), [ADR-0007](0007-local-demo-ui-over-http-and-sse.md) (the demo page, which the Mac shows live)

## Context

The user presents the project from an Apple M4 MacBook, and most agent work runs on Macs. MicroVM Sandbox is built on Firecracker, and Firecracker needs Linux KVM (`/dev/kvm`). macOS has no KVM, so Firecracker cannot run on macOS itself.

On an Apple M3 or newer with macOS 15 or newer, Apple's Virtualization framework can give a Linux VM *nested virtualization*: that Linux VM has its own `/dev/kvm`. Whether Firecracker actually works there (vCPU creation, the interrupt controller (vGIC), snapshot restore, and whether the guest kernel sees VMGenID) could not be known in advance; Apple's cores also have no architectural PMU. So the plan (R2.8) made part B start with **B0, a feasibility spike** on the user's M4, and said that the rest of part B is built only if B0 passes.

## Decision

1. **On a Mac, MicroVM runs unchanged inside a Linux VM.** [Lima](https://lima-vm.io) creates and runs that VM from [`contrib/lima/microvm.yaml`](../../contrib/lima/microvm.yaml): `vmType: vz` (Apple's Virtualization framework), `nestedVirtualization: true`, Debian 13 arm64 (a dated cloud image pinned by SHA-512), 4 CPUs, 8 GiB, 30 GiB. That VM is the host as far as MicroVM is concerned: sandboxd, Firecracker and every clone run in it, on arm64 (aarch64). It adds one more isolation boundary around everything.
2. **Supported Macs: Apple M3 or newer, macOS 15 or newer, Lima 1.0.0 or newer** (the first Lima with `nestedVirtualization` for vz). `scripts/macos/setup.sh --check` and `spike.sh --check` check all three and install nothing on macOS. M1 and M2 Macs, Intel Macs and Windows are not supported.
3. **Nothing of the Mac is shared with the VM** (`mounts: []`). The repository and the state folder live on the VM's own ext4 disk: MicroVM needs hard links and one filesystem (`st_dev`), which a shared macOS folder cannot give.
4. **Only one port reaches the Mac:** the VM's `127.0.0.1:8090` (the demo page, ADR-0007) is forwarded to the Mac's `127.0.0.1:8090`, and a second rule ignores every other port, TCP and UDP. The page keeps its loopback-only and token rules; `scripts/macos/demo-ui.sh` starts it in the VM, rootless by default.
5. **One codebase, two architectures.** The aarch64 port is part of the same tree: one architecture mapping (`internal/arch`, `scripts/lib/arch.sh`, a test checks they agree), `snapshot.BootArgs(arch)` as the one source of the kernel command line, and a literal pin for every aarch64 download next to the x86_64 one. A snapshot store records its architecture and refuses another (manifest format 3).
6. **Numbers measured on the Mac are nested numbers** and are always labelled so: the daemon reports whether its host is a VM, and recordings carry it (ADR-0007).
7. **Jailer mode works the same inside the VM**, where Lima's default user has passwordless sudo. That also means a rootless escape there reaches root in the Linux VM (still inside the macOS VM boundary); the threat model says so (T9).

## What is verified, and what is not

**Verified on the x86_64 Linux desktop** (no aarch64 VM can run there):
- **The pins match.** Firecracker and jailer v1.17.0 aarch64 (the tarball's SHA-256, and the release's SHA256SUMS); the aarch64 guest kernel 6.1.155 from Firecracker CI `v1.15/aarch64/` (trust on first use, documented); Alpine 3.24.4 aarch64 minirootfs; Go 1.27.4 for linux-arm64 and linux-amd64 (installed through `scripts/linux/install-go.sh`); the Debian 13 arm64 image's SHA-512 against Debian's SHA512SUMS.
- **The arm64 builds work.** Into scratch folders: the aarch64 Firecracker, jailer and kernel, a `GOARCH=arm64` `sandbox-agent`, and an aarch64 root disk built from it, all read as aarch64 from their own headers (ELF, or the arm64 boot Image). CI runs `make lint test build generate-check` on `ubuntu-24.04-arm` as well as x86_64.
- **The fake-Mac dry run works.** With stand-ins for `sw_vers`, `sysctl`, `uname` and `limactl` (the "VM" being the desktop under another home folder): `spike.sh --check` passes, a missing `limactl` prints `brew install lima` and fails, and the full spike passes all three checks and writes its results file; `setup.sh` runs from an empty "VM" home to a built guest. `limactl validate` accepts the template (Lima 2.3.0 for Linux).

**Reported by the user, not yet recorded:** the user ran `scripts/macos/spike.sh` on their M4 and reported that it ran and worked. The results file has not come back yet, so none of its numbers are in this record:

| | Result |
|---|---|
| Commit tested (in the VM) | [pending: commit from the results file] |
| macOS | [pending: macOS version and build from the results file] |
| Chip | [pending: chip and model from the results file] |
| Lima | [pending: Lima version from the results file] |
| VM kernel | [pending: VM kernel from the results file] |
| Firecracker | [pending: Firecracker version from the results file] |
| Check 1: `/dev/kvm` in the VM, page size 4096 | [pending: PASS/FAIL and time from the results file] |
| Check 2: cold boot (`make boot`) | [pending: PASS/FAIL, boot ms and time from the results file] |
| Check 3: snapshot create and restore (`Spike\|Restore`) | [pending: PASS/FAIL, restore ms and time from the results file] |
| VMGenID in the aarch64 guest | [pending: VMGenID result from the results file] |
| VM restarted once for group `kvm` | [pending: yes/no from the results file] |

**Not verified anywhere yet:** the checklist after the spike (`make e2e`, `make demo1`, `make e2e-jailer` and the live demo page inside the VM, opened from the Mac); see [docs/macos.md](../macos.md), "Checklist results".

## Consequences

**Good:**
- The project would run on the presenter's own laptop, live, with the same code, the same tests and the same demo page as on Linux, once the checklist in [docs/macos.md](../macos.md) passes.
- The Linux VM is an extra boundary: a clone that escaped Firecracker would still be inside a VM on the Mac.
- The arm64 port is useful beyond the Mac: any Linux arm64 host with KVM gets the same build (bare metal untested).

**Bad:**
- Two layers of virtualization. Restores and boots are slower than on the desktop by an amount only the results file will say: [pending: restore ms and cold boot ms from the results file, next to the desktop's 15–20 ms and 80 ms].
- It depends on Apple and Lima keeping nested virtualization working; a macOS or Lima update may change it, so every run records their versions.
- Only M3 or newer with macOS 15 or newer; older Macs can show recordings only (the export from ADR-0007).
- In the VM, Lima's default user has passwordless sudo, so a rootless-mode escape there is root in the Linux VM.
- A first start downloads and builds a lot (Debian image, Go, Firecracker, the guest), 15–30 minutes.

**Alternatives rejected:**
- *Firecracker on macOS itself:* not possible; it needs KVM.
- *QEMU with Apple's Hypervisor framework (HVF):* not used. Lima's `vz` type is where nested virtualization is offered on Apple Silicon, and the project needs nothing QEMU adds.
- *A macOS-native VMM (a microVM monitor written on Apple's Virtualization or Hypervisor framework):* that would not be Firecracker: no jailer, a different snapshot format and a different device model, so a second code path to build and to trust.
- *A container runtime's VM (Docker Desktop and the like):* built for containers; MicroVM needs `/dev/kvm` and its own state folder on the VM's disk, which Lima gives directly.
- *A remote Linux machine (the desktop over a VPN):* the M4 can do it locally; kept on the "Later" list as a fallback only.
- *Recordings only on the Mac:* still the fallback if nested virtualization fails or regresses (the replay page and export of ADR-0007), but not the decision while the spike passes.

## To finalize

When the results file is in, fill every `[pending: …]` from it, set the status to Accepted (or Rejected with the failing step, as the plan's R2.8 says), date it, and record the same numbers in the build plan and in docs/macos.md.
