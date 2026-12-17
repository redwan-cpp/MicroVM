#!/usr/bin/env python3
"""The release gate: a local security review of a billing update.

    python3 research/release_gate.py --candidate=debug --amount=75     one review
    python3 research/release_gate.py --candidate=fixed --amount=75 --release
                                                                        review, then the simulated release step
    python3 research/release_gate.py --amount=75                        the walkthrough (all four, scripted advice)
    python3 research/release_gate.py --page --amount=75 [--open]        the comparison page from saved reports

Exit codes: 0 ELIGIBLE, 1 BLOCK, 2 REVIEW (also any internal error),
64 usage error, 130 cancelled. Progress goes to stderr; stdout holds only
the decision text (or, with --json, the report). Standard library only,
Python 3.9 or newer. An unaudited teaching system: it shows specific
behavior during one run and cannot certify a program as safe.
"""

from __future__ import annotations

import argparse
import os
import signal
import sys
from typing import Dict, List, Optional

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

from gate import advice, candidates, decision, output, page, policy, release, render, report, review  # noqa: E402

EXIT_USAGE = 64
EXIT_CANCELLED = 130
EXIT_REVIEW = 2
DEFAULT_REVIEW_DIR = os.path.join(os.path.dirname(os.path.dirname(os.path.abspath(__file__))), ".review")


class UsageError(Exception):
    pass


class Parser(argparse.ArgumentParser):
    def error(self, message: str) -> None:  # type: ignore[override]
        raise UsageError(message)


def make_parser() -> Parser:
    p = Parser(prog="release_gate.py", add_help=False, allow_abbrev=False,
               description="A local security review of a billing update in a fresh microVM.")
    p.add_argument("--candidate", metavar="NAME", help="one of: " + ", ".join(candidates.NAMES))
    p.add_argument("--amount", metavar="N", help="the bill amount, a whole number from 1 to 9999")
    p.add_argument("--agent", action="store_true",
                   help="walkthrough only: ask Claude Code for live advice (may use account usage)")
    p.add_argument("--release", action="store_true", help="with --candidate: review, then the simulated release step")
    p.add_argument("--page", action="store_true", help="build the comparison page from saved reports (no sandbox)")
    p.add_argument("--open", action="store_true", help="with --page: open the page (open on macOS, xdg-open elsewhere)")
    p.add_argument("--json", action="store_true", help="print the report as JSON on stdout instead of text")
    p.add_argument("--no-color", action="store_true", help="no color (NO_COLOR is honored too)")
    p.add_argument("--review-dir", metavar="DIR", help="where reports go (default: .review in the repository)")
    p.add_argument("-h", "--help", action="store_true", help="show this help")
    return p


def usage_line() -> str:
    return ("usage: python3 research/release_gate.py --candidate=NAME --amount=N [--json]\n"
            "       python3 research/release_gate.py --amount=N    (the walkthrough; see --help)\n")


class Context:
    def __init__(self, args, env: Dict[str, str], out: output.Output, platform: str, review_dir: str) -> None:
        self.args = args
        self.env = env
        self.out = out
        self.platform = platform
        self.review_dir = review_dir
        self.color = (not args.no_color) and "NO_COLOR" not in env and out.is_terminal()
        self.session: Optional[review.Session] = None

    def open_session(self) -> review.Session:
        if self.session is None:
            self.session = review.Session(self.env, self.platform)
            if self.session.server == "custom":
                self.out.err("Using a custom sandbox command; results are marked custom.\n")
        return self.session

    def close(self) -> None:
        if self.session is not None:
            self.session.close()


def shown_path(path: str) -> str:
    rel = os.path.relpath(path)
    return path if rel.startswith("..") else rel


def save_report(ctx: Context, rep: dict) -> str:
    base = os.path.join(report.reports_dir(ctx.review_dir), report.filename(rep))
    path = base
    for n in range(2, 100):
        try:
            ctx.out.write_new_file(path, report.to_json(rep))
            break
        except FileExistsError:
            path = base[:-len(".json")] + "-%d.json" % n
    else:
        raise FileExistsError("no free report name")
    ctx.out.err("Report   %s (a record for people, never an authorization)\n" % shown_path(path))
    return path


def show_failure_context(ctx: Context, rev: review.Review, saved_path: str) -> None:
    """After a failed setup: the server's words, then the previous run as history."""
    assert ctx.session is not None
    ctx.out.server_words("The sandbox server said:", ctx.session.server_words())
    for saved in report.list_saved(ctx.review_dir):
        if (saved.path != saved_path and saved["server"] == "standard" and saved["candidate"] == rev.candidate.name
                and saved["amount"] == rev.amount):
            ctx.out.err(render.previous_run_text(saved))
            break


def review_one(ctx: Context, name: str, amount: int, quiet_stdout: bool = False) -> review.Review:
    session = ctx.open_session()
    ctx.out.err("Reviewing %s with the amount %d (expected total %d)\n" % (name, amount, policy.expected_total(amount)))
    rev = review.perform(name, amount, session, ctx.out.err)
    rep = report.build(rev)
    path = save_report(ctx, rep)
    if rev.failure is not None:
        show_failure_context(ctx, rev, path)
    if not quiet_stdout:
        if ctx.args.json:
            ctx.out.out(render.json_text(rep))
        else:
            ctx.out.out(render.decision_text(rev, ctx.color, ctx.platform))
    return rev


def walkthrough(ctx: Context, amount: int, advisor) -> int:
    """original, debug, the advice step, then fixed (or debug again), then stalled.

    One decision per step and a summary; the exit code is the last
    candidate's, as the user's plan says.
    """
    done: List[review.Review] = []
    steps = ["original", "debug"]
    for i, name in enumerate(steps, start=1):
        ctx.out.err("\nStep %d: %s\n" % (i, candidates.LABELS[name]))
        done.append(review_one(ctx, name, amount))
        ctx.out.out("\n")
    ctx.out.err("\nStep 3: advice\n")
    adv = get_advice(ctx, advisor, done)
    ctx.out.out(render.advice_text(adv))
    nxt = adv.next_candidate
    if nxt is not None and adv.source != "scripted":
        answer = ctx.out.ask("Run the suggested version (%s)? [y/N] " % nxt)
        if answer.lower() not in ("y", "yes"):
            ctx.out.out("Declined. The update stays on hold under the same rules.\n")
            nxt = None
    if nxt is None:
        ctx.out.out("No suggested version was reviewed. The update stays on hold.\n")
    ctx.out.out("\n")
    step = 4
    if nxt is not None:
        ctx.out.err("\nStep %d: %s (%s advice)\n" % (step, candidates.LABELS[nxt], adv.source))
        done.append(review_one(ctx, nxt, amount))
        ctx.out.out("\n")
        step += 1
    ctx.out.err("\nStep %d: %s\n" % (step, candidates.LABELS["stalled"]))
    done.append(review_one(ctx, "stalled", amount))
    ctx.out.out("\n" + render.summary_text(done, amount))
    return done[-1].decision.exit_code


def get_advice(ctx: Context, advisor, done: List[review.Review]) -> "advice.Advice":
    if isinstance(advisor, advice.ClaudeAdvisor) and advisor.executable is not None:
        # The exact prompt, before it is sent, with what leaves the machine.
        ctx.out.err(advice.DISCLOSURE + "----- prompt -----\n" + advisor.prompt_for(done) + "----- end of prompt -----\n")
        ctx.out.err("Asking Claude Code (at most %d seconds)...\n" % advice.DEADLINE)
    try:
        adv = advisor.advise(done)
    except Exception:  # noqa: BLE001 - failed advice never changes a decision
        adv = advice.Advice(None, "", getattr(advisor, "source", "scripted"), "the advisor failed")
    if adv.note:
        ctx.out.err("Advice: %s\n" % adv.note)
    return adv


def release_step(ctx: Context, rev: review.Review, amount: int) -> int:
    """The simulated release step, in the same operation as the review."""
    if rev.decision.decision != decision.ELIGIBLE:
        ctx.out.out("\nRelease refused. %s The update stays on hold.\n" % release.TEXT["NOT_ELIGIBLE"])
        return rev.decision.exit_code
    ctx.out.err("Checking the reviewed script, the rules, the amount and the sandbox's runtime again...\n")
    assert ctx.session is not None
    result = release.release(rev, ctx.session, amount)
    if not result.released:
        ctx.out.out("\nHOLD    Release step · %s\n\n%s\nReason  %s\n" % (rev.candidate.name, result.sentence, result.code))
        return EXIT_REVIEW
    ctx.out.out("\nRELEASE SIMULATED. Nothing was deployed or published.\n"
                "Released the reviewed bytes, source %s, policy %s, amount %d, run %s.\n"
                % (result.released_sha256[:12], rev.policy_sha256[:12], rev.amount, rev.evidence.run_id))
    return 0


def build_page(out: output.Output, amount: int, review_dir: str, open_it: bool, platform: str) -> int:
    """The comparison page from saved standard reports; no sandbox is started."""
    chosen = page.select(report.list_saved(review_dir), amount)
    path = os.path.join(review_dir, "compare-%d.html" % amount)
    out.replace_file(path, page.build(chosen, amount))
    for name in page.PAGE_CANDIDATES:
        r = chosen[name]
        out.err("%-9s %s\n" % (name, "saved result %s, %s" % (r["run_id"], r["decision"]) if r else "no saved result"))
    out.out("Page    %s\n" % shown_path(path))
    if open_it and not out.open_local_file(path, platform):
        out.err("The page could not be opened automatically; open the file above in a browser.\n")
    return 0


def parse_amount(text: Optional[str]) -> int:
    if text is None:
        raise UsageError("--amount is required")
    try:
        return policy.parse_amount(text)
    except ValueError:
        raise UsageError("--amount must be a whole number from 1 to 9999") from None


def run(argv: List[str], env: Dict[str, str], out: output.Output, platform: str, review_dir: Optional[str]) -> int:
    parser = make_parser()
    args = parser.parse_args(argv)
    if args.help:
        out.out(parser.format_help())
        return 0
    amount = parse_amount(args.amount)
    if args.open and not args.page:
        raise UsageError("--open needs --page")
    if args.page:
        if args.candidate is not None or args.json or args.release or args.agent:
            raise UsageError("--page takes only --amount, --open and --review-dir")
        return build_page(out, amount, args.review_dir or review_dir or DEFAULT_REVIEW_DIR, args.open, platform)
    if args.candidate is not None and args.candidate not in candidates.NAMES:
        raise UsageError("--candidate must be one of " + ", ".join(candidates.NAMES))
    if args.candidate is None and args.json:
        raise UsageError("--json needs --candidate (the walkthrough prints text only)")
    if args.agent and args.candidate is not None:
        raise UsageError("--agent is for the walkthrough (--amount alone)")
    if args.release and (args.candidate is None or args.json):
        raise UsageError("--release needs --candidate and prints text only")
    ctx = Context(args, env, out, platform, args.review_dir or review_dir or DEFAULT_REVIEW_DIR)
    try:
        if args.candidate is None:
            advisor = advice.ClaudeAdvisor(env) if args.agent else advice.ScriptedAdvisor()
            return walkthrough(ctx, amount, advisor)
        rev = review_one(ctx, args.candidate, amount)
        if args.release:
            return release_step(ctx, rev, amount)
        return rev.decision.exit_code
    except KeyboardInterrupt:
        signal.signal(signal.SIGINT, signal.SIG_IGN)
        raise
    finally:
        ctx.close()


def main(argv: Optional[List[str]] = None, env: Optional[Dict[str, str]] = None, out: Optional[output.Output] = None,
         platform: str = sys.platform, review_dir: Optional[str] = None) -> int:
    out = out or output.Output()
    env = dict(os.environ) if env is None else env
    previous = signal.getsignal(signal.SIGINT)
    try:
        return run(sys.argv[1:] if argv is None else argv, env, out, platform, review_dir)
    except UsageError as e:
        try:
            out.err("release_gate.py: %s\n%s" % (e, usage_line()))
        except output.RedactionRefused:
            out.err("release_gate.py: invalid arguments\n" + usage_line())
        return EXIT_USAGE
    except KeyboardInterrupt:
        out.err("\nCancelled. Nothing was approved.\n")
        return EXIT_CANCELLED
    except output.RedactionRefused:
        out.err("A report was withheld because it would have shown a hidden value. The update stays on hold.\n")
        return EXIT_REVIEW
    except SystemExit as e:
        if e.code in (0, None):
            return 0
        out.err("The review could not be completed (SystemExit). The update stays on hold.\n")
        return EXIT_REVIEW
    except BaseException as e:  # noqa: BLE001 - never a traceback, never the message
        out.err("The review could not be completed (%s). The update stays on hold.\n" % type(e).__name__)
        return EXIT_REVIEW
    finally:
        try:
            signal.signal(signal.SIGINT, previous)
        except (TypeError, ValueError):
            pass


if __name__ == "__main__":
    sys.exit(main())
