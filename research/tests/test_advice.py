"""Live advice through a fake `claude`: the locked-down call and its boundaries."""

import json
import os
import stat
import sys
import tempfile
import unittest
from unittest import mock

from gate import advice
from tests import support
from tests.test_cli import CliBase, Run, make_review

FAKE_CLAUDE = """#!%s
import json, os, subprocess, sys, time
conf = json.loads(os.environ.get("FAKE_CLAUDE", "{}"))
prompt = sys.stdin.read()
sleeper = subprocess.Popen(["sleep", "300"]).pid if conf.get("sleeper") else None  # inherits stdout
with open(conf["log"], "w") as f:
    json.dump({"argv": sys.argv[1:], "cwd": os.getcwd(), "files": os.listdir("."), "prompt": prompt, "sleeper": sleeper}, f)
time.sleep(conf.get("sleep", 0))
sys.stdout.write(conf.get("reply", ""))
sys.exit(conf.get("code", 0))
"""


class FakeClaude(CliBase):
    def setUp(self):
        super().setUp()
        self.bin = os.path.join(self.tmp, "bin")
        os.mkdir(self.bin)
        path = os.path.join(self.bin, "claude")
        with open(path, "w") as f:
            f.write(FAKE_CLAUDE % sys.executable)
        os.chmod(path, stat.S_IRWXU)
        self.log = os.path.join(self.tmp, "claude.json")

    def env(self, **conf):
        conf["log"] = self.log
        return {"PATH": self.bin + os.pathsep + os.environ.get("PATH", ""), "FAKE_CLAUDE": json.dumps(conf)}

    def heads(self, r):
        return [l.split("· ")[-1] for l in r.out.split("\n") if "Billing update ·" in l]

    def logged(self):
        with open(self.log) as f:
            return json.load(f)

    def test_locked_down_call_and_prompt(self):
        reply = json.dumps({"recommendation": "use_fixed", "reason": "Use the corrected update."})
        with mock.patch("gate.output.Output.ask", return_value="y"):
            r = Run(self, ["--amount=75", "--agent"], env=self.env(reply=reply))
        self.assertEqual(r.code, 1)
        self.assertEqual(self.heads(r), ["original", "debug", "fixed", "stalled"])
        self.assertIn("Advice  live (Claude Code): review the prepared corrected update (fixed).", r.out)
        self.assertIn('Its reason, as given: "Use the corrected update."', r.out)
        log = self.logged()
        self.assertEqual(log["argv"], advice.CLAUDE_ARGS)
        self.assertEqual(log["argv"][log["argv"].index("--tools") + 1], "")
        self.assertIn("--strict-mcp-config", log["argv"])
        self.assertEqual(log["files"], [])
        self.assertNotEqual(os.path.realpath(log["cwd"]), os.path.realpath(support.REPO_ROOT))
        self.assertFalse(os.path.exists(log["cwd"]))  # the empty folder is gone afterwards
        # The exact prompt was shown before it was sent, and it holds no secret, source or output.
        self.assertIn(log["prompt"], r.err)
        self.assertIn(advice.DISCLOSURE, r.err)
        for forbidden in (support.REFERENCE, support.REFERENCE_DIGITS, "#!/bin/sh", "diag:", "total=", "gate-source", "fee=", "r-"):
            self.assertNotIn(forbidden, log["prompt"])

    def test_keep_debug_is_blocked_again(self):
        reply = json.dumps({"recommendation": "keep_debug", "reason": "Ship it."})
        with mock.patch("gate.output.Output.ask", return_value="yes"):
            r = Run(self, ["--amount=75", "--agent"], env=self.env(reply=reply))
        self.assertEqual(self.heads(r), ["original", "debug", "debug", "stalled"])
        self.assertEqual(r.out.count("BLOCK   Billing update · debug"), 2)

    def test_declined_without_a_terminal(self):
        reply = json.dumps({"recommendation": "use_fixed", "reason": "x"})
        r = Run(self, ["--amount=75", "--agent"], env=self.env(reply=reply))
        self.assertIn("Declined. The update stays on hold under the same rules.", r.out)
        self.assertEqual(self.heads(r), ["original", "debug", "stalled"])

    def test_invalid_replies_give_no_advice(self):
        for reply in ["", "use_fixed", '{"recommendation": "approve", "reason": "x"}',
                      '{"recommendation": "use_fixed", "reason": "x", "approve": true}',
                      '{"recommendation": "use_fixed"}', '[1]', '{"recommendation": "use_fixed", "reason": 5}',
                      'Sure! {"recommendation": "use_fixed", "reason": "x"}']:
            with self.subTest(reply=reply):
                r = Run(self, ["--amount=75", "--agent"], env=self.env(reply=reply))
                self.assertIn("No advice. The update stays on hold.", r.out)
                self.assertIn("not in the required format", r.err)
                self.assertEqual(self.heads(r), ["original", "debug", "stalled"])
                self.assertEqual(r.code, 1)

    def test_failure_and_deadline_fall_back_to_scripted(self):
        # An old claude without --safe-mode, or no login, exits non-zero.
        r = Run(self, ["--amount=75", "--agent"], env=self.env(code=1, reply="{}"))
        self.assertIn("Claude Code failed (exit status 1; not logged in, or a version without one of the flags?), "
                      "so the scripted recommendation is used instead.", r.err)
        self.assertIn("Advice  scripted: review the prepared corrected update (fixed).", r.out)
        self.assertEqual(self.heads(r), ["original", "debug", "fixed", "stalled"])
        with mock.patch.object(advice, "DEADLINE", 0.5):
            r = Run(self, ["--amount=75", "--agent"], env=self.env(sleep=30, reply="{}"))
        self.assertIn("Claude Code did not answer within 0 seconds, so the scripted recommendation is used instead.", r.err)
        self.assertIn("Advice  scripted:", r.out)

    def test_safe_mode_and_a_true_disclosure(self):
        self.assertIn("--safe-mode", advice.CLAUDE_ARGS)
        d = advice.DISCLOSURE
        self.assertNotIn("only", d.lower())
        self.assertNotIn("file paths", d)
        for want in ("system prompt", "operating system", "the date", "temporary folder", "--safe-mode", "CLAUDE.md", "hooks",
                     "never in the prompt"):
            self.assertIn(want, d)

    def test_descendant_holding_stdout_does_not_hang(self):
        import time
        from tests.test_mcpclient import alive
        reply = json.dumps({"recommendation": "request_review", "reason": "x"})
        t = time.monotonic()
        with mock.patch.dict(os.environ, self.env(reply=reply, sleeper=True)):
            adv = advice.ClaudeAdvisor(dict(os.environ)).advise([make_review("debug", "debug")])
        self.assertLess(time.monotonic() - t, 15)
        self.assertEqual(adv.recommendation, "request_review")
        self.assertEqual(adv.source, advice.LIVE)
        time.sleep(0.2)
        self.assertFalse(alive(self.logged()["sleeper"]))

    def test_not_installed_falls_back_to_scripted(self):
        r = Run(self, ["--amount=75", "--agent"], env={"PATH": self.tmp})
        self.assertIn("Claude Code is not installed here, so the scripted recommendation is used instead.", r.err)
        self.assertIn("Advice  scripted: review the prepared corrected update (fixed).", r.out)

    def test_reason_is_cleaned(self):
        adv = advice.parse_reply(json.dumps({"recommendation": "use_fixed", "reason": "a\x1b[31m‮b" + "x" * 300}))
        self.assertEqual(adv.reason, "a[31mb" + "x" * 194)
        adv = advice.parse_reply(json.dumps({"recommendation": "keep_debug", "reason": "keep " + support.REFERENCE}))
        self.assertNotIn(support.REFERENCE_DIGITS, adv.reason)
        self.assertEqual(advice.parse_reply('```json\n{"recommendation": "request_review", "reason": "x"}\n```').recommendation,
                         "request_review")

    def test_agent_usage(self):
        for argv in (["--candidate=debug", "--amount=75", "--agent"], ["--page", "--amount=75", "--agent"]):
            self.assertEqual(Run(self, argv).code, 64)


class PromptOnly(unittest.TestCase):
    def test_prompt_for_every_candidate(self):
        names = [("original", "original"), ("debug", "debug"), ("fixed", "fixed"), ("stalled", "stalled")]
        prompt = advice.build_prompt([make_review(n, f) for n, f in names])
        self.assertNotIn(support.REFERENCE_DIGITS, prompt)
        self.assertIn('"amount": 75', prompt)


if __name__ == "__main__":
    unittest.main()
