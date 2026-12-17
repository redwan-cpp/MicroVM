# MicroVM development plan

**A local security review before software ships**

December 13–27, 2026 · 24 development hours · Feature freeze on December 23

> A shop updates its billing software. Every bill still adds up, but the new version copies customer numbers into troubleshooting messages. MicroVM runs the update in a temporary computer, shows the unwanted behavior, and tells the developer what to fix before release.

**The milestone** is a five-minute demonstration that a teacher can follow and a developer can reproduce. The teacher chooses a bill amount. The developer sees a release decision, the reason behind it and the next action. Both see the same evidence.

[Developer experience](#developer-experience) · [Decision rules](#decision-rules) · [Build schedule](#build-schedule) · [Presentation script](#presentation-script) · [Runbook](#runbook)

## What exists and what to build

| Today | By December 23 | After the presentation |
|---|---|---|
| Four reviewed billing scripts run in fresh Firecracker microVMs. | One local command produces a decision and a redacted report for a selected version. | Add explicit selection of files from a trusted Git checkout. |
| The Python driver checks the result, deadline and diagnostic output. | A simulated release step refuses blocked, incomplete and stale results. | Move from formatted MCP text to structured daemon results, including cleanup status. |
| The dashboard shows execution history. The terminal shows release decisions. | A simple local comparison page explains the same decisions in everyday language. | Integrate comparisons into the dashboard and development tools. |
| An optional Claude Code path can recommend a prepared change. Only the scripted path has been rehearsed on the Mac. | Rehearse live advice and keep a working offline path. | Evaluate agent-proposed changes in projects with broader language support. |

**Scope for these two weeks.** Use the reviewed [billing examples](../research/release_gate.py), synthetic customer references and the existing Mac/Lima setup. No public uploads, real customer data, real malware or production deployments. This is an [unaudited teaching system](../SECURITY.md). It can show specific behavior during one run. It cannot certify a program as safe.

## Developer experience

### Fit the way a developer already works

Picture a developer reviewing a proposed change in their editor. They open the integrated terminal, run one command, inspect the reason for a block and compare the revision. They can stay in their project folder the entire time.

| Familiar surface | How MicroVM should behave |
|---|---|
| Editor and Git diff | Keep the editor and branch untouched. Show the old and new versions side by side. Highlight the line that changed when the comparison is known. Never stage, rewrite or commit files automatically. |
| Terminal | Start with the decision, then the reason and next action. Print progress to stderr, leave stdout usable by scripts, and support plain text without color. Ctrl-C cancels the operation and never produces an approval. |
| Local development environment | Show the actual runtime before execution. Here it is Linux with BusyBox, a fresh writable `/work`, no guest network and a one-second deadline. No host home directory or credentials are needed. If a dependency is missing, explain the limitation. Never silently run on the host. |
| Build checks | One command checks one candidate. Exit codes are stable. A passing result applies to the exact script and policy reviewed. Changes require another run. |
| Code review | Show a short source fingerprint, run ID, observed behavior and suggested change. Put raw infrastructure timings in a details view. A developer can read the decision without a dashboard or a model account. |
| AI assistant | Offer advice on request. Say what information leaves the machine. A user can decline the suggestion and continue with the same release rules. |

### First run and daily use

On a prepared Mac, use the commands in the [runbook](#runbook) now. For the two-week build, add a thin Makefile entry point around the existing Python driver. Reuse one implementation for terminal, report and release decisions.

**Planned shortcuts**

```sh
make review CANDIDATE=debug AMOUNT=75
make review CANDIDATE=fixed AMOUNT=75
make review-demo AMOUNT=75
```

Make `CANDIDATE` mandatory for a single review. Accept only the four known candidate names and an integer amount from 1 to 9999. Pass values as data to the driver. Keep shell evaluation out of the input path. For automation use the Python entry point directly, since Make can translate a failed command's exit code.

**Proposed terminal output**

```text
BLOCK   Billing update · debug

The total was correct (100).
A customer reference appeared in diagnostic output.
The report has hidden the value.

Next    Keep the processing message and remove the customer reference.
Rerun   make review CANDIDATE=fixed AMOUNT=75

Run     r-c9c3af8d6730c998      Source  7706694d1a21
Mode    Rootless · Linux arm64 · guest network off
```

If setup fails, display a specific recovery action such as “The sandbox did not answer. Run scripts/macos/mcp.sh --check.” Keep the previous result visible as history and label it **Previous run**. Never display it as the outcome of the new request.

### The screen a teacher should see

Build a read-only HTML page from the redacted decision records. Open it locally without a new server. Use large type, explicit words beside every status color and a single **Technical details** disclosure. Render only known report fields as escaped text. Keep raw logs, tokens, command lines and unrelated runs off the projector.

**Proposed comparison view for a bill of 75 plus a fixed fee of 25**

```text
Would you approve the update?                    DEMONSTRATION DATA

                        Current version      Proposed update
Bill total                    100                   100
Customer number in
troubleshooting notes          No                    Yes
Release decision          Can proceed              Hold

Why hold it?
The bill is right, but the update includes a private customer number
in a message intended for support staff.

After the change      Total 100 · Customer number hidden · Can proceed

[ Technical details ]
```

Make the comparison work without the AI. Label saved reports **Saved result** with the run date. Reserve **Live** for an execution currently being observed. Use the existing dashboard for the technical follow-up.

## Decision rules

The software being reviewed runs in the guest. The driver on the Mac calculates the expected total and compares it with the returned output. The agent receives only a summary if explicitly enabled.

```mermaid
flowchart LR
    A[Reviewed change] --> B[Local driver]
    B --> C[Fresh isolated VM]
    C --> D[Observed output and outcome]
    D --> E[Rules on the host]
    E --> F[Decision and redacted report]
    F --> G[Developer review]
    F -. Optional summary .-> H[AI advice]
    H -. Prepared revision .-> B
```

| Decision | Meaning for this demonstration | Next step | Single-candidate exit |
|---|---|---|---:|
| **ELIGIBLE** | The total matches and the observed output fits the rule. | Continue to human review. Nothing deploys automatically. | 0 |
| **BLOCK** | The synthetic reference appeared, the total was wrong, or a deadline or output limit was reached. | Explain the specific finding. Change the candidate and rerun. | 1 |
| **REVIEW** | Evidence is incomplete, the environment failed, exit was unexpected or the diagnostic format was unrecognized. | Hold the release. Resolve the uncertainty before trying again. | 2 |

**Enforcement to add.** The simulated release step should accept only a fresh eligible result from the same local review operation. Bind it to the exact source bytes, policy version and digest, input amount and runtime identity. Hold if any field is missing or changed. Use the already reviewed bytes when advancing. A saved JSON file is a record for people and must never serve as independent authorization.

**Evidence to save.** Include schema version, timestamp, run ID, candidate, full SHA-256 source digest, policy digest, amount, snapshot ID, mode, observed outcome, decision and reason code. Generate human-readable text from known reason codes. Keep the raw synthetic reference, raw output, prompt and credentials out of the report. The daemon can retain output independently. Redacting the report does not erase that history.

**Agent boundary.** In the existing release demo the driver uses MCP. Claude Code, when enabled, receives a redacted summary and can recommend keeping debug output, selecting the prepared redacted version or requesting review. It cannot change policy or authorize a release. A recommendation to keep the leak should lead to another block. Missing advice must never turn a previous block into approval.

## Build schedule

| Dates | Hours | Deliverable | Done when |
|---|---:|---|---|
| Dec 13–14 | 3 | Rehearse all four scenarios and document boundaries. | Both correct totals are visible. The leaking and stalled versions are blocked. Match the run IDs to history. |
| Dec 15–16 | 4 | Add the terminal entry points and plain-language reasons. Try optional agent advice. | A developer can run either version from the project root. A bad suggestion cannot override the decision. |
| Dec 17–19 | 5 | Separate decision data from printing. Add a redacted JSON report and offline checks. | The same result drives text and JSON. Missing evidence holds the release. The synthetic reference never appears in the report. |
| Dec 20–21 | 4 | Build the local release simulation and comparison page. | A changed script loses eligibility. A viewer can explain why two equal totals received different decisions. |
| Dec 22–23 | 3 | Check failure cases and freeze the demo. | Rehearse normal output, harmless diagnostics, synthetic disclosure, timeout, malformed evidence and a changed candidate. Record expected and actual outcomes. |
| Dec 24–25 | 3 | Present to one person who does not code. Record the working demo. | They can explain the problem and the fix without reading the terminal. The talk runs under five minutes. |
| Dec 26–27 | 2 | Keep a buffer for an earlier presentation or setup problems. | The recording, saved comparison and commands all work locally. |

**If time runs short**, keep the two equal bills, the blocked update, the corrected rerun and the saved comparison. Cut live AI advice and UI polish first. The existing script is the fallback for all proposed command shortcuts.

### Implementation order for a coding agent

1. In [release_gate.py](../research/release_gate.py), return a structured decision from each run. Keep component checks independent of Claude and Lima so they can run offline.
2. Add report serialization and one rendering function for the terminal. Add the two [Makefile](../Makefile) targets. Keep the existing Python commands compatible.
3. Generate a self-contained HTML comparison from the same redacted records. Use only this session's matching invoice amount and policy. If the corrected run is absent, show **Correction pending**.
4. Add the local release simulation. Exercise missing records, stale digests, wrong suggestions and cancellation. Never publish an artifact.
5. Rehearse on the Mac and record the visible results. Use [the existing dashboard](../internal/ui/web/app.js) to look up run IDs. Leave the Go execution engine unchanged unless an observed problem requires a fix.

## Presentation script

**Audience** — A teacher or shop owner who has never used a terminal. Keep the technical dashboard out of sight until the audience understands the decision.

| Time | Show or do | Say |
|---|---|---|
| 0:00–0:35 | Ask the audience for a price. Use 75 if nobody volunteers. | “Imagine you own a shop. Your billing app adds a delivery fee of 25. What should the customer pay?” |
| 0:35–1:05 | Show only the two totals first. Cover the lower rows or use two prepared slides. | “The old version and the update both got it right. Would you install the update?” Pause for a vote. |
| 1:05–1:50 | Reveal the customer-number row and the hold decision. | “The update also copied a customer number into a message for support staff. They only needed to know that the bill was processed. We used a made-up customer number so nobody's information was at risk.” |
| 1:50–2:35 | Show the two separate runs. | “We tried each version on a temporary computer with sample data. It had no internet connection. It could still send messages back to us, which is where we spotted the number. We throw that computer away after the run.” |
| 2:35–3:25 | Run the corrected version with the same amount. Show the unchanged total and the clean message. | “We kept the useful message and removed the customer number. The bill is still correct. This version can go forward for review.” |
| 3:25–4:05 | If time permits, show the stalled version. | “What if an update freezes? We gave this job one second. The system stopped it and could still run the next version.” |
| 4:05–4:40 | Point to the three decisions and ask for another vote. | “Which version would you choose now, and why? What changed your mind?” |
| 4:40–5:00 | Close with the product promise. | “MicroVM gives developers a place to try a change before customers depend on it. It can show a specific problem and hold that version back. A person still decides what ships.” |

**If someone asks about AI**, say whether advice was live or scripted. “The assistant can suggest a change. We run that version again under the same rules.” The current demo uses a prepared correction.

**If someone asks what you built**, distinguish the project's Go daemon, clone lifecycle, guest communication, limits, audit history and review driver from Firecracker, Linux, Lima and the external model. Open one matching run ID. Explain that the execution record answers “What ran?” and the decision report answers “Why was it held?”

### Ready-to-show audience card

Use this card with the prepared **75 + 25** example in a Markdown preview that supports collapsible sections. For a different audience amount, use the live figures on the board. This card is a saved example, independent of the running software.

> **Would you install the update?**
>
> A customer spends 75. Delivery costs 25.
>
> | Current app | Updated app |
> |---|---|
> | Customer pays **100** | Customer pays **100** |

<details>
<summary>Reveal what went into the support messages</summary>

| Version | What the support message contains | Decision |
|---|---|---|
| Current | No customer number | Can proceed |
| Update | Customer number included, hidden here | Hold |
| Corrected update | “Invoice processed” | Can proceed |

**Ask the audience** — “Who needed the customer number to know that the bill was processed?”

</details>

## Runbook

These commands work with the existing prototype from the repository root on the prepared Mac. Before presenting, run the readiness check. If the dashboard is already running, leave it open. Otherwise launch it in a separate terminal. Keep its private URL off the projector.

```sh
scripts/macos/mcp.sh --check
scripts/macos/demo-ui.sh --open
```

Use a second terminal. For the audience reveal, run one line at a time. Replace 75 with the same chosen amount in each command. A blocked version intentionally exits with code 1.

```sh
python3 research/release_gate.py --candidate original --amount 75
python3 research/release_gate.py --candidate debug --amount 75
python3 research/release_gate.py --candidate fixed --amount 75
python3 research/release_gate.py --candidate stalled --amount 75
```

Until the comparison page exists, show the two totals on a slide or write them on a board. Then reveal the actual terminal decisions. The current dashboard shows recent execution history, while the driver prints policy decisions.

For one continuous rehearsal with a scripted recommendation and real VM executions, run `python3 research/release_gate.py --amount 75`. Adding `--agent` calls Claude Code and may consume account usage. The full walkthrough ends with the final candidate's status. Use single-candidate mode for an individual release decision.

### If something goes wrong

If the model is unavailable, use the scripted recommendation and disclose it. If the VM is unavailable, show a clearly labeled recording of the rehearsal. If a live run produces an unexpected result, leave the change on hold and explain the uncertainty. Stop the dashboard you started with Ctrl-C after class.

[Measured rehearsal and run IDs](security-demo.md) · [Threat model](threat-model.md) · [Semester backlog](build-plan.md)
