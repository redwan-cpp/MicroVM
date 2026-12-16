"""The MCP client against the fake server (offline)."""

import json
import os
import sys
import tempfile
import time
import unittest

from gate import candidates, decision, evidence, mcpclient
from tests import support

FAKE = os.path.join(support.TESTS_DIR, "fake_mcp.py")


def fake_env(**conf):
    env = dict(os.environ)
    env["FAKE_MCP"] = json.dumps(conf)
    return env


def alive(pid):
    try:
        os.kill(pid, 0)
    except ProcessLookupError:
        return False
    try:  # a zombie is not alive
        with open("/proc/%d/stat" % pid) as f:
            return f.read().split(")")[-1].split()[0] != "Z"
    except OSError:
        return True


class ServerCommandTest(unittest.TestCase):
    def test_selection(self):
        sc = mcpclient.server_command({}, "linux")
        self.assertEqual(sc.argv, [os.path.join(support.REPO_ROOT, "bin", "sandboxctl"), "mcp", "--autostart"])
        self.assertFalse(sc.custom)
        sc = mcpclient.server_command({}, "darwin")
        self.assertEqual(sc.argv, [os.path.join(support.REPO_ROOT, "scripts", "macos", "mcp.sh")])
        sc = mcpclient.server_command({"MICROVM_MCP_COMMAND": "python3 '/a b/fake.py' --x"}, "linux")
        self.assertEqual(sc, mcpclient.ServerCommand(["python3", "/a b/fake.py", "--x"], True))
        with self.assertRaises(mcpclient.McpError):
            mcpclient.server_command({"MICROVM_MCP_COMMAND": "  "}, "linux")


class ClientTest(unittest.TestCase):
    def client(self, **conf):
        c = mcpclient.Client([sys.executable, FAKE], fake_env(**conf))
        self.addCleanup(c.close, 2)
        c.start()
        return c

    def test_info_and_run(self):
        c = self.client(mode="garbage")
        c.initialize(5)
        info = evidence.parse_info(c.call_tool("sandbox_info", {}, 5))
        self.assertEqual(info.network, "none")
        cand = candidates.load("fixed")
        res = c.call_tool("sandbox_run", {"command": candidates.build_command(cand, 75), "timeout_seconds": 1, "size_class": "small"}, 5)
        d = decision.decide(evidence.parse_run(res), 75, cand.sha256, info)
        self.assertEqual(d.decision, decision.ELIGIBLE)
        self.assertIn("fake sandbox server", c.stderr_text())

    def test_missing_command(self):
        c = mcpclient.Client(["/nonexistent/sandboxctl"], dict(os.environ))
        with self.assertRaises(mcpclient.McpError) as e:
            c.start()
        self.assertEqual(e.exception.kind, "missing")

    def test_exits_at_once(self):
        c = self.client(mode="exit")
        with self.assertRaises(mcpclient.McpError) as e:
            c.initialize(5)
        self.assertEqual(e.exception.kind, "exited")
        c.close(2)
        self.assertIn("no sandboxd answers", c.stderr_text())

    def test_never_answers(self):
        c = self.client(mode="silent")
        t = time.monotonic()
        with self.assertRaises(mcpclient.McpError) as e:
            c.initialize(0.5)
        self.assertEqual(e.exception.kind, "timeout")
        self.assertLess(time.monotonic() - t, 3)

    def test_close_kills_the_group(self):
        with tempfile.TemporaryDirectory() as d:
            pidfile = os.path.join(d, "pids")
            c = self.client(mode="hang-run", pidfile=pidfile)
            c.initialize(5)
            for _ in range(50):
                if os.path.exists(pidfile) and os.path.getsize(pidfile):
                    break
                time.sleep(0.05)
            with open(pidfile) as f:
                pids = [int(p) for p in f.read().split()]
            c.close(0.5)
            time.sleep(0.2)
            for pid in pids:
                self.assertFalse(alive(pid), pid)

    def test_stderr_is_bounded_and_clean(self):
        c = mcpclient.Client([sys.executable, "-c", "import sys; sys.stderr.write('x\\x1b[31m' * 50000 + 'end\\n')"], dict(os.environ))
        c.start()
        c.proc.wait()
        c.close(1)
        text = c.stderr_text()
        self.assertLessEqual(len(text), mcpclient.MAX_STDERR)
        self.assertNotIn("\x1b", text)
        self.assertTrue(text.endswith("end"))


if __name__ == "__main__":
    unittest.main()
