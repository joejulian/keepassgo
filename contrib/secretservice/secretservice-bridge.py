#!/usr/bin/env python3
"""User-session Secret Service backed by KeePassGO's local VaultService."""

import base64
import binascii
from collections import Counter
from dataclasses import dataclass
from functools import wraps
import json
import os
from pathlib import Path
import pwd
import re
import subprocess
import sys
from threading import Event, Thread, Timer
from time import monotonic
import uuid

import dbus
import dbus.service
from dbus.mainloop.glib import DBusGMainLoop
from gi.repository import Gio, GLib
from credential_store import CredentialError, read_token
from session_state import SessionState


SERVICE = "org.freedesktop.Secret.Service"
COLLECTION = "org.freedesktop.Secret.Collection"
ITEM = "org.freedesktop.Secret.Item"
SESSION = "org.freedesktop.Secret.Session"
PROPERTIES = "org.freedesktop.DBus.Properties"
BUS_ERROR = "org.freedesktop.DBus.Error."
SECRET_ERROR = "org.freedesktop.Secret.Error."
BUS_NAME = "org.freedesktop.secrets"
ROOT = "/org/freedesktop/secrets"
LOGIN = ROOT + "/collection/login"
DEFAULT = ROOT + "/aliases/default"
ITEMS = LOGIN + "/item"
GROUP = ["dbus-secrets", pwd.getpwuid(os.getuid()).pw_name]

OWNER_FIELD = "KeePassGO-Secret-Service-Owner"
ATTRS_FIELD = "KeePassGO-Secret-Service-Attributes"
ENCODING_FIELD = "KeePassGO-Secret-Service-Encoding"
CONTENT_TYPE_FIELD = "KeePassGO-Secret-Service-Content-Type"
OWNER = "org.freedesktop.secrets:1"
MAX_GRPC_RESPONSE_BYTES = 4 * 1024 * 1024
MAX_GROUP_WRITE_BYTES = MAX_GRPC_RESPONSE_BYTES // 2
INVALID_XML_CHARACTER = re.compile(r"[^\x09\x0a\x0d\x20-\ud7ff\ue000-\ufffd\U00010000-\U0010ffff]")
GRPC_STATUS = re.compile(rb"^\s*Code: ([A-Za-z]+)[ \t]*$", re.MULTILINE)
GRPC_ERRORS = {
    b"Unauthenticated": ("AccessDenied", "KeePassGO rejected the adapter credential"),
    b"PermissionDenied": ("AccessDenied", "KeePassGO denied the operation"),
    b"Unavailable": ("Failed", "KeePassGO is unavailable"),
    b"DeadlineExceeded": ("Failed", "KeePassGO did not respond in time"),
}
FAILED = "KeePassGO could not complete the operation"
RPC_TIMEOUT = 60
APPROVAL_DELAY = 0.4
APPROVAL_INTERVAL = 2
APPROVAL_RPC_TIMEOUT = 1.5
NOTIFICATIONS = "org.freedesktop.Notifications"
NOTIFICATION_PATH = "/org/freedesktop/Notifications"


class ServiceError(dbus.DBusException):
    """A D-Bus error carrying only a fixed, public message."""


def fail(message=FAILED, name=BUS_ERROR + "Failed"):
    raise ServiceError(message, name=name)


def denied():
    fail("The session belongs to a different D-Bus client", BUS_ERROR + "AccessDenied")


def missing():
    fail("The KeePassGO item no longer exists", SECRET_ERROR + "NoSuchObject")


def locked():
    fail("Unlock the vault in KeePassGO", SECRET_ERROR + "IsLocked")


def unsupported():
    fail("This operation is not supported by the KeePassGO adapter", BUS_ERROR + "NotSupported")


def invalid():
    fail("Invalid Secret Service arguments", BUS_ERROR + "InvalidArgs")


def method(interface, **options):
    """Redact unexpected Python exceptions before dbus-python can send them."""
    def decorate(function):
        @wraps(dbus.service.method(interface, **options)(function))
        def dispatch(*args, **kwargs):
            try:
                return function(*args, **kwargs)
            except ServiceError:
                raise
            except Exception:
                fail()
        return dispatch
    return decorate


def is_text(value):
    return isinstance(value, str) and "\0" not in value


def is_xml_text(value):
    return isinstance(value, str) and not INVALID_XML_CHARACTER.search(value)


def json_size(value):
    return len(json.dumps(value, separators=(",", ":")))


def attributes(value, invalid_value=invalid):
    if not isinstance(value, dict) or any(
        not is_text(key) or not is_text(item) for key, item in value.items()
    ):
        invalid_value()
    return dict(value)


def item_path(entry_id):
    try:
        raw = base64.b64decode(entry_id, validate=True)
    except (ValueError, TypeError):
        fail("A KeePassGO adapter entry has an invalid identifier")
    if len(raw) != 16 or base64.b64encode(raw).decode("ascii") != entry_id:
        fail("A KeePassGO adapter entry has an invalid identifier")
    return ITEMS + "/" + raw.hex()


def show_approval_notification(done):
    cancellable = Gio.Cancellable()
    timer = Timer(1, cancellable.cancel)
    timer.start()
    try:
        bus = Gio.bus_get_sync(Gio.BusType.SESSION, cancellable)
    finally:
        timer.cancel()
        timer.join()
    if done.is_set():
        return None
    reply = bus.call_sync(
        NOTIFICATIONS, NOTIFICATION_PATH, NOTIFICATIONS, "Notify",
        GLib.Variant("(susssasa{sv}i)", (
            "KeePassGO", 0, "", "KeePassGO approval needed",
            "Open KeePassGO to review the pending request. Save the vault if you choose a permanent permission.",
            [], {"desktop-entry": GLib.Variant("s", "keepassgo"), "urgency": GLib.Variant("y", 2)}, 65_000,
        )),
        GLib.VariantType.new("(u)"), Gio.DBusCallFlags.NONE, 1_000, None,
    )
    return bus, reply.unpack()[0]


def close_approval_notification(notification):
    bus, notification_id = notification
    bus.call_sync(
        NOTIFICATIONS, NOTIFICATION_PATH, NOTIFICATIONS, "CloseNotification",
        GLib.Variant("(u)", (notification_id,)), None, Gio.DBusCallFlags.NONE, 1_000, None,
    )


@dataclass
class EntryList:
    owned: dict
    ids: Counter
    size: int

    def entry(self, path):
        if path not in self.owned:
            missing()
        return self.owned[path]


class Backend:
    def __init__(self):
        runtime_dir = os.environ.get("XDG_RUNTIME_DIR") or f"/run/user/{os.getuid()}"
        self.socket = os.environ.get(
            "KEEPASSGO_SECRET_SERVICE_SOCKET", runtime_dir + "/keepassgo/keepassgo-grpc.sock"
        )
        self.grpcurl = os.environ.get("KEEPASSGO_SECRET_SERVICE_GRPCURL", "/usr/bin/grpcurl")

    def command(self, rpc, timeout, data):
        return [
            self.grpcurl, "-plaintext", "-connect-timeout", "1",
            "-max-msg-sz", str(MAX_GRPC_RESPONSE_BYTES),
            "-max-time", str(timeout), "-d", data, "-expand-headers",
            "-rpc-header", "authorization: Bearer ${KEEPASSGO_BEARER_TOKEN}",
            f"unix://{self.socket}", f"keepassgo.v1.VaultService/{rpc}",
        ]

    def approval_pending(self, env, done, deadline):
        deadline = min(deadline, monotonic() + APPROVAL_RPC_TIMEOUT)
        with subprocess.Popen(
            self.command("GetSessionStatus", 1, "{}"),
            stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, env=env,
        ) as process:
            try:
                while not done.is_set():
                    remaining = deadline - monotonic()
                    if remaining <= 0:
                        break
                    try:
                        stdout, _ = process.communicate(timeout=min(remaining, 0.05))
                    except subprocess.TimeoutExpired:
                        continue
                    if process.returncode == 0:
                        count = json.loads(stdout).get("tokenPendingApprovalCount", 0)
                        return type(count) is int and count > 0
                    break
            finally:
                if process.poll() is None:
                    process.kill()
        return False

    def watch_approval(self, env, done):
        try:
            deadline = monotonic() + RPC_TIMEOUT
            if done.wait(APPROVAL_DELAY):
                return
            while monotonic() < deadline and not done.is_set():
                if self.approval_pending(env, done, deadline):
                    if done.is_set():
                        return
                    notification = show_approval_notification(done)
                    if notification is not None:
                        done.wait(max(0, deadline - monotonic()))
                        close_approval_notification(notification)
                    return
                if done.wait(max(0, min(APPROVAL_INTERVAL, deadline - monotonic()))):
                    return
        except Exception:
            # Approvals remain usable in the app if the observer or shell fails.
            return

    def call(self, rpc, payload=None):
        done = Event()
        observer = None
        try:
            try:
                token = read_token("secret-service")
            except CredentialError:
                fail("Unlock the KeePassGO adapter credential through PAM", BUS_ERROR + "AccessDenied")
            env = dict(os.environ, KEEPASSGO_BEARER_TOKEN=token)
            if rpc != "GetSessionStatus":
                observer = Thread(target=self.watch_approval, args=(env, done))
                try:
                    observer.start()
                except RuntimeError:
                    observer = None
            reply = subprocess.run(
                self.command(rpc, RPC_TIMEOUT, "@"),
                input=json.dumps(payload or {}).encode(), capture_output=True,
                timeout=65, env=env,
            )
        except (OSError, UnicodeError, ValueError):
            fail("KeePassGO or its adapter credential is unavailable")
        except subprocess.TimeoutExpired:
            fail("KeePassGO did not respond in time")
        finally:
            done.set()
            if observer is not None:
                observer.join()
        if reply.returncode:
            match = GRPC_STATUS.search(reply.stderr)
            if match and match[1] in GRPC_ERRORS:
                error_name, message = GRPC_ERRORS[match[1]]
                fail(message, BUS_ERROR + error_name)
            fail()
        try:
            body = json.loads(reply.stdout)
        except (ValueError, UnicodeError):
            fail()
        if not isinstance(body, dict):
            fail()
        return body

    def status(self):
        status = self.call("GetSessionStatus")
        for field in ("locked", "dirty"):
            if type(status.get(field, False)) is not bool:
                fail()
        return status

    def ready(self):
        status = self.status()
        if status.get("locked", False):
            locked()
        return status

    def entries(self):
        self.ready()
        entries = self.call("ListEntries", {"path": GROUP}).get("entries", [])
        self.ready()
        if not isinstance(entries, list) or any(not isinstance(entry, dict) for entry in entries):
            fail()
        counts = Counter(
            entry["id"] for entry in entries if isinstance(entry.get("id"), str)
        )
        owned = {}
        for entry in entries:
            fields = entry.get("fields", {})
            if (entry.get("path") != GROUP or not isinstance(fields, dict)
                    or fields.get(OWNER_FIELD) != OWNER):
                continue
            entry_id = entry.get("id")
            path = item_path(entry_id)
            if counts[entry_id] != 1:
                fail("A KeePassGO adapter entry identifier is ambiguous")
            owned[path] = entry
        return EntryList(owned, counts, json_size({"entries": entries}))

    def entry(self, path):
        return self.entries().entry(path)

    def require_no_attachments(self, entry):
        names = self.call("ListAttachments", {"entryId": entry["id"]}).get("names", [])
        if not isinstance(names, list) or any(not isinstance(name, str) for name in names):
            fail()
        if names:
            fail("This KeePassGO item has attachments. Edit it in KeePassGO.")

    def save(self):
        try:
            self.call("SaveVault")
        except ServiceError:
            fail("KeePassGO did not confirm saving the change. Check the vault in KeePassGO.")

    def upsert(self, snapshot, entry, original=None):
        defaults = {"title": "", "password": ""}
        if original is not None and defaults | entry == defaults | original:
            # A previous write can be present in the live vault even though
            # saving it failed. Retrying that write must retry persistence.
            if self.ready().get("dirty", False):
                self.save()
            return False
        if not is_xml_text(entry.get("title", "")) or not is_xml_text(
            entry["fields"].get(CONTENT_TYPE_FIELD, "")
        ):
            invalid()
        # Leave room for protobuf overhead and other KeePassGO writers.
        listed_size = snapshot.size - (json_size(original) if original is not None else 0)
        if listed_size + json_size(entry) + 1 > MAX_GROUP_WRITE_BYTES:
            fail("The KeePassGO Secret Service collection exceeded its write size limit")
        if original is not None:
            self.require_no_attachments(original)
        self.ready()
        # UpsertEntry authorizes this exact path and creates its group when
        # saved. Listing or mutating the vault root is unnecessary.
        saved = self.call("UpsertEntry", {"entry": entry}).get("entry")
        if (not isinstance(saved, dict) or saved.get("id") != entry["id"]
                or saved.get("path") != GROUP or saved.get("fields") != entry["fields"]):
            fail("KeePassGO did not confirm the requested item change")
        self.save()
        return True


def stored_attrs(entry):
    try:
        value = json.loads(entry["fields"][ATTRS_FIELD])
    except (KeyError, ValueError, TypeError):
        fail()
    return attributes(value, fail)


def stored_secret(entry, session):
    fields = entry["fields"]
    content_type = fields.get(CONTENT_TYPE_FIELD)
    if fields.get(ENCODING_FIELD) != "base64" or not is_text(content_type):
        fail()
    try:
        value = base64.b64decode(entry.get("password", ""), validate=True)
    except (ValueError, TypeError, binascii.Error):
        fail()
    return session, dbus.ByteArray(b""), dbus.ByteArray(value), content_type


class PropertyObject(dbus.service.Object):
    @method(PROPERTIES, in_signature="ss", out_signature="v", path_keyword="path")
    def Get(self, iface, name, path=None):
        self.check_interface(iface)
        return self.property(name, path)

    @method(PROPERTIES, in_signature="s", out_signature="a{sv}", path_keyword="path")
    def GetAll(self, iface, path=None):
        self.check_interface(iface)
        return self.all_properties(path)

    @method(PROPERTIES, in_signature="ssv", out_signature="", path_keyword="path")
    def Set(self, iface, name, value, path=None):
        self.check_interface(iface)
        self.set_property(name, value, path)

    def check_interface(self, iface):
        if iface != self.interface:
            fail("Unknown Secret Service interface", BUS_ERROR + "UnknownInterface")

    def property(self, name, path):
        result = self.all_properties(path)
        if name not in result:
            fail("Unknown Secret Service property", BUS_ERROR + "UnknownProperty")
        return result[name]

    def set_property(self, name, value, path):
        fail("This Secret Service property is read-only", BUS_ERROR + "PropertyReadOnly")


class Session(dbus.service.Object):
    def __init__(self, bridge, path, sender):
        super().__init__(bridge.bus, path)
        self.bridge = bridge
        self.path = path
        self.sender = sender

    @method(SESSION, in_signature="", out_signature="", sender_keyword="sender")
    def Close(self, sender=None):
        self.bridge.session(self.path, sender)
        self.bridge.close_session(self.path)


class Items(PropertyObject, dbus.service.FallbackObject):
    interface = ITEM

    def __init__(self, bridge):
        super().__init__(bridge.bus, ITEMS)
        self.bridge = bridge

    @method(ITEM, in_signature="", out_signature="o", path_keyword="path")
    def Delete(self, path=None):
        entry = self.bridge.backend.entry(path)
        self.bridge.backend.require_no_attachments(entry)
        self.bridge.backend.ready()
        self.bridge.backend.call("DeleteEntry", {"id": entry["id"]})
        self.bridge.backend.save()
        self.bridge.collection.ItemDeleted(path)
        return "/"

    @method(ITEM, in_signature="o", out_signature="(oayays)", path_keyword="path",
            sender_keyword="sender")
    def GetSecret(self, session, path=None, sender=None):
        self.bridge.session(session, sender)
        return stored_secret(self.bridge.backend.entry(path), session)

    @method(ITEM, in_signature="(oayays)", out_signature="", path_keyword="path",
            sender_keyword="sender", byte_arrays=True)
    def SetSecret(self, secret, path=None, sender=None):
        password, content_type = self.bridge.new_secret(secret, sender)
        snapshot = self.bridge.backend.entries()
        original = snapshot.entry(path)
        entry = dict(original, password=password, fields=original["fields"] | {
            ENCODING_FIELD: "base64",
            CONTENT_TYPE_FIELD: content_type,
        })
        if self.bridge.backend.upsert(snapshot, entry, original):
            self.bridge.collection.ItemChanged(path)

    def all_properties(self, path):
        entry = self.bridge.backend.entry(path)
        label = entry.get("title", "")
        if not is_text(label):
            fail()
        return {
            "Locked": dbus.Boolean(False),
            "Attributes": dbus.Dictionary(stored_attrs(entry), signature="ss"),
            "Label": dbus.String(label),
            "Created": dbus.UInt64(0),
            "Modified": dbus.UInt64(0),
        }

    def property(self, name, path):
        if name == "Locked" and self.bridge.backend.status().get("locked", False):
            return dbus.Boolean(True)
        return super().property(name, path)

    def set_property(self, name, value, path):
        if name not in ("Label", "Attributes"):
            super().set_property(name, value, path)
        snapshot = self.bridge.backend.entries()
        original = snapshot.entry(path)
        entry = dict(original)
        if name == "Label":
            if not is_xml_text(value):
                invalid()
            entry["title"] = value
        else:
            attrs = attributes(value)
            if attrs != stored_attrs(original):
                entry["fields"] = original["fields"] | {ATTRS_FIELD: json.dumps(attrs, sort_keys=True)}
        if self.bridge.backend.upsert(snapshot, entry, original):
            self.bridge.collection.ItemChanged(path)


class Collection(PropertyObject):
    interface = COLLECTION
    SUPPORTS_MULTIPLE_OBJECT_PATHS = True

    def __init__(self, bridge):
        super().__init__(bridge.bus, LOGIN)
        self.add_to_connection(bridge.bus, DEFAULT)
        self.bridge = bridge

    @method(COLLECTION, in_signature="", out_signature="o")
    def Delete(self):
        unsupported()

    @method(COLLECTION, in_signature="a{ss}", out_signature="ao")
    def SearchItems(self, query):
        return self.bridge.search(query)

    @method(COLLECTION, in_signature="a{sv}(oayays)b", out_signature="oo",
            sender_keyword="sender", byte_arrays=True)
    def CreateItem(self, properties, secret, replace, sender=None):
        password, content_type = self.bridge.new_secret(secret, sender)
        label = properties.get(ITEM + ".Label", "")
        attrs = attributes(properties.get(ITEM + ".Attributes", {}))
        if not is_xml_text(label):
            invalid()

        snapshot = self.bridge.backend.entries()
        matches = [entry for entry in snapshot.owned.values() if stored_attrs(entry) == attrs] if replace else []
        if len(matches) > 1:
            fail("Several KeePassGO items have the same attributes")
        if matches:
            original = matches[0]
            entry = dict(original, fields=dict(original["fields"]))
        else:
            original = None
            entry_id = base64.b64encode(uuid.uuid4().bytes).decode("ascii")
            if snapshot.ids[entry_id]:
                fail("A KeePassGO adapter entry identifier collided")
            entry = {"id": entry_id, "path": GROUP, "fields": {}}
        entry["title"] = label
        entry["password"] = password
        entry["fields"].update({
            OWNER_FIELD: OWNER,
            ATTRS_FIELD: original["fields"][ATTRS_FIELD] if original else json.dumps(attrs, sort_keys=True),
            ENCODING_FIELD: "base64",
            CONTENT_TYPE_FIELD: content_type,
        })
        changed = self.bridge.backend.upsert(snapshot, entry, original)
        path = item_path(entry["id"])
        if changed:
            if matches:
                self.ItemChanged(path)
            else:
                self.ItemCreated(path)
        return path, "/"

    @dbus.service.signal(COLLECTION, signature="o")
    def ItemCreated(self, item):
        pass

    @dbus.service.signal(COLLECTION, signature="o")
    def ItemDeleted(self, item):
        pass

    @dbus.service.signal(COLLECTION, signature="o")
    def ItemChanged(self, item):
        pass

    def property(self, name, path):
        if name == "Locked":
            return dbus.Boolean(self.bridge.backend.status().get("locked", False))
        if name == "Items":
            return dbus.Array(self.bridge.backend.entries().owned, signature="o")
        if name == "Label":
            return dbus.String("KeePassGO")
        if name in ("Created", "Modified"):
            return dbus.UInt64(0)
        fail("Unknown Secret Service property", BUS_ERROR + "UnknownProperty")

    def all_properties(self, path):
        is_locked = self.property("Locked", path)
        return {
            "Items": dbus.Array([], signature="o") if is_locked else self.property("Items", path),
            "Label": self.property("Label", path),
            "Locked": is_locked,
            "Created": dbus.UInt64(0),
            "Modified": dbus.UInt64(0),
        }


class Bridge(PropertyObject):
    interface = SERVICE

    def __init__(self, bus):
        super().__init__(bus, ROOT)
        self.bus = bus
        self.backend = Backend()
        self.sessions = {}
        bus_id = dbus.Interface(bus.get_object("org.freedesktop.DBus", "/org/freedesktop/DBus"),
                                "org.freedesktop.DBus").GetId()
        self.session_state = SessionState(bus_id)
        self.collection = Collection(self)
        self.items = Items(self)
        bus.add_signal_receiver(
            self.name_owner_changed, signal_name="NameOwnerChanged",
            dbus_interface="org.freedesktop.DBus", bus_name="org.freedesktop.DBus",
            path="/org/freedesktop/DBus",
        )
        for path, sender in self.session_state.load().items():
            if bus.name_has_owner(sender):
                self.sessions[path] = Session(self, path, sender)
        self.store_sessions(self.sessions)

    def all_properties(self, path):
        return {"Collections": dbus.Array([LOGIN], signature="o")}

    def session(self, path, sender):
        session = self.sessions.get(path)
        if session is None:
            fail("The Secret Service session does not exist", SECRET_ERROR + "NoSession")
        if session.sender != sender:
            denied()

    def store_sessions(self, sessions):
        try:
            self.session_state.save({str(path): str(session.sender) for path, session in sessions.items()})
        except OSError:
            fail("The Secret Service session state could not be saved")

    def close_session(self, path):
        self.store_sessions({key: session for key, session in self.sessions.items() if key != path})
        self.sessions.pop(path).remove_from_connection()

    def name_owner_changed(self, name, previous, current):
        if name.startswith(":") and previous and not current:
            for path, session in list(self.sessions.items()):
                if session.sender == name:
                    try:
                        self.close_session(path)
                    except ServiceError:
                        # A disconnected unique bus name cannot be reused; a
                        # later restart also rejects it during restoration.
                        self.sessions.pop(path).remove_from_connection()

    def new_secret(self, secret, sender):
        session, parameters, value, content_type = secret
        self.session(session, sender)
        if parameters or not isinstance(value, (bytes, dbus.Array)) or not is_xml_text(content_type):
            invalid()
        if len(value) * 4 // 3 > MAX_GROUP_WRITE_BYTES:
            fail("The secret exceeded the KeePassGO Secret Service write size limit")
        return base64.b64encode(bytes(value)).decode("ascii"), content_type

    def search(self, query):
        query = attributes(query)
        matches = []
        for path, entry in self.backend.entries().owned.items():
            stored = stored_attrs(entry)
            if all(stored.get(key) == value for key, value in query.items()):
                matches.append(path)
        return matches

    @method(SERVICE, in_signature="sv", out_signature="vo", sender_keyword="sender")
    def OpenSession(self, algorithm, input_value, sender=None):
        if algorithm != "plain":
            unsupported()
        if input_value != "":
            invalid()
        path = ROOT + "/session/s" + uuid.uuid4().hex
        if path in self.sessions:
            fail()
        session = Session(self, path, sender)
        try:
            self.store_sessions(self.sessions | {path: session})
        except ServiceError:
            session.remove_from_connection()
            raise
        self.sessions[path] = session
        return dbus.String(""), path

    @method(SERVICE, in_signature="a{sv}s", out_signature="oo")
    def CreateCollection(self, properties, alias):
        if alias not in ("default", "login"):
            unsupported()
        return LOGIN, "/"

    @method(SERVICE, in_signature="a{ss}", out_signature="aoao")
    def SearchItems(self, query):
        return self.search(query), []

    @method(SERVICE, in_signature="ao", out_signature="aoo")
    def Unlock(self, objects):
        self.backend.ready()
        if all(path in (LOGIN, DEFAULT) for path in objects):
            return objects, "/"
        entries = self.backend.entries().owned
        return [path for path in objects if path in entries or path in (LOGIN, DEFAULT)], "/"

    @method(SERVICE, in_signature="ao", out_signature="aoo")
    def Lock(self, objects):
        unsupported()

    @method(SERVICE, in_signature="aoo", out_signature="a{o(oayays)}", sender_keyword="sender")
    def GetSecrets(self, paths, session, sender=None):
        self.session(session, sender)
        entries = self.backend.entries().owned
        return {path: stored_secret(entries[path], session) for path in paths if path in entries}

    @method(SERVICE, in_signature="s", out_signature="o")
    def ReadAlias(self, alias):
        return LOGIN if alias in ("default", "login") else "/"

    @method(SERVICE, in_signature="so", out_signature="")
    def SetAlias(self, alias, collection):
        if alias not in ("default", "login") or collection not in (LOGIN, DEFAULT):
            unsupported()


def main():
    DBusGMainLoop(set_as_default=True)
    bus = dbus.SessionBus(private=True)
    loop = GLib.MainLoop()
    name = dbus.service.BusName(BUS_NAME, bus=bus, do_not_queue=True)
    bridge = Bridge(bus)
    bus.call_on_disconnection(lambda _connection: loop.quit())
    loop.run()


if __name__ == "__main__":
    try:
        main()
    except KeyboardInterrupt:
        sys.exit(0)
    except Exception:
        print("KeePassGO Secret Service could not start", file=sys.stderr)
        sys.exit(1)
