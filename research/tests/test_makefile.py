"""The Makefile targets with hostile values, and what processes a review starts."""

import io
import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

import release_gate
from gate import output
from tests import support
from tests.test_cli import fake_command


@unittest.skipUnless(shutil.which("make"), "make is not installed")
class HostileMakeValues(unittest.TestCase):
    def make(self, *args):
        env = dict(os.environ, MICROVM_MCP_COMMAND="/nonexistent/never-started")
        env.pop("CANDIDATE", None)
        env.pop("AMOUNT", None)
        return subprocess.run(["make", "--no-print-directory", "-C", support.REPO_ROOT] + list(args), env=env,
                              stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=60)

    def test_hostile_values_run_nothing(self):
        with tempfile.TemporaryDirectory() as d:
            pwned = os.path.join(d, "pwned")
            values = [
                ("CANDIDATE=debug;touch " + pwned,),
                ("CANDIDATE=debug", "AMOUNT=75 --release"),
                ("CANDIDATE=debug", "AMOUNT=75;touch " + pwned),
                ("CANDIDATE=-h", "AMOUNT=75"),
                ("CANDIDATE=--release", "AMOUNT=75"),
                ("CANDIDATE=debug", "AMOUNT=-75"),
                ("CANDIDATE=`touch " + pwned + "`",),
                ("CANDIDATE=debug\ntouch " + pwned,),
                ("CANDIDATE=debug", "AMOUNT=75\n"),
                ("CANDIDATE=debug' && touch " + pwned + " && echo '",),
                ("CANDIDATE=\"; touch " + pwned + "; \"",),
            ]
            for args in values:
                with self.subTest(args=args):
                    r = self.make("review", *args)
                    self.assertEqual(r.returncode, 2, r.stderr)
                    self.assertIn(b"Error 64", r.stderr)
                    self.assertIn(b"usage:", r.stderr)
                    self.assertFalse(os.path.exists(pwned))
            for args in [("CANDIDATE=$(shell touch " + pwned + ")ok",), ("CANDIDATE=debug", "AMOUNT=$(shell touch " + pwned + ")75"),
                         ("CANDIDATE=$$(touch " + pwned + ")",)]:
                with self.subTest(args=args):
                    r = self.make("review", *args)
                    self.assertEqual(r.returncode, 2)
                    self.assertIn(b"CANDIDATE and AMOUNT must not contain a dollar sign", r.stderr)
                    self.assertNotIn(b"release_gate", r.stderr)
                    self.assertFalse(os.path.exists(pwned))

    def test_candidate_is_required(self):
        r = self.make("review")
        self.assertEqual(r.returncode, 2)
        self.assertIn(b"CANDIDATE is required", r.stderr)
        self.assertIn(b"Error 64", r.stderr)


class NoHostExecution(unittest.TestCase):
    def test_only_the_server_is_started(self):
        started = []
        real = subprocess.Popen

        def spy(argv, *a, **kw):
            started.append(list(argv))
            return real(argv, *a, **kw)

        with tempfile.TemporaryDirectory() as d, mock.patch("subprocess.Popen", side_effect=spy):
            env = dict(os.environ, MICROVM_MCP_COMMAND=fake_command(), FAKE_MCP="{}")
            code = release_gate.main(["--candidate=debug", "--amount=75"], env,
                                     output.Output(io.StringIO(), io.StringIO()), "linux", d)
        self.assertEqual(code, 1)
        self.assertEqual(started, [[sys.executable, os.path.join(support.TESTS_DIR, "fake_mcp.py")]])


if __name__ == "__main__":
    unittest.main()
