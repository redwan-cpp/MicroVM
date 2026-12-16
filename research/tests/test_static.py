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
