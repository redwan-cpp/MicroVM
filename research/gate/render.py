"""Terminal text and JSON for a review. Builds strings; never prints."""

from __future__ import annotations

import sys
from typing import List, Optional

from . import decision as D
from . import policy, report

COLORS = {D.ELIGIBLE: "\x1b[1;32m", D.BLOCK: "\x1b[1;31m", D.REVIEW: "\x1b[1;33m"}
RESET = "\x1b[0m"

# Where a prepared fix exists: the candidate to review instead.
PREPARED_FIX = {"debug": "fixed"}


def _label(word: str) -> str:
    return word.ljust(8) if len(word) < 8 else word + "  "


def status_word(dec: str, color: bool) -> str:
    padded = _label(dec)
    if not color:
        return padded
    return COLORS[dec] + dec + RESET + padded[len(dec):]


def recovery_action(failure: Optional[str], platform: str) -> Optional[str]:
    """A specific recovery action when the sandbox could not be used."""
    if failure in ("unavailable", "info"):
        if platform == "darwin":
            return "The sandbox did not answer. Run scripts/macos/mcp.sh --check."
        return "The sandbox did not answer. Run make build guest snapshots, then try again."
    if failure == "network":
        return "The sandbox reports guest networking. Use a sandbox with the guest network off."
    return None


def total_sentence(expected: int, observed: Optional[int]) -> str:
    if observed is None:
        return "No total was observed (expected %d)." % expected
    if observed == expected:
        return "The total was correct (%d)." % observed
    return "The total was wrong: expected %d, got %d." % (expected, observed)


def body_lines(dec: D.Decision, expected: int) -> List[str]:
    lines = [total_sentence(expected, dec.observed_total)]
    for code in dec.reasons:
        if code == "TOTAL_MISMATCH":
            continue  # the total sentence says it
        lines.append(D.reason_sentence(code, dec.reference_in))
        if code == "REFERENCE_DISCLOSED":
            lines.append("The report has hidden the value.")
    return lines


def mode_line(review) -> str:
    rt = review.runtime
    if rt is None:
        return "Mode    unknown (the sandbox did not answer)"
    network = "guest network off" if rt.network == "none" else "guest network " + rt.network
    return "Mode    %s · Linux %s · %s" % (rt.mode.capitalize(), rt.arch, network)


def decision_text(review, color: bool = False, platform: str = sys.platform) -> str:
    """The decision first, then the reason and the next action (stdout)."""
    dec = review.decision
    name = review.candidate.name
    out = [status_word(dec.decision, color) + "Billing update · " + name, ""]
    out.extend(body_lines(dec, policy.expected_total(review.amount)))
    out.append("")
    action = None
    if dec.primary == "ENVIRONMENT_FAILED":
        action = recovery_action(review.failure, platform)
    out.append("Next    " + (action or D.next_action(dec.primary)))
    fix = PREPARED_FIX.get(name)
    if fix and dec.primary == "REFERENCE_DISCLOSED":
        out.append("Rerun   make review CANDIDATE=%s AMOUNT=%d" % (fix, review.amount))
    out.append("")
    run_id = review.evidence.run_id or "none"
    out.append("Run     %s      Source  %s" % (run_id.ljust(18), review.candidate.sha256[:12]))
    out.append(mode_line(review))
    if review.server == "custom":
        out.append("Server  custom (a test or development command, not the standard sandbox)")
    return "\n".join(out) + "\n"


def json_text(rep: dict) -> str:
    return report.to_json(rep)


def previous_run_text(saved) -> str:
    """A saved result, labelled as history (stderr only, never this request's outcome)."""
    when = saved["created_at"].replace("T", " ").replace("Z", " UTC")
    return ("Previous run (saved %s; not the outcome of this request): %s · %s · amount %d · %s\n"
            % (when, saved["decision"], saved["candidate"], saved["amount"], saved["run_id"] or "no run"))


def advice_text(adv) -> str:
    """The advice, labelled scripted or live; its reason is shown as labelled text only."""
    if adv.recommendation is None:
        return "Advice  %s: none. No advice. The update stays on hold.\n" % adv.source
    nxt = adv.next_candidate
    what = {"use_fixed": "review the prepared corrected update (fixed)",
            "keep_debug": "keep the proposed update as it is (debug)",
            "request_review": "hold the update for a person to review"}[adv.recommendation]
    lines = ["Advice  %s: %s." % (adv.source, what)]
    if adv.reason:
        lines.append("        Its reason, as given: \"%s\"" % adv.reason)
    if nxt is not None:
        lines.append("        Advice only picks what is reviewed next. The same rules decide.")
    return "\n".join(lines) + "\n"


def summary_text(reviews, amount: int) -> str:
    """One line per step, then the final status (the last candidate's)."""
    lines = ["Summary  amount %d, expected total %d" % (amount, policy.expected_total(amount))]
    for r in reviews:
        total = "total %d" % r.decision.observed_total if r.decision.observed_total is not None else "no total"
        lines.append("  %-9s %-9s %-10s %s" % (r.candidate.name, r.decision.decision, total, r.evidence.run_id or "no run"))
    last = reviews[-1]
    lines.append("Final    %s (%s): the exit code is the last candidate's." % (last.decision.decision, last.candidate.name))
    return "\n".join(lines) + "\n"
