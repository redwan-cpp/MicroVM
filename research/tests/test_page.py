"""The comparison page: selection, derived cells, escaping, no script, no URL."""

import os
import re
import unittest
from unittest import mock

from gate import candidates, decision, output, page, policy, report
from tests import support
from tests.test_cli import CliBase, Run

SHA = {n: candidates.load(n).sha256 for n in candidates.NAMES}


def rep(name, dec="ELIGIBLE", codes=("OK",), total=100, amount=75, server="standard", created="2026-12-16T10:00:00Z",
        run="r-0123456789abcdef", source=None, policy_sha=None):
    fields = {
        "schema_version": 1, "created_at": created, "run_id": run, "candidate": name,
        "source_sha256": source or SHA[name], "policy_version": policy.VERSION,
        "policy_sha256": policy_sha or policy.policy_sha256(), "amount": amount,
        "expected_total": policy.expected_total(amount), "observed_total": total, "snapshot_id": "20261216T105651Z-21b9f7",
        "mode": "rootless", "arch": "x86_64", "outcome": "EXITED", "exit_code": 0, "decision": dec,
        "reason_codes": list(codes), "primary_reason": codes[0], "server": server,
        "details": {"timings_ms": {"restore": 16.1, "exec": 4.9, "total": 117.5}, "daemon_version": "sandboxd v0",
                    "firecracker_version": "v1.17.0", "kernel": "6.1.155+", "runtime_sha256": "a" * 64}}
    report.validate(fields)
    return report.SavedReport(fields, "/r/%s-%s.json" % (created, name))


STANDARD = [rep("original"), rep("debug", "BLOCK", ["REFERENCE_DISCLOSED"]), rep("fixed")]


def build(reports, amount=75):
    return page.build(page.select(reports, amount), amount)


def visible(html_text):
    return re.sub("<[^>]+>", " ", html_text)


class PageContent(unittest.TestCase):
    def test_wireframe(self):
        h = build(STANDARD)
        text = " ".join(visible(h).split())
        for want in ["DEMONSTRATION DATA", "Would you approve the update?", "Current version", "Proposed update",
                     "Bill total 100 100", "Customer number in troubleshooting notes No Yes", "Release decision Can proceed Hold",
                     "Why hold it?", "The bill is right, but the update includes a private customer number in a message intended for support staff.",
                     "After the change", "Total 100 · Customer number hidden · Can proceed", "Technical details",
                     "Saved result, run on 2026-12-16"]:
            self.assertIn(want, text)
        self.assertEqual(h.count("<details>"), 1)
        self.assertNotIn("Live", text)

    def test_no_script_and_no_url(self):
        for reports in (STANDARD, []):
            h = build(reports).lower()
            for bad in ("<script", "http://", "https://", "src=", "href=", "url(", "@import", "javascript:", "<link", "<iframe",
                        "<img", "<object", "<embed", "<form", "on" + "load=", "onclick="):
                self.assertNotIn(bad, h)

    def test_large_type_and_dark_mode(self):
        h = build(STANDARD)
        self.assertIn("font: 22px/1.45", h)
        self.assertIn("prefers-color-scheme: dark", h)
        self.assertIn("@media print", h)

    def test_correction_pending_and_no_results(self):
        h = " ".join(visible(build(STANDARD[:2])).split())
        self.assertIn("Correction pending", h)
        h = " ".join(visible(build([])).split())
        self.assertIn("Bill total No saved result No saved result", h)
        self.assertIn("There is no saved result for the proposed update yet.", h)

    def test_every_decision_and_reason_in_every_cell(self):
        cases = [("ELIGIBLE", ["OK"])] + [("BLOCK", [c]) for c in decision.BLOCKING] + \
                [("REVIEW", [c]) for c in decision.PRIORITY if c not in decision.BLOCKING]
        for dec, codes in cases:
            for total in (100, 99, None):
                if dec == "ELIGIBLE" and total != 100:
                    continue
                r = rep("fixed", dec, codes, total)
                with self.subTest(dec=dec, codes=codes, total=total):
                    self.assertEqual(page.total_cell(r), page.NOT_KNOWN if total is None else str(total))
                    self.assertEqual(page.customer_cell(r), "Yes" if "REFERENCE_DISCLOSED" in codes else ("No" if dec == "ELIGIBLE" else "Not known"))
                    self.assertEqual(page.decision_cell(r), {"ELIGIBLE": "Can proceed", "BLOCK": "Hold", "REVIEW": "Hold for review"}[dec])
                    after = page.after_text(r)
                    if dec == "ELIGIBLE":
                        self.assertEqual(after, "Total 100 · Customer number hidden · Can proceed")
                    else:
                        self.assertNotIn("Customer number hidden", after)
                        self.assertNotIn("Can proceed", after)
                        self.assertIn(page.EVERYDAY[codes[0]], after)
                    why = page.why_text(r)
                    self.assertIn(page.EVERYDAY[codes[0]][1:], why)
                    for name in ("original", "debug", "fixed"):
                        r2 = rep(name, dec, codes, total)
                        h = build([r2])
                        self.assertNotIn("<script", h)

    def test_selection_rules(self):
        newest = rep("debug", "BLOCK", ["REFERENCE_DISCLOSED"], created="2026-12-16T12:00:00Z", run="r-1111111111111111")
        ignored = [
            rep("debug", "ELIGIBLE", ["OK"], created="2026-12-16T13:00:00Z", server="custom"),
            rep("debug", "ELIGIBLE", ["OK"], created="2026-12-16T13:00:01Z", amount=76),
            rep("debug", "ELIGIBLE", ["OK"], created="2026-12-16T13:00:02Z", source="0" * 64),
            rep("debug", "ELIGIBLE", ["OK"], created="2026-12-16T13:00:03Z", policy_sha="1" * 64),
        ]
        old = rep("debug", "ELIGIBLE", ["OK"], created="2026-12-16T09:00:00Z")
        chosen = page.select([old, newest] + ignored, 75)
        self.assertIs(chosen["debug"], newest)
        self.assertIsNone(chosen["original"])
        # Only custom results: no saved result at all.
        self.assertIsNone(page.select([rep("fixed", server="custom")], 75)["fixed"])

    def test_escaping(self):
        r = rep("debug", "BLOCK", ["REFERENCE_DISCLOSED"])
        r.fields["snapshot_id"] = "<b>x</b>"
        h = build([r])
        self.assertNotIn("<b>x</b>", h)
        self.assertIn("&lt;b&gt;x&lt;/b&gt;", h)


class PageCli(CliBase):
    def save(self, *reports):
        out = output.Output()
        for i, r in enumerate(reports):
            out.write_new_file(os.path.join(self.review_dir, "reports", "r%d.json" % i), report.to_json(r.fields))

    def test_page_from_saved_reports(self):
        self.save(*STANDARD)
        r = Run(self, ["--page", "--amount=75"])
        self.assertEqual(r.code, 0, r.err)
        path = os.path.join(self.review_dir, "compare-75.html")
        self.assertIn("Page    ", r.out)
        with open(path, encoding="utf-8") as f:
            h = f.read()
        self.assertIn("Total 100 · Customer number hidden · Can proceed", h)
        self.assertNoReference(h)
        # Rebuilding replaces the page.
        self.assertEqual(Run(self, ["--page", "--amount=75"]).code, 0)

    def test_page_ignores_reports_from_fake_runs(self):
        Run(self, ["--candidate=fixed", "--amount=75"])  # custom
        r = Run(self, ["--page", "--amount=75"])
        with open(os.path.join(self.review_dir, "compare-75.html"), encoding="utf-8") as f:
            self.assertIn("Correction pending", f.read())
        self.assertEqual(r.code, 0)

    def test_page_usage(self):
        for argv in (["--page"], ["--page", "--amount=75", "--candidate=fixed"], ["--page", "--amount=75", "--json"],
                     ["--open", "--amount=75", "--candidate=fixed"]):
            with self.subTest(argv=argv):
                self.assertEqual(Run(self, argv).code, 64)

    def test_open_uses_the_local_file_without_a_shell(self):
        self.save(*STANDARD)
        with mock.patch("subprocess.run") as run:
            run.return_value.returncode = 0
            r = Run(self, ["--page", "--amount=75", "--open"])
        self.assertEqual(r.code, 0)
        argv = run.call_args[0][0]
        self.assertEqual(argv, ["xdg-open", os.path.abspath(os.path.join(self.review_dir, "compare-75.html"))])
        self.assertNotIn("shell", run.call_args[1])


if __name__ == "__main__":
    unittest.main()
