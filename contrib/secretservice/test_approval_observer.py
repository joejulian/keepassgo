#!/usr/bin/env python3
"""Isolated approval tests with fake subprocesses and notification endpoints."""

import contextlib
import importlib.util
import io
import json
from pathlib import Path
import subprocess
import sys
from threading import Event
from time import monotonic, sleep
import unittest
from unittest.mock import Mock, patch


path = Path(__file__).with_name("secretservice-bridge.py")
spec = importlib.util.spec_from_file_location("approval_test_bridge", path)
bridge = importlib.util.module_from_spec(spec)
sys.modules[spec.name] = bridge
spec.loader.exec_module(bridge)

TOKEN = "Reuben's bankroll"
DETAIL = "Bellagio vault blueprints"


class StatusProcess:
    def __init__(self, response):
        self.response = response
        self.returncode = None
        self.killed = False
        self.reaped = False

    def __enter__(self):
        return self

    def __exit__(self, *exc):
        self.reaped = True

    def communicate(self, timeout):
        if self.response is None:
            sleep(timeout)
            raise subprocess.TimeoutExpired([], timeout)
        self.returncode = 0
        return json.dumps(self.response).encode(), None

    def poll(self):
        return self.returncode

    def kill(self):
        self.killed = True
        self.returncode = -9


class ApprovalTests(unittest.TestCase):
    def setUp(self):
        self.backend = bridge.Backend()
        credential = patch.object(bridge, "read_token", return_value=TOKEN)
        credential.start()
        self.addCleanup(credential.stop)
        self.tune = patch.multiple(bridge, APPROVAL_DELAY=0.02, APPROVAL_INTERVAL=0.03, APPROVAL_RPC_TIMEOUT=0.075)
        self.tune.start()
        self.addCleanup(self.tune.stop)
        self.status_probes = []
        self.status_started = Event()
        self.notified = Event()
        self.status_results = [{}]
        self.result = subprocess.CompletedProcess([], 0, b'{"saved":true}', b"")
        self.run = Mock(return_value=self.result)
        self.send = Mock(side_effect=self.notify)
        self.close = Mock()
        for target, member, value in (
            (bridge.subprocess, "run", self.run),
            (bridge.subprocess, "Popen", self.launch_status),
            (bridge, "show_approval_notification", self.send),
            (bridge, "close_approval_notification", self.close),
        ):
            replacement = patch.object(target, member, value)
            replacement.start()
            self.addCleanup(replacement.stop)

    def notify(self, done):
        self.notified.set()
        return "fixture notification"

    def launch_status(self, args, **kwargs):
        index = min(len(self.status_probes), len(self.status_results) - 1)
        process = StatusProcess(self.status_results[index])
        self.status_probes.append((args, kwargs, process))
        self.status_started.set()
        return process

    def test_fast_request_skips_probe_and_notification(self):
        self.assertEqual(self.backend.call("ListEntries"), {"saved": True})
        self.assertFalse(self.status_probes)
        self.send.assert_not_called()
        args, kwargs = self.run.call_args
        self.assertEqual(args[0][args[0].index("-max-time") + 1], "60")
        self.assertEqual(kwargs["timeout"], 65)
        self.assertFalse(any(TOKEN in arg for arg in args[0]))

    def test_adapter_uses_only_its_own_unlocked_credential(self):
        with patch.object(bridge, "read_token", side_effect=bridge.CredentialError("Locked")) as read:
            with self.assertRaises(bridge.ServiceError) as error:
                self.backend.call("ListEntries")
        read.assert_called_once_with("secret-service")
        self.assertEqual(error.exception.get_dbus_name(), bridge.BUS_ERROR + "AccessDenied")
        self.run.assert_not_called()

    def test_later_current_token_approval_notifies_once_and_closes(self):
        self.status_results = [
            {"pendingApprovalCount": 1},
            {"pendingApprovalCount": 2, "tokenPendingApprovalCount": 1},
        ]

        def main(*args, **kwargs):
            self.assertTrue(self.notified.wait(1), "approval was not observed")
            sleep(0.06)
            return self.result

        self.run.side_effect = main
        self.backend.call("ListEntries")
        self.send.assert_called_once()
        self.close.assert_called_once_with("fixture notification")
        self.assertEqual(len(self.status_probes), 2)
        env = self.run.call_args.kwargs["env"]
        for args, kwargs, process in self.status_probes:
            self.assertIs(kwargs["env"], env)
            self.assertEqual(args[args.index("-max-time") + 1], "1")
            self.assertTrue(args[-1].endswith("/GetSessionStatus"))
            self.assertTrue(process.reaped)
            self.assertFalse(any(TOKEN in arg for arg in args))

    def test_ignores_pending_from_other_tokens_and_bounds_polls(self):
        self.status_results = [{"pendingApprovalCount": 1}]

        def main(*args, **kwargs):
            sleep(0.21)
            return self.result

        self.run.side_effect = main
        with patch.object(bridge, "RPC_TIMEOUT", 0.13):
            self.backend.call("UpsertEntry")
        self.send.assert_not_called()
        self.close.assert_not_called()
        self.assertIn(len(self.status_probes), range(2, 6))
        self.assertTrue(all(process.reaped for _, _, process in self.status_probes))

    def test_status_rpc_has_no_recursive_observer(self):
        def main(*args, **kwargs):
            sleep(0.07)
            return self.result

        self.run.side_effect = main
        self.backend.call("GetSessionStatus")
        self.assertFalse(self.status_probes)
        self.send.assert_not_called()

    def test_hung_status_probe_is_killed_and_has_a_retry(self):
        self.status_results = [None, {"tokenPendingApprovalCount": 1}]

        def main(*args, **kwargs):
            self.assertTrue(self.notified.wait(1), "pending approval was missed after status deadline")
            return self.result

        self.run.side_effect = main
        self.backend.call("ListEntries")
        self.assertEqual(len(self.status_probes), 2)
        process = self.status_probes[0][2]
        self.assertTrue(process.killed and process.reaped)
        self.close.assert_called_once()

    def test_cancellation_immediately_kills_and_reaps_status_probe(self):
        self.status_results = [None]

        def main(*args, **kwargs):
            self.assertTrue(self.status_started.wait(1), "no approval probe started")
            raise KeyboardInterrupt

        self.run.side_effect = main
        start = monotonic()
        with patch.object(bridge, "APPROVAL_RPC_TIMEOUT", 1.5):
            with self.assertRaises(KeyboardInterrupt):
                self.backend.call("UpsertEntry")
        self.assertLess(monotonic() - start, 0.5)
        process = self.status_probes[0][2]
        self.assertTrue(process.killed and process.reaped)
        self.send.assert_not_called()

    def test_finishing_during_notify_closes_late_reply(self):
        self.status_results = [{"tokenPendingApprovalCount": 1}]

        def race(done):
            self.notified.set()
            self.assertTrue(done.wait(1), "original call failed to signal completion")
            return "fixture notification"

        def main(*args, **kwargs):
            self.assertTrue(self.notified.wait(1), "Notify did not begin")
            return self.result

        self.send.side_effect = race
        self.run.side_effect = main
        self.backend.call("ListEntries")
        self.close.assert_called_once_with("fixture notification")

    def test_notification_failure_does_not_break_or_log_rpc(self):
        self.status_results = [{"tokenPendingApprovalCount": 1}]

        def failed(done):
            self.notified.set()
            raise RuntimeError(DETAIL)

        def main(*args, **kwargs):
            self.assertTrue(self.notified.wait(1), "Notify did not begin")
            return self.result

        self.send.side_effect = failed
        self.run.side_effect = main
        output = io.StringIO()
        with contextlib.redirect_stderr(output), contextlib.redirect_stdout(output):
            self.assertEqual(self.backend.call("ListEntries"), {"saved": True})
        self.assertEqual(output.getvalue(), "")
        self.close.assert_not_called()

    def test_rpc_failure_closes_notification_and_redacts_details(self):
        self.status_results = [{"tokenPendingApprovalCount": 1}]

        def failed(*args, **kwargs):
            self.assertTrue(self.notified.wait(1), "Notify did not begin")
            return subprocess.CompletedProcess([], 1, b"", f"Code: PermissionDenied\nMessage: {DETAIL}".encode())

        self.run.side_effect = failed
        with self.assertRaises(bridge.ServiceError) as error:
            self.backend.call("UpsertEntry")
        self.assertEqual(error.exception.get_dbus_name(), bridge.BUS_ERROR + "AccessDenied")
        self.assertFalse(any(value in str(error.exception) for value in (DETAIL, TOKEN)))
        self.close.assert_called_once_with("fixture notification")


class NotificationTests(unittest.TestCase):
    def test_notification_targets_existing_app_and_has_bounded_calls(self):
        conn = Mock()
        conn.call_sync.return_value = bridge.GLib.Variant("(u)", (42,))
        with patch.object(bridge.Gio, "bus_get_sync", return_value=conn):
            notification = bridge.show_approval_notification(Event())
        bridge.close_approval_notification(notification)
        notify, close = [call.args for call in conn.call_sync.call_args_list]
        self.assertEqual(notify[3], "Notify")
        self.assertEqual(close[3], "CloseNotification")
        args = notify[4].unpack()
        self.assertEqual(args[3], "KeePassGO approval needed")
        self.assertEqual(args[5], [])
        self.assertEqual(args[6], {"desktop-entry": "keepassgo", "urgency": 2})
        self.assertFalse(any(value in args[4] for value in (DETAIL, TOKEN)))
        self.assertEqual(notify[7], 1000)
        self.assertEqual(close[7], 1000)
        self.assertEqual(close[4].unpack(), (42,))


if __name__ == "__main__":
    unittest.main()
