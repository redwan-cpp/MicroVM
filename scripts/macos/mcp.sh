#!/bin/bash
# mcp.sh: the sandbox's MCP server for an AI agent on a Mac (Claude Code).
# The agent's client starts this script as its MCP server command; the
# server itself, `bin/sandboxctl mcp --autostart`, runs inside the Mac's
# Linux VM, reached over Lima's own SSH configuration. Its stdin and stdout
# are the MCP session (JSON-RPC, one message per line); everything else
# goes to stderr. docs/agents.md says how to connect Claude Code:
#
#   claude mcp add --scope user microvm -- /path/to/MicroVM/scripts/macos/mcp.sh
#
#   scripts/macos/mcp.sh               serve one MCP session (what the client runs)
#   scripts/macos/mcp.sh --check       check the pieces and print PASS or FAIL for each
#   scripts/macos/mcp.sh --vm NAME     another Lima VM name (default microvm)
#
# It uses the same daemon socket in the VM as scripts/macos/demo-ui.sh
# (~/.microvm-ui/sandboxd.sock), so the demo page shows the agent's runs.
# Start order does not matter: with the page running, the agent uses its
# daemon; without it, the server starts one (--autostart) that the page
# then uses too, and stops it when the agent's session ends.
#
# It runs on macOS's own /bin/bash 3.2 with the BSD tools: no bash 4
# features, no GNU-only options.
set -euo pipefail

# An app that starts this script (the Claude desktop app, from the Dock,
# say) may have only the system PATH, without Homebrew's folders, where
# limactl lives. They are added at the end, so they matter only when
# nothing before them has the command.
PATH="${PATH}:/opt/homebrew/bin:/usr/local/bin"
export PATH

usage() {
  sed -n '2,22p' "$0" | sed 's/^# \{0,1\}//'
}

VM="${MICROVM_VM:-microvm}"
ACTION="serve"
while [[ $# -gt 0 ]]; do
  case "$1" in
    --vm) VM="${2:?--vm needs a Lima VM name}"; shift 2 ;;
    --check) ACTION="check"; shift ;;
    -h | --help) usage >&2; exit 0 ;;
    *) echo "mcp.sh: unknown option: $1" >&2; usage >&2; exit 2 ;;
  esac
done

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
TEMPLATE="${REPO_ROOT}/contrib/lima/microvm.yaml"
# Never stdout: in a session, stdout is the MCP client's.
say() {
  printf '%s\n' "$*" >&2
}
# shellcheck source=lib.sh
. "${REPO_ROOT}/scripts/macos/lib.sh"

# Lima writes an SSH configuration for each VM, with the host alias
# lima-<name> (https://lima-vm.io/docs/usage/ssh/).
LIMA_DIR="${LIMA_HOME:-${HOME}/.lima}"
SSH_CONFIG="${LIMA_DIR}/${VM}/ssh.config"
SSH_HOST="lima-${VM}"

# The server's command line in the VM, run by the VM user's shell. Single
# quotes: nothing in it is expanded on the Mac. MCP_ARGS is "mcp
# --autostart --socket ..." for a session, or "--check" for the checks'
# version probe. The PATH is vm.sh's.
# shellcheck disable=SC2016
IN_VM='repo="${HOME}/MicroVM"
cd "${repo}" 2>/dev/null || { echo "mcp.sh: there is no ${repo} in the VM; run scripts/macos/setup.sh on the Mac" >&2; exit 1; }
[ -x bin/sandboxctl ] && [ -x bin/sandboxd ] || { echo "mcp.sh: the VM has no bin/sandboxctl; on the Mac run: scripts/macos/vm.sh make build snapshots" >&2; exit 1; }
export PATH="${HOME}/.local/go/bin:${HOME}/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
exec bin/sandboxctl mcp --autostart --socket "${HOME}/.microvm-ui/sandboxd.sock"'

# What --check shows when the daemon did not answer: which sandboxd
# processes run in the VM, then the end of the log of the daemon that
# --autostart starts (it is in the state folder in the VM, not on this
# Mac). The log comes last, so its last line is the newest event.
# shellcheck disable=SC2016
IN_VM_LOG='echo "sandboxd processes in the VM:"
pgrep -a sandboxd 2>&1 || echo "(none)"
log="${MICROVM_STATE_DIR:-${HOME}/MicroVM/guest/out/state}/sandboxd-autostart.log"
echo "the daemon log in the VM, ${log} (last 25 lines, the newest last):"
tail -n 25 "${log}" 2>&1 || true'

# vm_ssh ARG...: ssh into the VM without a TTY, never asking anything.
vm_ssh() {
  ssh -T -F "${SSH_CONFIG}" -o BatchMode=yes -o LogLevel=ERROR -o ConnectTimeout=10 "${SSH_HOST}" "$@"
}

# vm_ready: the VM exists and runs (it is started if it is stopped; all
# of that output goes to stderr). Status 1 with a message if not.
vm_ready() {
  if ! command -v limactl >/dev/null 2>&1; then
    say "mcp.sh: Lima is not installed. Install it with: brew install lima"
    return 1
  fi
  case "$(vm_status)" in
    Running) ;;
    Stopped)
      say "mcp.sh: starting the Lima VM ${VM} (this takes a little while)"
      limactl start --tty=false "${VM}" </dev/null >&2 || {
        say "mcp.sh: the Lima VM ${VM} did not start (see above)"
        return 1
      }
      ;;
    "")
      say "mcp.sh: there is no Lima VM ${VM}; prepare it with scripts/macos/setup.sh"
      return 1
      ;;
    *)
      say "mcp.sh: the Lima VM ${VM} is $(vm_status); see limactl list"
      return 1
      ;;
  esac
  if [[ ! -f "${SSH_CONFIG}" ]]; then
    say "mcp.sh: Lima's SSH configuration ${SSH_CONFIG} is missing"
    return 1
  fi
}

if [[ "${ACTION}" == "serve" ]]; then
  vm_ready || exit 1
  # exec: this script ends here; ssh carries stdin and stdout to the
  # server in the VM, and its exit status is the session's.
  exec ssh -T -F "${SSH_CONFIG}" -o BatchMode=yes -o LogLevel=ERROR -o ConnectTimeout=10 "${SSH_HOST}" "${IN_VM}"
fi

# --check: each piece, one line each, PASS or FAIL. Nothing is changed
# except that a stopped VM is started.
FAILED=0
pass() { printf 'PASS: %s\n' "$*"; }
fail() {
  printf 'FAIL: %s\n' "$*"
  FAILED=1
}
finish() {
  if [[ "${FAILED}" -eq 0 ]]; then
    printf 'PASS: everything; connect the agent as docs/agents.md says\n'
    exit 0
  fi
  printf 'FAIL: see above\n'
  exit 1
}

if command -v limactl >/dev/null 2>&1; then
  pass "limactl is installed ($(limactl --version 2>/dev/null | awk '{print $NF}'))"
else
  fail "limactl is not installed (brew install lima)"
  finish
fi
if vm_ready 2>/dev/null; then
  pass "the Lima VM ${VM} runs; its SSH configuration is ${SSH_CONFIG}"
else
  vm_ready || true
  fail "the Lima VM ${VM} is not ready (see the message above)"
  finish
fi
if out="$(vm_ssh 'echo ok' </dev/null 2>&1)" && [[ "${out}" == "ok" ]]; then
  pass "ssh -T -F ${SSH_CONFIG} ${SSH_HOST} works, without a TTY, and prints nothing extra"
else
  fail "ssh to ${SSH_HOST} failed or printed more than asked: ${out}"
  finish
fi

# One session: initialize, then tools/list. The server must answer both
# on stdout with JSON-RPC lines only, and list the two tools. Closing its
# stdin ends it (and stops a daemon it started).
REQUESTS='{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"mcp.sh-check","version":"1"}}}
{"jsonrpc":"2.0","method":"notifications/initialized"}
{"jsonrpc":"2.0","id":2,"method":"tools/list"}'
ERRLOG="$(mktemp "${TMPDIR:-/tmp}/microvm-mcp-check.XXXXXX")"
DONE="${ERRLOG}.done"
REPLYFILE="${ERRLOG}.out"
trap 'rm -f "${ERRLOG}" "${DONE}" "${REPLYFILE}"' EXIT
# The session's output goes to a file and is read from there. macOS's
# bash 3.2 cannot parse a `case` inside $( ... ): the pattern's closing
# parenthesis ends the substitution, and it fails only when that line
# runs, so `bash -n` on a newer bash never shows it. So there is no `case`
# in a substitution here, and no pipe whose reader may stop early (with
# pipefail, the writer's SIGPIPE would count as a failure).
#
# The server may need a while to start a daemon (it hashes the snapshot
# store first), so its stdin stays open until the second answer is in or
# its output has ended, at most 90 s.
{ printf '%s\n' "${REQUESTS}"; for _ in $(seq 900); do [[ -s "${DONE}" ]] && break; sleep 0.1; done; } |
  vm_ssh "${IN_VM}" 2>"${ERRLOG}" |
  {
    while IFS= read -r line; do
      printf '%s\n' "${line}"
      if [[ "${line}" == *'"id":2'* ]]; then echo x >"${DONE}"; fi
    done
    echo x >"${DONE}"
  } >"${REPLYFILE}" || true
lines="$(grep -c . "${REPLYFILE}" || true)"
nonjson="$(grep -v '^{"jsonrpc":"2.0",' "${REPLYFILE}" | grep -c . || true)"
tools_line="$(grep '"id":2' "${REPLYFILE}" || true)"
if [[ "${lines}" -eq 2 && "${nonjson}" -eq 0 ]] && grep -q '"id":1,"result":{.*"protocolVersion":"2025-06-18"' "${REPLYFILE}"; then
  pass "sandboxctl mcp answers initialize (stdout carries JSON-RPC only)"
else
  fail "sandboxctl mcp did not answer initialize cleanly; stdout was:"
  sed 's/^/    /' "${REPLYFILE}"
  say "  its stderr:"
  sed 's/^/    /' "${ERRLOG}" >&2
fi
if [[ "${tools_line}" == *'"name":"sandbox_run"'* && "${tools_line}" == *'"name":"sandbox_info"'* ]]; then
  pass "tools/list offers sandbox_run and sandbox_info"
else
  fail "tools/list did not offer sandbox_run and sandbox_info"
fi
mode="$(printf '%s\n' "${tools_line}" | grep -o 'this sandbox runs in [a-z]* mode' | head -n 1 || true)"
if [[ -n "${mode}" ]]; then
  pass "the daemon answered: ${mode}"
else
  fail "the daemon did not answer (the server's stderr, then the daemon's own log from the VM):"
  sed 's/^/    /' "${ERRLOG}" >&2
  vmlog="$(vm_ssh "${IN_VM_LOG}" </dev/null 2>&1 || true)"
  printf '%s\n' "${vmlog}" | sed 's/^/    /' >&2
  # The daemon's newest log line says why it stopped, for the two causes
  # seen so far.
  lastline="${vmlog##*$'\n'}"
  if [[ "${lastline}" == *"another sandboxd already uses the state folder"* ]]; then
    say "  Why: a sandboxd that this script did not start holds the state folder (see the process list"
    say "  above), and it listens on another socket than the agent and the demo page use, so neither"
    say "  can start its own. Stop it, then run the check again:"
    say "      scripts/macos/vm.sh pkill -x sandboxd"
    say "  (a demo page's own daemon: scripts/macos/demo-ui.sh --stop)"
  elif [[ "${lastline}" == *"no snapshots in"* ]]; then
    say "  Why: the VM has no snapshots yet. Build them (a few minutes), then run the check again:"
    say "      scripts/macos/vm.sh make snapshots"
  fi
fi
finish
