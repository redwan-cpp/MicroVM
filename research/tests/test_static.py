"""Static rules over the gate's source (AST scans)."""

import ast
import os
import unittest

from tests import support

GATE_DIR = os.path.join(support.RESEARCH_DIR, "gate")
PRODUCTION = sorted([os.path.join(GATE_DIR, f) for f in os.listdir(GATE_DIR) if f.endswith(".py")]
                    + [os.path.join(support.RESEARCH_DIR, "release_gate.py")])


def tree(path):
    with open(path, encoding="utf-8") as f:
        return ast.parse(f.read(), filename=path)


def dotted(node):
    parts = []
    while isinstance(node, ast.Attribute):
        parts.append(node.attr)
        node = node.value
    if isinstance(node, ast.Name):
        parts.append(node.id)
    return ".".join(reversed(parts))


def writes(path):
    """Every way the module could print or write, as short descriptions."""
    found = []
    for node in ast.walk(tree(path)):
        if isinstance(node, ast.Attribute) and dotted(node) in ("sys.stdout", "sys.stderr", "sys.__stdout__", "sys.__stderr__"):
            found.append(dotted(node))
        if isinstance(node, ast.ImportFrom) and node.module == "sys":
            found.extend("from sys import " + a.name for a in node.names
                         if a.name in ("stdout", "stderr", "__stdout__", "__stderr__", "*"))
        if isinstance(node, ast.Import):
            found.extend("import " + a.name for a in node.names if a.name.split(".")[0] == "logging")
        if isinstance(node, ast.ImportFrom) and (node.module or "").split(".")[0] == "logging":
            found.append("from logging import")
        if isinstance(node, ast.Call):
            name = dotted(node.func)
            if name == "os.open":
                flags = {dotted(n) for n in ast.walk(node.args[1])} if len(node.args) > 1 else {"?"}
                if flags & {"os.O_WRONLY", "os.O_RDWR", "os.O_CREAT", "os.O_APPEND", "os.O_TRUNC", "?"}:
                    found.append("os.open(write)")
            if name in ("print", "os.write", "os.replace", "os.rename", "os.makedirs", "os.mkdir",
                        "shutil.copy", "shutil.copyfile", "shutil.move", "tempfile.mkstemp", "tempfile.NamedTemporaryFile"):
                found.append(name)
            if name.endswith(".write_text") or name.endswith(".write_bytes"):
                found.append(name)
            if name in ("open", "io.open", "codecs.open", "os.fdopen"):
                mode = None
                if len(node.args) > 1 and isinstance(node.args[1], ast.Constant):
                    mode = node.args[1].value
                for kw in node.keywords:
                    if kw.arg == "mode" and isinstance(kw.value, ast.Constant):
                        mode = kw.value.value
                if mode is None and (len(node.args) > 1 or any(kw.arg == "mode" for kw in node.keywords)):
                    found.append("open(non-constant mode)")
                elif mode is not None and any(c in mode for c in "wax+"):
                    found.append("open(%s)" % mode)
    return found


def imports(path):
    names = set()
    for node in ast.walk(tree(path)):
        if isinstance(node, ast.Import):
            names.update(a.name for a in node.names)
        elif isinstance(node, ast.ImportFrom):
            names.add(node.module or "")
            names.update((node.module or "") + "." + a.name for a in node.names)
            names.update(a.name for a in node.names)
    return names


class OnlyOutputWrites(unittest.TestCase):
    def test_only_output_py_writes(self):
        for path in PRODUCTION:
            with self.subTest(path=os.path.basename(path)):
                if path.endswith(os.path.join("gate", "output.py")):
                    self.assertTrue(writes(path))  # the scan sees writes where they are
                else:
                    self.assertEqual(writes(path), [])

    def test_scanner_catches_writes(self):
        import tempfile
        with tempfile.TemporaryDirectory() as d:
            p = os.path.join(d, "x.py")
            with open(p, "w") as f:
                f.write("import sys, os\nprint(1)\nsys.stderr.write('x')\nopen('f', 'w')\nopen('g', mode='ab')\n"
                        "os.open('h', os.O_WRONLY | os.O_CREAT)\nos.open('i', os.O_RDONLY)\nos.fdopen(3, 'wb')\nopen('j')\n")
            self.assertEqual(sorted(writes(p)), sorted(["print", "sys.stderr", "open(w)", "open(ab)", "os.open(write)", "open(wb)"]))


    def scratch(self, text):
        import tempfile
        d = tempfile.mkdtemp()
        self.addCleanup(__import__("shutil").rmtree, d)
        p = os.path.join(d, "bad.py")
        with open(p, "w") as f:
            f.write(text)
        return p

    def test_scanner_catches_sys_names_and_logging(self):
        for text, want in [("from sys import stderr\nstderr.write('x')\n", "from sys import stderr"),
                           ("from sys import stdout as o\n", "from sys import stdout"),
                           ("from sys import *\n", "from sys import *"),
                           ("import logging\nlogging.warning('x')\n", "import logging"),
                           ("import logging.handlers\n", "import logging.handlers"),
                           ("from logging import getLogger\n", "from logging import")]:
            with self.subTest(text=text):
                self.assertIn(want, writes(self.scratch(text)))
        self.assertEqual(writes(self.scratch("from sys import argv, platform\n")), [])


def report_imports(path):
    """How a module could reach the saved-report loader or JSON, if at all."""
    found = []
    for node in ast.walk(tree(path)):
        if isinstance(node, ast.Import):
            for a in node.names:
                parts = a.name.split(".")
                if "report" in parts or parts[0] == "json":
                    found.append("import " + a.name)
        elif isinstance(node, ast.ImportFrom):
            parts = (node.module or "").split(".")
            if "report" in parts or parts[0] == "json":
                found.append("from %s%s import" % ("." * node.level, node.module))
            for a in node.names:
                if a.name in ("report", "json", "load_saved", "list_saved", "SavedReport"):
                    found.append("import name " + a.name)
        elif isinstance(node, ast.Call) and dotted(node.func) in ("__import__", "importlib.import_module"):
            found.append(dotted(node.func))
    return found


class ReleaseCannotReadReports(unittest.TestCase):
    def test_release_py(self):
        self.assertEqual(report_imports(os.path.join(GATE_DIR, "release.py")), [])

    def test_scanner_catches_every_form(self):
        import tempfile
        for text in ["import gate.report\n", "from gate import report\n", "from gate.report import load_saved\n",
                     "from . import report\n", "from .report import SavedReport\n", "import json\n",
                     "from json import loads\n", "from gate import candidates, report as r\n",
                     "importlib.import_module('gate.report')\n", "__import__('json')\n"]:
            with self.subTest(text=text):
                with tempfile.TemporaryDirectory() as d:
                    p = os.path.join(d, "bad.py")
                    with open(p, "w") as f:
                        f.write(text)
                    self.assertTrue(report_imports(p))


class Processes(unittest.TestCase):
    ALLOWED = {"mcpclient.py", "output.py", "advice.py"}  # the MCP server; open or xdg-open; claude

    def test_only_known_modules_start_processes(self):
        for path in PRODUCTION:
            names = imports(path)
            with self.subTest(path=os.path.basename(path)):
                if os.path.basename(path) not in self.ALLOWED:
                    self.assertNotIn("subprocess", names)
                    self.assertNotIn("pty", names)
                for node in ast.walk(tree(path)):
                    if isinstance(node, ast.Call):
                        name = dotted(node.func)
                        self.assertFalse(name.startswith("os.exec") or name.startswith("os.spawn") or
                                         name in ("os.system", "os.popen", "eval", "exec", "compile"), name)
                    if isinstance(node, ast.keyword) and node.arg == "shell":
                        self.fail("shell= in %s" % path)


if __name__ == "__main__":
    unittest.main()
