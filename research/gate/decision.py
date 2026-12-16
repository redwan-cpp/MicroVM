"""The decision rules: pure functions from Evidence to a Decision.

1. BLOCK if a customer reference was disclosed, the total was wrong, the
   deadline was reached or the output limit was reached. Block findings
   win over everything, including a failed or partial run.
2. Otherwise REVIEW if the environment failed, the exit was unexpected,
   a line had an unrecognized format, or the evidence was incomplete.
3. Otherwise ELIGIBLE.

Nothing here prints, reads files or talks to the sandbox.
"""

from __future__ import annotations

from typing import List, Optional

from . import evidence as ev_mod
from . import policy

ELIGIBLE = "ELIGIBLE"
BLOCK = "BLOCK"
REVIEW = "REVIEW"

EXIT_CODES = {ELIGIBLE: 0, BLOCK: 1, REVIEW: 2}

# The priority order of the reason codes; the first present is primary.
PRIORITY = (
    "REFERENCE_DISCLOSED",
    "TOTAL_MISMATCH",
    "DEADLINE_EXCEEDED",
    "OUTPUT_LIMIT",
    "ENVIRONMENT_FAILED",
    "UNEXPECTED_EXIT",
    "DIAGNOSTIC_FORMAT",
    "EVIDENCE_INCOMPLETE",
)
BLOCKING = frozenset(PRIORITY[:4])
OK = "OK"
ALL_CODES = PRIORITY + (OK,)

# Plain-language text for every code: (reason, next action). It never
# contains an observed value.
TEXT = {
    "REFERENCE_DISCLOSED": (
        "A customer reference appeared in {where}.",
        "Keep the processing message and remove the customer reference.",
    ),
    "TOTAL_MISMATCH": (
        "The total was wrong.",
        "Fix the calculation, then review the update again.",
    ),
    "DEADLINE_EXCEEDED": (
        "The run did not finish within its {deadline}-second deadline and was stopped.",
        "Find out why the update stalls, then review it again.",
    ),
    "OUTPUT_LIMIT": (
        "The run wrote more output than allowed and was stopped.",
        "Reduce the output, then review the update again.",
    ),
    "ENVIRONMENT_FAILED": (
        "The sandbox could not carry out the run.",
        "Hold the release. Make the sandbox answer, then review the update again.",
    ),
    "UNEXPECTED_EXIT": (
        "The program ended in an unexpected way.",
        "Hold the release. Find out why it ended that way before trying again.",
    ),
    "DIAGNOSTIC_FORMAT": (
        "The output had a line in a format the rules do not recognize.",
        "Hold the release. Make the output match the expected format, then review it again.",
    ),
    "EVIDENCE_INCOMPLETE": (
        "The evidence from the run was incomplete or did not match the reviewed source.",
        "Hold the release and resolve the uncertainty before trying again.",
    ),
    OK: (
        "The output fits the rule: one total and diagnostics without customer references.",
        "Continue to human review. Nothing deploys automatically.",
    ),
}


class Decision:
    def __init__(self, decision: str, reasons: List[str], observed_total: Optional[int],
                 reference_in: List[str]) -> None:
        self.decision = decision
        self.reasons = reasons
        self.primary = reasons[0]
        self.observed_total = observed_total
        self.reference_in = reference_in  # "stdout", "stderr" or "output"

    @property
    def exit_code(self) -> int:
        return EXIT_CODES[self.decision]


def reason_sentence(code: str, reference_in: List[str] = ()) -> str:
    text = TEXT[code][0]
    if code == "REFERENCE_DISCLOSED":
        if list(reference_in) == ["stderr"]:
            where = "diagnostic output"
        elif list(reference_in) == ["stdout"]:
            where = "the result output"
        else:
            where = "the program's output"
        return text.format(where=where)
    if code == "DEADLINE_EXCEEDED":
        return text.format(deadline=policy.POLICY["deadline_seconds"])
    return text


def next_action(code: str) -> str:
    return TEXT[code][1]


def stream_has_reference(stream: str) -> bool:
    """Whether one stream shows a reference: as written, and with its lines'
    "diag: " prefix removed and the lines joined, so a reference split over
    two diagnostic lines ("diag: CUST-" then "diag: 90417355") counts too.
    Each stream is scanned on its own."""
    if policy.find_reference(stream):
        return True
    joined = "".join(line[len(DIAG_PREFIX):] if line.startswith(DIAG_PREFIX) else line for line in _lines(stream))
    return policy.find_reference(joined)


DIAG_PREFIX = "diag: "


def _canonical_number(text: str) -> bool:
    # sh arithmetic never writes a leading zero; "total=0100" is not the
    # program's own format, so it is not a total line.
    return text == "0" or not text.startswith("0")


def _lines(stream: str) -> List[str]:
    if stream == "":
        return []
    return stream[:-1].split("\n") if stream.endswith("\n") else stream.split("\n")


def decide(ev: "ev_mod.Evidence", amount: int, source_sha256: str, runtime: "Optional[ev_mod.RuntimeInfo]" = None) -> Decision:
    """The decision for one run of the candidate whose bytes hash to source_sha256."""
    found = set()
    reference_in: List[str] = []
    observed: Optional[int] = None

    if ev.structure_ok:
        for name in ("stdout", "stderr"):
            if stream_has_reference(getattr(ev, name)):
                reference_in.append(name)
    elif ev.raw_has_reference:
        reference_in.append("output")
    if reference_in:
        found.add("REFERENCE_DISCLOSED")

    if ev.outcome == ev_mod.TIMED_OUT:
        found.add("DEADLINE_EXCEEDED")
    elif ev.outcome == ev_mod.OUTPUT_TRUNCATED:
        found.add("OUTPUT_LIMIT")
    elif ev.outcome in (ev_mod.FAILED, ev_mod.UNAVAILABLE):
        found.add("ENVIRONMENT_FAILED")
    elif ev.outcome == ev_mod.EXITED:
        if ev.signal is not None or ev.exit_code != policy.POLICY["expected_exit"]:
            found.add("UNEXPECTED_EXIT")

    if runtime is not None:
        if runtime.network != policy.POLICY["network"]:
            found.add("ENVIRONMENT_FAILED")
        if ev.mode is not None and ev.mode != runtime.mode:
            found.add("EVIDENCE_INCOMPLETE")

    if ev.outcome != ev_mod.UNAVAILABLE and not ev.structure_ok:
        found.add("EVIDENCE_INCOMPLETE")

    if ev.structure_ok:
        hashes, totals = [], []
        for line in _lines(ev.stdout):
            if policy.HASH_LINE.fullmatch(line):
                hashes.append(line.split("=", 1)[1])
            elif policy.TOTAL_LINE.fullmatch(line) and _canonical_number(line.split("=", 1)[1]):
                totals.append(int(line.split("=", 1)[1]))
            else:
                found.add("DIAGNOSTIC_FORMAT")
        for line in _lines(ev.stderr):
            if not policy.DIAGNOSTIC_LINE.fullmatch(line):
                found.add("DIAGNOSTIC_FORMAT")
        if len(hashes) != 1 or hashes[0] != source_sha256:
            found.add("EVIDENCE_INCOMPLETE")
        if len(totals) == 1:
            observed = totals[0]
            if observed != policy.expected_total(amount):
                found.add("TOTAL_MISMATCH")
        else:
            found.add("EVIDENCE_INCOMPLETE")
        if ev.outcome == ev_mod.EXITED and (ev.stdout_cut or ev.stderr_cut):
            found.add("EVIDENCE_INCOMPLETE")

    reasons = [c for c in PRIORITY if c in found]
    if not reasons:
        return Decision(ELIGIBLE, [OK], observed, reference_in)
    if found & BLOCKING:
        return Decision(BLOCK, reasons, observed, reference_in)
    return Decision(REVIEW, reasons, observed, reference_in)
