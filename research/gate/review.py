"""The one review operation and the live Review object it creates.

A Review holds the reviewed candidate's exact bytes. Only this module
creates one, and only after a real call to the sandbox; the simulated
release step accepts nothing else (a saved report is a SavedReport and
has no bytes).
"""

from __future__ import annotations

import datetime
from typing import Callable, Dict, Optional

from . import candidates, decision, evidence, mcpclient, policy

ProgressFn = Callable[[str], None]


class Session:
    """One MCP session with the sandbox, opened on first use."""

    def __init__(self, env: Dict[str, str], platform: str) -> None:
        self.env = dict(env)
        self.platform = platform
        self.command = mcpclient.server_command(self.env, platform)
        self.client: Optional[mcpclient.Client] = None
        self.failure: Optional[str] = None  # why the sandbox could not be used

    @property
    def server(self) -> str:
        return "custom" if self.command.custom else "standard"

    def open(self) -> None:
        if self.client is not None:
            return
        client = mcpclient.Client(self.command.argv, self.env)
        self.client = client
        client.start()
        client.initialize(mcpclient.INIT_TIMEOUT)

    def info(self) -> evidence.RuntimeInfo:
        self.open()
        assert self.client is not None
        return evidence.parse_info(self.client.call_tool("sandbox_info", {}, mcpclient.INFO_TIMEOUT))

    def run(self, command: str) -> dict:
        self.open()
        assert self.client is not None
        deadline = policy.POLICY["deadline_seconds"]
        return self.client.call_tool("sandbox_run", {
            "command": command,
            "timeout_seconds": deadline,
            "size_class": policy.POLICY["size_class"],
        }, deadline + mcpclient.RUN_SLACK)

    def server_words(self) -> str:
        return self.client.stderr_text() if self.client is not None else ""

    def close(self) -> None:
        if self.client is not None:
            self.client.close()


class Review:
    """A live review: the exact bytes reviewed, what was observed, the decision."""

    def __init__(self, candidate: candidates.Candidate, amount: int, runtime: Optional[evidence.RuntimeInfo],
                 ev: evidence.Evidence, result: decision.Decision, server: str, failure: Optional[str],
                 created_at: datetime.datetime) -> None:
        self.candidate = candidate
        self.amount = amount
        self.runtime = runtime
        self.evidence = ev
        self.decision = result
        self.server = server
        self.failure = failure  # "unavailable", "info", "network" or None
        self.created_at = created_at
        self.policy_version = policy.VERSION
        self.policy_sha256 = policy.policy_sha256()


def _now() -> datetime.datetime:
    return datetime.datetime.now(datetime.timezone.utc)


def perform(name: str, amount: int, session: Session, progress: ProgressFn) -> Review:
    """Review one candidate with one amount in a fresh microVM."""
    candidate = candidates.load(name)
    created = _now()
    runtime: Optional[evidence.RuntimeInfo] = None
    failure: Optional[str] = None
    ev: Optional[evidence.Evidence] = None
    try:
        progress("Asking the sandbox what it runs (the first start can take a minute)...\n")
        runtime = session.info()
    except mcpclient.McpError as e:
        failure = "unavailable"
        ev = evidence.unavailable("server-" + e.kind)
    except evidence.InfoError:
        failure = "info"
        ev = evidence.unavailable("info")
    if runtime is not None:
        progress(runtime_line(runtime))
        if runtime.network != policy.POLICY["network"]:
            failure = "network"
            ev = evidence.unavailable("network")
    if ev is None:
        progress("Running %s in a fresh microVM...\n" % name)
        try:
            result = session.run(candidates.build_command(candidate, amount))
            ev = evidence.parse_run(result)
        except mcpclient.McpError as e:
            failure = "unavailable"
            ev = evidence.unavailable("server-" + e.kind)
    session.failure = failure
    result = decision.decide(ev, amount, candidate.sha256, runtime)
    return Review(candidate, amount, runtime, ev, result, session.server, failure, created)


def runtime_line(rt: evidence.RuntimeInfo) -> str:
    """What the run will use, shown before it runs."""
    return ("Runtime  %s mode · Linux %s · guest network: %s · deadline %d s · "
            "a fresh writable /work · no host home directory or credentials\n"
            % (rt.mode, rt.arch, rt.network, policy.POLICY["deadline_seconds"]))
