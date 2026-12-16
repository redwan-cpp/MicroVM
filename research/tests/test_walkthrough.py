"""The walkthrough and the advice boundary (scripted and stand-in advisors)."""

import json
import unittest
from unittest import mock

import release_gate
from gate import advice
from tests import support
from tests.test_cli import CliBase, Run


class FixedAdvisor:
    def __init__(self, rec, source="live (Claude Code)", fail=False):
        self.rec, self.source, self.fail = rec, source, fail

    def advise(self, reviews):
        if self.fail:
            raise RuntimeError("down")
        return advice.Advice(self.rec, "stand-in", self.source)


def run_with(test, adv, conf=None):
    with mock.patch.object(advice, "ScriptedAdvisor", return_value=adv):
        return Run(test, ["--amount=75"], conf)


class Walkthrough(CliBase):
    def test_scripted(self):
        r = Run(self, ["--amount=75"])
        self.assertEqual(r.code, 1)  # the last candidate's (stalled)
        order = [s["candidate"] for s in sorted(r.reports(), key=lambda s: s.path)]
        self.assertEqual(sorted(order), sorted(["original", "debug", "fixed", "stalled"]))
        self.assertIn("Advice  scripted: review the prepared corrected update (fixed).", r.out)
        lines = r.out.split("\n")
        heads = [l.split("· ")[-1] for l in lines if "Billing update ·" in l]
        self.assertEqual(heads, ["original", "debug", "fixed", "stalled"])
        self.assertIn("Final    BLOCK (stalled): the exit code is the last candidate's.", r.out)
        self.assertNoReference(r.out, r.err, self.all_files_text())

    def test_json_refused(self):
        r = Run(self, ["--amount=75", "--json"])
        self.assertEqual(r.code, 64)

    def test_keep_debug_leads_to_another_block(self):
        r = run_with(self, FixedAdvisor("keep_debug", source="scripted"))
        heads = [l.split("· ")[-1] for l in r.out.split("\n") if "Billing update ·" in l]
        self.assertEqual(heads, ["original", "debug", "debug", "stalled"])
        self.assertEqual(r.out.count("BLOCK   Billing update · debug"), 2)

    def test_request_review_and_failed_advice_keep_the_hold(self):
        for adv, text in [(FixedAdvisor("request_review", source="scripted"), "hold the update for a person to review"),
                          (FixedAdvisor(None, fail=True), "No advice. The update stays on hold.")]:
            with self.subTest(text=text):
                r = run_with(self, adv)
                self.assertIn(text, r.out)
                self.assertIn("No suggested version was reviewed. The update stays on hold.", r.out)
                heads = [l.split("· ")[-1] for l in r.out.split("\n") if "Billing update ·" in l]
                self.assertEqual(heads, ["original", "debug", "stalled"])

    def test_live_advice_declined_without_a_terminal(self):
        r = run_with(self, FixedAdvisor("use_fixed"))
        self.assertIn("Advice  live (Claude Code): review the prepared corrected update (fixed).", r.out)
        self.assertIn("Declined. The update stays on hold under the same rules.", r.out)
        heads = [l.split("· ")[-1] for l in r.out.split("\n") if "Billing update ·" in l]
        self.assertNotIn("fixed", heads)

    def test_live_advice_accepted(self):
        with mock.patch("gate.output.Output.ask", return_value="y"):
            r = run_with(self, FixedAdvisor("use_fixed"))
        heads = [l.split("· ")[-1] for l in r.out.split("\n") if "Billing update ·" in l]
        self.assertEqual(heads, ["original", "debug", "fixed", "stalled"])

    def test_scripted_advisor(self):
        from tests.test_cli import make_review
        self.assertEqual(advice.ScriptedAdvisor().advise([make_review("debug", "debug")]).recommendation, "use_fixed")
        self.assertEqual(advice.ScriptedAdvisor().advise([make_review("stalled", "stalled")]).recommendation, "request_review")
        self.assertEqual(advice.ScriptedAdvisor().advise([make_review("fixed", "fixed")]).recommendation, "request_review")

    def test_summary_is_redacted(self):
        from tests.test_cli import make_review
        s = json.dumps(advice.summary([make_review("original", "original"), make_review("debug", "debug")]))
        self.assertNoReference(s)
        for forbidden in ("diag", "total=", "#!/bin/sh", "gate-source", "r-"):
            self.assertNotIn(forbidden, s)


if __name__ == "__main__":
    unittest.main()
