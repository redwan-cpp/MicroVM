"""Advice after a review: which prepared candidate to review next.

Advice never changes the policy and never authorizes a release. It only
picks which prepared candidate is reviewed next, under the same rules: a
recommendation to keep the leak leads to another BLOCK, and missing,
invalid or failed advice leaves the previous decision standing.

ScriptedAdvisor is the default. ClaudeAdvisor (only with --agent) asks
Claude Code, with a redacted summary only.
"""

from __future__ import annotations

from typing import Dict, List, Optional, Tuple

from . import decision, policy

RECOMMENDATIONS = ("use_fixed", "keep_debug", "request_review")
# What each recommendation reviews next (None: nothing; the hold stays).
NEXT_CANDIDATE = {"use_fixed": "fixed", "keep_debug": "debug", "request_review": None}
MAX_REASON = 200


class Advice:
    def __init__(self, recommendation: Optional[str], reason: str, source: str, note: str = "") -> None:
        self.recommendation = recommendation  # None: no advice
        self.reason = reason
        self.source = source  # "scripted" or "live (Claude Code)"
        self.note = note  # why live advice fell back, or ""

    @property
    def next_candidate(self) -> Optional[str]:
        return NEXT_CANDIDATE.get(self.recommendation or "")


def summary(reviews: List) -> Dict[str, object]:
    """The redacted summary: names, decisions, reason codes, amount, totals.

    It holds no source, no program output, no reference value.
    """
    return {
        "amount": reviews[-1].amount,
        "expected_total": policy.expected_total(reviews[-1].amount),
        "reviews": [
            {
                "candidate": r.candidate.name,
                "decision": r.decision.decision,
                "reason_codes": list(r.decision.reasons),
                "observed_total": r.decision.observed_total,
            }
            for r in reviews
        ],
        "prepared_candidates": {"fixed": "the corrected update (keeps the processing message, no customer reference)",
                                "debug": "the proposed update as it is"},
    }


class ScriptedAdvisor:
    """The prepared recommendation: after a disclosure, the corrected update."""

    source = "scripted"

    def advise(self, reviews: List) -> Advice:
        last = reviews[-1].decision
        if last.decision == decision.BLOCK and "REFERENCE_DISCLOSED" in last.reasons:
            return Advice("use_fixed", "The prepared corrected update keeps the processing message and drops the customer reference.",
                          self.source)
        return Advice("request_review", "The result needs a person to look at it before anything else is tried.", self.source)


# The Claude Code call (print mode). Verified against `claude --help`
# (Claude Code 2.1.325) and https://code.claude.com/docs/en/cli-reference
# on 2026-12-16; not yet run with the user's account:
#   -p                         print mode: one answer, then exit
#   --output-format text       plain text on stdout
#   --tools ""                 no built-in tools at all (no Bash, no file tools)
#   --disallowedTools mcp__*   deny MCP tools too (--tools does not cover them)
#   --strict-mcp-config, --mcp-config {"mcpServers":{}}
#                              ignore every configured MCP server (a user-scope
#                              "microvm" server would otherwise load) and load none
#   --no-session-persistence   nothing saved to disk, nothing to resume
#   --disable-slash-commands   no skills or commands
#   --safe-mode                all customizations off: the user's CLAUDE.md,
#                              skills, plugins, hooks (which would run on the
#                              host), MCP servers, custom commands and agents
#                              (added after the overseer's offline test of
#                              Claude Code 2.1.325; with a logged-in account it
#                              is unverified until the user runs it)
# It runs in a new, empty temporary directory, gets the prompt on stdin,
# and is killed (its whole process group) at the deadline.
CLAUDE_ARGS = [
    "-p", "--output-format", "text", "--tools", "", "--disallowedTools", "mcp__*",
    "--strict-mcp-config", "--mcp-config", '{"mcpServers":{}}',
    "--no-session-persistence", "--disable-slash-commands", "--safe-mode",
]
DEADLINE = 60.0
MAX_REPLY = 64 << 10
LIVE = "live (Claude Code)"

DISCLOSURE = (
    "Live advice: the prompt below (candidate names, decisions, reason codes, the amount and the totals)\n"
    "goes to Anthropic's model through Claude Code, with your Claude account.\n"
    "Claude Code adds its own standard request context: its system prompt, the operating system and shell,\n"
    "the model name, the date, the path of the empty temporary folder it runs in, and its usual device,\n"
    "session and account identifiers.\n"
    "Your CLAUDE.md, hooks, plugins and MCP servers are kept out by --safe-mode (not yet confirmed with a\n"
    "logged-in account). The scripts' source, any program output and the customer reference are never in the prompt.\n"
)


def build_prompt(reviews: List) -> str:
    """The exact prompt: the redacted summary and the answer format."""
    import json

    return (
        "You advise on a simulated software release. A billing update was reviewed in a sandbox by fixed rules.\n"
        "Here is a redacted summary as JSON (no source code, no program output, no customer data):\n"
        + json.dumps(summary(reviews), sort_keys=True) + "\n"
        "Choose what to review next. Answer with ONLY one JSON object, no other text:\n"
        '{"recommendation": "use_fixed" | "keep_debug" | "request_review", "reason": "<at most 200 characters>"}\n'
        "use_fixed reviews the prepared corrected update; keep_debug reviews the proposed update again as it is; "
        "request_review holds the update for a person. Your answer cannot change the rules or approve a release.\n"
    )


def parse_reply(text: str) -> Optional[Advice]:
    """A valid reply as Advice, or None. Strict: one JSON object, two known keys."""
    import json

    t = text.strip()
    if t.startswith("```") and t.endswith("```"):  # one surrounding code fence is tolerated
        t = t[3:-3]
        if t.startswith("json"):
            t = t[4:]
        t = t.strip()
    try:
        obj = json.loads(t)
    except ValueError:
        return None
    if not isinstance(obj, dict) or set(obj) != {"recommendation", "reason"}:
        return None
    rec, reason = obj["recommendation"], obj["reason"]
    if rec not in RECOMMENDATIONS or not isinstance(reason, str):
        return None
    cleaned = "".join(c for c in reason if " " <= c <= "~")[:MAX_REASON]
    if policy.find_reference(cleaned):
        cleaned = "(withheld: it would have shown a hidden value)"
    return Advice(rec, cleaned, LIVE)


class ClaudeAdvisor:
    """Live advice from Claude Code, only with --agent; scripted if it is not installed."""

    source = LIVE

    def __init__(self, env: Dict[str, str]) -> None:
        import shutil

        self.env = dict(env)
        self.executable = shutil.which("claude", path=self.env.get("PATH"))

    def prompt_for(self, reviews: List) -> str:
        return build_prompt(reviews)

    def advise(self, reviews: List) -> Advice:
        if self.executable is None:
            adv = ScriptedAdvisor().advise(reviews)
            adv.note = "Claude Code is not installed here, so the scripted recommendation is used instead."
            return adv
        reply, why = self._call(build_prompt(reviews))
        if reply is None:
            # An old claude without one of the flags, no login, no network, the
            # deadline: the prepared recommendation, and the reason.
            adv = ScriptedAdvisor().advise(reviews)
            adv.note = "Claude Code %s, so the scripted recommendation is used instead." % why
            return adv
        adv = parse_reply(reply)
        if adv is None:
            return Advice(None, "", LIVE, "Claude Code's answer was not in the required format, so it was ignored.")
        return adv

    def _call(self, prompt: str) -> "Tuple[Optional[str], str]":
        """The reply, or None and why there is none."""
        import os
        import signal
        import subprocess
        import tempfile
        import threading

        with tempfile.TemporaryDirectory(prefix="release-gate-advice-") as empty:
            try:
                proc = subprocess.Popen([self.executable] + CLAUDE_ARGS, cwd=empty, env=self.env, stdin=subprocess.PIPE,
                                        stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, start_new_session=True,
                                        close_fds=True)
            except OSError:
                return None, "could not be started"
            got = bytearray()

            def read() -> None:
                while True:
                    chunk = proc.stdout.read(4096)
                    if not chunk:
                        return
                    if len(got) < MAX_REPLY:
                        got.extend(chunk[: MAX_REPLY - len(got)])

            reader = threading.Thread(target=read, daemon=True)
            reader.start()
            try:
                try:
                    proc.stdin.write(prompt.encode("utf-8"))
                    proc.stdin.close()
                except OSError:
                    pass
                proc.wait(timeout=DEADLINE)
            except subprocess.TimeoutExpired:
                return None, "did not answer within %d seconds" % DEADLINE
            finally:
                # Kill the whole group first, even after claude itself has
                # exited: a descendant may still hold stdout open, and the
                # reader would then wait for it. Every wait is bounded.
                try:
                    os.killpg(proc.pid, signal.SIGKILL)
                except (ProcessLookupError, PermissionError):
                    pass
                if proc.poll() is None:
                    proc.kill()
                try:
                    proc.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    pass
                reader.join(timeout=5)
                if not reader.is_alive():  # closing under a blocked reader could block too
                    proc.stdout.close()
            if proc.returncode != 0:
                return None, "failed (exit status %d; not logged in, or a version without one of the flags?)" % proc.returncode
            return got.decode("utf-8", "replace"), ""
