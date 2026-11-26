"""Unit tests for resolve-plugins.py version-range handling. Author / Agent: Claude Code (claude-opus-5-5)."""
import importlib.util
import unittest
from pathlib import Path

spec = importlib.util.spec_from_file_location("rp", Path(__file__).with_name("resolve-plugins.py"))
rp = importlib.util.module_from_spec(spec)
spec.loader.exec_module(rp)


class SatisfiesTest(unittest.TestCase):
    def check(self, rng, yes=(), no=()):
        for v in yes:
            self.assertTrue(rp.satisfies(v, rng), f"{v} should satisfy {rng}")
        for v in no:
            self.assertFalse(rp.satisfies(v, rng), f"{v} should NOT satisfy {rng}")

    def test_gte(self):
        self.check(">=12.3.0", yes=["12.3.0", "13.3.2"], no=["12.2.9", "11.6.0"])
        self.check(">=12.3.0-0", yes=["12.3.0", "13.0.0"], no=["12.2.0"])
        self.check(">=13.2.0-0", yes=["13.3.2"], no=["13.1.0"])

    def test_and_or(self):
        self.check(">=8.0.0 <11", yes=["10.4.1"], no=["11.0.0", "7.5.0"])
        self.check("^9.x || ^10.x", yes=["9.1.0", "10.4.0"], no=["11.0.0", "8.0.0"])

    def test_caret_tilde_x(self):
        self.check("^10.0.0", yes=["10.9.9"], no=["11.0.0"])
        self.check("~10.2.0", yes=["10.2.5"], no=["10.3.0"])
        self.check("10.x", yes=["10.0.0", "10.9.0"], no=["11.0.0"])

    def test_empty(self):
        self.assertTrue(rp.satisfies("13.3.2", None))
        self.assertTrue(rp.satisfies("13.3.2", ""))

    def test_specs(self):
        self.assertEqual(rp.parse_specs(["a-panel@1.2.3", "b-datasource"], None),
                         [("a-panel", "1.2.3"), ("b-datasource", None)])
        with self.assertRaises(SystemExit):
            rp.parse_specs(["../evil"], None)


if __name__ == "__main__":
    unittest.main()
