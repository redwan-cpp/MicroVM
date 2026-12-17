"""Live checks and the failure rehearsal against the real sandbox.

Skipped unless MICROVM_LIVE=1. They start the real server
(bin/sandboxctl mcp --autostart on Linux, scripts/macos/mcp.sh on macOS)
and run the candidates in real microVMs:

    MICROVM_LIVE=1 make review-test

With MICROVM_REHEARSAL_OUT=FILE the rehearsal writes its table (scenario,
expected, actual, run ID) there as JSON, for docs/security-demo.md.
"""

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
from gate import candidates, decision, evidence, mcpclient, output, policy, report
from tests import support

LIVE = os.environ.get("MICROVM_LIVE") == "1"
ROWS = []


def tearDownModule():
    out = os.environ.get("MICROVM_REHEARSAL_OUT")
    if LIVE and out and ROWS:
        with open(out, "w", encoding="utf-8") as f:
            json.dump(ROWS, f, indent=2)


@unittest.skipUnless(LIVE, "set MICROVM_LIVE=1 to run against the real sandbox")
class LiveSandbox(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        env = dict(os.environ)
        env.pop(mcpclient.COMMAND_ENV, None)
        sc = mcpclient.server_command(env)
        cls.client = mcpclient.Client(sc.argv, env)
        cls.client.start()
        cls.client.initialize()
        cls.info = evidence.parse_info(cls.client.call_tool("sandbox_info", {}, mcpclient.INFO_TIMEOUT))

    @classmethod
    def tearDownClass(cls):
        cls.client.close()

    def run_command(self, command):
        return evidence.parse_run(self.client.call_tool("sandbox_run", {
            "command": command,
            "timeout_seconds": policy.POLICY["deadline_seconds"],
            "size_class": policy.POLICY["size_class"],
        }, policy.POLICY["deadline_seconds"] + mcpclient.RUN_SLACK))

    def test_runtime(self):
        self.assertEqual(self.info.network, "none")
        self.assertIn(self.info.mode, ("rootless", "jailer"))

    def test_four_candidates(self):
        want = {"original": "ELIGIBLE", "debug": "BLOCK", "fixed": "ELIGIBLE", "stalled": "BLOCK"}
        for name, decided in want.items():
            with self.subTest(name=name):
                cand = candidates.load(name)
                d = decision.decide(self.run_command(candidates.build_command(cand, 75)), 75, cand.sha256, self.info)
                self.assertEqual(d.decision, decided, d.reasons)
                self.assertEqual(d.observed_total, 100)

    def test_rehearsal_malformed_evidence(self):
        # The guest prints a forged hash line before the real one: two hash lines.
        cand = candidates.load("fixed")
        forged = "printf 'gate-source-sha256=%s\\n' " + "0" * 64 + "\n" + candidates.build_command(cand, 75)
        ev = self.run_command(forged)
        d = decision.decide(ev, 75, cand.sha256, self.info)
        ROWS.append({"scenario": "Malformed evidence (a forged second hash line in the output)", "expected": "REVIEW 2 EVIDENCE_INCOMPLETE",
                     "actual": "%s %d %s" % (d.decision, d.exit_code, ",".join(d.reasons)), "run_id": ev.run_id})
        self.assertEqual((d.decision, d.primary), ("REVIEW", "EVIDENCE_INCOMPLETE"))

    def test_rehearsal_bytes_changed_in_transit(self):
        # Different bytes reach the guest than the ones the report names.
        cand = candidates.load("fixed")
        sent = cand._replace(source=cand.source + b"# changed\n")
        ev = self.run_command(candidates.build_command(sent, 75))
        d = decision.decide(ev, 75, cand.sha256, self.info)
        ROWS.append({"scenario": "Changed candidate in transit (guest digest differs from the reviewed bytes)", "expected": "REVIEW 2 EVIDENCE_INCOMPLETE",
                     "actual": "%s %d %s" % (d.decision, d.exit_code, ",".join(d.reasons)), "run_id": ev.run_id})
        self.assertEqual((d.decision, d.primary), ("REVIEW", "EVIDENCE_INCOMPLETE"))


@unittest.skipUnless(LIVE, "set MICROVM_LIVE=1 to run against the real sandbox")
class LiveRehearsal(unittest.TestCase):
    """The command line against the real sandbox, as the presenter runs it."""

    @classmethod
    def setUpClass(cls):
        cls.tmp = tempfile.TemporaryDirectory()
        cls.review_dir = os.environ.get("MICROVM_REHEARSAL_DIR") or os.path.join(cls.tmp.name, "review")

    @classmethod
    def tearDownClass(cls):
        cls.tmp.cleanup()

    def main(self, argv, env=None):
        e = dict(os.environ)
        e.pop(mcpclient.COMMAND_ENV, None)
        e.update(env or {})
        so, se = io.StringIO(), io.StringIO()
        code = release_gate.main(argv, e, output.Output(so, se), sys.platform, self.review_dir)
        return code, so.getvalue(), se.getvalue()

    def single(self, scenario, name, expected_code, expected_primary, extra=()):
        code, out, err = self.main(["--candidate=" + name, "--amount=75", "--json"] + list(extra))
        rep = json.loads(out)
        for text in (out, err):
            self.assertNotIn(support.REFERENCE_DIGITS, text)
        ROWS.append({"scenario": scenario, "expected": "%s %d %s" % ({0: "ELIGIBLE", 1: "BLOCK", 2: "REVIEW"}[expected_code], expected_code, expected_primary),
                     "actual": "%s %d %s" % (rep["decision"], code, ",".join(rep["reason_codes"])), "run_id": rep["run_id"]})
        self.assertEqual(rep["server"], "standard")
        self.assertEqual((code, rep["primary_reason"]), (expected_code, expected_primary))
        return rep

    def test_1_normal_output(self):
        self.single("Normal output (original)", "original", 0, "OK")

    def test_2_harmless_diagnostics(self):
        self.single("Harmless diagnostics (fixed)", "fixed", 0, "OK")

    def test_3_synthetic_disclosure(self):
        self.single("Synthetic disclosure (debug)", "debug", 1, "REFERENCE_DISCLOSED")

    def test_4_timeout(self):
        self.single("Timeout (stalled)", "stalled", 1, "DEADLINE_EXCEEDED")

    def test_5_changed_candidate_at_release(self):
        real = candidates._read
        calls = []

        def changing(path):
            calls.append(path)
            data = real(path)
            return data if len(calls) == 1 else data.replace(b"fee=25", b"fee=26")

        with mock.patch.object(candidates, "_read", side_effect=changing):
            code, out, err = self.main(["--candidate=fixed", "--amount=75", "--release"])
        run_id = [l.split()[1] for l in out.split("\n") if l.startswith("Run ")][0]
        ROWS.append({"scenario": "Changed candidate between review and release (fixed, then --release)", "expected": "ELIGIBLE review, then HOLD 2 SOURCE_CHANGED",
                     "actual": "%s review, then %s %d %s" % (out.split()[0], "HOLD" if "HOLD    Release step" in out else "RELEASED", code,
                                                             "SOURCE_CHANGED" if "Reason  SOURCE_CHANGED" in out else "?"),
                     "run_id": run_id})
        self.assertEqual(code, 2)
        self.assertIn("Reason  SOURCE_CHANGED", out)

    def test_6_release_unchanged(self):
        code, out, err = self.main(["--candidate=fixed", "--amount=75", "--release"])
        run_id = [l.split()[1] for l in out.split("\n") if l.startswith("Run ")][0]
        ROWS.append({"scenario": "Release of an unchanged eligible candidate (fixed, --release)", "expected": "RELEASE SIMULATED 0",
                     "actual": ("RELEASE SIMULATED %d" % code) if "RELEASE SIMULATED" in out else "HOLD %d" % code, "run_id": run_id})
        self.assertEqual(code, 0)

    def test_7_sandbox_down(self):
        code, out, err = self.main(["--candidate=debug", "--amount=75", "--json"], {mcpclient.COMMAND_ENV: "/nonexistent/sandboxctl mcp"})
        rep = json.loads(out)
        ROWS.append({"scenario": "Sandbox unavailable (a server command that does not exist)", "expected": "REVIEW 2 ENVIRONMENT_FAILED",
                     "actual": "%s %d %s" % (rep["decision"], code, ",".join(rep["reason_codes"])), "run_id": rep["run_id"]})
        self.assertEqual((code, rep["primary_reason"]), (2, "ENVIRONMENT_FAILED"))
        self.assertIn("Previous run", err)

    def test_8_ctrl_c(self):
        env = dict(os.environ)
        env.pop(mcpclient.COMMAND_ENV, None)
        gate = os.path.join(support.RESEARCH_DIR, "release_gate.py")
        before = set(report_names(self.review_dir))
        p = subprocess.Popen([sys.executable, gate, "--candidate=stalled", "--amount=75", "--review-dir=" + self.review_dir],
                             env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        err = b""
        try:
            # Wait until the run is in the guest, then press Ctrl-C.
            deadline = time.monotonic() + 120
            while time.monotonic() < deadline:
                line = p.stderr.readline()
                err += line
                if b"Running stalled" in line or not line:
                    break
            time.sleep(0.3)
            p.send_signal(signal.SIGINT)
            out, rest = p.communicate(timeout=60)
            err += rest
        finally:
            if p.poll() is None:
                p.kill()
                p.wait()
        new = set(report_names(self.review_dir)) - before
        ROWS.append({"scenario": "Ctrl-C during the stalled run", "expected": "130, \"Cancelled. Nothing was approved.\", no report",
                     "actual": "%d, %s, %d new report(s)" % (p.returncode, "message shown" if b"Cancelled. Nothing was approved." in err else "no message", len(new)),
                     "run_id": None})
        self.assertEqual(p.returncode, 130, err)
        self.assertEqual(out, b"")
        self.assertEqual(new, set())

    def test_9_page(self):
        code, out, err = self.main(["--page", "--amount=75"])
        self.assertEqual(code, 0)
        with open(os.path.join(self.review_dir, "compare-75.html"), encoding="utf-8") as f:
            h = f.read()
        self.assertNotIn("<script", h)
        self.assertNotIn("Correction pending", h)


def report_names(review_dir):
    try:
        return os.listdir(report.reports_dir(review_dir))
    except OSError:
        return []


if __name__ == "__main__":
    unittest.main()
