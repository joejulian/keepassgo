#!/usr/bin/env python3
"""Test libsecret against the real adapter on a private bus and a fake vault."""

import importlib.util
import json
from pathlib import Path
import subprocess
import sys
import tempfile
from time import monotonic, sleep


directory = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location("persistence_fixtures", directory / "test_persistence.py")
fixtures = importlib.util.module_from_spec(spec)
spec.loader.exec_module(fixtures)
bridge = fixtures.bridge


def serve(control):
    class Backend(fixtures.FakeBackend):
        def __init__(self):
            super().__init__(dirty=True)

        def call(self, rpc, payload=None):
            self.save_fails = json.loads(control.read_text()).get("save_fails", False)
            return super().call(rpc, payload)

    bridge.Backend = Backend
    bridge.main()


def run():
    import dbus

    with tempfile.TemporaryDirectory(prefix="oceans-keyring-", dir=directory) as temporary:
        control = Path(temporary) / "control.json"
        control.write_text("{}")
        service = subprocess.Popen(
            [sys.executable, str(Path(__file__).resolve()), "serve", str(control)],
            stdout=subprocess.DEVNULL, stderr=subprocess.PIPE,
        )
        try:
            bus = dbus.SessionBus(private=True)
            deadline = monotonic() + 5
            while not bus.name_has_owner(bridge.BUS_NAME):
                if service.poll() is not None or monotonic() > deadline:
                    raise AssertionError("Isolated adapter did not start")
                sleep(0.02)

            query = ["crew", "Ocean", "vault", "Bellagio"]

            def call(operation, payload=None):
                arguments = ["secret-tool", operation]
                if operation == "store":
                    arguments += ["--label=Bellagio vault"]
                return subprocess.run(
                    arguments + query, input=payload, capture_output=True, timeout=5,
                )

            result = call("lookup")
            assert result.returncode == 1 and not result.stdout and not result.stderr, "Dirty-vault lookup failed"

            result = call("store", fixtures.PAYLOAD + b"\n")
            assert result.returncode == 0 and not result.stderr, "Dirty-vault store failed"
            result = call("lookup")
            assert result.returncode == 0 and result.stdout.rstrip(b"\n") == fixtures.PAYLOAD, "Stored credential was not readable"

            control.write_text(json.dumps({"save_fails": True}))
            replacement = b"Rusty's second plan"
            for _ in range(2):
                result = call("store", replacement + b"\n")
                assert result.returncode != 0 and b"did not confirm saving" in result.stderr, "Failed save was acknowledged"

            control.write_text("{}")
            result = call("store", replacement + b"\n")
            assert result.returncode == 0 and not result.stderr, "Retry did not save the pending credential"
            result = call("lookup")
            assert result.returncode == 0 and result.stdout.rstrip(b"\n") == replacement, "Retry changed the credential"

            result = call("clear")
            assert result.returncode == 0 and not result.stderr, "Credential deletion failed"
            result = call("lookup")
            assert result.returncode == 1 and not result.stdout and not result.stderr, "Deleted credential still exists"
            print("Private D-Bus/libsecret checks passed: dirty-vault lookup, store, read, save failure, failed retry, successful retry, delete.")
        finally:
            if service.poll() is None:
                service.terminate()
            service.communicate(timeout=5)


if __name__ == "__main__":
    if len(sys.argv) > 1 and sys.argv[1] == "serve":
        serve(Path(sys.argv[2]))
    else:
        run()
