"""Unit tests for the licence policy evaluator. Run: python -m unittest scripts/license/test_check.py"""

import sys
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))

from check import match_exception, satisfies

ALLOWED = {"MIT", "Apache-2.0", "BSD-3-Clause", "Apache-2.0 WITH LLVM-exception"}


class SatisfiesTest(unittest.TestCase):
    def test_single_and_alias(self) -> None:
        self.assertTrue(satisfies("MIT", ALLOWED))
        self.assertTrue(satisfies("MIT License", ALLOWED))
        self.assertFalse(satisfies("GPL-3.0-only", ALLOWED))

    def test_or_needs_one_allowed_branch(self) -> None:
        self.assertTrue(satisfies("MIT OR Apache-2.0", ALLOWED))
        self.assertTrue(satisfies("GPL-2.0 OR MIT", ALLOWED))
        self.assertTrue(satisfies("MIT/Apache-2.0", ALLOWED))
        self.assertFalse(satisfies("GPL-2.0 OR LGPL-3.0", ALLOWED))

    def test_and_needs_every_part(self) -> None:
        self.assertTrue(satisfies("MIT AND BSD-3-Clause", ALLOWED))
        self.assertFalse(satisfies("Apache-2.0 AND LGPL-3.0-or-later", ALLOWED))

    def test_precedence_and_parentheses(self) -> None:
        # AND binds tighter than OR.
        self.assertTrue(satisfies("GPL-3.0 AND MIT OR Apache-2.0", ALLOWED))
        self.assertFalse(satisfies("GPL-3.0 AND (MIT OR Apache-2.0)", ALLOWED))
        self.assertTrue(satisfies("(MIT OR Apache-2.0) AND BSD-3-Clause", ALLOWED))

    def test_with_exception(self) -> None:
        self.assertTrue(satisfies("Apache-2.0 WITH LLVM-exception", ALLOWED))
        self.assertFalse(satisfies("GPL-2.0 WITH Classpath-exception-2.0", ALLOWED))

    def test_malformed_expression_raises(self) -> None:
        with self.assertRaises(ValueError):
            satisfies("(MIT OR Apache-2.0", ALLOWED)
        with self.assertRaises(ValueError):
            satisfies("MIT OR", ALLOWED)


class ExceptionMatchTest(unittest.TestCase):
    def test_exact_and_prefix(self) -> None:
        rules = {"npm:caniuse-lite": "r", "npm:@img/sharp-*": "r"}
        self.assertEqual(match_exception("npm:caniuse-lite", rules), "npm:caniuse-lite")
        self.assertEqual(match_exception("npm:@img/sharp-win32-x64", rules), "npm:@img/sharp-*")
        self.assertIsNone(match_exception("npm:caniuse-lite-extra", rules))
        self.assertIsNone(match_exception("go:@img/sharp-x", rules))


if __name__ == "__main__":
    unittest.main()
