#!/bin/bash
# demo-ui.sh: the live demo page on a Mac. The page (scripts/demo-ui.sh,
# sandboxctl ui) runs inside the Linux VM, rootless unless --jailer, and
# Lima forwards the VM's 127.0.0.1:8090 to this Mac's 127.0.0.1:8090, so
# the address it prints opens in a browser on the Mac. Run it on the Mac:
#
#   scripts/macos/demo-ui.sh                  start the page in the VM and show its output
#   scripts/macos/demo-ui.sh --open           the same, and open the address in the browser
#   scripts/macos/demo-ui.sh --stop           stop a page that still runs in the VM
#   scripts/macos/demo-ui.sh --jailer         jailer mode in the VM (sudo there needs no password)
#   scripts/macos/demo-ui.sh --record FILE    also record the session into FILE, in the VM's repository
#   scripts/macos/demo-ui.sh --vm NAME        another Lima VM name (default microvm)
#   scripts/macos/demo-ui.sh --check          only check this Mac (chip, macOS, Lima)
#
# Ctrl-C, or closing the Terminal window, stops the page, then the daemon,
# and every clone is destroyed, as with make demo-ui on Linux. The daemon
# listens on ~/.microvm-ui/sandboxd.sock in the VM, the socket the agent's
# MCP server (scripts/macos/mcp.sh) uses too, so the page shows the
# agent's runs. If the agent started that daemon first, the page uses it
# and leaves it running: the agent's session stops it when it ends. If the stop
# does not happen (the Mac sleeps, the shell is killed), --stop does it
# later: the page keeps running in the VM until then. The page's
# address carries its token once; the page then sets a cookie and sends
# the browser on to / (ADR-0007). Only 127.0.0.1:8090 is forwarded
# (contrib/lima/microvm.yaml), so the page always listens there.
#
# Needs the VM prepared by scripts/macos/setup.sh. It runs on macOS's own
# /bin/bash 3.2 with the BSD tools: no bash 4 features, no GNU-only options.
set -euo pipefail

usage() {
  sed -n '2,28p' "$0" | sed 's/^# \{0,1\}//'
}

VM="${MICROVM_VM:-microvm}"
ACTION="start"
OPEN=0
MODE="rootless mode"
PASS=() # passed on to scripts/demo-ui.sh in the VM
while [[ $# -gt 0 ]]; do
  case "$1" in
    --vm) VM="${2:?--vm needs a Lima VM name}"; shift 2 ;;
    --stop) ACTION="stop"; shift ;;
    --check) ACTION="check"; shift ;;
    --open) OPEN=1; shift ;;
    --jailer) PASS+=(--jailer); MODE="jailer mode"; shift ;;
    --record) PASS+=(--record "${2:?--record needs a file name}"); shift 2 ;;
    -h | --help) usage; exit 0 ;;
    *) echo "unknown option: $1" >&2; usage >&2; exit 2 ;;
  esac
done
export MICROVM_VM="${VM}" # for vm.sh

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
TEMPLATE="${REPO_ROOT}/contrib/lima/microvm.yaml"
VM_SH="${REPO_ROOT}/scripts/macos/vm.sh"
PORT=8090 # the one port the Lima template forwards
say() {
  printf '%s\n' "$*"
}
# shellcheck source=lib.sh
. "${REPO_ROOT}/scripts/macos/lib.sh"

if [[ "${ACTION}" == "check" ]]; then
  if mac_checks; then
    say "PASS: this Mac can show the live page (after scripts/macos/setup.sh)"
    exit 0
  fi
  say "FAIL: this Mac cannot run MicroVM yet (see above)"
  exit 1
fi

command -v limactl >/dev/null 2>&1 || {
  echo "error: Lima is not installed. Install it with: brew install lima" >&2
  exit 1
}

# These run in the VM, in its repository (through vm.sh), where the page's
# files live in guest/out/ (git ignores it). Single quotes: nothing in them
# is expanded on the Mac.
#
# IN_VM_START [ARG...]: start scripts/demo-ui.sh in its own session, so it
# does not end with this Mac's SSH connection, and print its PID. Its
# socket is in a private folder in the VM user's home rather than in
# $XDG_RUNTIME_DIR, which the VM may remove when its last login ends.
# shellcheck disable=SC2016
IN_VM_START='set -euo pipefail
pidfile=guest/out/demo-ui-mac.pid log=guest/out/demo-ui-mac.log
mkdir -p guest/out
pid="$(cat "${pidfile}" 2>/dev/null || true)"
if [ -n "${pid}" ] && ps -o args= -p "${pid}" 2>/dev/null | grep -q "scripts/demo-ui.sh"; then
  echo "the page already runs in the VM (pid ${pid}); stop it with scripts/macos/demo-ui.sh --stop" >&2
  exit 3
fi
rm -f "${pidfile}"
[ -x scripts/demo-ui.sh ] || {
  echo "the VM'"'"'s repository has no scripts/demo-ui.sh: update it with scripts/macos/setup.sh" >&2
  exit 1
}
export SANDBOXD_SOCKET="${HOME}/.microvm-ui/sandboxd.sock"
: > "${log}"
setsid /bin/bash -c '"'"'echo $$ > "$1"; shift; exec scripts/demo-ui.sh "$@"'"'"' demo-ui "${pidfile}" \
  --listen 127.0.0.1:8090 "$@" < /dev/null >> "${log}" 2>&1 &
for _ in $(seq 50); do
  [ -s "${pidfile}" ] && break
  sleep 0.1
done
cat "${pidfile}"'

# IN_VM_FOLLOW PID: print the page's output as it comes, until it ends.
# shellcheck disable=SC2016
IN_VM_FOLLOW='exec tail -n +1 --pid="$1" -f guest/out/demo-ui-mac.log'

# IN_VM_STOP: stop the page as Ctrl-C does on Linux: SIGINT to its whole
# process group (the script, the page and the rootless daemon); the script
# then stops the daemon (with sudo in jailer mode) and waits for it.
# shellcheck disable=SC2016
IN_VM_STOP='pidfile=guest/out/demo-ui-mac.pid
pid="$(cat "${pidfile}" 2>/dev/null || true)"
# The PID must still be the page'"'"'s script, not a later process that got it.
if [ -z "${pid}" ] || ! ps -o args= -p "${pid}" 2>/dev/null | grep -q "scripts/demo-ui.sh"; then
  rm -f "${pidfile}"
  echo "the page does not run in the VM"
  exit 0
fi
kill -INT -- "-${pid}" 2>/dev/null || kill -INT "${pid}"
# The daemon takes at most 10 s to stop (daemon.ShutdownTimeout).
for _ in $(seq 200); do
  kill -0 "${pid}" 2>/dev/null || break
  sleep 0.1
done
if kill -0 "${pid}" 2>/dev/null; then
  echo "the page (pid ${pid}) did not stop within 20 s; in the VM: kill -TERM -- -${pid}" >&2
  exit 1
fi
rm -f "${pidfile}"
tail -n 3 guest/out/demo-ui-mac.log
echo "the page stopped in the VM, and its daemon if the page had started it"'

stop_in_vm() {
  "${VM_SH}" /bin/bash -c "${IN_VM_STOP}" stop </dev/null
}

case "$(vm_status)" in
  Running) ;;
  Stopped)
    if [[ "${ACTION}" == "stop" ]]; then
      say "The Lima VM ${VM} is stopped, so the page does not run."
      exit 0
    fi
    say "Starting the Lima VM ${VM}."
    limactl start --tty=false "${VM}" </dev/null
    ;;
  "")
    say "There is no Lima VM ${VM} yet. Prepare it first: scripts/macos/setup.sh" >&2
    exit 1
    ;;
  *)
    say "The Lima VM ${VM} is $(vm_status): see limactl list." >&2
    exit 1
    ;;
esac

if [[ "${ACTION}" == "stop" ]]; then
  stop_in_vm
  exit $?
fi

# Something on the Mac already on 127.0.0.1:8090 (a page started before,
# or another program) would keep Lima from forwarding the port.
if command -v lsof >/dev/null 2>&1 && lsof -nP -iTCP:"${PORT}" -sTCP:LISTEN >/dev/null 2>&1; then
  say "Port ${PORT} on this Mac is in use already:" >&2
  lsof -nP -iTCP:"${PORT}" -sTCP:LISTEN >&2 || true
  say "If it is a page started before: scripts/macos/demo-ui.sh --stop. Otherwise stop that program first." >&2
  exit 1
fi

# The stop step runs on every way out once this point is reached: normal
# end, Ctrl-C (also during the start, which takes a few seconds), TERM, and
# HUP (the Terminal window closed). It must not depend on writing anywhere:
# after the window closes, every write fails.
STOPPED=0
cleanup() {
  set +e # no failed write may abort the stop step
  trap '' INT TERM HUP PIPE # a second signal must not interrupt it either
  if ((STOPPED == 0)); then
    STOPPED=1
    say "" || true
    say "==> Stopping the page in the VM" || true
    stop_in_vm || say "Stop it by hand: scripts/macos/demo-ui.sh --stop" >&2 || true
  fi
}
trap cleanup EXIT
trap 'exit 130' INT TERM HUP

say "==> The live demo page, in the Linux VM ${VM} (${MODE})"
say "    The first start builds the programs and snapshots in the VM; that takes a while."
status=0
PID="$("${VM_SH}" /bin/bash -c "${IN_VM_START}" start ${PASS[@]+"${PASS[@]}"} </dev/null)" || status=$?
if [[ "${status}" -eq 3 ]]; then
  # A page that was started before runs already: it is not ours to stop.
  STOPPED=1
  exit 1
fi
if [[ "${status}" -ne 0 || -z "${PID}" ]]; then
  say "FAIL: the page did not start in the VM (see above)" >&2
  exit 1
fi

# Follow the page's output. When its address appears, say that it opens on
# this Mac too (Lima forwards the port); the address and its token are the
# page's own, unchanged.
"${VM_SH}" /bin/bash -c "${IN_VM_FOLLOW}" follow "${PID}" </dev/null | while IFS= read -r line; do
  printf '%s\n' "${line}"
  case "${line}" in
    *"http://127.0.0.1:${PORT}/?token="*)
      url="${line#"${line%%http://*}"}"
      url="${url%%[[:space:]]*}"
      say ""
      say "==> On this Mac, open: ${url}"
      say "    (Lima forwards the VM's 127.0.0.1:${PORT} to this Mac's 127.0.0.1:${PORT}."
      say "    The token is in the address once; the page then moves to / and keeps a cookie.)"
      say "    Ctrl-C here stops the page in the VM, and the daemon if the page started it."
      say ""
      if ((OPEN)); then
        open "${url}" || true
      fi
      ;;
  esac
done
