import contextlib
import io
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import run_unit_tests

PASSING = """import unittest
class Sample(unittest.TestCase):
    def test_a(self): pass
    def test_b(self): pass
    @unittest.skip("not here")
    def test_c(self): pass
"""


class RunUnitTestsTests(unittest.TestCase):
    def run_files(self, files, part_bytes=run_unit_tests.PART_BYTES):
        with tempfile.TemporaryDirectory() as root:
            for name, text in files.items():
                Path(root, name).write_text(text)
            output = io.StringIO()
            with patch.object(run_unit_tests, "SLOW_PARTS", {}), patch.object(run_unit_tests, "PART_BYTES", part_bytes), \
                    contextlib.redirect_stdout(output):
                code = run_unit_tests.main(["--jobs", "2", "--directory", root])
            return code, output.getvalue()

    def test_split_files_run_every_test_once(self):
        code, output = self.run_files({"test_one.py": PASSING, "test_two.py": PASSING}, part_bytes=100)
        self.assertEqual(code, 0, output)
        self.assertIn("test_one (1/", output)
        self.assertIn("Ran 6 deployment tests", output)
        self.assertIn("2 skipped, 0 failed parts", output)

    def test_failures_import_errors_and_early_exits_fail_the_run(self):
        for name, text in {
            "assertion": PASSING.replace("test_b(self): pass", "test_b(self): self.fail('expected detail')"),
            "import": "import a_module_that_does_not_exist\n",
            "exit": "import os\nos._exit(0)\n",
        }.items():
            with self.subTest(name):
                code, output = self.run_files({"test_bad.py": text, "test_good.py": PASSING})
                self.assertEqual(code, 1, output)
                self.assertIn("Failed: test_bad", output)

    def test_empty_directory_is_refused(self):
        with self.assertRaises(SystemExit):
            self.run_files({})


if __name__ == "__main__":
    unittest.main()
