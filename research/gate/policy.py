"""The policy (v1), its digest, and the one matcher for customer references.

The decision rules and the redaction guard in output.py use the same
matcher, find_reference, so what the rules call a disclosure is exactly
what the guard refuses to print.
"""

from __future__ import annotations

import hashlib
import json
import re
import unicodedata

POLICY = {
    "version": "release-gate-policy-1",
    "fixed_fee": 25,
    "amount_min": 1,
    "amount_max": 9999,
    "deadline_seconds": 1,
    "size_class": "small",
    "network": "none",
    "expected_exit": 0,
    "reference_patterns": ["CUST-[0-9]{4,}"],
    # The compact form searches the text with every non-alphanumeric
    # character removed, where the dashed form could never match.
    "reference_patterns_compact": ["cust[0-9]{4,}"],
    "total_line": "^total=[0-9]{1,6}$",
    "diagnostic_line": "^diag: [ -~]{1,200}$",
    "hash_line": "^gate-source-sha256=[0-9a-f]{64}$",
}

VERSION = POLICY["version"]


def canonical_json(value: object) -> bytes:
    """Sorted keys, no spaces, UTF-8: the form that is hashed."""
    return json.dumps(value, sort_keys=True, separators=(",", ":"), ensure_ascii=False).encode("utf-8")


def policy_sha256(policy: dict = None) -> str:
    """The SHA-256 of the policy's canonical JSON."""
    return hashlib.sha256(canonical_json(POLICY if policy is None else policy)).hexdigest()


def _line(pattern: str) -> "re.Pattern[str]":
    # Every line pattern is used with fullmatch and ASCII semantics; the
    # anchors in the policy text are for people and change nothing.
    return re.compile(pattern, re.ASCII)


TOTAL_LINE = _line(POLICY["total_line"])
DIAGNOSTIC_LINE = _line(POLICY["diagnostic_line"])
HASH_LINE = _line(POLICY["hash_line"])
AMOUNT_TEXT = re.compile("[0-9]{1,4}", re.ASCII)

_DASHED = [re.compile(p, re.IGNORECASE | re.ASCII) for p in POLICY["reference_patterns"]]
_COMPACT = [re.compile(p, re.ASCII) for p in POLICY["reference_patterns_compact"]]
_NOT_ALNUM = re.compile("[^0-9a-z]", re.ASCII)


def find_reference(text: str) -> bool:
    """Whether text contains a customer reference.

    The text is NFKC-normalized (full-width and other compatibility forms
    become ASCII) and case-folded, then searched with the dashed patterns
    and, with every character other than 0-9 and a-z removed, with the
    compact ones: CUST-90417355, cust 90417355 and C-U-S-T_90417355 all
    count. An encoded reference (base64, hex) is not found.
    """
    folded = unicodedata.normalize("NFKC", text).casefold()
    if not folded.isascii():
        # Decimal digits of other scripts (Arabic-Indic, Devanagari, ...)
        # count as the ASCII digit they stand for.
        folded = "".join(_ascii_digit(c) for c in folded)
    if any(p.search(folded) for p in _DASHED):
        return True
    compact = _NOT_ALNUM.sub("", folded)
    return any(p.search(compact) for p in _COMPACT)


def _ascii_digit(c: str) -> str:
    value = unicodedata.decimal(c, None)
    return c if value is None else str(value)


def parse_amount(text: str) -> int:
    """The amount as an integer, or ValueError: 1 to 4 ASCII digits, 1 to 9999."""
    if not isinstance(text, str) or AMOUNT_TEXT.fullmatch(text) is None:
        raise ValueError("the amount must be a whole number from 1 to 9999")
    value = int(text)
    if not POLICY["amount_min"] <= value <= POLICY["amount_max"]:
        raise ValueError("the amount must be a whole number from 1 to 9999")
    return value


def expected_total(amount: int) -> int:
    """What the bill should come to: the amount plus the fixed fee."""
    return amount + POLICY["fixed_fee"]
