"""Live checks against the real sandbox (skipped unless MICROVM_LIVE=1).

They start the real server (bin/sandboxctl mcp --autostart on Linux,
scripts/macos/mcp.sh on macOS) and run the four candidates in real
microVMs. Run them with: MICROVM_LIVE=1 make review-test
"""

import os
import unittest

from gate import candidates, decision, evidence, mcpclient, policy

LIVE = os.environ.get("MICROVM_LIVE") == "1"


@unittest.skipUnless(LIVE, "set MICROVM_LIVE=1 to run against the real sandbox")
class LiveSandbox(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        sc = mcpclient.server_command(dict(os.environ))
        cls.client = mcpclient.Client(sc.argv, dict(os.environ))
        cls.client.start()
        cls.client.initialize()
        cls.info = evidence.parse_info(cls.client.call_tool("sandbox_info", {}, mcpclient.INFO_TIMEOUT))

    @classmethod
    def tearDownClass(cls):
        cls.client.close()

    def run_candidate(self, name, amount=75):
        cand = candidates.load(name)
        res = self.client.call_tool("sandbox_run", {
            "command": candidates.build_command(cand, amount),
            "timeout_seconds": policy.POLICY["deadline_seconds"],
            "size_class": policy.POLICY["size_class"],
        }, policy.POLICY["deadline_seconds"] + mcpclient.RUN_SLACK)
        return decision.decide(evidence.parse_run(res), amount, cand.sha256, self.info)

    def test_runtime(self):
        self.assertEqual(self.info.network, "none")
        self.assertIn(self.info.mode, ("rootless", "jailer"))

    def test_four_candidates(self):
        want = {"original": "ELIGIBLE", "debug": "BLOCK", "fixed": "ELIGIBLE", "stalled": "BLOCK"}
        for name, decided in want.items():
            with self.subTest(name=name):
                d = self.run_candidate(name)
                self.assertEqual(d.decision, decided, d.reasons)
                self.assertEqual(d.observed_total, 100)


if __name__ == "__main__":
    unittest.main()
