# ADR-0009: Letting an AI agent run its code in the sandbox

- **Status:** Accepted (PR 1: the shared core and the MCP front end); decisions 2 and 4 amended by [ADR-0010](0010-files-into-and-out-of-a-run.md) (2026-12-14): files into and out of a run, and a larger MCP line limit
- **Date:** 2026-12-09 (week 4c, a scope change after the freeze)
- **Amends:** [ADR-0002](0002-grpc-for-apis.md) (gRPC for the APIs): a fourth interface, an MCP client ↔ `sandboxctl mcp`, is JSON-RPC over stdio

## Context

The project runs untrusted code, and the most common source of untrusted code today is an AI agent that writes a program and then wants to run it. The user asked to show their instructor exactly that: "our AI agent works in the sandbox". The demo is presented from the MacBook, where the sandbox runs in the Lima VM ([ADR-0008](0008-macos-apple-silicon-through-lima.md)).

An agent's client (Claude Code, for example) runs tools through MCP, the Model Context Protocol: it starts a server as a subprocess and talks JSON-RPC 2.0 with it over stdin and stdout. The agent is a new kind of caller: what it sends is written by a model that may have read hostile text (prompt injection), and what it reads back is the output of code it does not control.

## Decision

1. **A shared core, then thin front ends.** `internal/sandboxrun` runs one command through the daemon's existing `Run` call and returns the daemon's own verdict (outcome, exit code only when exited, timings, mode), with the first 16 KiB of each stream; `internal/agenttool` is the one tool, `sandbox_run`, with its schema, its description and the formatting of results; `internal/textsafe` (moved out of `internal/ui`) cleans every text both of them show. Front ends only translate. PR 1 has one: `sandboxctl mcp`. A built-in agent (`sandboxctl ask`, with an API key) is the second PR.
2. **One tool, narrow on purpose.** `sandbox_run` takes `command` (run as `sh -c` in `/work`; *bash -c since the [ADR-0004 amendment](0004-alpine-guest-rootfs.md#amendment-2026-12-13-python-3-and-bash-through-a-lockfile) of 2026-12-13, which adds Python 3 and bash to the guest*), `stdin`, `timeout_seconds` (1 to 120, default 30) and `size_class`; the schema has `additionalProperties: false` and every limit is checked before anything runs. Not exposed: environment variables, argv form, the output cap, file upload (heredocs in the command write files). *(Amended by ADR-0010: the tool also takes `files`, text files written under `/work` before the command, and `outputs`, paths read back after it.)* `sandbox_info` is read-only. The description tells the model the true environment, and never claims more isolation than the daemon's mode gives.
3. **Both directions are untrusted.** The model's input is validated and refused (as a tool error), never repaired. The guest's output goes back as data: after a header that carries only the host's verdict, each stream is cleaned (control characters, escape sequences, bidirectional overrides, invalid UTF-8), capped and fenced by markers with a fresh random tag per result, so a program cannot fake the end of its output or the verdict.
4. **The MCP server is hand-rolled** on the standard library (no new Go modules): newline-delimited JSON-RPC 2.0, protocol versions 2025-06-18, 2025-03-26 and 2024-11-05. Stdout carries only JSON-RPC, written under one lock; logs go to stderr. Stdin is read with a size-bounded line reader (1 MiB; a longer message is skipped and answered, and serving goes on). *(Amended by ADR-0010: the limit is derived from the largest valid input at the worst JSON escaping, about 3.8 MiB.)* The read loop never waits for a run: each `tools/call` has its own goroutine, at most two run at once and a third gets an immediate "busy" result; `notifications/cancelled` cancels the run, and the end of stdin cancels all of them.
5. **A self-reported label, never an identity.** `RunRequest.client` (additive) is at most 64 bytes of printable ASCII, refused otherwise. The audit log records it as `client_claimed` next to `caller_uid`; `sandboxctl ps` and the page show it only after the real UID: `uid 1000 · via "mcp:claude-code" (claimed)`. `sandboxctl run` sends `cli`, the page `ui`, the MCP server `mcp:<clientInfo.name>` reduced to `[A-Za-z0-9._:-]`. SO_PEERCRED stays the authority.
6. **`--autostart`, and one daemon for the agent and the page.** `sandboxctl mcp --autostart` starts a rootless `sandboxd` if none answers, and stops only a daemon it started. The demo page uses a daemon that already answers on its socket and never stops one it did not start, so the page shows the agent's runs live whichever was started first.
7. **On the Mac, `scripts/macos/mcp.sh`** is the server command: it execs `ssh -T` with Lima's own `ssh.config` into the VM and runs `sandboxctl mcp --autostart` there on the demo page's socket. No TTY, nothing but the session on stdout.

## Consequences

**Good:**
- The agent's code runs in a fresh microVM per command, with no network and nothing kept; every run is in `sandboxctl ps`, the page and the hash-chained audit log, labelled with the tool that started it.
- The front ends share one tested core, so the second front end is a small addition.
- Nothing new runs with privileges; the daemon's limits and audit log apply unchanged.

**Bad:**
- The client's own tools (Claude Code's Bash and file tools) are outside our control: an agent with them can still run code on the host. [docs/agents.md](../agents.md) says how to deny them; the server cannot.
- Rootless mode, which `--autostart` and the Mac wrapper start, is for code you would run as yourself: a VMM escape reaches the user's files (threat model T9, T14).
- A third hand-rolled protocol implementation to maintain; checked by unit tests and `make e2e`, not by a conformance suite.
- The Mac wrapper's `--check` passes on the user's Mac after fixing a bash 3.2 bug it found there; a real Claude Code session has not been run by the builder.

**Alternatives rejected:**
- *An MCP SDK for Go:* a new module for a protocol this small.
- *Exposing argv, env and file upload:* more surface for prompt injection to use, for little gain over a shell command with heredocs. *(File upload was reconsidered in ADR-0010: with Python in the guest, data in files and reports back are the work itself; names and sizes are bounded and checked at every layer.)*
- *Trusting the client's name as identity:* any local program can claim any name.
- *An HTTP transport for MCP:* a new network listener; stdio needs none.
