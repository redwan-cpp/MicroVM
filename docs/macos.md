# MicroVM on a Mac (Apple Silicon)

**Status: unverified.** Nothing on this page has run on a Mac yet. The
first step is a feasibility spike (step B0 of the build plan). It finds out
whether Firecracker works at all inside a Linux VM on Apple Silicon. Until
the spike's results come back, this page only says how to run it.

## How it works

macOS has no KVM, so Firecracker cannot run on it directly. On an **Apple
M3 or newer with macOS 15 or newer**, Apple's Virtualization framework can
give a Linux VM *nested virtualization*. That Linux VM then has its own
`/dev/kvm`, and MicroVM runs inside it unchanged, on arm64 (aarch64):

```
macOS (M3+, 15+)
└── Lima VM "microvm": Debian 13 arm64, 4 CPUs, 8 GiB  (vz, nestedVirtualization)
    └── Firecracker microVMs: guest kernel 6.1 (arm64 Image), Alpine 3.24 aarch64
```

[Lima](https://lima-vm.io) creates and runs the Linux VM from
[`contrib/lima/microvm.yaml`](../contrib/lima/microvm.yaml). No folder of
the Mac is shared with it. The repository and everything MicroVM builds stay
on the VM's own disk, and only the VM's `127.0.0.1:8090` is forwarded to
the Mac's `127.0.0.1:8090`, for the demo page.

M1 and M2 Macs, Intel Macs and Windows are not supported: they cannot give
a Linux VM nested virtualization this way.

What can go wrong is in the build plan's risk register ("Nested
Firecracker on Apple Silicon"). It could fail at the vCPU, the interrupt
controller (vGIC) or snapshot restore. Every time is a nested time and will
be slower than on a Linux desktop.

## Running the Mac spike

From a fresh Mac. Nothing here needs `sudo` or your password, except
installing Homebrew if you don't have it yet.

1. **Open Terminal** (Applications → Utilities → Terminal). Check that
   it runs natively, not under Rosetta:

   ```sh
   uname -m        # must print arm64
   ```

2. **Homebrew**, if `brew --version` says "command not found": install it
   as [brew.sh](https://brew.sh) says. The installer asks for your password
   and installs the Xcode command line tools, which include `git`. At the
   end it prints two or three commands that put `brew` on your PATH. Run
   them, then check `brew --version`.

3. **Lima** (1.0.0 or newer):

   ```sh
   brew install lima
   limactl --version
   ```

4. **This repository**, on the branch with the spike:

   ```sh
   git clone --branch macos-apple-silicon https://github.com/redwan-cpp/MicroVM.git
   cd MicroVM
   ```

5. **Check the Mac** (quick, changes nothing):

   ```sh
   scripts/macos/spike.sh --check
   ```

   It prints PASS or FAIL for the chip (M3 or newer), macOS (15 or newer)
   and Lima. Without Lima it prints `brew install lima` and stops.

6. **Run the spike** (15–30 minutes the first time, mostly downloads):

   ```sh
   scripts/macos/spike.sh
   ```

   It creates the Lima VM `microvm` from the template (after `limactl
   validate`), clones this repository at `macos-apple-silicon` inside it,
   installs the pinned Go (its SHA-256 checked), and then runs, each with
   PASS or FAIL:

   - **check 1:** `/dev/kvm` exists and is usable in the VM, and the
     memory page size is 4096 (`scripts/linux/check-kvm.sh`);
   - Firecracker and the guest image (`make firecracker guest`);
   - **check 2:** a cold boot of one microVM (`make boot`);
   - **check 3:** snapshot create and restore, and the VMGenID probe
     (`go test -tags e2e -run 'Spike|Restore' ./test/e2e`).

   If `/dev/kvm` is denied right after the VM was first set up, the spike
   restarts the VM once and says so. Lima reuses one SSH connection, which
   still has your groups from before the setup added you to group `kvm`;
   a restart opens a new one. By hand: `limactl stop microvm && limactl
   start microvm`.

7. **Send the results back.** The last lines name the results file, in
   `spike-results/` (git ignores it). It holds the result, the commit,
   the macOS, chip, Lima, VM kernel and Firecracker versions, and every
   step's time. Copy it and paste it back:

   ```sh
   pbcopy < spike-results/spike-<time>.txt
   ```

   The full output is in the `.log` file beside it, if it is asked for.

The VM stays afterwards, so a second run is quick. To run one command in
it, in the repository there and with the pinned Go on the PATH:

```sh
scripts/macos/vm.sh go version
scripts/macos/vm.sh make boot
```

To remove everything the spike made (the VM and its disk, under `~/.lima`):

```sh
limactl delete --force microvm
```

## After the spike

The rest of the Mac support is built only if the spike passes. Then
`scripts/macos/setup.sh` (already here: the same Mac checks, then it
prepares the VM and runs `make firecracker build guest snapshots` in it)
leads to a checklist: `scripts/macos/vm.sh make e2e`, `… make demo1`, and
the jailer test, `… make e2e-jailer` (sudo inside the VM needs no
password). The spike's result, pass or fail, goes into the build plan.
Once it is known it is also recorded in an ADR (ADR-0008).
