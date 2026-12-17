"""A small MCP client over stdio (JSON-RPC 2.0, one message per line).

It starts the sandbox's MCP server as a child process in its own session
(so Ctrl-C in the terminal reaches only this program, which then closes
the session in order), calls sandbox_info and sandbox_run, and keeps the
child's stderr in a bounded buffer that is shown only on failure.

The server command is chosen in one place, server_command():
MICROVM_MCP_COMMAND if set (a test and development hook; results made
that way are marked custom), else scripts/macos/mcp.sh on macOS, else
bin/sandboxctl mcp --autostart, resolved from the repository root.
"""

from __future__ import annotations

import json
import os
import queue
import shlex
import signal
import subprocess
import sys
import threading
import time
from typing import Dict, List, NamedTuple, Optional

REPO_ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
COMMAND_ENV = "MICROVM_MCP_COMMAND"
CLIENT_NAME = "release-gate"
PROTOCOL_VERSION = "2025-06-18"

INIT_TIMEOUT = 60.0
INFO_TIMEOUT = 90.0  # --autostart can take a minute
RUN_SLACK = 30.0
MAX_LINE = 2 << 20  # the server's messages are far smaller
MAX_STDERR = 64 << 10
CLOSE_WAIT = 15.0  # the server stops a daemon it started when stdin ends


class McpError(Exception):
    """The server could not be used. kind: missing, exited, timeout, protocol."""

    def __init__(self, kind: str) -> None:
        super().__init__(kind)
        self.kind = kind


class ServerCommand(NamedTuple):
    argv: List[str]
    custom: bool


def server_command(env: Dict[str, str], platform: str = sys.platform) -> ServerCommand:
    custom = env.get(COMMAND_ENV)
    if custom is not None:
        argv = shlex.split(custom)
        if not argv:
            raise McpError("missing")
        return ServerCommand(argv, True)
    if platform == "darwin":
        return ServerCommand([os.path.join(REPO_ROOT, "scripts", "macos", "mcp.sh")], False)
    return ServerCommand([os.path.join(REPO_ROOT, "bin", "sandboxctl"), "mcp", "--autostart"], False)


def _clean(data: bytes) -> str:
    text = data.decode("utf-8", "replace")
    return "".join(c for c in text if c == "\n" or (c >= " " and c != "\x7f" and not 0x80 <= ord(c) < 0xA0))


class Client:
    def __init__(self, argv: List[str], env: Dict[str, str], cwd: str = REPO_ROOT) -> None:
        self.argv = list(argv)
        self.env = dict(env)
        self.cwd = cwd
        self.proc: Optional[subprocess.Popen] = None
        self._messages: "queue.Queue[Optional[dict]]" = queue.Queue()
        self._stderr = bytearray()
        self._stderr_lock = threading.Lock()
        self._next_id = 1
        self._threads: List[threading.Thread] = []

    # -- lifecycle --------------------------------------------------------

    def start(self) -> None:
        try:
            self.proc = subprocess.Popen(
                self.argv, cwd=self.cwd, env=self.env, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                stderr=subprocess.PIPE, start_new_session=True, close_fds=True,
            )
        except OSError:
            raise McpError("missing") from None
        for target, stream in ((self._read_stdout, self.proc.stdout), (self._read_stderr, self.proc.stderr)):
            t = threading.Thread(target=target, args=(stream,), daemon=True)
            t.start()
            self._threads.append(t)

    def _read_stdout(self, stream) -> None:
        try:
            while True:
                line = stream.readline(MAX_LINE)
                if not line:
                    break
                if not line.endswith(b"\n") and len(line) >= MAX_LINE:
                    while line and not line.endswith(b"\n"):  # skip the rest of an oversized line
                        line = stream.readline(MAX_LINE)
                    continue
                try:
                    msg = json.loads(line.decode("utf-8"))
                except ValueError:
                    continue
                if isinstance(msg, dict):
                    self._messages.put(msg)
        except (OSError, ValueError):
            pass
        finally:
            self._messages.put(None)

    def _read_stderr(self, stream) -> None:
        try:
            while True:
                chunk = stream.read1(4096) if hasattr(stream, "read1") else stream.read(4096)
                if not chunk:
                    break
                with self._stderr_lock:
                    self._stderr.extend(chunk)
                    if len(self._stderr) > MAX_STDERR:
                        del self._stderr[: len(self._stderr) - MAX_STDERR]
        except (OSError, ValueError):
            pass

    def stderr_text(self) -> str:
        """The server's own words (bounded, control characters removed)."""
        with self._stderr_lock:
            data = bytes(self._stderr)
        return _clean(data).strip("\n")

    def close(self, wait: float = CLOSE_WAIT) -> None:
        """End the session: close stdin, wait, then stop the whole group."""
        proc = self.proc
        if proc is None:
            return
        try:
            if proc.stdin and not proc.stdin.closed:
                proc.stdin.close()
        except OSError:
            pass
        try:
            proc.wait(timeout=wait)
        except subprocess.TimeoutExpired:
            pass
        for sig in (signal.SIGTERM, signal.SIGKILL):
            try:
                os.killpg(proc.pid, sig)  # the child leads its own session
            except (ProcessLookupError, PermissionError):
                break
            try:
                proc.wait(timeout=5)
            except subprocess.TimeoutExpired:
                continue
        if proc.returncode is None:
            proc.kill()
            proc.wait()
        for stream in (proc.stdout, proc.stderr):
            try:
                if stream:
                    stream.close()
            except OSError:
                pass
        self.proc = None

    # -- JSON-RPC ---------------------------------------------------------

    def _send(self, msg: dict) -> None:
        if self.proc is None or self.proc.stdin is None:
            raise McpError("exited")
        try:
            self.proc.stdin.write((json.dumps(msg) + "\n").encode("utf-8"))
            self.proc.stdin.flush()
        except (OSError, ValueError):
            raise McpError("exited") from None

    def _request(self, method: str, params: dict, timeout: float) -> dict:
        rid = self._next_id
        self._next_id += 1
        self._send({"jsonrpc": "2.0", "id": rid, "method": method, "params": params})
        deadline = time.monotonic() + timeout
        while True:
            left = deadline - time.monotonic()
            if left <= 0:
                raise McpError("timeout")
            try:
                msg = self._messages.get(timeout=min(left, 0.5))
            except queue.Empty:
                continue
            if msg is None:
                raise McpError("exited")
            if msg.get("id") != rid:
                continue
            if "error" in msg or not isinstance(msg.get("result"), dict):
                raise McpError("protocol")
            return msg["result"]

    def initialize(self, timeout: float = INIT_TIMEOUT) -> None:
        res = self._request("initialize", {
            "protocolVersion": PROTOCOL_VERSION,
            "capabilities": {},
            "clientInfo": {"name": CLIENT_NAME, "version": "1"},
        }, timeout)
        if not isinstance(res.get("protocolVersion"), str):
            raise McpError("protocol")
        self._send({"jsonrpc": "2.0", "method": "notifications/initialized"})

    def call_tool(self, name: str, arguments: dict, timeout: float) -> dict:
        return self._request("tools/call", {"name": name, "arguments": arguments}, timeout)
