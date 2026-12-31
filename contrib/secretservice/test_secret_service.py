#!/usr/bin/env python3
"""Test libsecret against the real adapter on a private bus and a fake vault."""

import importlib.util
import json
import os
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
        environment = dict(os.environ, XDG_RUNTIME_DIR=temporary)
        def start_service():
            return subprocess.Popen(
                [sys.executable, str(Path(__file__).resolve()), "serve", str(control)],
                stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, env=environment,
            )
        service = start_service()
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

            # Keep the client and its session alive while the server restarts.
            api = dbus.Interface(bus.get_object(bridge.BUS_NAME, bridge.ROOT), bridge.SERVICE)
            _, session = api.OpenSession("plain", dbus.String("", variant_level=1))
            def restart_service():
                nonlocal service
                service.terminate()
                service.communicate(timeout=5)
                service = start_service()
                limit = monotonic() + 5
                while not bus.name_has_owner(bridge.BUS_NAME):
                    if service.poll() is not None or monotonic() > limit:
                        raise AssertionError("Isolated adapter did not restart")
                    sleep(0.02)
                # The bus name is acquired just before objects are exported.
                while monotonic() < limit:
                    try:
                        dbus.Interface(bus.get_object(bridge.BUS_NAME, bridge.ROOT),
                                       bridge.SERVICE).ReadAlias("default")
                        return
                    except dbus.DBusException:
                        sleep(0.02)
                raise AssertionError("Restarted adapter did not export its objects")

            restart_service()
            properties = {
                bridge.ITEM + ".Label": dbus.String("Ocean's session rehearsal"),
                bridge.ITEM + ".Attributes": dbus.Dictionary({"heist": "Ocean"}, signature="ss"),
            }
            secret = (dbus.ObjectPath(session), dbus.ByteArray(b""),
                      dbus.ByteArray(fixtures.PAYLOAD), "text/plain")
            collection = dbus.Interface(bus.get_object(bridge.BUS_NAME, bridge.LOGIN), bridge.COLLECTION)
            collection.CreateItem(properties, secret, True)
            other = dbus.SessionBus(private=True)
            foreign = dbus.Interface(other.get_object(bridge.BUS_NAME, bridge.LOGIN), bridge.COLLECTION)
            try:
                foreign.CreateItem(properties, secret, True)
                raise AssertionError("A different client reused the restored session")
            except dbus.DBusException as error:
                assert error.get_dbus_name() == bridge.BUS_ERROR + "AccessDenied"
            finally:
                other.close()
            dbus.Interface(bus.get_object(bridge.BUS_NAME, session), bridge.SESSION).Close()
            restart_service()
            collection = dbus.Interface(bus.get_object(bridge.BUS_NAME, bridge.LOGIN), bridge.COLLECTION)
            try:
                collection.CreateItem(properties, secret, True)
                raise AssertionError("A closed session was restored")
            except dbus.DBusException as error:
                assert error.get_dbus_name() == bridge.SECRET_ERROR + "NoSession"
            state = Path(temporary) / "keepassgo-secretservice/plain-sessions.json"
            assert fixtures.PAYLOAD not in state.read_bytes(), "Session metadata contains a secret"
            print("Restart checks passed: live session preserved, different sender denied, closed session not restored.")
        finally:
            if service.poll() is None:
                service.terminate()
            service.communicate(timeout=5)


if __name__ == "__main__":
    if len(sys.argv) > 1 and sys.argv[1] == "serve":
        serve(Path(sys.argv[2]))
    else:
        run()
