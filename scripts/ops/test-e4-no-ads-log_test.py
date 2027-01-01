#!/usr/bin/env python3
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path


ROOT = Path(__file__).resolve().parent
SCRIPT = ROOT / "test-e4-no-ads-log.py"


class NoAdsLogScannerTest(unittest.TestCase):
    def run_scanner(self, mode, stage, *paths):
        return subprocess.run(
            [sys.executable, "-I", str(SCRIPT), mode, stage, *(str(path) for path in paths)],
            text=True,
            capture_output=True,
            check=False,
        )

    def write_log(self, directory, name, content):
        path = directory / name
        path.write_text(content, encoding="utf-8")
        return path

    def test_diagnose_emits_only_bounded_fields(self):
        with tempfile.TemporaryDirectory() as temporary:
            directory = Path(temporary)
            log = self.write_log(
                directory,
                "report.log",
                "    /tmp/no_ads_transport_linux_test.go:462: actual detail\n"
                "synthetic_secret_test.go:42: must not escape\n"
                "unrelated body foo_test.go:999: must not escape\n"
                "T28_OVERLAP stage=parallel-account probe=1 cause=deadline arrivals=0 expired=false\n"
                "T28_CLOSURE mode=river phase=reconnect step=2\n",
            )
            result = self.run_scanner("diagnose", "report", log)
            self.assertEqual(result.returncode, 0)
            self.assertIn("no_ads_transport_linux_test.go:462", result.stderr)
            self.assertNotIn("/tmp/", result.stderr)
            self.assertNotIn("foo_test.go:999", result.stderr)
            self.assertNotIn("synthetic_secret_test.go:42", result.stderr)
            self.assertNotIn("actual detail", result.stderr)
            self.assertIn("T28_OVERLAP stage=parallel-account", result.stderr)
            self.assertIn("T28_CLOSURE mode=river phase=reconnect step=2", result.stderr)

    def test_rejects_markers_and_invalid_tail(self):
        with tempfile.TemporaryDirectory() as temporary:
            directory = Path(temporary)
            log = self.write_log(
                directory,
                "queue.log",
                "T28_OVERLAP stage=parallel probe=0 cause=missing arrivals=0 expired=true\n"
                "T28_CLOSURE mode=plain phase=verify step=99 trailing foo_test.go:999\n",
            )
            result = self.run_scanner("reject", "markers", log)
            self.assertNotEqual(result.returncode, 0)
            self.assertEqual(result.stderr, "FAIL stage=markers code=1\n")
            self.assertNotIn("foo_test.go:999", result.stderr)

            diagnosed = self.run_scanner("diagnose", "markers", log)
            self.assertEqual(diagnosed.returncode, 0)
            self.assertEqual(
                diagnosed.stderr,
                "FAIL stage=markers code=1\n"
                "T28_OVERLAP stage=parallel probe=0 cause=missing arrivals=0 expired=true\n"
                "MARKER_INVALID\n",
            )

    def test_rejects_one_valid_marker(self):
        with tempfile.TemporaryDirectory() as temporary:
            log = self.write_log(
                Path(temporary),
                "marker.log",
                "T28_OVERLAP stage=parallel-account probe=2 cause=transport arrivals=1 expired=false\n",
            )
            result = self.run_scanner("reject", "markers", log)
            self.assertNotEqual(result.returncode, 0)
            self.assertEqual(result.stderr, "FAIL stage=markers code=1\n")

    def test_rejects_one_invalid_marker(self):
        with tempfile.TemporaryDirectory() as temporary:
            log = self.write_log(
                Path(temporary),
                "invalid.log",
                "T28_CLOSURE mode=plain phase=verify step=99 trailing\n",
            )
            result = self.run_scanner("reject", "markers", log)
            self.assertNotEqual(result.returncode, 0)
            self.assertEqual(result.stderr, "FAIL stage=markers code=1\n")

    def test_marker_tail_cannot_leak_location_or_sqlstate(self):
        with tempfile.TemporaryDirectory() as temporary:
            log = self.write_log(
                Path(temporary),
                "tail.log",
                "T28_CLOSURE mode=river phase=verify step=7 foo_test.go:999 SQLSTATE 23505\n",
            )
            result = self.run_scanner("diagnose", "markers", log)
            self.assertEqual(result.returncode, 0)
            self.assertNotIn("foo_test.go:999", result.stderr)
            self.assertNotIn("23505", result.stderr)
            self.assertEqual(result.stderr, "FAIL stage=markers code=1\nMARKER_INVALID\n")

    def test_missing_log_diagnoses_but_rejects(self):
        with tempfile.TemporaryDirectory() as temporary:
            directory = Path(temporary)
            missing = directory / "missing.log"
            diagnosed = self.run_scanner("diagnose", "queue-proof", missing)
            self.assertEqual(diagnosed.returncode, 0)
            self.assertEqual(diagnosed.stderr, "FAIL stage=queue-proof code=1\nLOG_READ_FAILED\n")
            rejected = self.run_scanner("reject", "markers", missing)
            self.assertNotEqual(rejected.returncode, 0)
            self.assertEqual(rejected.stderr, "FAIL stage=markers code=1\n")

            diagnosed_directory = self.run_scanner("diagnose", "queue-proof", directory)
            self.assertEqual(diagnosed_directory.returncode, 0)
            self.assertEqual(
                diagnosed_directory.stderr,
                "FAIL stage=queue-proof code=1\nLOG_READ_FAILED\n",
            )

    def test_invalid_stage_is_rejected_without_traceback(self):
        with tempfile.TemporaryDirectory() as temporary:
            log = self.write_log(Path(temporary), "clean.log", "ordinary clean result\n")
            result = self.run_scanner("reject", "not-a-stage", log)
            self.assertEqual(result.returncode, 2)
            self.assertEqual(result.stderr, "FAIL stage=usage code=2\n")

    def test_long_path_has_one_bounded_prefix(self):
        with tempfile.TemporaryDirectory() as temporary:
            long_prefix = "segment/" * 4000
            log = self.write_log(
                Path(temporary),
                "long.log",
                f"  {long_prefix}no_ads_transport_linux_test.go:17: detail\n",
            )
            result = self.run_scanner("diagnose", "report", log)
            self.assertEqual(result.returncode, 0)
            self.assertIn("no_ads_transport_linux_test.go:17", result.stderr)
            self.assertNotIn("detail", result.stderr)

    def test_clean_success_has_no_output(self):
        with tempfile.TemporaryDirectory() as temporary:
            log = self.write_log(Path(temporary), "clean.log", "ordinary clean result\n")
            result = self.run_scanner("reject", "markers", log)
            self.assertEqual(result.returncode, 0)
            self.assertEqual(result.stderr, "")


if __name__ == "__main__":
    unittest.main()
