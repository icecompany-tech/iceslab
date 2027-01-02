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

    def test_diagnose_keeps_sqlstate_from_ordinary_line(self):
        with tempfile.TemporaryDirectory() as temporary:
            log = self.write_log(
                Path(temporary),
                "ordinary.log",
                "ordinary database failure SQLSTATE 23505\n",
            )
            result = self.run_scanner("diagnose", "report", log)
            self.assertEqual(result.returncode, 0)
            self.assertIn("SQLSTATE 23505", result.stderr)

    def test_reject_keeps_original_status_for_l1_lines(self):
        with tempfile.TemporaryDirectory() as temporary:
            log = self.write_log(
                Path(temporary),
                "operator.log",
                "L1 peak 527 6324 p50_us=1 p95_us=2 p99_us=3 max_us=4 dispatch_us=5 errors=0\n",
            )
            result = self.run_scanner("reject", "markers", log)
            self.assertEqual(result.returncode, 0)
            self.assertEqual(result.stderr, "")

    def test_operator_l1_summaries_and_failure_buckets(self):
        with tempfile.TemporaryDirectory() as temporary:
            log = self.write_log(
                Path(temporary),
                "operator.log",
                "\n".join(
                    [
                        "L1 background 88 264 p50_us=10 p95_us=20 p99_us=30 max_us=40 dispatch_us=50 errors=1",
                        "    queue_recovery_peak_test.go:207: peak background errors=1",
                        "    queue_recovery_peak_test.go:210: peak background transport_request=1",
                        "L1 peak 527 6324 p50_us=11 p95_us=21 p99_us=31 max_us=41 dispatch_us=51 errors=2",
                        "    queue_recovery_peak_test.go:207: peak peak errors=2",
                        "    queue_recovery_peak_test.go:210: peak peak status_non200=1",
                        "    queue_recovery_peak_test.go:222: peak peak skipped_slot=1",
                        "L1 recovery 88 440 p50_us=12 p95_us=22 p99_us=32 max_us=42 dispatch_us=52 errors=0",
                        "L1 verified history=7028 users=2 pending_max=0 touch_max=0 revoke_ms=1 drain_ms=2 overlap=0",
                    ]
                )
                + "\n",
            )
            result = self.run_scanner("diagnose", "squad-setup", log)
            self.assertEqual(result.returncode, 0)
            self.assertTrue(result.stderr.startswith("FAIL stage=squad-setup code=1\n"))
            self.assertIn("L1_SUMMARY stage=background rate=88 count=264", result.stderr)
            self.assertIn("L1_SUMMARY stage=peak rate=527 count=6324", result.stderr)
            self.assertIn("L1_SUMMARY stage=recovery rate=88 count=440", result.stderr)
            self.assertIn("L1_FAILURE stage=background transport_request=1", result.stderr)
            self.assertIn("L1_FAILURE stage=peak status_non200=1", result.stderr)
            self.assertIn("L1_FAILURE stage=peak skipped_slot=1", result.stderr)
            self.assertNotIn("peak peak status_non200=1", result.stderr)

    def test_operator_l1_duplicate_stage_is_not_summarized(self):
        with tempfile.TemporaryDirectory() as temporary:
            log = self.write_log(
                Path(temporary),
                "operator.log",
                "L1 background 88 264 p50_us=1 p95_us=2 p99_us=3 max_us=4 dispatch_us=5 errors=0\n"
                "L1 background 88 264 p50_us=1 p95_us=2 p99_us=3 max_us=4 dispatch_us=5 errors=0\n"
                "L1 background 88 264 p50_us=1 p95_us=2 p99_us=3 max_us=4 dispatch_us=5 errors=0\n"
                "L1 peak 527 6324 p50_us=1 p95_us=2 p99_us=3 max_us=4 dispatch_us=5 errors=0\n",
            )
            result = self.run_scanner("diagnose", "squad-setup", log)
            self.assertEqual(result.returncode, 0)
            self.assertIn("L1_INVALID", result.stderr)
            self.assertNotIn("L1_SUMMARY stage=background", result.stderr)
            self.assertIn("L1_SUMMARY stage=peak", result.stderr)

    def test_operator_l1_invalid_tail_and_sum_mismatch_are_silent(self):
        with tempfile.TemporaryDirectory() as temporary:
            directory = Path(temporary)
            invalid_tail = self.write_log(
                directory,
                "operator.log",
                "L1 peak 527 6324 p50_us=1 p95_us=2 p99_us=3 max_us=4 dispatch_us=5 errors=1\n"
                "    queue_recovery_peak_test.go:222: peak peak skipped_slot=1 trailing foo_test.go:999\n",
            )
            result = self.run_scanner("diagnose", "squad-setup", invalid_tail)
            self.assertEqual(result.returncode, 0)
            self.assertIn("L1_SUMMARY stage=peak", result.stderr)
            self.assertNotIn("L1_FAILURE", result.stderr)
            self.assertNotIn("foo_test.go:999", result.stderr)

            mismatch = self.write_log(
                directory,
                "operator.log",
                "L1 peak 527 6324 p50_us=1 p95_us=2 p99_us=3 max_us=4 dispatch_us=5 errors=2\n"
                "    queue_recovery_peak_test.go:207: peak peak errors=3\n"
                "    queue_recovery_peak_test.go:222: peak peak skipped_slot=3\n",
            )
            result = self.run_scanner("diagnose", "squad-setup", mismatch)
            self.assertEqual(result.returncode, 0)
            self.assertNotIn("L1_FAILURE", result.stderr)

    def test_operator_l1_truncated_summary_is_not_summarized(self):
        with tempfile.TemporaryDirectory() as temporary:
            log = self.write_log(
                Path(temporary),
                "operator.log",
                "L1 peak 527 6324 p50_us=1 p95_us=2 p99_us=3 max_us=4 dispatch_us=5 errors=1",
            )
            result = self.run_scanner("diagnose", "squad-setup", log)
            self.assertEqual(result.returncode, 0)
            self.assertIn("L1_INVALID", result.stderr)
            self.assertNotIn("L1_SUMMARY stage=peak", result.stderr)

    def test_operator_l1_truncated_detail_has_no_breakdown(self):
        with tempfile.TemporaryDirectory() as temporary:
            log = self.write_log(
                Path(temporary),
                "operator.log",
                "L1 peak 527 6324 p50_us=1 p95_us=2 p99_us=3 max_us=4 dispatch_us=5 errors=1\n"
                "    queue_recovery_peak_test.go:207: peak peak errors=1\n"
                "    queue_recovery_peak_test.go:222: peak peak skipped_slot=1",
            )
            result = self.run_scanner("diagnose", "squad-setup", log)
            self.assertEqual(result.returncode, 0)
            self.assertIn("L1_SUMMARY stage=peak", result.stderr)
            self.assertNotIn("L1_FAILURE", result.stderr)

            with log.open("a", encoding="utf-8", newline="") as handle:
                handle.write("\n")
            result = self.run_scanner("diagnose", "squad-setup", log)
            self.assertEqual(result.returncode, 0)
            self.assertIn("L1_SUMMARY stage=peak", result.stderr)
            self.assertIn("L1_FAILURE stage=peak skipped_slot=1", result.stderr)

    def test_operator_l1_read_error_suppresses_partial_summaries(self):
        with tempfile.TemporaryDirectory() as temporary:
            directory = Path(temporary)
            log = self.write_log(
                directory,
                "operator.log",
                "L1 peak 527 6324 p50_us=1 p95_us=2 p99_us=3 max_us=4 dispatch_us=5 errors=1\n"
                "    queue_recovery_peak_test.go:207: peak peak errors=1\n"
                "    queue_recovery_peak_test.go:222: peak peak skipped_slot=1\n",
            )
            missing = directory / "missing.log"
            result = self.run_scanner("diagnose", "squad-setup", log, missing)
            self.assertTrue(result.stderr.startswith("FAIL stage=squad-setup code=1\n"))
            self.assertIn("LOG_READ_FAILED", result.stderr)
            self.assertNotIn("L1_", result.stderr)

    def test_operator_l1_invalid_tail_does_not_leak_sqlstate_or_bucket(self):
        with tempfile.TemporaryDirectory() as temporary:
            log = self.write_log(
                Path(temporary),
                "operator.log",
                "L1 peak 527 6324 p50_us=1 p95_us=2 p99_us=3 max_us=4 dispatch_us=5 errors=1\n"
                "    queue_recovery_peak_test.go:223: peak peak skipped_slot=1 SQLSTATE ABCDE\n",
            )
            result = self.run_scanner("diagnose", "squad-setup", log)
            self.assertNotIn("SQLSTATE ABCDE", result.stderr)
            self.assertNotIn("L1_FAILURE", result.stderr)

    def test_operator_l1_excessive_metrics_and_non_operator_log_are_ignored(self):
        with tempfile.TemporaryDirectory() as temporary:
            directory = Path(temporary)
            excessive = self.write_log(
                directory,
                "operator.log",
                "L1 peak 527 6324 p50_us=1 p95_us=2 p99_us=3 max_us=4 dispatch_us=1000000000001 errors=0\n",
            )
            result = self.run_scanner("diagnose", "squad-setup", excessive)
            self.assertEqual(result.returncode, 0)
            self.assertIn("L1_INVALID", result.stderr)
            self.assertNotIn("L1_SUMMARY", result.stderr)

            other = self.write_log(
                directory,
                "report.log",
                "L1 peak 527 6324 p50_us=1 p95_us=2 p99_us=3 max_us=4 dispatch_us=5 errors=0\n",
            )
            result = self.run_scanner("diagnose", "report", other)
            self.assertEqual(result.returncode, 0)
            self.assertNotIn("L1_", result.stderr)

    def test_operator_l1_read_error_has_no_summary(self):
        with tempfile.TemporaryDirectory() as temporary:
            missing = Path(temporary) / "operator.log"
            result = self.run_scanner("diagnose", "squad-setup", missing)
            self.assertEqual(result.returncode, 0)
            self.assertIn("LOG_READ_FAILED", result.stderr)
            self.assertNotIn("L1_", result.stderr)


if __name__ == "__main__":
    unittest.main()
