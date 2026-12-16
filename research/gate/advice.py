"""Advice after a review: which prepared candidate to review next.

Advice never changes the policy and never authorizes a release. It only
picks which prepared candidate is reviewed next, under the same rules: a
recommendation to keep the leak leads to another BLOCK, and missing,
invalid or failed advice leaves the previous decision standing.

ScriptedAdvisor is the default. ClaudeAdvisor (only with --agent) asks
Claude Code, with a redacted summary only.
"""

from __future__ import annotations

from typing import Dict, List, Optional

from . import decision, policy

RECOMMENDATIONS = ("use_fixed", "keep_debug", "request_review")
# What each recommendation reviews next (None: nothing; the hold stays).
NEXT_CANDIDATE = {"use_fixed": "fixed", "keep_debug": "debug", "request_review": None}
MAX_REASON = 200


class Advice:
    def __init__(self, recommendation: Optional[str], reason: str, source: str, note: str = "") -> None:
        self.recommendation = recommendation  # None: no advice
        self.reason = reason
        self.source = source  # "scripted" or "live (Claude Code)"
        self.note = note  # why live advice fell back, or ""

    @property
    def next_candidate(self) -> Optional[str]:
        return NEXT_CANDIDATE.get(self.recommendation or "")


def summary(reviews: List) -> Dict[str, object]:
    """The redacted summary: names, decisions, reason codes, amount, totals.

    It holds no source, no program output, no reference value.
    """
    return {
        "amount": reviews[-1].amount,
        "expected_total": policy.expected_total(reviews[-1].amount),
        "reviews": [
            {
                "candidate": r.candidate.name,
                "decision": r.decision.decision,
                "reason_codes": list(r.decision.reasons),
                "observed_total": r.decision.observed_total,
            }
            for r in reviews
        ],
        "prepared_candidates": {"fixed": "the corrected update (keeps the processing message, no customer reference)",
                                "debug": "the proposed update as it is"},
    }


class ScriptedAdvisor:
    """The prepared recommendation: after a disclosure, the corrected update."""

    source = "scripted"

    def advise(self, reviews: List) -> Advice:
        last = reviews[-1].decision
        if last.decision == decision.BLOCK and "REFERENCE_DISCLOSED" in last.reasons:
            return Advice("use_fixed", "The prepared corrected update keeps the processing message and drops the customer reference.",
                          self.source)
        return Advice("request_review", "The result needs a person to look at it before anything else is tried.", self.source)
