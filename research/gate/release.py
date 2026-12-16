"""The simulated release step: the enforcement.

It accepts only the live Review object that the review path created in
this same process and operation, which holds the reviewed bytes. A saved
report (a SavedReport, with no bytes) is refused, and this module imports
neither the report loader nor json, so it cannot read one.

After an ELIGIBLE review it re-reads the candidate file, recomputes the
policy digest, checks the amount and asks the sandbox for its runtime
identity again. If anything differs or is missing, or the review ran on a
custom server command (MICROVM_MCP_COMMAND), it holds. The policy
and amount checks are consistency checks (they are values in the same
process); the protections that matter are the byte digest, the runtime
identity and the rule that only a live review can be released. Advice
never reaches this step. On success it advances using the reviewed bytes
and deploys, writes and publishes nothing.
"""

from __future__ import annotations

import hashlib
from typing import Optional

from . import candidates, decision, evidence, mcpclient, policy
from .review import Review, Session

TEXT = {
    "NOT_ELIGIBLE": "The review did not make the update eligible, so it cannot be released.",
    "CUSTOM_SERVER": "The review ran on a custom sandbox command, not the standard sandbox, so it cannot be released.",
    "SOURCE_CHANGED": "The script changed after it was reviewed. Review it again.",
    "POLICY_CHANGED": "The rules changed after the review. Review it again.",
    "AMOUNT_CHANGED": "The amount is not the one that was reviewed. Review it again.",
    "RUNTIME_CHANGED": "The sandbox's runtime changed after the review. Review it again.",
    "RECORD_MISSING": "Part of the review record is missing. Review it again.",
}


class ReleaseResult:
    def __init__(self, released: bool, code: Optional[str], released_sha256: Optional[str] = None) -> None:
        self.released = released
        self.code = code
        self.released_sha256 = released_sha256

    @property
    def sentence(self) -> str:
        return "" if self.code is None else TEXT[self.code]


def _hold(code: str) -> ReleaseResult:
    return ReleaseResult(False, code)


def release(rev: object, session: Session, amount: int) -> ReleaseResult:
    """Release the live review rev, or hold with a reason code."""
    if type(rev) is not Review:
        raise TypeError("only a live review from this operation can be released")
    if rev.decision is None or rev.decision.decision != decision.ELIGIBLE:
        return _hold("NOT_ELIGIBLE")
    if rev.server != "standard":
        return _hold("CUSTOM_SERVER")
    cand = rev.candidate
    if (cand is None or not cand.source or not cand.sha256 or rev.runtime is None or not rev.evidence.run_id
            or not rev.policy_sha256 or rev.amount is None):
        return _hold("RECORD_MISSING")
    if hashlib.sha256(cand.source).hexdigest() != cand.sha256:
        return _hold("SOURCE_CHANGED")
    try:
        now = candidates.load(cand.name)
    except (OSError, candidates.CandidateError):
        return _hold("SOURCE_CHANGED")
    if now.sha256 != cand.sha256 or now.source != cand.source:
        return _hold("SOURCE_CHANGED")
    if policy.policy_sha256() != rev.policy_sha256:
        return _hold("POLICY_CHANGED")
    if amount != rev.amount:
        return _hold("AMOUNT_CHANGED")
    try:
        runtime = session.info()
    except (mcpclient.McpError, evidence.InfoError):
        return _hold("RECORD_MISSING")
    if runtime != rev.runtime:
        return _hold("RUNTIME_CHANGED")
    # Advance with the bytes that were reviewed, never with a fresh read.
    return ReleaseResult(True, None, hashlib.sha256(cand.source).hexdigest())
