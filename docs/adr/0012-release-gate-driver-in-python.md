# ADR-0012: The release-gate driver is Python, outside the daemon

- **Status:** Accepted
- **Date:** 2026-12-16 (week 4e, a scope change requested by the user)
- **Amends:** [ADR-0001](0001-go-for-all-components.md) (Go for all components), which says "Python stays for the escape tests and the benchmark scripts"

## Context

The user's [development plan](../development-plan.md) asks for a five-minute demonstration, "a local security review before software ships": a billing script is run in a fresh microVM, a driver on the host compares the observed total and output with fixed rules, and the developer gets a decision (ELIGIBLE, BLOCK or REVIEW), a redacted report, a comparison page for a non-technical audience and a simulated release step.

The driver runs on the presenter's Mac, next to Lima, where the sandbox itself is inside the Linux VM ([ADR-0008](0008-macos-apple-silicon-through-lima.md)). It talks to the sandbox only through the existing MCP server (`sandboxctl mcp`, [ADR-0009](0009-agent-integration.md)), started by `scripts/macos/mcp.sh` on the Mac and by `bin/sandboxctl mcp --autostart` on Linux. The user's plan names it `research/release_gate.py` and runs it as `python3 research/release_gate.py`.

## Decision

1. **The release-gate driver is a Python program under `research/`**, a host-side demonstration tool. It is never part of `sandboxd`, `sandboxctl`, `sandbox-agent` or the guest image, and nothing in Go imports or starts it.
2. **Standard library only, Python 3.9 or newer.** It must run with the `python3` that macOS ships (3.9) with no build step, no virtual environment and no download. A test parses every file with `ast.parse(feature_version=(3, 9))`, and the unit tests also run in a real Python 3.9.
3. **It is a client of the existing tools only:** `sandbox_info` and `sandbox_run` (command text, `sh -c`, 16 KiB per stream). It needs neither Python in the guest nor file upload; the candidate's exact bytes travel in a quoted heredoc and the guest reports their SHA-256 back.
4. **It never runs candidate content on the host.** The only processes it starts are the MCP server, the optional `claude` (behind `--agent`) and `open` or `xdg-open` on a local file.

**What stays Go:** everything that runs or isolates code (the daemon, the clone lifecycle, the guest agent, the limits, the audit log), the MCP server and its result format, and the demo page. A problem the driver observes in them is fixed in Go, in its own change.

## Consequences

**Good:**
- The demonstration runs on the Mac with nothing to install beyond what the Mac checklist already set up.
- The decision rules are pure functions over parsed evidence and are tested offline, without a VM, Lima or a model account.

**Bad:**
- A second language with its own tests (`make review-test`); Go's tooling does not check it.
- The driver parses the MCP tool's text, made for a model, not a structured result. A change to that text yields REVIEW, never a pass; structured daemon results are on the list for after the demonstration.

**Alternatives rejected:**
- *A Go subcommand (`sandboxctl review`):* a new feature in the shipped tools for a two-week demonstration, against the freeze; on the Mac it would need a macOS build of `sandboxctl` or run inside the VM, away from the presenter's files and browser.
- *A shell script:* the strict parsing, the digests and the report schema are hard to get right and to test in bash 3.2.
