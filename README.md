# MicroVM Sandbox

**Run untrusted code in its own virtual machine, ready in about 20 ms.**

https://github.com/user-attachments/assets/4e54602d-5ca0-4906-8958-c8e954abeddb

[Technical report (PDF, 55 pages)](technical-report.pdf) · [Demo video (MP4, 3:58)](demo-final.mp4?raw=true) · [Threat model](docs/threat-model.md) · [Manual](docs/usage.md)

AI agents and scripts run code with your permissions, so one bad command can delete files or leak secrets. Containers share the host's kernel, and full VMs take seconds to start.

MicroVM Sandbox gives every command a fresh [Firecracker](https://firecracker-microvm.github.io) microVM, restored from a snapshot. When the command ends, the VM is destroyed and an audit record is kept.

## Highlights

| | |
|---|---|
| **Fast** | A clone restores in about 20 ms, against about 80 ms for a cold boot. |
| **Isolated** | Each run has its own guest kernel, a read-only root disk, a private `/work` and no network. |
| **Bounded** | Time and output limits are enforced by the host, which treats everything from the guest as untrusted. |
| **Accountable** | Every run is written to a hash-chained audit log that `sandboxctl audit verify` can check. |
| **Ready for AI agents** | An MCP server lets tools like Claude Code run the code they write inside the sandbox. |

Timings are from the Linux x86_64 development machine in rootless mode. The [manual](docs/usage.md) has the detailed measurements.

## How it works

```mermaid
flowchart LR
    U[You or an AI agent] --> C[sandboxctl]
    C -- gRPC over unix socket --> D[sandboxd]
    D -- restores a snapshot --> F[Firecracker microVM]
    D -- gRPC over vsock --> A[agent inside the VM]
    A --- F
    D --> L[(hash-chained audit log)]
```

1. `sandboxctl` sends the command to the daemon, `sandboxd`.
2. The daemon restores a clone from the base snapshot. Memory is copy-on-write, so clones share pages until they write.
3. An agent inside the VM fixes the clock, reseeds the random number generator, runs the command and streams its output back.
4. The clone is destroyed and one audit record is written.

An optional **jailer mode** also puts each Firecracker process in its own chroot, user ID and cgroup. It needs root.

## Quick start

You need Linux with KVM, Go 1.27+ and a few standard tools ([full list](docs/usage.md#building-from-source)).

```bash
make firecracker guest snapshots   # once: Firecracker, the guest image, the base snapshots
bin/sandboxd serve &
until bin/sandboxctl ps > /dev/null 2>&1; do sleep 0.1; done   # wait for the daemon
bin/sandboxctl run -- sh -c 'echo hello from a microVM'
bin/sandboxctl audit verify
```

To see it in a browser, with a fork bomb and other hostile code being contained, run `make demo-ui`.

## Status

This is a research and teaching project. It has **not been security audited**, so don't rely on it to protect production systems. See [SECURITY.md](SECURITY.md).

| Area | State |
|---|---|
| Snapshot restore, parallel clones, file transfer, audit log, demo page, MCP server | Working on Linux x86_64 |
| Jailer mode | Tests pass in manual root runs; not covered by CI |
| Linux arm64 | Builds and passes unit tests; not tested on real hardware |
| macOS on Apple silicon (M3 or newer), through a Linux VM | In progress |
| Per-run policies, escape-test suite, published benchmarks | Planned ([build plan](docs/build-plan.md)) |

## Engineering

- **Tests:** more than 300 Go test functions. CI runs lint, race-detector tests and builds on x86_64 and arm64. End-to-end tests boot real microVMs and need KVM.
- **Reproducible inputs:** Firecracker, the guest kernel and every guest package are pinned and checked by SHA-256.
- **Written decisions:** the reasoning behind each major choice is in the [architecture decision records](docs/adr).
- **Learn from it:** the [learning docs](docs/learn/README.md) explain every part, starting from zero.

**Built with** Go, Firecracker, KVM, gRPC, cgroup v2 and vanilla JavaScript for the demo page.

## License

[Apache 2.0](LICENSE)
