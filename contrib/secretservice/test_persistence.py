#!/usr/bin/env python3
"""Exercise live-vault persistence with a fake backend and no real D-Bus or vault."""

import base64
from copy import deepcopy
import importlib.util
import json
from pathlib import Path
from types import SimpleNamespace
import sys
import unittest
from unittest.mock import Mock


spec = importlib.util.spec_from_file_location(
    "persistence_test_bridge", Path(__file__).with_name("secretservice-bridge.py")
)
bridge = importlib.util.module_from_spec(spec)
sys.modules[spec.name] = bridge
spec.loader.exec_module(bridge)

ENTRY_ID = base64.b64encode(bytes(range(16))).decode("ascii")
SESSION = "/oceans/session"
SENDER = ":oceans.11"
ATTRIBUTES = {"crew": "Ocean", "vault": "Bellagio"}
PAYLOAD = b"Reuben's bankroll"


def owned_entry():
    return {
        "id": ENTRY_ID,
        "path": bridge.GROUP[:],
        "title": "Bellagio vault",
        "password": base64.b64encode(PAYLOAD).decode("ascii"),
        "fields": {
            bridge.OWNER_FIELD: bridge.OWNER,
            bridge.ATTRS_FIELD: json.dumps(ATTRIBUTES, sort_keys=True),
            bridge.ENCODING_FIELD: "base64",
            bridge.CONTENT_TYPE_FIELD: "text/plain",
        },
    }


class FakeBackend(bridge.Backend):
    def __init__(self, entries=(), *, dirty=False):
        self.live = {entry["id"]: deepcopy(entry) for entry in entries}
        self.persisted = deepcopy(self.live)
        self.dirty = dirty
        self.locked = False
        self.groups = [bridge.GROUP[0]]
        self.calls = []
        self.save_fails = False
        self.denied_rpc = None
        self.permanent_list_grant = False
        self.unrelated = "Ocean's pending plan"
        self.persisted_unrelated = "Ocean's original plan"

    def call(self, rpc, payload=None):
        self.calls.append(rpc)
        if rpc == self.denied_rpc:
            bridge.fail("KeePassGO denied the operation", bridge.BUS_ERROR + "AccessDenied")
        if rpc == "GetSessionStatus":
            return {"locked": self.locked, "dirty": self.dirty}
        if rpc == "ListEntries":
            if self.permanent_list_grant:
                self.dirty = True
            return {"entries": deepcopy(list(self.live.values()))}
        if rpc == "ListGroups":
            return {"names": self.groups[:]}
        if rpc == "CreateGroup":
            self.groups.append(payload["name"])
            self.dirty = True
            return {}
        if rpc == "ListAttachments":
            return {"names": []}
        if rpc == "UpsertEntry":
            entry = deepcopy(payload["entry"])
            self.live[entry["id"]] = entry
            self.dirty = True
            return {"entry": deepcopy(entry)}
        if rpc == "DeleteEntry":
            del self.live[payload["id"]]
            self.dirty = True
            return {}
        if rpc == "SaveVault":
            if self.save_fails:
                bridge.fail("KeePassGO could not complete the operation")
            self.persisted = deepcopy(self.live)
            self.persisted_unrelated = self.unrelated
            self.dirty = False
            return {}
        raise AssertionError("Unexpected fake RPC: " + rpc)

    def restarted_adapter(self):
        """Only the backend object is new; KeePassGO's live vault is unchanged."""
        replacement = FakeBackend(self.live.values(), dirty=self.dirty)
        replacement.persisted = deepcopy(self.persisted)
        replacement.groups = self.groups[:]
        replacement.unrelated = self.unrelated
        replacement.persisted_unrelated = self.persisted_unrelated
        return replacement

    def reopened_vault(self):
        """Reload the fake vault from its successfully persisted contents."""
        return FakeBackend(self.persisted.values())


class PersistenceTests(unittest.TestCase):
    def fixture(self, entries=(), *, dirty=False):
        self.backend = FakeBackend(entries, dirty=dirty)
        self.client = SimpleNamespace(backend=self.backend)
        self.collection = SimpleNamespace(
            bridge=self.client, ItemCreated=Mock(), ItemChanged=Mock(), ItemDeleted=Mock()
        )
        self.client.collection = self.collection
        self.client.session = Mock()
        self.client.new_secret = lambda value, sender: bridge.Bridge.new_secret(
            self.client, value, sender
        )
        self.items = SimpleNamespace(bridge=self.client)

    def create(self, payload=PAYLOAD):
        properties = {
            bridge.ITEM + ".Label": "Bellagio vault",
            bridge.ITEM + ".Attributes": ATTRIBUTES.copy(),
        }
        return bridge.Collection.CreateItem(
            self.collection, properties, (SESSION, b"", payload, "text/plain"),
            True, sender=SENDER,
        )

    def restart_adapter(self):
        self.backend = self.backend.restarted_adapter()
        self.client.backend = self.backend

    def assert_unsaved_error(self, action):
        with self.assertRaises(bridge.ServiceError) as error:
            action()
        self.assertIn("did not confirm saving", str(error.exception))

    def test_dirty_vault_allows_search_and_secret_read_without_saving(self):
        self.fixture([owned_entry()], dirty=True)
        path = bridge.item_path(ENTRY_ID)
        self.assertEqual(bridge.Bridge.search(self.client, ATTRIBUTES), [path])
        secret = bridge.Items.GetSecret(self.items, SESSION, path=path, sender=SENDER)
        self.assertEqual(bytes(secret[2]), PAYLOAD)
        self.assertTrue(self.backend.dirty)
        self.assertNotIn("SaveVault", self.backend.calls)
        self.assertEqual(self.backend.persisted_unrelated, "Ocean's original plan")

    def test_permanent_read_authorization_does_not_block_lookup(self):
        self.fixture([owned_entry()])
        self.backend.permanent_list_grant = True
        self.assertEqual(bridge.Bridge.search(self.client, ATTRIBUTES), [bridge.item_path(ENTRY_ID)])
        self.assertTrue(self.backend.dirty)
        self.assertNotIn("SaveVault", self.backend.calls)

    def test_dirty_vault_allows_unlock_without_saving(self):
        self.fixture(dirty=True)
        objects = [bridge.LOGIN]
        self.assertEqual(bridge.Bridge.Unlock(self.client, objects), (objects, "/"))
        self.assertNotIn("SaveVault", self.backend.calls)

    def test_dirty_vault_create_is_saved_and_survives_vault_reopen(self):
        self.fixture(dirty=True)
        self.backend.groups = []
        path, prompt = self.create()
        self.assertEqual(prompt, "/")
        self.assertNotIn("CreateGroup", self.backend.calls)
        self.assertNotIn("ListGroups", self.backend.calls)
        self.assertEqual(self.backend.calls[-1], "SaveVault")
        self.assertFalse(self.backend.dirty)
        self.assertEqual(self.backend.persisted_unrelated, self.backend.unrelated)
        self.collection.ItemCreated.assert_called_once_with(path)
        reopened = self.backend.reopened_vault()
        self.assertIn(path, reopened.entries().owned)

    def test_dirty_vault_updates_and_saves_existing_secret(self):
        self.fixture([owned_entry()], dirty=True)
        self.create(b"Tess's replacement plan")
        self.assertEqual(len(self.backend.persisted), 1)
        entry = self.backend.persisted[ENTRY_ID]
        self.assertEqual(base64.b64decode(entry["password"]), b"Tess's replacement plan")
        self.collection.ItemChanged.assert_called_once_with(bridge.item_path(ENTRY_ID))

    def test_clean_equivalent_write_does_not_mutate_or_save(self):
        self.fixture([owned_entry()])
        self.create()
        self.assertNotIn("UpsertEntry", self.backend.calls)
        self.assertNotIn("SaveVault", self.backend.calls)
        self.collection.ItemChanged.assert_not_called()

    def test_failed_create_save_can_be_retried_after_adapter_restart(self):
        self.fixture(dirty=True)
        self.backend.save_fails = True
        self.assert_unsaved_error(self.create)
        self.assertEqual(self.backend.persisted, {})
        self.assertEqual(len(self.backend.live), 1)
        self.collection.ItemCreated.assert_not_called()
        self.restart_adapter()
        path, _ = self.create()
        self.assertEqual(len(self.backend.persisted), 1)
        self.assertEqual(self.backend.calls.count("SaveVault"), 1)
        self.assertNotIn("UpsertEntry", self.backend.calls)
        self.assertIn(path, self.backend.reopened_vault().entries().owned)

    def test_equivalent_retry_still_fails_when_save_is_denied(self):
        self.fixture([owned_entry()], dirty=True)
        self.backend.denied_rpc = "SaveVault"
        self.assert_unsaved_error(self.create)
        self.assertNotIn("UpsertEntry", self.backend.calls)
        self.collection.ItemChanged.assert_not_called()

    def test_failed_secret_change_retry_does_not_duplicate_mutation(self):
        self.fixture([owned_entry()])
        self.backend.save_fails = True
        self.assert_unsaved_error(lambda: self.create(b"Rusty's replacement plan"))
        self.assertEqual(base64.b64decode(self.backend.persisted[ENTRY_ID]["password"]), PAYLOAD)
        self.restart_adapter()
        self.create(b"Rusty's replacement plan")
        self.assertNotIn("UpsertEntry", self.backend.calls)
        self.assertEqual(self.backend.calls.count("SaveVault"), 1)
        self.assertEqual(base64.b64decode(self.backend.persisted[ENTRY_ID]["password"]), b"Rusty's replacement plan")

    def test_equivalent_attributes_retry_saves_without_reserializing(self):
        entry = owned_entry()
        entry["fields"][bridge.ATTRS_FIELD] = json.dumps(ATTRIBUTES, indent=2)
        self.fixture([entry], dirty=True)
        bridge.Items.set_property(self.items, "Attributes", ATTRIBUTES, bridge.item_path(ENTRY_ID))
        self.assertEqual(self.backend.calls.count("SaveVault"), 1)
        self.assertNotIn("UpsertEntry", self.backend.calls)
        self.assertEqual(self.backend.persisted[ENTRY_ID]["fields"][bridge.ATTRS_FIELD], entry["fields"][bridge.ATTRS_FIELD])

    def test_equivalent_label_retry_saves(self):
        self.fixture([owned_entry()], dirty=True)
        bridge.Items.set_property(self.items, "Label", "Bellagio vault", bridge.item_path(ENTRY_ID))
        self.assertEqual(self.backend.calls.count("SaveVault"), 1)
        self.assertNotIn("UpsertEntry", self.backend.calls)

    def test_dirty_vault_delete_is_saved_before_success(self):
        self.fixture([owned_entry()], dirty=True)
        path = bridge.item_path(ENTRY_ID)
        self.assertEqual(bridge.Items.Delete(self.items, path=path), "/")
        self.assertEqual(self.backend.persisted, {})
        self.assertEqual(self.backend.calls[-1], "SaveVault")
        self.collection.ItemDeleted.assert_called_once_with(path)
        self.assertEqual(self.backend.reopened_vault().entries().owned, {})

    def test_failed_delete_save_is_an_error_and_missing_retry_cannot_save(self):
        self.fixture([owned_entry()])
        self.backend.save_fails = True
        path = bridge.item_path(ENTRY_ID)
        self.assert_unsaved_error(lambda: bridge.Items.Delete(self.items, path=path))
        self.collection.ItemDeleted.assert_not_called()
        self.assertIn(ENTRY_ID, self.backend.persisted)
        self.restart_adapter()
        with self.assertRaises(bridge.ServiceError) as error:
            bridge.Items.Delete(self.items, path=path)
        self.assertEqual(error.exception.get_dbus_name(), bridge.SECRET_ERROR + "NoSuchObject")
        self.assertNotIn("SaveVault", self.backend.calls)

    def test_locked_vault_still_rejects_reads_and_writes(self):
        self.fixture([owned_entry()], dirty=True)
        self.backend.locked = True
        for action in (lambda: bridge.Bridge.search(self.client, ATTRIBUTES), self.create):
            with self.assertRaises(bridge.ServiceError) as error:
                action()
            self.assertEqual(error.exception.get_dbus_name(), bridge.SECRET_ERROR + "IsLocked")
        self.assertEqual(set(self.backend.calls), {"GetSessionStatus"})

    def test_denied_read_and_invalid_write_cannot_trigger_save(self):
        self.fixture([owned_entry()], dirty=True)
        self.backend.denied_rpc = "ListEntries"
        with self.assertRaises(bridge.ServiceError):
            self.create()
        self.assertNotIn("SaveVault", self.backend.calls)
        self.backend.denied_rpc = None
        with self.assertRaises(bridge.ServiceError):
            bridge.Items.set_property(self.items, "Label", "Bellagio\0", bridge.item_path(ENTRY_ID))
        self.assertNotIn("SaveVault", self.backend.calls)

    def test_unowned_item_is_inaccessible_and_does_not_trigger_save(self):
        entry = owned_entry()
        del entry["fields"][bridge.OWNER_FIELD]
        self.fixture([entry], dirty=True)
        self.assertEqual(bridge.Bridge.search(self.client, ATTRIBUTES), [])
        with self.assertRaises(bridge.ServiceError) as error:
            bridge.Items.Delete(self.items, path=bridge.item_path(ENTRY_ID))
        self.assertEqual(error.exception.get_dbus_name(), bridge.SECRET_ERROR + "NoSuchObject")
        self.assertNotIn("SaveVault", self.backend.calls)

    def test_store_is_per_user_and_never_requests_root_group_access(self):
        self.fixture(dirty=True)
        self.assertEqual(len(bridge.GROUP), 2)
        self.assertEqual(bridge.GROUP[0], "dbus-secrets")
        self.assertTrue(bridge.GROUP[1])
        self.backend.denied_rpc = "CreateGroup"
        path, _ = self.create()
        self.assertNotIn("CreateGroup", self.backend.calls)
        self.assertNotIn("ListGroups", self.backend.calls)
        self.assertEqual(self.backend.entries().entry(path)["path"], bridge.GROUP)

    def test_other_user_subtree_is_inaccessible(self):
        entry = owned_entry()
        entry["path"] = ["dbus-secrets", "Benedict"]
        self.fixture([entry], dirty=True)
        self.assertEqual(bridge.Bridge.search(self.client, ATTRIBUTES), [])
        with self.assertRaises(bridge.ServiceError):
            bridge.Items.GetSecret(self.items, SESSION, path=bridge.item_path(ENTRY_ID), sender=SENDER)


if __name__ == "__main__":
    unittest.main()
