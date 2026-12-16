"""The comparison page: one self-contained HTML file from saved reports.

For a teacher, not a developer: large type, a word beside every color,
one "Technical details" disclosure. No script and no URL of any kind.
Only known report fields are rendered, always as escaped text. Every
cell is derived from the report's decision and reason codes, never
assumed. Built as a string; output.py writes it.
"""

from __future__ import annotations

import html
from typing import Dict, List, Optional

from . import candidates, decision, policy, report

PAGE_CANDIDATES = ("original", "debug", "fixed")

# Everyday words for each reason code: why a version is held.
EVERYDAY = {
    "REFERENCE_DISCLOSED": "the update includes a private customer number in a message intended for support staff.",
    "TOTAL_MISMATCH": "the update charges the wrong amount.",
    "DEADLINE_EXCEEDED": "the update froze and had to be stopped.",
    "OUTPUT_LIMIT": "the update wrote far more messages than allowed and had to be stopped.",
    "ENVIRONMENT_FAILED": "the test computer could not run the update, so nothing is known yet.",
    "UNEXPECTED_EXIT": "the update stopped in an unexpected way.",
    "DIAGNOSTIC_FORMAT": "the update wrote a message the checks do not recognize.",
    "EVIDENCE_INCOMPLETE": "the test did not give complete evidence, so a person must look first.",
    "OK": "the bill is right and the support messages hold no customer number.",
}

NO_RESULT = "No saved result"
NOT_KNOWN = "Not known"


def select(saved: List[report.SavedReport], amount: int, digests: Optional[Dict[str, str]] = None) -> Dict[str, Optional[report.SavedReport]]:
    """Per candidate, the newest standard report for this amount whose policy
    digest is the current policy's and whose source digest is the file's now."""
    current_policy = policy.policy_sha256()
    if digests is None:
        digests = {n: candidates.load(n).sha256 for n in PAGE_CANDIDATES}
    chosen: Dict[str, Optional[report.SavedReport]] = {n: None for n in PAGE_CANDIDATES}
    for r in sorted(saved, key=lambda s: (s["created_at"], s.path), reverse=True):
        name = r["candidate"]
        if (name in chosen and chosen[name] is None and r["server"] == "standard" and r["amount"] == amount
                and r["policy_sha256"] == current_policy and r["source_sha256"] == digests.get(name)):
            chosen[name] = r
    return chosen


def total_cell(r: Optional[report.SavedReport]) -> str:
    if r is None:
        return NO_RESULT
    return str(r["observed_total"]) if r["observed_total"] is not None else NOT_KNOWN


def customer_cell(r: Optional[report.SavedReport]) -> str:
    if r is None:
        return NO_RESULT
    if "REFERENCE_DISCLOSED" in r["reason_codes"]:
        return "Yes"
    if r["decision"] == decision.ELIGIBLE:
        return "No"
    return NOT_KNOWN


def decision_cell(r: Optional[report.SavedReport]) -> str:
    if r is None:
        return NO_RESULT
    return {decision.ELIGIBLE: "Can proceed", decision.BLOCK: "Hold", decision.REVIEW: "Hold for review"}[r["decision"]]


def why_text(r: Optional[report.SavedReport]) -> str:
    if r is None:
        return "There is no saved result for the proposed update yet."
    words = EVERYDAY[r["primary_reason"]]
    if r["decision"] == decision.ELIGIBLE:
        return words[0].upper() + words[1:]
    right = r["observed_total"] is not None and r["observed_total"] == r["expected_total"]
    if right and r["primary_reason"] != "TOTAL_MISMATCH":
        return "The bill is right, but " + words
    return words[0].upper() + words[1:]


def after_text(r: Optional[report.SavedReport]) -> str:
    if r is None:
        return "Correction pending"
    total = "Total %s" % total_cell(r)
    if r["decision"] == decision.ELIGIBLE:
        return "%s · Customer number hidden · Can proceed" % total
    return "%s · %s: %s" % (total, decision_cell(r), EVERYDAY[r["primary_reason"]])


def _class(text: str) -> str:
    return {"Can proceed": "ok", "Hold": "hold", "Hold for review": "hold", "Yes": "hold", "No": "ok"}.get(text, "none")


def _cell(text: str) -> str:
    return '<td class="%s">%s</td>' % (_class(text), html.escape(text))


def _date(r: Optional[report.SavedReport]) -> str:
    if r is None:
        return NO_RESULT
    return "Saved result, run on %s (UTC)" % r["created_at"][:10]


CSS = """
:root { color-scheme: light dark; --bg: #ffffff; --fg: #1a1a1a; --muted: #555555; --line: #c8c8c8;
  --ok-bg: #e3f4e6; --ok-fg: #14532d; --hold-bg: #fde7e7; --hold-fg: #7f1d1d; --none-bg: #f1f1f1; --none-fg: #333333; }
@media (prefers-color-scheme: dark) {
  :root { --bg: #161616; --fg: #f2f2f2; --muted: #bdbdbd; --line: #4a4a4a;
    --ok-bg: #12351d; --ok-fg: #c9f2d3; --hold-bg: #4a1717; --hold-fg: #ffd6d6; --none-bg: #2a2a2a; --none-fg: #e6e6e6; }
}
* { box-sizing: border-box; }
body { margin: 0; padding: 24px 16px 48px; background: var(--bg); color: var(--fg);
  font: 22px/1.45 -apple-system, "Segoe UI", Helvetica, Arial, sans-serif; }
main { max-width: 980px; margin: 0 auto; }
.banner { display: inline-block; border: 3px solid var(--fg); padding: 4px 12px; font-weight: 700; letter-spacing: 0.08em; }
h1 { font-size: 40px; line-height: 1.2; margin: 20px 0 8px; }
.amount { color: var(--muted); margin: 0 0 24px; }
table { width: 100%; border-collapse: collapse; margin: 8px 0 28px; }
th, td { text-align: left; padding: 14px 12px; border-bottom: 2px solid var(--line); vertical-align: top; }
thead th { font-size: 22px; }
td.ok { background: var(--ok-bg); color: var(--ok-fg); font-weight: 700; }
td.hold { background: var(--hold-bg); color: var(--hold-fg); font-weight: 700; }
td.none { background: var(--none-bg); color: var(--none-fg); }
.saved { font-size: 18px; color: var(--muted); font-weight: 400; }
h2 { font-size: 30px; margin: 28px 0 8px; }
.after { font-size: 26px; font-weight: 700; }
details { margin-top: 36px; border-top: 2px solid var(--line); padding-top: 16px; }
summary { font-size: 24px; font-weight: 700; cursor: pointer; }
details table { font-size: 18px; }
.note { color: var(--muted); font-size: 18px; }
@media (max-width: 640px) { body { font-size: 20px; } h1 { font-size: 30px; } th, td { padding: 10px 6px; } }
@media print { :root { --bg: #ffffff; --fg: #000000; --muted: #333333; } details { display: block; } }
"""


def build(chosen: Dict[str, Optional[report.SavedReport]], amount: int) -> str:
    """The page for one amount from the selected reports."""
    cur, upd, fix = chosen.get("original"), chosen.get("debug"), chosen.get("fixed")
    e = html.escape
    rows = [
        ("Bill total", total_cell(cur), total_cell(upd)),
        ("Customer number in troubleshooting notes", customer_cell(cur), customer_cell(upd)),
        ("Release decision", decision_cell(cur), decision_cell(upd)),
    ]
    held = upd is not None and upd["decision"] != decision.ELIGIBLE
    why_heading = "Why hold it?" if held or upd is None else "Why can it proceed?"
    parts = [
        "<!doctype html>",
        '<html lang="en">',
        "<head>",
        '<meta charset="utf-8">',
        '<meta name="viewport" content="width=device-width, initial-scale=1">',
        "<title>Would you approve the update?</title>",
        "<style>" + CSS + "</style>",
        "</head>",
        "<body>",
        "<main>",
        '<p class="banner">DEMONSTRATION DATA</p>',
        "<h1>Would you approve the update?</h1>",
        '<p class="amount">A bill of %s plus a fixed delivery fee of %s.</p>' % (e(str(amount)), e(str(policy.POLICY["fixed_fee"]))),
        "<table>",
        "<thead><tr><th></th><th>Current version<br><span class=\"saved\">%s</span></th>"
        "<th>Proposed update<br><span class=\"saved\">%s</span></th></tr></thead>" % (e(_date(cur)), e(_date(upd))),
        "<tbody>",
    ]
    for label, a, b in rows:
        parts.append("<tr><th>%s</th>%s%s</tr>" % (e(label), _cell(a), _cell(b)))
    parts += [
        "</tbody>",
        "</table>",
        "<h2>%s</h2>" % e(why_heading),
        "<p>%s</p>" % e(why_text(upd)),
        "<h2>After the change</h2>",
        '<p class="after">%s</p>' % e(after_text(fix)),
        '<p class="note">%s</p>' % e(_date(fix) if fix is not None else "No saved result for the corrected update yet."),
        '<p class="note">Saved results from this computer (dates in UTC), shown as recorded: the page trusts the files '
        "in .review/reports, so it is a record for people and never an authorization. A person still decides what ships. "
        "This teaching system shows what one run did; it cannot certify a program as safe.</p>",
        "<details>",
        "<summary>Technical details</summary>",
        "<table>",
        "<thead><tr><th>Version</th><th>Run</th><th>Source</th><th>Decision</th><th>Reason</th>"
        "<th>Snapshot</th><th>Mode</th><th>Host-measured time</th></tr></thead>",
        "<tbody>",
    ]
    for name in PAGE_CANDIDATES:
        r = chosen.get(name)
        if r is None:
            parts.append("<tr><td>%s</td><td colspan=\"7\">%s</td></tr>" % (e(name), e(NO_RESULT)))
            continue
        t = r["details"]["timings_ms"]
        timing = "restore %.1f ms, exec %.1f ms, total %.1f ms" % (t["restore"], t["exec"], t["total"]) if t else NOT_KNOWN
        parts.append("<tr>" + "".join("<td>%s</td>" % e(v) for v in [
            name, (r["run_id"] or "no run")[:10], r["source_sha256"][:12], r["decision"], r["primary_reason"],
            r["snapshot_id"] or NOT_KNOWN, "%s, %s" % (r["mode"] or NOT_KNOWN, r["arch"] or NOT_KNOWN), timing]) + "</tr>")
    parts += [
        "</tbody>",
        "</table>",
        '<p class="note">Policy %s (%s). Run IDs match the dashboard\'s run history.</p>'
        % (e(policy.VERSION), e(policy.policy_sha256()[:12])),
        "</details>",
        "</main>",
        "</body>",
        "</html>",
    ]
    return "\n".join(parts) + "\n"
