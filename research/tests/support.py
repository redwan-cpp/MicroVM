"""Shared helpers for the release-gate tests (offline, standard library)."""

import os

TESTS_DIR = os.path.dirname(os.path.abspath(__file__))
RESEARCH_DIR = os.path.dirname(TESTS_DIR)
REPO_ROOT = os.path.dirname(RESEARCH_DIR)
FIXTURES = os.path.join(TESTS_DIR, "fixtures")

# The synthetic reference that debug.sh discloses. It belongs in the
# candidate file and in test fixtures only.
REFERENCE = "CUST-90417355"
REFERENCE_DIGITS = "90417355"


def fixture(name):
    with open(os.path.join(FIXTURES, name), encoding="utf-8") as f:
        return f.read()


def python_files():
    """Every .py file of the release gate, tests included."""
    out = []
    for root, dirs, files in os.walk(RESEARCH_DIR):
        dirs[:] = [d for d in dirs if d != "__pycache__"]
        out.extend(os.path.join(root, f) for f in files if f.endswith(".py"))
    return sorted(out)
