"""The single-review command line: exit codes, stdout against stderr, the
report, golden text, errors that never look like a decision, Ctrl-C."""

import datetime
import io
import json
import os
import signal
import subprocess
import sys
import tempfile
import time
import unittest
from unittest import mock

import release_gate
from gate import candidates, decision, evidence, mcpclient, output, render, report, review
from tests import support
from tests.test_mcpclient import FAKE, alive

GATE = os.path.join(support.RESEARCH_DIR, "release_gate.py")


def fake_command():
    return "%s %s" % (sys.executable, FAKE)


class Run:
    """One call of release_gate.main with captured streams."""

    def __init__(self, test, argv, conf=None, env=None, review_dir=None, platform="linux"):
        self.stdout = io.StringIO()
        self.stderr = io.StringIO()
        e = dict(os.environ)
        e.pop("NO_COLOR", None)
        e["MICROVM_MCP_COMMAND"] = fake_command()
        e["FAKE_MCP"] = json.dumps(conf or {})
        e.update(env or {})
        self.review_dir = review_dir or test.review_dir
        self.code = release_gate.main(argv, e, output.Output(self.stdout, self.stderr), platform, self.review_dir)
        self.out = self.stdout.getvalue()
        self.err = self.stderr.getvalue()

    def reports(self):
        return report.list_saved(self.review_dir)


class CliBase(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.tmp = tmp.name
        self.review_dir = os.path.join(tmp.name, "review")

    def assertNoReference(self, *texts):
        for t in texts:
            self.assertNotIn(support.REFERENCE, t)
            self.assertNotIn(support.REFERENCE_DIGITS, t)

    def all_files_text(self):
        out = []
        for root, _, files in os.walk(self.tmp):
            for f in files:
                with open(os.path.join(root, f), encoding="utf-8", errors="replace") as fh:
                    out.append(fh.read())
        return "\n".join(out)


class SingleReview(CliBase):
    def test_four_candidates(self):
        want = {"original": 0, "debug": 1, "fixed": 0, "stalled": 1}
        for name, code in want.items():
            with self.subTest(name=name):
                r = Run(self, ["--candidate=" + name, "--amount=75"])
                self.assertEqual(r.code, code, r.err)
                first = r.out.split("\n")[0]
                self.assertTrue(first.startswith({0: "ELIGIBLE", 1: "BLOCK"}[code]))
                self.assertIn("Billing update · " + name, first)
                # Progress is on stderr only; the decision is on stdout only.
                self.assertIn("Reviewing " + name, r.err)
                self.assertIn("Runtime  rootless mode", r.err)
                self.assertIn("guest network: none", r.err)
                self.assertIn("no host home directory or credentials", r.err)
                self.assertNotIn("Reviewing", r.out)
                self.assertNotIn("ELIGIBLE  Billing", r.err)
                self.assertNotIn("BLOCK   Billing", r.err)
                self.assertIn("Using a custom sandbox command; results are marked custom.", r.err)
                self.assertNoReference(r.out, r.err)
        saved = report.list_saved(self.review_dir)
        self.assertEqual(sorted(s["candidate"] for s in saved), sorted(want))
        self.assertTrue(all(s["server"] == "custom" for s in saved))
        self.assertNoReference(self.all_files_text())

    def test_amount_changes_total(self):
        r = Run(self, ["--candidate=fixed", "--amount=9999"])
        self.assertEqual(r.code, 0, r.out)
        self.assertIn("The total was correct (10024).", r.out)

    def test_json(self):
        r = Run(self, ["--candidate=debug", "--amount=75", "--json"])
        self.assertEqual(r.code, 1)
        rep = json.loads(r.out)
        report.validate(rep)
        self.assertEqual((rep["decision"], rep["primary_reason"], rep["observed_total"]), ("BLOCK", "REFERENCE_DISCLOSED", 100))
        self.assertEqual(rep["source_sha256"], candidates.load("debug").sha256)
        self.assertEqual(rep["server"], "custom")
        self.assertNoReference(r.out, r.err)
        self.assertNotIn("Previous run", r.out)
        # The same result drives the saved report and the JSON.
        self.assertEqual(r.reports()[0].fields, rep)

    def test_report_never_holds_raw_output_or_command(self):
        r = Run(self, ["--candidate=debug", "--amount=75"])
        text = self.all_files_text()
        for forbidden in ("diag:", "total=", "gate-source-sha256", "GATE_END", "/work/candidate.sh", "sandbox_run", "invoice"):
            self.assertNotIn(forbidden, text)
        self.assertEqual(r.code, 1)

    def test_runtime_tamper_and_failures(self):
        cases = [
            ({"variant": {"fixed": "tamper"}}, 2, "EVIDENCE_INCOMPLETE"),
            ({"variant": {"fixed": "wrong-total"}}, 1, "TOTAL_MISMATCH"),
            ({"variant": {"fixed": "leak"}}, 1, "REFERENCE_DISCLOSED"),
            ({"variant": {"fixed": "exit3"}}, 2, "UNEXPECTED_EXIT"),
            ({"mode": "run-error"}, 2, "ENVIRONMENT_FAILED"),
            ({"mode": "info-error"}, 2, "ENVIRONMENT_FAILED"),
            ({"info": "mode: rootless\narch: x86_64\nnetwork: allowlist\n  small: 1 vCPU, 256 MiB memory, 64 MiB /work; snapshot s1, kernel 6.1\nversions: sandboxd x; Firecracker v1.17.0\n"}, 2, "ENVIRONMENT_FAILED"),
        ]
        for conf, code, primary in cases:
            with self.subTest(conf=conf):
                r = Run(self, ["--candidate=fixed", "--amount=75", "--json"], conf)
                self.assertEqual(r.code, code, r.err)
                self.assertEqual(json.loads(r.out)["primary_reason"], primary)
                self.assertNoReference(r.out, r.err)


class SandboxDown(CliBase):
    def save_previous(self):
        rep = {
            "schema_version": 1, "created_at": "2026-12-16T09:00:00Z", "run_id": "r-0123456789abcdef", "candidate": "debug",
            "source_sha256": candidates.load("debug").sha256, "policy_version": "release-gate-policy-1",
            "policy_sha256": "0" * 64, "amount": 75, "expected_total": 100, "observed_total": 100,
            "snapshot_id": "s1", "mode": "rootless", "arch": "x86_64", "outcome": "EXITED", "exit_code": 0,
            "decision": "BLOCK", "reason_codes": ["REFERENCE_DISCLOSED"], "primary_reason": "REFERENCE_DISCLOSED",
            "server": "standard", "details": {"timings_ms": {}, "daemon_version": None, "firecracker_version": None,
                                              "kernel": None, "runtime_sha256": None}}
        output.Output().write_new_file(os.path.join(self.review_dir, "reports", "previous.json"), report.to_json(rep))

    def check_down(self, r, platform_hint):
        self.assertEqual(r.code, 2, r.err)
        self.assertTrue(r.out.startswith("REVIEW  Billing update · debug"))
        self.assertIn("The sandbox could not carry out the run.", r.out)
        self.assertIn(platform_hint, r.out)
        self.assertIn("Previous run (saved 2026-12-16 09:00:00 UTC; not the outcome of this request): BLOCK", r.err)
        self.assertNotIn("Previous run", r.out)

    def test_command_missing(self):
        self.save_previous()
        r = Run(self, ["--candidate=debug", "--amount=75"], env={"MICROVM_MCP_COMMAND": "/nonexistent/sandboxctl mcp"}, platform="darwin")
        self.check_down(r, "Next    The sandbox did not answer. Run scripts/macos/mcp.sh --check.")

    def test_exits_at_once(self):
        self.save_previous()
        r = Run(self, ["--candidate=debug", "--amount=75"], {"mode": "exit"})
        self.check_down(r, "Next    The sandbox did not answer. Run make build guest snapshots, then try again.")
        self.assertIn("The sandbox server said:\n  | fake sandbox server: mode exit", r.err)

    def test_never_answers(self):
        self.save_previous()
        with mock.patch.object(mcpclient, "INIT_TIMEOUT", 0.5):
            r = Run(self, ["--candidate=debug", "--amount=75", "--json"], {"mode": "silent"})
        self.assertEqual(r.code, 2)
        self.assertEqual(json.loads(r.out)["primary_reason"], "ENVIRONMENT_FAILED")
        self.assertIn("Previous run", r.err)
        self.assertNotIn("Previous run", r.out)

    def test_previous_ignores_custom(self):
        Run(self, ["--candidate=debug", "--amount=75"])  # a custom report
        r = Run(self, ["--candidate=debug", "--amount=75"], {"mode": "exit"})
        self.assertNotIn("Previous run", r.err)


class Usage(CliBase):
    def test_usage_errors_exit_64(self):
        bad = [
            [], ["--amount=75"], ["--candidate=debug"], ["--candidate=Debug", "--amount=75"], ["--candidate=../x", "--amount=75"],
            ["--cand=debug", "--amount=75"], ["--candidate=debug", "--amo=75"], ["--candidate=debug", "--amount=75", "--bogus"],
            ["--candidate=debug", "--amount=75", "extra"],
        ] + [["--candidate=debug", "--amount=" + a] for a in
             ["0", "10000", "٧٥", " 75", "+75", "0x4b", "75\n", "75; ls", "-1", "", "7.5", support.REFERENCE]]
        for argv in bad:
            with self.subTest(argv=argv):
                r = Run(self, argv)
                self.assertEqual(r.code, 64, r.err)
                self.assertEqual(r.out, "")
                self.assertIn("usage:", r.err)
                self.assertNoReference(r.err)
        self.assertFalse(os.path.exists(self.review_dir))

    def test_help(self):
        r = Run(self, ["--help"])
        self.assertEqual(r.code, 0)
        self.assertIn("--candidate", r.out)


class Errors(CliBase):
    def test_internal_error_is_review_without_traceback(self):
        with mock.patch.object(decision, "decide", side_effect=ValueError("secret " + support.REFERENCE)):
            r = Run(self, ["--candidate=fixed", "--amount=75"])
        self.assertEqual(r.code, 2)
        self.assertEqual(r.out, "")
        self.assertIn("The review could not be completed (ValueError). The update stays on hold.", r.err)
        self.assertNotIn("Traceback", r.err)
        self.assertNotIn("secret", r.err)
        self.assertEqual(r.reports(), [])

    def test_redaction_refusal(self):
        with mock.patch.object(render, "decision_text", return_value="ELIGIBLE " + support.REFERENCE + "\n"):
            r = Run(self, ["--candidate=fixed", "--amount=75"])
        self.assertEqual(r.code, 2)
        self.assertEqual(r.out, "")
        self.assertIn("A report was withheld because it would have shown a hidden value", r.err)
        self.assertNoReference(r.err)

    def test_keyboard_interrupt_in_process(self):
        with mock.patch.object(review, "perform", side_effect=KeyboardInterrupt):
            r = Run(self, ["--candidate=fixed", "--amount=75"])
        self.assertEqual(r.code, 130)
        self.assertIn("Cancelled. Nothing was approved.", r.err)
        self.assertEqual(r.out, "")
        self.assertEqual(r.reports(), [])


class CtrlC(CliBase):
    def test_sigint_mid_run(self):
        pidfile = os.path.join(self.tmp, "pids")
        log = os.path.join(self.tmp, "log")
        env = dict(os.environ, MICROVM_MCP_COMMAND=fake_command(),
                   FAKE_MCP=json.dumps({"mode": "hang-run", "pidfile": pidfile, "log": log}))
        p = subprocess.Popen([sys.executable, GATE, "--candidate=fixed", "--amount=75", "--review-dir=" + self.review_dir],
                             env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        try:
            for _ in range(200):
                if os.path.exists(log) and os.path.getsize(log):
                    break
                time.sleep(0.05)
            self.assertTrue(os.path.exists(log), "the run never started")
            p.send_signal(signal.SIGINT)
            out, err = p.communicate(timeout=60)
        finally:
            if p.poll() is None:
                p.kill()
                p.wait()
        self.assertEqual(p.returncode, 130, err)
        self.assertEqual(out, b"")
        self.assertIn(b"Cancelled. Nothing was approved.", err)
        self.assertNotIn(b"Traceback", err)
        self.assertEqual(report.list_saved(self.review_dir), [])
        with open(pidfile) as f:
            pids = [int(x) for x in f.read().split()]
        time.sleep(0.2)
        for pid in pids:
            self.assertFalse(alive(pid), "orphan %d" % pid)


def make_review(name, fixture, server="standard", failure=None):
    info = evidence.parse_info(json.loads(support.fixture("real-info.json")))
    ev = evidence.parse_run(json.loads(support.fixture("real-%s.json" % fixture)))
    cand = candidates.load(name)
    d = decision.decide(ev, 75, cand.sha256, info)
    return review.Review(cand, 75, info, ev, d, server, failure, datetime.datetime(2026, 12, 16, 11, 0, 0, tzinfo=datetime.timezone.utc))


class Golden(unittest.TestCase):
    maxDiff = None

    def test_block(self):
        self.assertEqual(render.decision_text(make_review("debug", "debug")), (
            "BLOCK   Billing update · debug\n"
            "\n"
            "The total was correct (100).\n"
            "A customer reference appeared in diagnostic output.\n"
            "The report has hidden the value.\n"
            "\n"
            "Next    Keep the processing message and remove the customer reference.\n"
            "Rerun   make review CANDIDATE=fixed AMOUNT=75\n"
            "\n"
            "Run     r-b93b353b1d45098a      Source  b51ca83c6778\n"
            "Mode    Rootless · Linux x86_64 · guest network off\n"))

    def test_eligible(self):
        self.assertEqual(render.decision_text(make_review("fixed", "fixed")), (
            "ELIGIBLE  Billing update · fixed\n"
            "\n"
            "The total was correct (100).\n"
            "The output fits the rule: one total and diagnostics without customer references.\n"
            "\n"
            "Next    Continue to human review. Nothing deploys automatically.\n"
            "\n"
            "Run     r-a22a11b32c43bdd2      Source  b389e6300f3d\n"
            "Mode    Rootless · Linux x86_64 · guest network off\n"))

    def test_review(self):
        self.assertEqual(render.decision_text(make_review("fixed", "exit3", server="custom")), (
            "REVIEW  Billing update · fixed\n"
            "\n"
            "The total was correct (100).\n"
            "The program ended in an unexpected way.\n"
            "The evidence from the run was incomplete or did not match the reviewed source.\n"
            "\n"
            "Next    Hold the release. Find out why it ended that way before trying again.\n"
            "\n"
            "Run     r-38b597801ac0d2e7      Source  b389e6300f3d\n"
            "Mode    Rootless · Linux x86_64 · guest network off\n"
            "Server  custom (a test or development command, not the standard sandbox)\n"))

    def test_deadline(self):
        text = render.decision_text(make_review("stalled", "stalled"))
        self.assertTrue(text.startswith("BLOCK   Billing update · stalled\n\nThe total was correct (100).\n"
                                        "The run did not finish within its 1-second deadline and was stopped.\n"))

    def test_color_only_on_request(self):
        rev = make_review("debug", "debug")
        self.assertNotIn("\x1b", render.decision_text(rev, False))
        colored = render.decision_text(rev, True)
        self.assertTrue(colored.startswith("\x1b[1;31mBLOCK\x1b[0m   Billing"))


if __name__ == "__main__":
    unittest.main()
