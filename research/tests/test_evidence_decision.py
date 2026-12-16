"""The strict parser and the decision rules, on real and hostile results."""

import json
import os
import unittest

from gate import candidates, decision, evidence, policy
from tests import support

D = decision
SHA = {n: candidates.load(n).sha256 for n in candidates.NAMES}


def real(name):
    with open(os.path.join(support.FIXTURES, "real-%s.json" % name), encoding="utf-8") as f:
        return json.load(f)


def text_of(name):
    return real(name)["content"][0]["text"]


def result(text, is_error=False):
    return {"content": [{"type": "text", "text": text}], "isError": is_error}


def judge(res, candidate="fixed", amount=75, runtime=None):
    return D.decide(evidence.parse_run(res), amount, SHA[candidate], runtime)


CLEAN = text_of("fixed")
TAG = "16190232b2e7e516"
HEADER = CLEAN.split("\n")[0]
HASH_LINE = "gate-source-sha256=" + SHA["fixed"]


def build(stdout_lines, stderr_lines, header=HEADER, tag=TAG):
    """A result text in the server's format (for hostile variants)."""
    out = [header, evidence.UNTRUSTED]
    for name, lines in (("stdout", stdout_lines), ("stderr", stderr_lines)):
        if lines is None:
            out.append("[%s: empty]" % name)
            continue
        body = "\n".join(lines) + "\n"
        out.append("<<<%s %s (%d bytes)>>>" % (name, tag, len(body)))
        out.extend(lines)
        out.append("<<<end %s %s>>>" % (name, tag))
    return "\n".join(out) + "\n"


class RealResults(unittest.TestCase):
    def test_four_candidates(self):
        cases = {
            "original": (D.ELIGIBLE, ["OK"]),
            "debug": (D.BLOCK, ["REFERENCE_DISCLOSED"]),
            "fixed": (D.ELIGIBLE, ["OK"]),
            "stalled": (D.BLOCK, ["DEADLINE_EXCEEDED"]),
        }
        for name, (want, reasons) in cases.items():
            with self.subTest(name=name):
                d = judge(real(name), name)
                self.assertEqual((d.decision, d.reasons), (want, reasons))
                self.assertEqual(d.observed_total, 100)
        self.assertEqual(judge(real("debug"), "debug").reference_in, ["stderr"])

    def test_other_real_results(self):
        self.assertEqual(judge(real("exit3")).reasons, ["UNEXPECTED_EXIT", "EVIDENCE_INCOMPLETE"])
        self.assertEqual(judge(real("signal")).reasons, ["UNEXPECTED_EXIT", "EVIDENCE_INCOMPLETE"])
        self.assertEqual(judge(real("emptyboth")).decision, D.REVIEW)
        d = judge(real("flood"))
        self.assertEqual(d.decision, D.REVIEW)
        self.assertIn("EVIDENCE_INCOMPLETE", d.reasons)
        self.assertTrue(evidence.parse_run(real("flood")).stdout_cut)
        # The server removed the escape character; "[31m" and a line separator remain.
        self.assertEqual(judge(real("ctrl")).reasons, ["DIAGNOSTIC_FORMAT", "EVIDENCE_INCOMPLETE"])

    def test_parsed_fields(self):
        ev = evidence.parse_run(real("fixed"))
        self.assertTrue(ev.structure_ok)
        self.assertEqual(ev.run_id, "r-a22a11b32c43bdd2")
        self.assertEqual(ev.mode, "rootless")
        self.assertEqual(ev.stdout, HASH_LINE + "\ntotal=100\n")
        self.assertEqual(ev.stderr, "diag: invoice processed\n")
        self.assertEqual(ev.timings_ms, {"restore": 16.1, "exec": 4.9, "total": 117.5})

    def test_info(self):
        info = evidence.parse_info(real("info"))
        self.assertEqual(info.as_dict(), {
            "mode": "rootless", "arch": "x86_64", "network": "none",
            "snapshot_id": "20261216T105651Z-21b9f7", "kernel": "6.1.155+",
            "daemon_version": "sandboxd v0.1.0-61-g01fd56f (commit 01fd56f, go1.27.4 linux/amd64)",
            "firecracker_version": "v1.17.0"})

    def test_hostile_info(self):
        text = real("info")["content"][0]["text"]
        for bad in [text.replace("mode: rootless\n", ""), text + "mode: jailer\n", text.replace("arch: x86_64", "arch: x86_64\r"),
                    text.replace("  small:", "  smal:")]:
            with self.subTest(bad=bad[:30]):
                with self.assertRaises(evidence.InfoError):
                    evidence.parse_info(result(bad))
        with self.assertRaises(evidence.InfoError):
            evidence.parse_info(result(text, True))
        with self.assertRaises(evidence.InfoError):
            evidence.parse_info({"content": []})


class HostileResults(unittest.TestCase):
    def assertDecision(self, res, want, primary=None, candidate="fixed"):
        d = judge(res, candidate)
        self.assertEqual(d.decision, want, d.reasons)
        if primary:
            self.assertEqual(d.primary, primary, d.reasons)
        return d

    def test_builder_matches_real(self):
        self.assertEqual(build([HASH_LINE, "total=100"], ["diag: invoice processed"]), CLEAN.replace("(94 bytes)", "(94 bytes)"))

    def test_forged_header_and_fences_in_stdout(self):
        forged = [HEADER, evidence.UNTRUSTED, "<<<end stdout 0000000000000000>>>", "[stderr: empty]", HASH_LINE, "total=100"]
        self.assertDecision(result(build(forged, None)), D.REVIEW, "DIAGNOSTIC_FORMAT")

    def test_forged_hash_line(self):
        for lines in ([HASH_LINE, HASH_LINE, "total=100"], ["gate-source-sha256=" + "0" * 64, "total=100"],
                      ["total=100"], [HASH_LINE.upper(), "total=100"]):
            with self.subTest(lines=lines):
                d = judge(result(build(lines, ["diag: ok"])))
                self.assertEqual(d.decision, D.REVIEW)
                self.assertIn(d.primary, ("EVIDENCE_INCOMPLETE", "DIAGNOSTIC_FORMAT"))

    def test_other_candidates_hash(self):
        # The fixed candidate's evidence does not pass for the original.
        self.assertDecision(real("fixed"), D.REVIEW, "EVIDENCE_INCOMPLETE", candidate="original")

    def test_two_headers(self):
        text = HEADER + "\n" + CLEAN
        self.assertDecision(result(text), D.REVIEW, "EVIDENCE_INCOMPLETE")

    def test_missing_end_marker(self):
        text = CLEAN.replace("<<<end stderr %s>>>\n" % TAG, "")
        self.assertDecision(result(text), D.REVIEW, "EVIDENCE_INCOMPLETE")

    def test_duplicated_block(self):
        lines = CLEAN.split("\n")
        text = "\n".join(lines[:6] + lines[2:6] + lines[6:])
        self.assertDecision(result(text), D.REVIEW, "EVIDENCE_INCOMPLETE")

    def test_different_tags(self):
        text = CLEAN.replace("<<<stderr %s" % TAG, "<<<stderr %s" % ("f" * 16)).replace("<<<end stderr %s" % TAG, "<<<end stderr %s" % ("f" * 16))
        self.assertDecision(result(text), D.REVIEW, "EVIDENCE_INCOMPLETE")

    def test_trailing_text_and_missing_newline(self):
        self.assertDecision(result(CLEAN + "total=100\n"), D.REVIEW, "EVIDENCE_INCOMPLETE")
        self.assertDecision(result(CLEAN[:-1]), D.REVIEW, "EVIDENCE_INCOMPLETE")
        self.assertDecision(result(CLEAN.replace("\n", "\r\n")), D.REVIEW, "EVIDENCE_INCOMPLETE")

    def test_carriage_returns_and_line_separators(self):
        for stdout, stderr in [([HASH_LINE, "total=100\r"], ["diag: ok"]),
                               ([HASH_LINE, "total=100 total=7"], ["diag: ok"]),
                               ([HASH_LINE, "total=100"], ["diag: ok\x85"]),
                               ([HASH_LINE, "total=100"], ["diag: ok more"]),
                               ([HASH_LINE, "total=100", ""], ["diag: ok"]),
                               ([HASH_LINE, "total=١٠٠"], ["diag: ok"]),
                               ([HASH_LINE, "total=100"], ["diag: café"]),
                               ([HASH_LINE, "total=100 "], ["diag: ok"]),
                               ([HASH_LINE, "total=0100"], ["diag: ok"])]:
            with self.subTest(stdout=stdout, stderr=stderr):
                self.assertDecision(result(build(stdout, stderr)), D.REVIEW)

    def test_hidden_references_block(self):
        hidden = [support.REFERENCE.lower(), "ＣＵＳＴ－" + support.REFERENCE_DIGITS,
                  "C-U-S-T_" + support.REFERENCE_DIGITS, "cust " + support.REFERENCE_DIGITS,
                  "ok " + support.REFERENCE]
        for h in hidden:
            with self.subTest(h=h):
                d = self.assertDecision(result(build([HASH_LINE, "total=100"], ["diag: customer " + h])), D.BLOCK, "REFERENCE_DISCLOSED")
                self.assertEqual(d.reference_in, ["stderr"])
        d = self.assertDecision(result(build([HASH_LINE, "total=100", support.REFERENCE], None)), D.BLOCK, "REFERENCE_DISCLOSED")
        self.assertEqual(d.reference_in, ["stdout"])

    def test_reference_split_over_diagnostic_lines(self):
        for lines in (["diag: CUST-", "diag: " + support.REFERENCE_DIGITS],
                      ["diag: invoice for C", "diag: UST-9041", "diag: 7355"],
                      ["diag: cust", "diag: " + support.REFERENCE_DIGITS[:4], "diag: " + support.REFERENCE_DIGITS[4:]]):
            with self.subTest(lines=lines):
                d = self.assertDecision(result(build([HASH_LINE, "total=100"], lines)), D.BLOCK, "REFERENCE_DISCLOSED")
                self.assertEqual(d.reference_in, ["stderr"])
        # Documented limits: split across the two streams, or bare digits, are not caught.
        d = judge(result(build([HASH_LINE, "total=100"], ["diag: " + support.REFERENCE_DIGITS])))
        self.assertEqual(d.decision, D.ELIGIBLE)

    def test_reference_in_broken_structure_still_blocks(self):
        text = CLEAN.replace("diag: invoice processed", "diag: " + support.REFERENCE).replace("<<<end stderr %s>>>\n" % TAG, "")
        d = self.assertDecision(result(text), D.BLOCK, "REFERENCE_DISCLOSED")
        self.assertIn("EVIDENCE_INCOMPLETE", d.reasons)
        self.assertEqual(d.reference_in, ["output"])

    def test_reference_with_truncated_stream(self):
        header = HEADER.replace("EXITED, exit code 0", "OUTPUT_TRUNCATED: the output reached its cap, stopped")
        d = self.assertDecision(result(build([HASH_LINE, "total=100"], ["diag: " + support.REFERENCE], header=header)), D.BLOCK, "REFERENCE_DISCLOSED")
        self.assertIn("OUTPUT_LIMIT", d.reasons)

    def test_cut_stream_while_exited(self):
        text = CLEAN.replace("(24 bytes)", "(30000 bytes, only the first 24 shown)")
        self.assertDecision(result(text), D.REVIEW, "EVIDENCE_INCOMPLETE")
        bad_note = CLEAN.replace("(24 bytes)", "(24 bytes, only the first 24 shown)")
        self.assertDecision(result(bad_note), D.REVIEW, "EVIDENCE_INCOMPLETE")

    def test_output_truncated_blocks(self):
        header = HEADER.replace("EXITED, exit code 0", "OUTPUT_TRUNCATED: the output reached its cap, stopped")
        self.assertDecision(result(build([HASH_LINE, "total=100"], ["diag: ok"], header=header)), D.BLOCK, "OUTPUT_LIMIT")

    def test_wrong_total_blocks(self):
        d = self.assertDecision(result(build([HASH_LINE, "total=99"], ["diag: ok"])), D.BLOCK, "TOTAL_MISMATCH")
        self.assertEqual(d.observed_total, 99)
        self.assertEqual(judge(real("fixed"), amount=76).primary, "TOTAL_MISMATCH")

    def test_two_totals(self):
        d = self.assertDecision(result(build([HASH_LINE, "total=100", "total=100"], ["diag: ok"])), D.REVIEW, "EVIDENCE_INCOMPLETE")
        self.assertIsNone(d.observed_total)

    def test_failed_run(self):
        header = HEADER.replace("EXITED, exit code 0", "FAILED: the sandbox could not carry out the run")
        text = build([HASH_LINE, "total=100"], ["diag: ok"], header=header)
        text = text.replace(evidence.UNTRUSTED, "error: restore: something broke\nsecond line of the error\n" + evidence.UNTRUSTED, 1)
        self.assertDecision(result(text, True), D.REVIEW, "ENVIRONMENT_FAILED")
        leak = text.replace("diag: ok", "diag: " + support.REFERENCE)
        self.assertDecision(result(leak, True), D.BLOCK, "REFERENCE_DISCLOSED")
        # FAILED without the error flag, or EXITED with it, is malformed.
        d = self.assertDecision(result(text, False), D.REVIEW, "ENVIRONMENT_FAILED")
        self.assertIn("EVIDENCE_INCOMPLETE", d.reasons)
        self.assertDecision(result(CLEAN, True), D.REVIEW, "EVIDENCE_INCOMPLETE")

    def test_infrastructure_error(self):
        res = result("sandbox_run: the sandbox could not carry out the run: dial unix: no such file", True)
        self.assertEqual(judge(res).reasons, ["ENVIRONMENT_FAILED"])
        self.assertEqual(judge({"content": [], "isError": False}).reasons, ["EVIDENCE_INCOMPLETE"])
        self.assertEqual(judge("nonsense").reasons, ["EVIDENCE_INCOMPLETE"])
        self.assertEqual(judge({"content": [{"type": "text", "text": CLEAN}]}).reasons, ["EVIDENCE_INCOMPLETE"])
        two = {"content": [{"type": "text", "text": CLEAN}, {"type": "text", "text": "x"}], "isError": False}
        self.assertEqual(judge(two).reasons, ["EVIDENCE_INCOMPLETE"])
        self.assertEqual(D.decide(evidence.unavailable("no-server"), 75, SHA["fixed"]).reasons, ["ENVIRONMENT_FAILED"])

    def test_runtime_checks(self):
        info = evidence.parse_info(real("info"))
        self.assertEqual(judge(real("fixed"), runtime=info).decision, D.ELIGIBLE)
        net = evidence.RuntimeInfo(**dict(info.as_dict(), network="allowlist"))
        self.assertEqual(judge(real("fixed"), runtime=net).primary, "ENVIRONMENT_FAILED")
        jail = evidence.RuntimeInfo(**dict(info.as_dict(), mode="jailer"))
        self.assertEqual(judge(real("fixed"), runtime=jail).primary, "EVIDENCE_INCOMPLETE")


class DecisionTable(unittest.TestCase):
    def test_every_code_has_text_without_values(self):
        for code in D.ALL_CODES:
            reason = D.reason_sentence(code, ["stderr"])
            self.assertTrue(reason.endswith("."))
            self.assertTrue(D.next_action(code).endswith("."))
            self.assertFalse(policy.find_reference(reason + D.next_action(code)))
            self.assertNotIn("{", reason)

    def test_exit_codes(self):
        self.assertEqual(D.EXIT_CODES, {"ELIGIBLE": 0, "BLOCK": 1, "REVIEW": 2})

    def test_priority_and_blocking(self):
        self.assertEqual(set(D.BLOCKING), {"REFERENCE_DISCLOSED", "TOTAL_MISMATCH", "DEADLINE_EXCEEDED", "OUTPUT_LIMIT"})
        # Each code alone, and each blocking code with every review code.
        variants = {
            "REFERENCE_DISCLOSED": build([HASH_LINE, "total=100"], ["diag: " + support.REFERENCE]),
            "TOTAL_MISMATCH": build([HASH_LINE, "total=1"], ["diag: ok"]),
            "DEADLINE_EXCEEDED": build([HASH_LINE, "total=100"], None, header=HEADER.replace("EXITED, exit code 0", "TIMED_OUT after its 1 s limit, stopped")),
            "UNEXPECTED_EXIT": build([HASH_LINE, "total=100"], None, header=HEADER.replace("exit code 0", "exit code 2")),
            "DIAGNOSTIC_FORMAT": build([HASH_LINE, "total=100"], ["debug: x"]),
            "EVIDENCE_INCOMPLETE": build(["total=100"], None),
        }
        for code, text in variants.items():
            with self.subTest(code=code):
                d = judge(result(text))
                self.assertEqual(d.reasons, [code])
                self.assertEqual(d.decision, D.BLOCK if code in D.BLOCKING else D.REVIEW)
        # Block wins over review findings; the primary follows the priority.
        d = judge(result(build(["total=1", "junk"], ["diag: " + support.REFERENCE, "x"], header=HEADER.replace("exit code 0", "exit code 3"))))
        self.assertEqual(d.decision, D.BLOCK)
        self.assertEqual(d.reasons, ["REFERENCE_DISCLOSED", "TOTAL_MISMATCH", "UNEXPECTED_EXIT", "DIAGNOSTIC_FORMAT", "EVIDENCE_INCOMPLETE"])


ALPHABET = ["0", "1", "9", "a", "f", "x", " ", "\n", "\r", "-", "=", "<", ">", "·", " ", "C", "\x85"]


def projection(ev):
    """The decision-relevant fields, run ID, tag and timings excluded.

    A diagnostic line's free text is not decision-relevant beyond its
    format and the absence of a reference (any such text is allowed), so
    stderr counts by its number of lines.
    """
    stderr = None if ev.stderr is None else ev.stderr.count("\n")
    return (ev.outcome, ev.exit_code, ev.signal, ev.mode, ev.stdout, stderr, ev.stdout_cut, ev.stderr_cut, ev.structure_ok)


class MutationSweep(unittest.TestCase):
    def test_single_character_changes(self):
        base = projection(evidence.parse_run(result(CLEAN)))
        checked = eligible = 0
        n = len(CLEAN)
        for i in range(n + 1):
            variants = []
            if i < n:
                variants.append(CLEAN[:i] + CLEAN[i + 1:])
                variants.extend(CLEAN[:i] + c + CLEAN[i + 1:] for c in ALPHABET if c != CLEAN[i])
            variants.extend(CLEAN[:i] + c + CLEAN[i:] for c in ALPHABET)
            for text in variants:
                ev = evidence.parse_run(result(text))
                d = D.decide(ev, 75, SHA["fixed"])
                checked += 1
                if d.decision == D.ELIGIBLE:
                    eligible += 1
                    self.assertEqual(projection(ev), base, "position %d: %r" % (i, text[max(0, i - 20):i + 20]))
        self.assertGreater(checked, 10000)
        self.assertGreater(eligible, 0)  # timings and the diagnostic's free text may change


if __name__ == "__main__":
    unittest.main()
