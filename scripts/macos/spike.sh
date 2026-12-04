#!/bin/bash
# spike.sh: the Mac feasibility spike (step B0 of the macOS plan). Run it
# on an Apple Silicon Mac (M3 or newer, macOS 15 or newer). It answers,
# step by step, whether MicroVM can run there, inside a Linux VM:
#
#   check 1  Does the Linux VM have /dev/kvm (nested virtualization),
#            with 4 KiB memory pages?
#   check 2  Does a Firecracker microVM cold-boot in it (make boot)?
#   check 3  Do snapshot create and restore work (the Spike and Restore
#            end-to-end tests), and does the guest kernel have VMGenID?
#
# Every step prints PASS or FAIL in plain words. The versions (macOS, chip,
# Lima, the VM's kernel, Firecracker), the timings and the VMGenID result
# go into a results file to paste back, in spike-results/ next to this
# repository's README; the full output goes into a .log file beside it.
#
#   scripts/macos/spike.sh                 run it (15-30 minutes the first time)
#   scripts/macos/spike.sh --ref main      test another branch, tag or full commit
#   scripts/macos/spike.sh --vm NAME       use another Lima VM name (default microvm)
#   scripts/macos/spike.sh --check         only check this Mac (chip, macOS, Lima)
#
# What it changes on your Mac: only Lima's VM. It never installs anything on
# macOS (if Lima is missing it says how to get it) and needs no sudo there.
# It creates or starts the Lima VM "microvm" from contrib/lima/microvm.yaml
# (Debian 13 arm64, 4 CPUs, 8 GiB memory, up to 30 GiB disk under ~/.lima,
# none of your folders shared). In the VM it clones this repository from
# GitHub, installs the pinned Go, Firecracker and guest image, and runs the
# checks. Remove it all afterwards with: limactl delete --force microvm
#
# It runs on macOS's own /bin/bash 3.2 with the BSD tools: no bash 4
# features, no GNU-only options.
set -euo pipefail

usage() {
  sed -n '2,28p' "$0" | sed 's/^# \{0,1\}//'
}

REF="macos-apple-silicon" # B0 is not on main yet
VM="${MICROVM_VM:-microvm}"
CHECK_ONLY=0
while [[ $# -gt 0 ]]; do
  case "$1" in
    --ref) REF="${2:?--ref needs a branch, tag or full commit hash}"; shift 2 ;;
    --vm) VM="${2:?--vm needs a Lima VM name}"; shift 2 ;;
    --check) CHECK_ONLY=1; shift ;;
    -h | --help) usage; exit 0 ;;
    *) echo "unknown option: $1" >&2; usage >&2; exit 2 ;;
  esac
done

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
TEMPLATE="${REPO_ROOT}/contrib/lima/microvm.yaml"
VM_SH="${REPO_ROOT}/scripts/macos/vm.sh"
REPO_URL="https://github.com/redwan-cpp/MicroVM.git"
# The first Lima with nestedVirtualization for vz (contrib/lima/microvm.yaml
# says so too, as minimumLimaVersion).
MIN_LIMA="1.0.0"

# ---------------------------------------------------------------------------
# What we learn, for the results file. Everything starts as "not reached".
# ---------------------------------------------------------------------------
STARTED="$(date +%s)"
WHEN="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
MAC_COMMIT="$(git -C "${REPO_ROOT}" rev-parse --short HEAD 2>/dev/null || echo unknown)"
MACOS="not reached" CHIP="not reached" LIMA_VERSION="not reached"
VM_INFO="not reached" VM_COMMIT="not reached" GO_VERSION="not reached"
FC_VERSION="not reached" GUEST_KERNEL="not reached" VMGENID="not reached"
RESTARTED="no"
CHECK1="NOT RUN" CHECK2="NOT RUN" CHECK3="NOT RUN"
STEPS="" # the steps table, one line per step

if ((CHECK_ONLY)); then
  RESULTS_DIR="" LOG="/dev/null" DETAILS="/dev/null" STEP_LOG="$(mktemp "${TMPDIR:-/tmp}/microvm-spike.XXXXXX")"
else
  RESULTS_DIR="${REPO_ROOT}/spike-results"
  mkdir -p "${RESULTS_DIR}"
  STAMP="$(date -u +%Y%m%dT%H%M%SZ)"
  RESULTS="${RESULTS_DIR}/spike-${STAMP}.txt"
  LOG="${RESULTS_DIR}/spike-${STAMP}.log"
  DETAILS="${RESULTS_DIR}/.spike-${STAMP}.details"
  STEP_LOG="${RESULTS_DIR}/.spike-${STAMP}.step"
  : >"${LOG}"
  : >"${DETAILS}"
fi

# say TEXT: print a line and log it.
say() {
  printf '%s\n' "$*" | tee -a "${LOG}"
}

# detail HEADING: start a section of the results file's details; the
# section's lines are appended to ${DETAILS} afterwards.
detail() {
  printf '\n%s\n' "$1" >>"${DETAILS}"
}

# indent FILE: FILE's lines, indented, for the details.
indent() {
  sed 's/^/  /' "$1"
}

# run_step LABEL COMMAND...: run COMMAND, show its output and keep it in
# ${STEP_LOG} (and the log), and time it. Sets STEP_STATUS (its exit
# status) and STEP_SECS. COMMAND never reads from the terminal.
STEP_STATUS=0
STEP_SECS=0
run_step() {
  local label="$1" t0
  shift
  say ""
  say "==> ${label}"
  t0="$(date +%s)"
  set +e
  "$@" </dev/null 2>&1 | tee "${STEP_LOG}"
  STEP_STATUS="${PIPESTATUS[0]}"
  set -e
  STEP_SECS=$(($(date +%s) - t0))
  cat "${STEP_LOG}" >>"${LOG}"
}

# verdict LABEL RESULT [NOTE]: one line of the steps table, for the step
# run_step just ran (its time), printed now and kept for the results file.
verdict() {
  local line
  line="$(printf '  %-44s %-8s %5s s  %s' "$1" "$2" "${STEP_SECS}" "${3:-}")"
  STEPS="${STEPS}${line}
"
  say "${line}"
}

# pass_fail STATUS: PASS for exit status 0, FAIL otherwise.
pass_fail() {
  if [[ "$1" -eq 0 ]]; then echo "PASS"; else echo "FAIL"; fi
}

# write_results: the results file, from whatever is known so far. It runs
# when the script ends, however it ends.
write_results() {
  local status=$? result total
  if ((CHECK_ONLY)); then
    rm -f "${STEP_LOG}"
    return "${status}"
  fi
  total=$(($(date +%s) - STARTED))
  if [[ "${CHECK1}" == "PASS" && "${CHECK2}" == "PASS" && "${CHECK3}" == "PASS" ]]; then
    result="PASS: all three checks passed"
  elif [[ "${CHECK1}" == "FAIL" ]]; then
    result="FAIL at check 1: no usable /dev/kvm in the Linux VM"
  elif [[ "${CHECK2}" == "FAIL" || "${CHECK3}" == "FAIL" ]]; then
    result="FAIL: check 2 ${CHECK2}, check 3 ${CHECK3}"
  else
    result="INCOMPLETE: stopped before the checks finished (exit status ${status}; see the log)"
  fi
  {
    echo "MicroVM Mac spike (B0): results"
    echo "==============================="
    printf '%-16s %s\n' "result:" "${result}"
    printf '%-16s %s\n' "when:" "${WHEN} (${total} s in all)"
    printf '%-16s %s\n' "git ref:" "${REF}"
    printf '%-16s %s\n' "VM commit:" "${VM_COMMIT}"
    printf '%-16s %s\n' "Mac commit:" "${MAC_COMMIT} (this copy of spike.sh)"
    printf '%-16s %s\n' "macOS:" "${MACOS}"
    printf '%-16s %s\n' "chip:" "${CHIP}"
    printf '%-16s %s\n' "Lima:" "${LIMA_VERSION}"
    printf '%-16s %s\n' "Linux VM:" "${VM_INFO}"
    printf '%-16s %s\n' "VM restarted:" "${RESTARTED}"
    printf '%-16s %s\n' "Go:" "${GO_VERSION}"
    printf '%-16s %s\n' "Firecracker:" "${FC_VERSION}"
    printf '%-16s %s\n' "guest kernel:" "${GUEST_KERNEL}"
    printf '%-16s %s\n' "VMGenID:" "${VMGENID}"
    echo
    echo "Steps (result, seconds)"
    printf '%s' "${STEPS}"
    cat "${DETAILS}"
    echo
    echo "Full log: ${LOG}"
  } >"${RESULTS}"
  rm -f "${DETAILS}" "${STEP_LOG}"
  echo
  echo "==> ${result}"
  echo "    Results: ${RESULTS}"
  echo "    Copy them with: pbcopy < '${RESULTS}'   (then paste them back)"
  return "${status}"
}
trap write_results EXIT

# version_ge A B: is version A (like 2.3.0, v1.0.0-rc.1) at least B?
version_ge() {
  local a="${1#v}" b="${2#v}" i x y
  a="${a%%[!0-9.]*}"
  b="${b%%[!0-9.]*}"
  for i in 1 2 3; do
    x="$(echo "${a}" | cut -d. -f"${i}")"
    y="$(echo "${b}" | cut -d. -f"${i}")"
    x="${x:-0}" y="${y:-0}"
    if [[ "${x}" -gt "${y}" ]]; then return 0; fi
    if [[ "${x}" -lt "${y}" ]]; then return 1; fi
  done
  return 0
}

# in_vm SCRIPT [ARG...]: run a bash script in the VM, in the VM user's
# home folder (vm.sh is for commands in the repository).
in_vm() {
  local script="$1"
  shift
  limactl shell --workdir / "${VM}" /bin/bash -c "cd && ${script}" spike "$@"
}

# ---------------------------------------------------------------------------
# Step 0: this Mac. Nothing is installed or changed here.
# ---------------------------------------------------------------------------
say "MicroVM Mac spike (B0), $(date)"
say ""
say "==> Checking this Mac"
mac_ok=1
if [[ "$(uname -s)" != "Darwin" ]]; then
  say "FAIL: this is not macOS ($(uname -s)). On Linux, run make e2e instead."
  exit 1
fi
MACOS="$(sw_vers -productVersion) ($(sw_vers -buildVersion))"
CHIP="$(sysctl -n machdep.cpu.brand_string 2>/dev/null || echo unknown) ($(sysctl -n hw.model 2>/dev/null || echo unknown))"
say "  macOS ${MACOS}, ${CHIP}, /bin/bash ${BASH_VERSION}"

# Apple Silicon, M3 or newer, and not an Intel shell under Rosetta.
if [[ "$(sysctl -n hw.optional.arm64 2>/dev/null || echo 0)" != "1" ]]; then
  say "  FAIL: this is not an Apple Silicon Mac; nested virtualization needs an M3 or newer"
  mac_ok=0
elif [[ "$(uname -m)" != "arm64" ]]; then
  say "  FAIL: this shell runs as $(uname -m) (Rosetta); open a Terminal that runs natively"
  mac_ok=0
else
  brand="$(sysctl -n machdep.cpu.brand_string 2>/dev/null || true)"
  generation=""
  case "${brand}" in
    "Apple M"[0-9]*)
      generation="${brand#Apple M}"
      generation="${generation%%[!0-9]*}"
      ;;
  esac
  if [[ -z "${generation}" ]]; then
    say "  FAIL: cannot tell the chip generation from '${brand}'; this needs an Apple M3 or newer"
    mac_ok=0
  elif [[ "${generation}" -lt 3 ]]; then
    say "  FAIL: an M${generation} has no nested virtualization; it needs an Apple M3 or newer"
    mac_ok=0
  else
    say "  PASS: Apple M${generation} (M3 or newer)"
  fi
fi

macos_major="$(sw_vers -productVersion | cut -d. -f1)"
if [[ "${macos_major}" -lt 15 ]]; then
  say "  FAIL: macOS ${macos_major} is too old: nested virtualization needs macOS 15 or newer"
  mac_ok=0
else
  say "  PASS: macOS ${macos_major} (15 or newer)"
fi

if ! command -v limactl >/dev/null 2>&1; then
  LIMA_VERSION="not installed"
  say "  FAIL: Lima is not installed. Install it with Homebrew, then run this again:"
  say ""
  say "      brew install lima"
  say ""
  say "  (No Homebrew yet? See https://brew.sh. This script never installs anything itself.)"
  mac_ok=0
else
  LIMA_VERSION="$(limactl --version 2>/dev/null | awk '{print $NF}')"
  if [[ ! "${LIMA_VERSION#v}" =~ ^[0-9]+\.[0-9]+ ]]; then
    say "  NOTE: cannot read Lima's version ('${LIMA_VERSION}'); limactl validate will check it"
  elif version_ge "${LIMA_VERSION}" "${MIN_LIMA}"; then
    say "  PASS: Lima ${LIMA_VERSION} (${MIN_LIMA} or newer)"
  else
    say "  FAIL: Lima ${LIMA_VERSION} is too old: nestedVirtualization needs ${MIN_LIMA} or newer (brew upgrade lima)"
    mac_ok=0
  fi
fi

STEP_SECS=0
if ((!mac_ok)); then
  verdict "this Mac (M3+, macOS 15+, Lima ${MIN_LIMA}+)" "FAIL"
  exit 1
fi
verdict "this Mac (M3+, macOS 15+, Lima ${MIN_LIMA}+)" "PASS"
if ((CHECK_ONLY)); then
  say "This Mac can run the spike: scripts/macos/spike.sh"
  exit 0
fi

# ---------------------------------------------------------------------------
# Step 1: the Linux VM, created from the template or started.
# ---------------------------------------------------------------------------
vm_status() {
  limactl list --format '{{.Name}} {{.Status}}' 2>/dev/null | awk -v name="${VM}" '$1 == name {print $2}'
}

vm_up() {
  limactl validate "${TEMPLATE}" || return 1
  case "$(vm_status)" in
    "")
      echo "Creating the Lima VM ${VM} from ${TEMPLATE}."
      echo "The first start downloads Debian 13 (about 340 MB) and takes a few minutes."
      limactl start --name="${VM}" --tty=false "${TEMPLATE}"
      ;;
    Running)
      echo "The Lima VM ${VM} is already running; it is used as it is."
      echo "(To start from scratch: limactl delete --force ${VM})"
      ;;
    Stopped)
      echo "Starting the existing Lima VM ${VM}."
      limactl start --tty=false "${VM}"
      ;;
    *)
      echo "The Lima VM ${VM} is $(vm_status): see limactl list. To start from scratch: limactl delete --force ${VM}"
      return 1
      ;;
  esac
}
run_step "Step 1: the Linux VM (Lima, vz, nested virtualization)" vm_up
if [[ "${STEP_STATUS}" -ne 0 ]]; then
  verdict "Linux VM created or started" "FAIL"
  detail "Linux VM (end of the output)"
  tail -n 30 "${STEP_LOG}" | sed 's/^/  /' >>"${DETAILS}"
  exit 1
fi
verdict "Linux VM created or started" "PASS"

# What the VM is, as Lima configured it and as it says itself.
# shellcheck disable=SC2016 # expanded in the VM
facts='. /etc/os-release
echo "${PRETTY_NAME}, Debian $(cat /etc/debian_version), kernel $(uname -r), $(uname -m), $(nproc) CPUs, $(awk "/^MemTotal:/ {printf \"%.1f GiB\", \$2 / 1048576}" /proc/meminfo), page size $(getconf PAGESIZE)"'
lima_conf="$(limactl list --format '{{.VMType}}, nestedVirtualization {{.Config.NestedVirtualization}}' "${VM}" 2>/dev/null || echo "unknown Lima config")"
VM_INFO="${VM} (${lima_conf}): $(in_vm "${facts}" </dev/null 2>/dev/null || echo "facts not readable")"
say "  ${VM_INFO}"

# ---------------------------------------------------------------------------
# Step 2: the repository, cloned into the VM's own disk at REF.
# ---------------------------------------------------------------------------
# shellcheck disable=SC2016 # expanded in the VM
clone='set -euo pipefail
ref="$1" url="$2" repo="${HOME}/MicroVM"
if [ ! -d "${repo}/.git" ]; then
  echo "Cloning ${url} into ${repo} (the VM'"'"'s own disk)"
  git clone --quiet "${url}" "${repo}"
fi
cd "${repo}"
git fetch --quiet origin "${ref}"
git checkout --quiet --detach FETCH_HEAD
echo "commit: $(git log -1 --format="%h %cs %s")"'
run_step "Step 2: clone the repository at ${REF} inside the VM" in_vm "${clone}" "${REF}" "${REPO_URL}"
VM_COMMIT="$(sed -n 's/^commit: //p' "${STEP_LOG}" | tail -n 1)"
[[ -n "${VM_COMMIT}" ]] || VM_COMMIT="unknown"
if [[ "${STEP_STATUS}" -ne 0 ]]; then
  verdict "repository cloned at ${REF}" "FAIL"
  detail "Clone (end of the output)"
  tail -n 20 "${STEP_LOG}" | sed 's/^/  /' >>"${DETAILS}"
  exit 1
fi
verdict "repository cloned at ${REF}" "PASS" "${VM_COMMIT%% *}"
if [[ "${MAC_COMMIT}" != "unknown" && "${VM_COMMIT%% *}" != "${MAC_COMMIT}" ]]; then
  say "  NOTE: the VM runs ${VM_COMMIT%% *}, this copy of spike.sh is ${MAC_COMMIT}: if that is not what you meant, git pull here or pass --ref"
fi

# ---------------------------------------------------------------------------
# Step 3: the pinned Go, into ~/.local/go in the VM (SHA-256 checked).
# ---------------------------------------------------------------------------
run_step "Step 3: install the pinned Go in the VM" "${VM_SH}" scripts/linux/install-go.sh
GO_VERSION="$(grep '^go version' "${STEP_LOG}" | tail -n 1 || true)"
[[ -n "${GO_VERSION}" ]] || GO_VERSION="unknown"
if [[ "${STEP_STATUS}" -ne 0 ]]; then
  verdict "Go installed" "FAIL"
  detail "Go (end of the output)"
  tail -n 20 "${STEP_LOG}" | sed 's/^/  /' >>"${DETAILS}"
  exit 1
fi
verdict "Go installed" "PASS" "${GO_VERSION#go version }"

# ---------------------------------------------------------------------------
# Check 1: /dev/kvm in the VM.
# ---------------------------------------------------------------------------
run_step "Check 1: /dev/kvm in the Linux VM (nested virtualization)" "${VM_SH}" scripts/linux/check-kvm.sh
if [[ "${STEP_STATUS}" -eq 3 ]] || grep -q '^kvm access: denied' "${STEP_LOG}"; then
  # Lima keeps one SSH connection open and reuses it for every shell. That
  # connection logged in before provisioning added the user to group kvm,
  # so its shells still have the old groups. A restart opens a new one.
  # (Status 3 is check-kvm.sh's word for exactly that; any other "denied"
  # gets the same one restart, since right after provisioning it is the
  # likely cause.)
  say ""
  say "  /dev/kvm is there but denied, most likely because Lima's reused SSH connection"
  say "  still has your groups from before provisioning added you to group kvm."
  say "  Restarting the VM once (limactl stop, then limactl start)."
  RESTARTED="yes, once: /dev/kvm was denied right after provisioning"
  limactl stop "${VM}" 2>&1 | tee -a "${LOG}"
  limactl start --tty=false "${VM}" </dev/null 2>&1 | tee -a "${LOG}"
  run_step "Check 1 again, after the restart" "${VM_SH}" scripts/linux/check-kvm.sh
fi
CHECK1="$(pass_fail "${STEP_STATUS}")"
verdict "check 1: /dev/kvm, 4 KiB pages" "${CHECK1}"
detail "Check 1: /dev/kvm (${CHECK1})"
indent "${STEP_LOG}" >>"${DETAILS}"

# The VM kernel's own messages about KVM (EL2/VHE, the vGIC, PSCI) say most
# about a failure. Reading them needs root; Lima's user has passwordless
# sudo inside the VM (never on the Mac). -n: never ask for a password.
# shellcheck disable=SC2016
kvm_messages='if log="$(sudo -n dmesg 2>/dev/null)"; then
  printf "%s\n" "${log}" | grep -iE "kvm|vgic|gic|psci|hyp|el2|vhe" | tail -n 40
else
  echo "(not readable: sudo -n dmesg failed)"
fi'
detail "Kernel messages of the Linux VM about KVM (sudo -n dmesg)"
in_vm "${kvm_messages}" </dev/null 2>&1 | sed 's/^/  /' >>"${DETAILS}" || true

if [[ "${CHECK1}" != "PASS" ]]; then
  say "  The other checks need /dev/kvm, so they do not run."
  exit 1
fi

# ---------------------------------------------------------------------------
# Firecracker and the guest image (make firecracker guest), then check 2.
# ---------------------------------------------------------------------------
run_step "Download Firecracker and build the guest image in the VM (make firecracker guest)" \
  "${VM_SH}" make firecracker guest
prep_status="${STEP_STATUS}"
verdict "Firecracker and guest image" "$(pass_fail "${prep_status}")"
FC_VERSION="$("${VM_SH}" third_party/firecracker/firecracker --version </dev/null 2>/dev/null | head -n 1 || true)"
# The kernel's architecture is read from the file itself (an arm64 Image).
GUEST_KERNEL="$("${VM_SH}" cat guest/out/vmlinux.VERSION </dev/null 2>/dev/null || true) ($("${VM_SH}" bash -c '. scripts/lib/arch.sh && microvm_file_arch guest/out/vmlinux' </dev/null 2>&1 || true))"
if [[ "${prep_status}" -ne 0 ]]; then
  detail "make firecracker guest (end of the output)"
  tail -n 30 "${STEP_LOG}" | sed 's/^/  /' >>"${DETAILS}"
  say "  Checks 2 and 3 need Firecracker and the guest image, so they do not run."
  exit 1
fi

run_step "Check 2: cold-boot one microVM (make boot)" "${VM_SH}" make boot
CHECK2="$(pass_fail "${STEP_STATUS}")"
verdict "check 2: cold boot (make boot)" "${CHECK2}" \
  "$(sed -n 's/.*running its first program, \([0-9]* ms\) after InstanceStart.*/first program \1 after InstanceStart/p' "${STEP_LOG}" | head -n 1)"
detail "Check 2: cold boot (${CHECK2})"
grep -E 'running its first program|It lived|kernel |vCPUs|memory |root disk|error|rror:' "${STEP_LOG}" | sed 's/^/  /' >>"${DETAILS}" || true
if [[ "${CHECK2}" != "PASS" ]]; then
  echo "  (end of the output)" >>"${DETAILS}"
  tail -n 30 "${STEP_LOG}" | sed 's/^/  /' >>"${DETAILS}"
fi

# ---------------------------------------------------------------------------
# Check 3: snapshot create and restore. It runs even if check 2 failed: a
# console problem can break make boot while the agent works.
# ---------------------------------------------------------------------------
run_step "Check 3: snapshot create and restore (go test -tags e2e -run 'Spike|Restore')" \
  "${VM_SH}" go test -tags e2e -count=1 -v -run 'Spike|Restore' ./test/e2e
# A skipped test (no KVM, no image) is no pass: both must say PASS.
if [[ "${STEP_STATUS}" -eq 0 ]] &&
  grep -q -- '--- PASS: TestSpikeSnapshotPaths' "${STEP_LOG}" &&
  grep -q -- '--- PASS: TestRestoreFromSnapshot' "${STEP_LOG}"; then
  CHECK3="PASS"
else
  CHECK3="FAIL"
fi
verdict "check 3: snapshot create + restore (e2e)" "${CHECK3}"
bound="$(sed -n 's/.*VMGenID: device bound to the guest.s vmgenid driver: \([a-z]*\).*/\1/p' "${STEP_LOG}" | head -n 1)"
reseeded="$(sed -n 's/.*virtual machine fork": \(clone 1 [a-z]*, clone 2 [a-z]*\).*/\1/p' "${STEP_LOG}" | head -n 1)"
if [[ -n "${bound}${reseeded}" ]]; then
  VMGENID="driver bound to a device: ${bound:-unknown}; guest kernel reseeded on restore: ${reseeded:-unknown}"
else
  VMGENID="unknown (see check 3)"
fi
detail "Check 3: snapshot create and restore (${CHECK3})"
grep -E -- '--- (PASS|FAIL|SKIP)|cold boot|LoadSnapshot|restore [0-9]|VMGenID|virtual machine fork|UUID|relative paths|store opened|^(ok|FAIL|PASS)|panic:' "${STEP_LOG}" |
  sed 's/^/  /' >>"${DETAILS}" || true
if [[ "${CHECK3}" != "PASS" ]]; then
  echo "  (end of the output)" >>"${DETAILS}"
  tail -n 40 "${STEP_LOG}" | sed 's/^/  /' >>"${DETAILS}"
fi

[[ "${CHECK2}" == "PASS" && "${CHECK3}" == "PASS" ]]
