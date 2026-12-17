"""The four reviewed candidates, their exact bytes, and how they travel.

Candidate bytes are read only from research/billing/, found through this
module's own path. There is no flag, environment variable or parameter
that points elsewhere. The bytes are never run on the host: they travel
to a fresh microVM inside the command text, in a quoted heredoc.
"""

from __future__ import annotations

import hashlib
import os
from typing import NamedTuple

from . import policy

NAMES = ("original", "debug", "fixed", "stalled")

# What each candidate is, in everyday words.
LABELS = {
    "original": "Current version",
    "debug": "Proposed update",
    "fixed": "Corrected update",
    "stalled": "Update that freezes",
}

BILLING_DIR = os.path.join(os.path.dirname(os.path.dirname(os.path.abspath(__file__))), "billing")

# The heredoc's delimiter. It is fixed and quoted, so nothing in the
# source is expanded, and a source that contains it is refused.
DELIMITER = "GATE_END_7F3A"
MAX_BYTES = 4096


class CandidateError(Exception):
    """A candidate that cannot be reviewed (unknown name, refused bytes)."""


class Candidate(NamedTuple):
    name: str
    source: bytes
    sha256: str


def _read(path: str) -> bytes:
    # The one place that reads candidate bytes; tests patch it to
    # simulate a file that changes between the review and the release.
    with open(path, "rb") as f:
        return f.read(MAX_BYTES + 1)


def check_source(source: bytes) -> None:
    """Refuse bytes that cannot travel safely or are not plain scripts."""
    if len(source) == 0 or len(source) > MAX_BYTES:
        raise CandidateError("the candidate must be 1 to %d bytes" % MAX_BYTES)
    if not all(b == 0x0A or 0x20 <= b <= 0x7E for b in source):
        raise CandidateError("the candidate must be printable ASCII lines (no tabs, carriage returns or NULs)")
    if not source.endswith(b"\n"):
        raise CandidateError("the candidate must end with a newline")
    if DELIMITER.encode("ascii") in source:
        raise CandidateError("the candidate contains the transport delimiter")


def path_of(name: str) -> str:
    if name not in NAMES:
        raise CandidateError("unknown candidate")
    return os.path.join(BILLING_DIR, name + ".sh")


def load(name: str) -> Candidate:
    """The candidate's exact bytes and their SHA-256, or CandidateError."""
    source = _read(path_of(name))
    check_source(source)
    return Candidate(name, source, hashlib.sha256(source).hexdigest())


def build_command(candidate: Candidate, amount: int) -> str:
    """The command text for sandbox_run.

    It writes the exact bytes to /work/candidate.sh, prints one line with
    their SHA-256 as the guest received them, then runs the script with
    the amount. The amount is checked again here: only digits ever reach
    the command text.
    """
    check_source(candidate.source)
    amount_text = str(int(amount))
    policy.parse_amount(amount_text)
    return (
        "cat > /work/candidate.sh <<'" + DELIMITER + "'\n"
        + candidate.source.decode("ascii")
        + DELIMITER + "\n"
        + "printf 'gate-source-sha256=%s\\n' \"$(sha256sum /work/candidate.sh | cut -d ' ' -f 1)\"\n"
        + "exec sh /work/candidate.sh " + amount_text + "\n"
    )
