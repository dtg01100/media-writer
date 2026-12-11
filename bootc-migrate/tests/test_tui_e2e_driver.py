"""Regression tests for the PTY-driven TUI test driver."""

import importlib.util
import os
import signal
import sys
import time
import unittest
from pathlib import Path
from unittest import mock


DRIVER_PATH = Path(__file__).with_name("tui-e2e-driver.py")
SPEC = importlib.util.spec_from_file_location("tui_e2e_driver", DRIVER_PATH)
driver_module = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(driver_module)


class TuiDriverExitTests(unittest.TestCase):
    def test_synced_check_stops_when_pty_reaches_eof(self):
        driver = object.__new__(driver_module.TuiDriver)
        driver.last_data = 0.0
        driver.last_sync_settled = False
        driver.pty_eof = False
        driver.force_repaint = mock.Mock()
        driver._drain = mock.Mock(return_value=False)

        result = driver.synced_check(lambda: "screen state", timeout=30)

        self.assertEqual(result, "screen state")
        self.assertFalse(driver.last_sync_settled)
        self.assertTrue(driver.pty_eof)
        driver._drain.assert_called_once_with(0.2)

    def test_navigation_waits_for_child_after_pty_eof(self):
        driver = mock.Mock()
        driver.last_sync_settled = False
        driver.pty_eof = True
        driver.synced_check.return_value = None
        driver.poll_exit.return_value = None

        class ExpectedFailure(Exception):
            pass

        failure_messages = []

        def capture_failure(message):
            failure_messages.append(message)
            raise ExpectedFailure

        driver.wait_exit.return_value = 23
        driver.fail.side_effect = capture_failure

        with self.assertRaises(ExpectedFailure):
            driver_module.goto_screen(driver, target=1, max_stalls=1)

        driver.wait_exit.assert_called_once_with(5)
        self.assertIn("rc=23", failure_messages[0])

    def test_navigation_reports_child_exit_code_on_eof(self):
        driver = driver_module.TuiDriver(
            [sys.executable, "-c", "import sys; sys.exit(23)"], "")
        original_synced_check = driver.synced_check

        def quick_synced_check(check, timeout=8):
            return original_synced_check(check, timeout=0.3)

        driver.synced_check = quick_synced_check
        failure_messages = []

        class ExpectedFailure(Exception):
            pass

        def capture_failure(message):
            failure_messages.append(message)
            raise ExpectedFailure

        driver.fail = capture_failure
        started = time.monotonic()
        try:
            with self.assertRaises(ExpectedFailure):
                driver_module.goto_screen(driver, target=1, max_stalls=1)
        finally:
            if driver.exit_code is None:
                try:
                    os.kill(driver.pid, signal.SIGKILL)
                except ProcessLookupError:
                    pass
                os.waitpid(driver.pid, 0)
            os.close(driver.fd)

        self.assertEqual(driver.exit_code, 23)
        self.assertIn("rc=23", failure_messages[0])
        self.assertLess(time.monotonic() - started, 2.0)


if __name__ == "__main__":
    unittest.main()
