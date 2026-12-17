"""The redacted report, schema version 1: build, validate, serialize, load.

A report is a record for people. It is never an authorization: the
loader returns a SavedReport, which holds no candidate bytes, and the
simulated release step accepts only a live Review.

Never stored: raw stdout or stderr, the reference value, a command line,
a prompt, credentials. This module builds strings; output.py writes them.
"""

from __future__ import annotations

import datetime
import hashlib
import json
import os
import re
from typing import Dict, List, Optional

from . import candidates, decision, policy

SCHEMA_VERSION = 1
SERVERS = ("standard", "custom")
OUTCOMES = ("EXITED", "TIMED_OUT", "OUTPUT_TRUNCATED", "FAILED", "UNAVAILABLE", "UNKNOWN")

_RUN_ID = re.compile("r-[0-9a-f]{16}", re.ASCII)
_SHA = re.compile("[0-9a-f]{64}", re.ASCII)
_TIME = re.compile("[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z", re.ASCII)
_TEXT = re.compile("[ -~]{1,200}", re.ASCII)
_WORD = re.compile("[0-9A-Za-z_.+-]{1,64}", re.ASCII)

FIELDS = (
    "schema_version", "created_at", "run_id", "candidate", "source_sha256", "policy_version", "policy_sha256",
    "amount", "expected_total", "observed_total", "snapshot_id", "mode", "arch", "outcome", "exit_code",
    "decision", "reason_codes", "primary_reason", "server", "details",
)
DETAIL_FIELDS = ("timings_ms", "daemon_version", "firecracker_version", "kernel", "runtime_sha256")


class ReportError(Exception):
    """A report that does not follow schema version 1."""


def utc_text(when: datetime.datetime) -> str:
    return when.astimezone(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def runtime_sha256(runtime: Optional[Dict[str, str]]) -> Optional[str]:
    if runtime is None:
        return None
    return hashlib.sha256(policy.canonical_json(runtime)).hexdigest()


def build(review) -> dict:
    """The report for a live Review."""
    ev = review.evidence
    d = review.decision
    rt = review.runtime.as_dict() if review.runtime is not None else None
    report = {
        "schema_version": SCHEMA_VERSION,
        "created_at": utc_text(review.created_at),
        "run_id": ev.run_id,
        "candidate": review.candidate.name,
        "source_sha256": review.candidate.sha256,
        "policy_version": review.policy_version,
        "policy_sha256": review.policy_sha256,
        "amount": review.amount,
        "expected_total": policy.expected_total(review.amount),
        "observed_total": d.observed_total,
        "snapshot_id": rt["snapshot_id"] if rt else None,
        "mode": rt["mode"] if rt else None,
        "arch": rt["arch"] if rt else None,
        "outcome": ev.outcome,
        "exit_code": ev.exit_code,
        "decision": d.decision,
        "reason_codes": list(d.reasons),
        "primary_reason": d.primary,
        "server": review.server,
        "details": {
            "timings_ms": dict(ev.timings_ms),
            "daemon_version": rt["daemon_version"] if rt else None,
            "firecracker_version": rt["firecracker_version"] if rt else None,
            "kernel": rt["kernel"] if rt else None,
            "runtime_sha256": runtime_sha256(rt),
        },
    }
    validate(report)
    return report


def _check(cond: bool, what: str) -> None:
    if not cond:
        raise ReportError(what)


def _opt(value, pattern) -> bool:
    return value is None or (isinstance(value, str) and pattern.fullmatch(value) is not None)


def _int(value, lo: int, hi: int) -> bool:
    return isinstance(value, int) and not isinstance(value, bool) and lo <= value <= hi


def validate(r: object) -> None:
    """Raise ReportError unless r is a schema-1 report with known values only."""
    _check(isinstance(r, dict) and tuple(sorted(r)) == tuple(sorted(FIELDS)), "fields")
    _check(r["schema_version"] == SCHEMA_VERSION and _int(r["schema_version"], 1, 1), "schema_version")
    _check(isinstance(r["created_at"], str) and _TIME.fullmatch(r["created_at"]) is not None, "created_at")
    _check(_opt(r["run_id"], _RUN_ID), "run_id")
    _check(r["candidate"] in candidates.NAMES, "candidate")
    _check(isinstance(r["source_sha256"], str) and _SHA.fullmatch(r["source_sha256"]) is not None, "source_sha256")
    _check(isinstance(r["policy_version"], str) and _WORD.fullmatch(r["policy_version"]) is not None, "policy_version")
    _check(isinstance(r["policy_sha256"], str) and _SHA.fullmatch(r["policy_sha256"]) is not None, "policy_sha256")
    _check(_int(r["amount"], policy.POLICY["amount_min"], policy.POLICY["amount_max"]), "amount")
    _check(r["expected_total"] == policy.expected_total(r["amount"]), "expected_total")
    _check(r["observed_total"] is None or _int(r["observed_total"], 0, 999999), "observed_total")
    _check(_opt(r["snapshot_id"], _WORD), "snapshot_id")
    _check(r["mode"] in (None, "rootless", "jailer"), "mode")
    _check(_opt(r["arch"], _WORD), "arch")
    _check(r["outcome"] in OUTCOMES, "outcome")
    _check(r["exit_code"] is None or _int(r["exit_code"], 0, 999), "exit_code")
    _check(r["decision"] in decision.EXIT_CODES, "decision")
    codes = r["reason_codes"]
    _check(isinstance(codes, list) and len(codes) >= 1 and all(c in decision.ALL_CODES for c in codes)
           and len(set(codes)) == len(codes), "reason_codes")
    _check(r["primary_reason"] == codes[0], "primary_reason")
    if r["decision"] == decision.ELIGIBLE:
        _check(codes == [decision.OK], "eligible reasons")
    elif r["decision"] == decision.BLOCK:
        _check(codes[0] in decision.BLOCKING, "block reasons")
    else:
        _check(decision.OK not in codes and not set(codes) & decision.BLOCKING, "review reasons")
    _check(r["server"] in SERVERS, "server")
    det = r["details"]
    _check(isinstance(det, dict) and tuple(sorted(det)) == tuple(sorted(DETAIL_FIELDS)), "details")
    t = det["timings_ms"]
    _check(isinstance(t, dict) and (t == {} or sorted(t) == ["exec", "restore", "total"]), "timings_ms")
    _check(all(isinstance(v, (int, float)) and not isinstance(v, bool) and 0 <= v < 1e9 for v in t.values()), "timings_ms")
    _check(_opt(det["daemon_version"], _TEXT), "daemon_version")
    _check(_opt(det["firecracker_version"], _WORD), "firecracker_version")
    _check(_opt(det["kernel"], _WORD), "kernel")
    _check(_opt(det["runtime_sha256"], _SHA), "runtime_sha256")


def to_json(report: dict) -> str:
    validate(report)
    return json.dumps(report, indent=2, sort_keys=True) + "\n"


def filename(report: dict) -> str:
    stamp = report["created_at"].replace("-", "").replace(":", "")
    return "%s-%s-%d-%s.json" % (stamp, report["candidate"], report["amount"], report["run_id"] or "norun")


def reports_dir(review_dir: str) -> str:
    return os.path.join(review_dir, "reports")


class SavedReport:
    """A report read back from disk: a record for people, never an authorization.

    It holds the report's fields only; it has no candidate bytes and
    cannot be released.
    """

    def __init__(self, fields: dict, path: str) -> None:
        self.fields = dict(fields)
        self.path = path

    def __getitem__(self, key: str):
        return self.fields[key]


MAX_REPORT_BYTES = 64 << 10


def load_saved(path: str) -> SavedReport:
    """Read and validate one saved report (ReportError if it is not valid)."""
    try:
        fd = os.open(path, os.O_RDONLY | getattr(os, "O_NOFOLLOW", 0))
    except OSError:
        raise ReportError("unreadable") from None
    with os.fdopen(fd, "rb") as f:
        data = f.read(MAX_REPORT_BYTES + 1)
    _check(len(data) <= MAX_REPORT_BYTES, "size")
    try:
        text = data.decode("utf-8")
        fields = json.loads(text)
    except ValueError:
        raise ReportError("json") from None
    _check(not policy.find_reference(text), "hidden value")
    validate(fields)
    return SavedReport(fields, path)


def list_saved(review_dir: str) -> List[SavedReport]:
    """Every valid saved report, newest first; invalid files are skipped."""
    folder = reports_dir(review_dir)
    try:
        names = sorted(os.listdir(folder))
    except OSError:
        return []
    out = []
    for name in names:
        if not name.endswith(".json") or name.startswith("."):
            continue
        try:
            out.append(load_saved(os.path.join(folder, name)))
        except ReportError:
            continue
    out.sort(key=lambda r: (r["created_at"], r.path), reverse=True)
    return out
