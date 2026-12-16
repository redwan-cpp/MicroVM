"""Every file parses as Python 3.9, the python3 that macOS ships."""

import ast
import unittest

from tests import support


class Python39Syntax(unittest.TestCase):
    def test_every_file_parses_as_3_9(self):
        files = support.python_files()
        self.assertGreater(len(files), 5)
        for path in files:
            with self.subTest(path=path):
                with open(path, encoding="utf-8") as f:
                    ast.parse(f.read(), filename=path, feature_version=(3, 9))

    def test_no_newer_library_calls(self):
        # Calls that parse in 3.9 but fail at run time there.
        banned = ("bit_count", "removeprefix(", "zip(strict", "strict=True", "match ", "TaskGroup", "tomllib", "ExceptionGroup")
        for path in support.python_files():
            if path.endswith("test_syntax39.py"):
                continue
            with open(path, encoding="utf-8") as f:
                text = f.read()
            for word in banned:
                with self.subTest(path=path, word=word):
                    if word == "match ":
                        tree = ast.parse(text)
                        self.assertFalse(any(type(n).__name__ == "Match" for n in ast.walk(tree)))
                    else:
                        self.assertNotIn(word, text)


if __name__ == "__main__":
    unittest.main()
