"""The simulated release step holds on anything missing or changed."""

import ast
import hashlib
import os
import unittest
from unittest import mock

from gate import candidates, output, policy, release, report, review
from tests import support
from tests.test_cli import CliBase, Run, make_review
from tests.test_page import rep


class CustomServer(CliBase):
    def test_custom_server_holds(self):
        # The fake server answers like the real one, but it is a custom command.
        r = Run(self, ["--candidate=fixed", "--amount=75", "--release"])
        self.assertEqual(r.code, 2)
        self.assertTrue(r.out.startswith("ELIGIBLE"))
        self.assertIn("Reason  CUSTOM_SERVER", r.out)
        self.assertIn(release.TEXT["CUSTOM_SERVER"], r.out)
        self.assertNotIn("RELEASE SIMULATED", r.out)

    def test_unit(self):
        rev = make_review("fixed", "fixed", server="custom")
        s = mock.Mock(spec=review.Session)
        s.info.return_value = rev.runtime
        self.assertEqual(release.release(rev, s, 75).code, "CUSTOM_SERVER")


class ReleaseCli(CliBase):
    """As if the fake server were the standard one (only the release rule reads it)."""

    def setUp(self):
        super().setUp()
        p = mock.patch.object(review.Session, "server", new_callable=mock.PropertyMock, return_value="standard")
        p.start()
        self.addCleanup(p.stop)

    def test_eligible_releases(self):
        r = Run(self, ["--candidate=fixed", "--amount=75", "--release"])
        self.assertEqual(r.code, 0, r.err)
        self.assertIn("RELEASE SIMULATED. Nothing was deployed or published.", r.out)
        self.assertIn("source %s" % candidates.load("fixed").sha256[:12], r.out)

    def test_blocked_and_stalled_are_refused(self):
        for name in ("debug", "stalled"):
            with self.subTest(name=name):
                r = Run(self, ["--candidate=" + name, "--amount=75", "--release"])
                self.assertEqual(r.code, 1)
                self.assertIn("Release refused.", r.out)
                self.assertNotIn("RELEASE SIMULATED", r.out)

    def test_review_result_is_refused(self):
        r = Run(self, ["--candidate=fixed", "--amount=75", "--release"], {"variant": {"fixed": "tamper"}})
        self.assertEqual(r.code, 2)
        self.assertNotIn("RELEASE SIMULATED", r.out)

    def changing_reader(self, later):
        real = candidates._read
        calls = []

        def read(path):
            calls.append(path)
            data = real(path)
            return data if len(calls) == 1 else later(data)

        return read

    def test_changed_source_holds(self):
        with mock.patch.object(candidates, "_read", side_effect=self.changing_reader(lambda d: d.replace(b"fee=25", b"fee=26"))):
            r = Run(self, ["--candidate=fixed", "--amount=75", "--release"])
        self.assertEqual(r.code, 2)
        self.assertIn("HOLD    Release step", r.out)
        self.assertIn("Reason  SOURCE_CHANGED", r.out)
        self.assertNotIn("RELEASE SIMULATED", r.out)

    def test_refused_source_holds(self):
        with mock.patch.object(candidates, "_read", side_effect=self.changing_reader(lambda d: b"echo hi\r\n")):
            r = Run(self, ["--candidate=fixed", "--amount=75", "--release"])
        self.assertEqual(r.code, 2)
        self.assertIn("Reason  SOURCE_CHANGED", r.out)

    def test_changed_policy_holds(self):
        real = policy.policy_sha256()
        calls = []

        def digest(*a):
            calls.append(1)
            return real if len(calls) <= 1 else "f" * 64

        with mock.patch.object(release.policy, "policy_sha256", side_effect=digest):
            r = Run(self, ["--candidate=fixed", "--amount=75", "--release"])
        self.assertEqual(r.code, 2)
        self.assertIn("Reason  POLICY_CHANGED", r.out)

    def test_changed_runtime_holds(self):
        r = Run(self, ["--candidate=fixed", "--amount=75", "--release"], {"info_changes": True})
        self.assertEqual(r.code, 2)
        self.assertIn("Reason  RUNTIME_CHANGED", r.out)
        r = Run(self, ["--candidate=fixed", "--amount=75", "--release"], {"info_fails_later": True})
        self.assertEqual(r.code, 2)
        self.assertIn("Reason  RECORD_MISSING", r.out)

    def test_edited_saved_report_changes_nothing(self):
        # A saved report that says ELIGIBLE for debug does not make debug releasable.
        forged = rep("debug", "ELIGIBLE", ["OK"], server="standard")
        output.Output().write_new_file(os.path.join(self.review_dir, "reports", "forged.json"), report.to_json(forged.fields))
        r = Run(self, ["--candidate=debug", "--amount=75", "--release"])
        self.assertEqual(r.code, 1)
        self.assertIn("Release refused.", r.out)

    def test_usage(self):
        for argv in (["--amount=75", "--release"], ["--candidate=fixed", "--amount=75", "--release", "--json"],
                     ["--page", "--amount=75", "--release"]):
            with self.subTest(argv=argv):
                self.assertEqual(Run(self, argv).code, 64)


class ReleaseUnit(unittest.TestCase):
    def session(self, info):
        s = mock.Mock(spec=review.Session)
        s.info.return_value = info
        return s

    def test_only_a_live_review(self):
        saved = rep("fixed")
        for thing in (saved, saved.fields, mock.Mock(spec=review.Review)):
            with self.assertRaises(TypeError):
                release.release(thing, mock.Mock(), 75)

    def test_holds(self):
        rev = make_review("fixed", "fixed")
        s = self.session(rev.runtime)
        self.assertTrue(release.release(rev, s, 75).released)
        self.assertEqual(release.release(rev, s, 76).code, "AMOUNT_CHANGED")
        self.assertEqual(release.release(make_review("debug", "debug"), s, 75).code, "NOT_ELIGIBLE")
        rev.runtime = None
        self.assertEqual(release.release(rev, s, 75).code, "RECORD_MISSING")
        rev = make_review("fixed", "fixed")
        rev.evidence.run_id = None
        self.assertEqual(release.release(rev, s, 75).code, "RECORD_MISSING")
        rev = make_review("fixed", "fixed")
        rev.candidate = rev.candidate._replace(source=rev.candidate.source + b"# changed in memory\n")
        self.assertEqual(release.release(rev, s, 75).code, "SOURCE_CHANGED")

    def test_releases_the_reviewed_bytes(self):
        rev = make_review("fixed", "fixed")
        res = release.release(rev, self.session(rev.runtime), 75)
        self.assertEqual(res.released_sha256, hashlib.sha256(rev.candidate.source).hexdigest())

    def test_release_module_cannot_read_reports(self):
        with open(os.path.join(support.RESEARCH_DIR, "gate", "release.py"), encoding="utf-8") as f:
            tree = ast.parse(f.read())
        names = set()
        for node in ast.walk(tree):
            if isinstance(node, ast.Import):
                names.update(a.name for a in node.names)
            elif isinstance(node, ast.ImportFrom):
                names.add(node.module or "")
                names.update(a.name for a in node.names)
        for banned in ("json", "report", "load_saved", "SavedReport", "advice"):
            self.assertNotIn(banned, names)


if __name__ == "__main__":
    unittest.main()
