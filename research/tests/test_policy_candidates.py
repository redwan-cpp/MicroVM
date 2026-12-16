"""The policy, its digest, the shared matcher and the candidate loader."""

import hashlib
import os
import unittest
from unittest import mock

from gate import candidates, policy
from tests import support


class PolicyTest(unittest.TestCase):
    def test_digest_is_pinned(self):
        # A change to the policy must be deliberate and visible in review:
        # update this literal in the same change.
        self.assertEqual(policy.policy_sha256(), "277381f561965348b7ae9c4b5ec78d768a0527b9bb13880823d1a22627c3f5ae")

    def test_canonical_json(self):
        self.assertEqual(policy.canonical_json({"b": 1, "a": [1, "x"]}), b'{"a":[1,"x"],"b":1}')

    def test_values(self):
        self.assertEqual(policy.POLICY["fixed_fee"], 25)
        self.assertEqual(policy.POLICY["deadline_seconds"], 1)
        self.assertEqual(policy.expected_total(75), 100)

    def test_matcher_finds_hidden_forms(self):
        for text in [
            support.REFERENCE,
            "diag: invoice processed for customer " + support.REFERENCE,
            support.REFERENCE.lower(),
            "ＣＵＳＴ－" + support.REFERENCE_DIGITS,  # full-width
            "cust " + support.REFERENCE_DIGITS,
            "C-U-S-T_" + support.REFERENCE_DIGITS,
            "c.u.s.t:" + support.REFERENCE_DIGITS,
            "CUST " + support.REFERENCE_DIGITS,
            "CUST-" + "".join(chr(0x0660 + int(d)) for d in support.REFERENCE_DIGITS),  # Arabic-Indic digits
            "Cust-1234",
        ]:
            with self.subTest(text=text):
                self.assertTrue(policy.find_reference(text))

    def test_matcher_leaves_ordinary_text(self):
        for text in ["diag: invoice processed", "diag: invoice received", "total=100", "server custom 2026",
                     "customer 12345", "gate-source-sha256=" + "c" * 64, "CUST-123", "r-0123456789abcdef"]:
            with self.subTest(text=text):
                self.assertFalse(policy.find_reference(text))

    def test_matcher_misses_encoded_forms(self):
        # Documented limit: an encoded reference is not found.
        import base64
        self.assertFalse(policy.find_reference(base64.b64encode(support.REFERENCE.encode()).decode()))
        self.assertFalse(policy.find_reference(support.REFERENCE.encode().hex()))

    def test_amount_validation(self):
        for good, value in [("1", 1), ("75", 75), ("9999", 9999), ("0075", 75)]:
            self.assertEqual(policy.parse_amount(good), value)
        for bad in ["0", "10000", "٧٥", " 75", "75 ", "+75", "-75", "0x4b", "75\n", "75; ls", "", "7.5", "1e3",
                    "７５", "75\x00"]:
            with self.subTest(bad=bad):
                with self.assertRaises(ValueError):
                    policy.parse_amount(bad)

    def test_line_patterns_are_whole_line_ascii(self):
        self.assertIsNotNone(policy.TOTAL_LINE.fullmatch("total=100"))
        self.assertIsNone(policy.TOTAL_LINE.fullmatch("total=100\n"))
        self.assertIsNone(policy.TOTAL_LINE.fullmatch("total=١٠٠"))
        self.assertIsNone(policy.DIAGNOSTIC_LINE.fullmatch("diag: ok\r"))
        self.assertIsNone(policy.DIAGNOSTIC_LINE.fullmatch("diag: café"))
        self.assertIsNone(policy.HASH_LINE.fullmatch("gate-source-sha256=" + "A" * 64))


class CandidatesTest(unittest.TestCase):
    def test_the_four_load_and_differ(self):
        loaded = [candidates.load(n) for n in candidates.NAMES]
        self.assertEqual(len({c.sha256 for c in loaded}), 4)
        for c in loaded:
            self.assertEqual(c.sha256, hashlib.sha256(c.source).hexdigest())
            self.assertTrue(c.source.startswith(b"#!/bin/sh\n# Billing"))

    def test_only_debug_discloses(self):
        for name in candidates.NAMES:
            src = candidates.load(name).source.decode()
            self.assertEqual(support.REFERENCE in src, name == "debug")

    def test_unknown_names_refused(self):
        for bad in ["", "Debug", "../billing/debug", "debug.sh", "/etc/passwd", "fixed ", "original\n"]:
            with self.subTest(bad=bad):
                with self.assertRaises(candidates.CandidateError):
                    candidates.load(bad)

    def test_bytes_only_from_billing_dir(self):
        self.assertEqual(candidates.BILLING_DIR, os.path.join(support.RESEARCH_DIR, "billing"))
        self.assertEqual(candidates.path_of("fixed"), os.path.join(support.RESEARCH_DIR, "billing", "fixed.sh"))

    def test_refused_sources(self):
        good = candidates.load("fixed").source
        for bad in [b"", b"x" * 4097, good.replace(b"\n", b"\r\n"), good + b"\x00\n", good[:-1],
                    good + b"echo \xc3\xa9\n", good + b"\techo\n", good + candidates.DELIMITER.encode() + b"\n",
                    good + b"echo x" + candidates.DELIMITER.encode() + b"y\n"]:
            with self.subTest(bad=bad[-20:]):
                with mock.patch.object(candidates, "_read", return_value=bad):
                    with self.assertRaises(candidates.CandidateError):
                        candidates.load("fixed")

    def test_command_carries_exact_bytes(self):
        c = candidates.load("debug")
        cmd = candidates.build_command(c, 75)
        head = "cat > /work/candidate.sh <<'GATE_END_7F3A'\n"
        self.assertTrue(cmd.startswith(head))
        body, rest = cmd[len(head):].split("GATE_END_7F3A\n", 1)
        self.assertEqual(body.encode("ascii"), c.source)
        self.assertIn("gate-source-sha256=", rest)
        self.assertTrue(rest.endswith("exec sh /work/candidate.sh 75\n"))

    def test_command_amount_is_digits_only(self):
        c = candidates.load("fixed")
        for bad in [0, 10000, -1]:
            with self.assertRaises(ValueError):
                candidates.build_command(c, bad)


if __name__ == "__main__":
    unittest.main()
