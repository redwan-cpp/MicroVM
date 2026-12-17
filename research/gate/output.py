"""THE ONLY module that prints or writes: stdout, stderr, report files, the page.

Every string passes the redaction guard on its way out: the shared
matcher (policy.find_reference) runs on it, and if it finds a customer
reference the string is refused (RedactionRefused) and nothing of it is
written. A static test fails if any other module prints, touches
sys.stdout or sys.stderr, or opens a file for writing.
"""

from __future__ import annotations

import os
import subprocess
import sys
from typing import Optional, TextIO

from . import policy


class RedactionRefused(Exception):
    """A string would have shown a hidden value; it was not written."""


def guard(text: str) -> str:
    if not isinstance(text, str):
        raise TypeError("only text is written")
    if policy.find_reference(text):
        raise RedactionRefused()
    return text


class Output:
    def __init__(self, stdout: Optional[TextIO] = None, stderr: Optional[TextIO] = None) -> None:
        self.stdout = stdout if stdout is not None else sys.stdout
        self.stderr = stderr if stderr is not None else sys.stderr

    def is_terminal(self) -> bool:
        try:
            return self.stdout.isatty()
        except (AttributeError, ValueError):
            return False

    def stdin_is_terminal(self) -> bool:
        try:
            return sys.stdin is not None and sys.stdin.isatty() and self.stderr.isatty()
        except (AttributeError, ValueError):
            return False

    def out(self, text: str) -> None:
        """The decision text or JSON: the only thing on stdout."""
        self.stdout.write(guard(text))
        self.stdout.flush()

    def err(self, text: str) -> None:
        """Progress and status, on stderr."""
        self.stderr.write(guard(text))
        self.stderr.flush()

    def server_words(self, label: str, text: str) -> None:
        """The sandbox server's own stderr, labelled, only on failure."""
        if not text:
            return
        try:
            self.err(label + "\n" + "".join("  | " + line + "\n" for line in text.split("\n")[-20:]))
        except RedactionRefused:
            self.err(label + " (withheld: it would have shown a hidden value)\n")

    def ask(self, question: str) -> str:
        """Ask on the terminal (stderr) and read one line; '' without a terminal."""
        if not self.stdin_is_terminal():
            return ""
        self.err(question)
        line = sys.stdin.readline()
        return line.strip()

    def write_new_file(self, path: str, text: str) -> None:
        """Create path exclusively (never overwrite, never follow a symlink)."""
        data = guard(text).encode("utf-8")
        os.makedirs(os.path.dirname(path), mode=0o700, exist_ok=True)
        fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL | getattr(os, "O_NOFOLLOW", 0), 0o644)
        with os.fdopen(fd, "wb") as f:
            f.write(data)

    def replace_file(self, path: str, text: str) -> None:
        """Write path through a new temporary file, then rename it into place."""
        data = guard(text).encode("utf-8")
        folder = os.path.dirname(path)
        os.makedirs(folder, mode=0o700, exist_ok=True)
        tmp = os.path.join(folder, ".%s.%d.tmp" % (os.path.basename(path), os.getpid()))
        fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_EXCL | getattr(os, "O_NOFOLLOW", 0), 0o644)
        try:
            with os.fdopen(fd, "wb") as f:
                f.write(data)
            os.replace(tmp, path)
        except BaseException:
            try:
                os.unlink(tmp)
            except OSError:
                pass
            raise

    def open_local_file(self, path: str, platform: str = sys.platform) -> bool:
        """Open a local file in the default viewer: open on macOS, xdg-open elsewhere, no shell."""
        tool = "open" if platform == "darwin" else "xdg-open"
        try:
            done = subprocess.run([tool, os.path.abspath(path)], stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
                                  stderr=subprocess.DEVNULL, timeout=30, check=False)
        except (OSError, subprocess.TimeoutExpired):
            return False
        return done.returncode == 0
