# The release-gate demonstration: rehearsal and limits

The user's [development plan](development-plan.md) asks for "a local security review before software ships": a billing update runs in a fresh microVM, rules on the host compare what it did with what it should do, and the developer gets a decision, a reason and a next action. This page is the rehearsal protocol, what was measured, and what the demonstration does and does not show. The design is in [ADR-0012](adr/0012-release-gate-driver-in-python.md); the threats are [T15](threat-model.md).

> **An unaudited teaching system.** It shows specific behavior during one run. It cannot certify a program as safe.

**Merge order:** this work is on branch `release-gate`, built on `agent-integration` (the MCP server and the fixed Mac wrapper). Merge `agent-integration` first, then `release-gate`.

## What runs where

| Piece | Where | What it is |
|---|---|---|
| `research/billing/{original,debug,fixed,stalled}.sh` | sent to the guest | The four reviewed candidates: POSIX `sh`, a fixed delivery fee of 25, one result line, diagnostics on stderr. `debug` copies a made-up customer reference into a diagnostic. `stalled` sleeps past the one-second deadline |
| `research/release_gate.py` and `research/gate/` | the host (the Mac, or the Linux desktop) | The driver: Python 3.9+, standard library only. It never runs a candidate on the host |
| `bin/sandboxctl mcp --autostart`, or `scripts/macos/mcp.sh` on a Mac | the host, or the Lima VM | The existing MCP server; each candidate runs in a fresh microVM with no network |

The candidate's exact bytes travel in a quoted heredoc. The guest prints `gate-source-sha256=` of the file it received before running it, and the driver requires exactly one such line, equal to the digest it reviewed. **This proves the guest received exactly the reviewed bytes; it does not prove what then ran.** The command text, source included, is in the daemon's run history and audit log (the dashboard's technical view, not the projector); redacting the report does not erase that history.

## Commands

```sh
make review CANDIDATE=debug AMOUNT=75     # one review; CANDIDATE is required: original, debug, fixed, stalled
make review-demo AMOUNT=75                # the walkthrough: all four, with scripted advice
make release CANDIDATE=fixed AMOUNT=75    # review, then the simulated release step (deploys nothing)
make review-page AMOUNT=75                # the comparison page from saved reports, .review/compare-75.html
make review-test                          # the offline tests; MICROVM_LIVE=1 adds the live ones
python3 research/release_gate.py --amount=75 --agent    # the walkthrough with live advice from Claude Code
```

Exit codes of `python3 research/release_gate.py`: **0** ELIGIBLE, **1** BLOCK, **2** REVIEW (also any internal error), **64** usage error, **130** cancelled. Make reports any failed command as its own status 2 (it prints `Error 1`), so automation should call the Python entry point. Decisions go to stdout; progress, the runtime and the report's path go to stderr. Reports are saved as `.review/reports/<time>-<candidate>-<amount>-<run>.json`: a record for people, never an authorization.

## Measured on Linux (2026-12-16 and 2026-12-17)

The Linux x86_64 dev machine with KVM, rootless mode, Firecracker v1.17.0, kernel 6.1.155+, snapshot `20261216T105651Z-21b9f7`, sandboxd `v0.1.0-61-g01fd56f`, through `bin/sandboxctl mcp --autostart` on its own socket. Every run ID below is in the daemon's audit log with `client_claimed` `mcp:release-gate` and the same outcome (`sandboxctl audit verify`: hash chain OK).

### The failure rehearsal (`MICROVM_LIVE=1`, `research/tests/test_live.py`)

| Scenario | Expected | Actual | Run ID |
|---|---|---|---|
| Normal output (`original`) | ELIGIBLE, exit 0 | ELIGIBLE, exit 0, `OK` | r-e88c2a0fa8d97b21 |
| Harmless diagnostics (`fixed`) | ELIGIBLE, exit 0 | ELIGIBLE, exit 0, `OK` | r-14491e91a752bf01 |
| Synthetic disclosure (`debug`) | BLOCK, exit 1, `REFERENCE_DISCLOSED` | BLOCK, exit 1, `REFERENCE_DISCLOSED`; the value in no output, report or page | r-0967d251e344a1cf |
| Timeout (`stalled`) | BLOCK, exit 1, `DEADLINE_EXCEEDED` | BLOCK, exit 1, `DEADLINE_EXCEEDED` | r-dc838815d814f89a |
| Malformed evidence (a forged second hash line in the guest's output) | REVIEW, exit 2, `EVIDENCE_INCOMPLETE` | REVIEW, exit 2, `EVIDENCE_INCOMPLETE` | r-0ba50a49794881d5 |
| Changed candidate in transit (the guest got other bytes than the reviewed ones) | REVIEW, exit 2, `EVIDENCE_INCOMPLETE` | REVIEW, exit 2, `EVIDENCE_INCOMPLETE` | r-298bfc681aa564b8 |
| Changed candidate between review and release (`fixed`, the file changes after the review) | ELIGIBLE, then HOLD, exit 2, `SOURCE_CHANGED` | ELIGIBLE, then HOLD, exit 2, `SOURCE_CHANGED` | r-1d500d50d7b44e5d |
| Release of an unchanged eligible candidate | RELEASE SIMULATED, exit 0 | RELEASE SIMULATED, exit 0 | r-6e35787e97ab919d |
| Sandbox unavailable (a server command that does not exist) | REVIEW, exit 2, `ENVIRONMENT_FAILED`, recovery action, "Previous run" on stderr only | as expected | none |
| Ctrl-C during the stalled run | exit 130, "Cancelled. Nothing was approved.", no report, no process left | as expected; no report was written, but the daemon logged the cancelled run as FAILED ("the caller went away") | r-fd44a3b3251e0913 |

The two changed-candidate cases are simulated by the test (it changes the bytes it sends, or patches the file reader); the production code has no option that does either.

### The presenter's commands (2026-12-17)

| Command | Expected | Actual (Python exit; Make status) | Run ID |
|---|---|---|---|
| `make review CANDIDATE=original AMOUNT=75` | ELIGIBLE | ELIGIBLE; 0; 0 | r-35575252b8458acd |
| `make review CANDIDATE=debug AMOUNT=75` | BLOCK | BLOCK; 1; 2 (`Error 1`) | r-2b00e24c8c4cd1c5 |
| `make review CANDIDATE=fixed AMOUNT=75` | ELIGIBLE | ELIGIBLE; 0; 0 | r-3a4bedbf098477c3 |
| `make review CANDIDATE=stalled AMOUNT=75` | BLOCK | BLOCK; 1; 2 (`Error 1`) | r-239ff624052e549e |
| `make review-demo AMOUNT=75` | original ELIGIBLE, debug BLOCK, scripted advice `use_fixed`, fixed ELIGIBLE, stalled BLOCK; the last one's code | as expected; Make status 2 | r-90e8c6bb57a129d5, r-1eaebd8309edf5d6, r-d182088e34a9638a, r-b59bc3488c40e3bb |
| `make release CANDIDATE=fixed AMOUNT=75` | RELEASE SIMULATED | as expected; 0 | r-c1e91693095c28f3 |
| `make release CANDIDATE=debug AMOUNT=75` | "Release refused" | as expected; Make status 2 | r-439840a51eb914e3 |
| `make review-page AMOUNT=75` | the page, no sandbox | `.review/compare-75.html`: 100 and 100, No and Yes, Can proceed and Hold, "After the change: Total 100 · Customer number hidden · Can proceed"; opened as a file: no script, no link or source attribute, one `<details>`; dates labelled UTC | none |

In every case stdout held only the decision text and stderr only the progress, and the synthetic reference appeared in neither, nor in any report or the page.

## On the Mac: pending

Not run yet: it needs the user's Mac. From the repository root on the prepared Mac (`scripts/macos/setup.sh` done, the VM's `make build snapshots` done):

```sh
scripts/macos/mcp.sh --check
make review-test
make review CANDIDATE=original AMOUNT=75; echo $?    # ELIGIBLE, 0
make review CANDIDATE=debug AMOUNT=75; echo $?       # BLOCK, 2 from Make (Python's code is 1)
make review CANDIDATE=fixed AMOUNT=75; echo $?       # ELIGIBLE, 0
make review CANDIDATE=stalled AMOUNT=75; echo $?     # BLOCK, 2 from Make
make review-demo AMOUNT=75
make release CANDIDATE=fixed AMOUNT=75
python3 research/release_gate.py --page --amount=75 --open
MICROVM_LIVE=1 make review-test                      # the failure rehearsal on the Mac
python3 research/release_gate.py --amount=75 --agent # live advice: uses the Claude account
```

Record here, with the run IDs from the demo page's history: macOS and Lima versions, the expected against actual for each line, whether the page opened in the Mac's browser, and for `--agent` the advice shown and whether it was live or fell back. Until then the Mac column is **pending**, and live advice is **unverified**: the `claude` flags below come from the documentation and were exercised only against a stand-in `claude` in the tests.

## Live advice (optional, `--agent`)

Claude Code is called in print mode, in a new empty temporary directory, with the prompt on stdin, a 60-second deadline (its process group is killed at the deadline) and at most 64 KiB read back:

`claude -p --output-format text --tools "" --disallowedTools "mcp__*" --strict-mcp-config --mcp-config '{"mcpServers":{}}' --no-session-persistence --disable-slash-commands --safe-mode`

No built-in tools, no MCP tools and no configured MCP servers (a user-scope `microvm` server would otherwise load), nothing saved, and with `--safe-mode` none of the user's customizations: no CLAUDE.md, skills, plugins or hooks (the user's SessionStart and UserPromptSubmit hooks would otherwise run on the host). Checked against `claude --help` of Claude Code 2.1.325 and the [CLI reference](https://code.claude.com/docs/en/cli-reference) on 2026-12-16; the overseer ran Claude Code 2.1.325 offline against a mock API with these flags and found that, without `--safe-mode`, the user's CLAUDE.md went into the request and the user's hooks ran; `--safe-mode` stopped both.

**What leaves the machine.** The prompt the gate prints on stderr before it is sent: candidate names, decisions, reason codes, the amount and the totals. It goes to Anthropic's model with the user's Claude account. Claude Code adds its own standard request context: its system prompt, the operating system and shell, the model name, the date, the path of the empty temporary folder it runs in, and its usual device, session and account identifiers. The scripts' source, any program output and the customer reference are never in the prompt. **Unverified:** `--safe-mode` together with a logged-in account has not been run; the user's `--agent` rehearsal is the check. On any failure (a `claude` without one of these flags, no login, no answer within the deadline) the gate uses the scripted recommendation and says why; if `claude` is not installed it does the same.

The reply must be one JSON object `{"recommendation": "use_fixed" | "keep_debug" | "request_review", "reason": "..."}`; anything else is ignored ("No advice. The update stays on hold."). On a terminal the walkthrough asks "Run the suggested version? [y/N]"; Enter or no terminal declines. Advice only picks which prepared candidate is reviewed next under the same rules; `keep_debug` leads to another BLOCK.

## What the demonstration shows, and what it does not

- **Detection is a pattern on the output of one run.** Each stream is NFKC-normalized and case-folded, then searched for `CUST-` followed by four or more digits, and again with every character other than letters and digits removed. Within each stream the `diag: ` prefixes are also removed and the lines joined, so a reference split over two diagnostic lines (`diag: CUST-`, then `diag: 90417355`) is caught. It **misses** an encoded reference (base64, hex), a reference split across stdout and stderr (an extra stdout line still makes the result REVIEW, never ELIGIBLE), the bare digits without the `CUST-` part, and one written in pieces with other text between.
- **The hash line proves which bytes the guest received**, not what then ran.
- **The release step's policy and amount re-checks are consistency checks** (values in the same process). What matters is the byte digest, the runtime identity from `sandbox_info`, and the rule that only the live review of this same operation can be released; a saved report, even edited to say ELIGIBLE, cannot.
- **Fake results:** setting `MICROVM_MCP_COMMAND` (a test hook) is announced and marks every report `custom`; the page and "Previous run" ignore custom reports, and the release step holds a review made that way (`CUSTOM_SERVER`), even an ELIGIBLE one. Whoever controls the host user's account can still change the code.
- **Format coupling:** the driver parses the MCP tool's text; a change in that format gives REVIEW, never a pass.
- **The page trusts the saved reports.** It shows the newest standard report per candidate from `.review/reports` that matches the amount, the current policy digest and the candidate's current source digest, as recorded: a report edited by hand to say ELIGIBLE shows "Can proceed". That is why a saved report, and the page made from it, is a record for people and never authorizes anything; only the live review in `make release` can. Its dates are the reports' UTC dates.
- **Not built:** the plan's "highlight the line that changed" between two versions (a redacted source diff); it is the first item for after the demonstration, with structured daemon results and dashboard integration.
