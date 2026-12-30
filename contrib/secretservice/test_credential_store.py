#!/usr/bin/env python3
import importlib.util
import io
import json
import os
from pathlib import Path
import stat
import subprocess
import tempfile
import unittest
from unittest.mock import Mock, patch

import credential_store as store


PASSWORD = b"Ocean's eleven"
NEXT_PASSWORD = b"Ocean's thirteen"
KEYS = {"codex": "Rusty's planning key", "secret-service": "Reuben's vault key"}


class MemoryKeys:
    def __init__(self):
        self.values = None

    def read(self):
        if self.values is None:
            raise store.CredentialError("Locked")
        return dict(self.values)

    def get(self, name):
        return self.read()[name]

    def write(self, values):
        self.values = dict(values)

    def clear(self):
        self.values = None


class CredentialStoreTests(unittest.TestCase):
    def setUp(self):
        self.work = tempfile.TemporaryDirectory(prefix="oceans-credentials-", dir=os.environ.get("KEEPASSGO_TEST_TMPDIR"))
        self.addCleanup(self.work.cleanup)
        self.path = Path(self.work.name) / "keys.enc"
        self.kernel = MemoryKeys()
        tune = patch.object(store, "SCRYPT_N", 2**14)
        tune.start()
        self.addCleanup(tune.stop)

    def save(self):
        with store.store_lock(self.path):
            store.write_encrypted(self.path, KEYS, PASSWORD)

    def test_disk_contains_only_encrypted_keys_and_requires_password(self):
        self.save()
        content = self.path.read_bytes()
        self.assertTrue(all(value.encode() not in content for value in KEYS.values()))
        self.assertNotIn(PASSWORD, content)
        self.assertEqual(store.decrypt(content, PASSWORD), KEYS)
        self.assertEqual(stat.S_IMODE(self.path.stat().st_mode), 0o600)
        with self.assertRaises(store.CredentialError):
            store.decrypt(content, b"Benedict's wrong password")

    def test_tampering_or_invalid_format_does_not_unlock(self):
        content = json.loads(store.encrypt(KEYS, PASSWORD))
        content["data"] = content["data"][:-5] + "AAAAA"
        for data in (json.dumps(content).encode(), b"{}", b"[]", b"null", b"x" * (store.MAX_BYTES + 1)):
            with self.subTest(data_type=type(data).__name__), self.assertRaises(store.CredentialError):
                store.decrypt(data, PASSWORD)
        self.assertIsNone(self.kernel.values)

    def test_unlock_places_separate_keys_only_in_kernel_provider(self):
        self.save()
        before = self.path.read_bytes()
        store.unlock(self.path, PASSWORD, self.kernel)
        with patch.object(store, "KernelKeys", return_value=self.kernel):
            self.assertEqual(store.read_token("codex"), KEYS["codex"])
            self.assertEqual(store.read_token("secret-service"), KEYS["secret-service"])
            self.kernel.clear()
            with self.assertRaises(store.CredentialError):
                store.read_token("codex")
        self.assertEqual(self.path.read_bytes(), before)

    def test_password_change_rewraps_both_keys(self):
        self.save()
        store.rekey(self.path, PASSWORD, NEXT_PASSWORD, self.kernel)
        self.assertEqual(store.decrypt(self.path.read_bytes(), NEXT_PASSWORD), KEYS)
        with self.assertRaises(store.CredentialError):
            store.decrypt(self.path.read_bytes(), PASSWORD)

    def test_bad_old_password_or_failed_replace_preserves_encrypted_file(self):
        self.save()
        original = self.path.read_bytes()
        with self.assertRaises(store.CredentialError):
            store.rekey(self.path, b"Benedict's password", NEXT_PASSWORD, self.kernel)
        self.assertEqual(self.path.read_bytes(), original)
        with patch.object(store.os, "replace", side_effect=OSError("Bellagio vault unavailable")):
            with self.assertRaises(OSError):
                store.rekey(self.path, PASSWORD, NEXT_PASSWORD, self.kernel)
        self.assertEqual(self.path.read_bytes(), original)
        self.assertFalse(list(self.path.parent.glob(".keys-*")))

    def test_administrative_password_change_can_rewrap_unlocked_keys(self):
        self.save()
        self.kernel.write(KEYS)
        store.rekey(self.path, b"", NEXT_PASSWORD, self.kernel)
        self.assertEqual(store.decrypt(self.path.read_bytes(), NEXT_PASSWORD), KEYS)

    def test_unsafe_file_and_symlink_are_rejected(self):
        self.save()
        self.path.chmod(0o644)
        with self.assertRaises(store.CredentialError):
            store.read_private(self.path)
        self.path.chmod(0o600)
        alias = self.path.with_name("Benedict-link")
        alias.symlink_to(self.path)
        with self.assertRaises(OSError):
            store.read_private(alias)

    def test_framing_is_bounded_and_binary_safe(self):
        self.assertEqual(store.read_frame(io.BytesIO(store.frame(PASSWORD))), PASSWORD)
        for value in (b"", b"\0\0", b"\0\0\x20\0", b"\0\0\0\x05x"):
            with self.assertRaises(store.CredentialError):
                store.read_frame(io.BytesIO(value))

    def test_kernel_commands_receive_secrets_only_on_stdin(self):
        kernel = store.KernelKeys()
        replies = [subprocess.CompletedProcess([], 1, b"", b""),
                   subprocess.CompletedProcess([], 0, b"12345\n", b""),
                   subprocess.CompletedProcess([], 0, b"", b"")] * 2
        with patch.object(store.subprocess, "run", side_effect=replies) as execute:
            kernel.write(KEYS)
        self.assertEqual(execute.call_args_list[1].kwargs["input"], KEYS["codex"].encode())
        self.assertEqual(execute.call_args_list[4].kwargs["input"], KEYS["secret-service"].encode())
        for call in execute.call_args_list:
            self.assertFalse(any(secret in str(call.args) for secret in KEYS.values()))
        self.assertEqual(execute.call_args_list[-1].args[0][-1], "0x3f3f0000")

    def test_token_lookup_reads_only_the_requested_kernel_key(self):
        kernel = Mock()
        kernel.get.return_value = KEYS["secret-service"]
        with patch.object(store, "KernelKeys", return_value=kernel):
            self.assertEqual(store.read_token("secret-service"), KEYS["secret-service"])
        kernel.get.assert_called_once_with("secret-service")
        kernel.read.assert_not_called()

    def test_logout_revokes_keys_even_if_encrypted_file_was_removed(self):
        self.kernel.write(KEYS)
        with patch.object(store, "drop_to_user", return_value=True), patch.object(store, "credential_path", return_value=self.path), patch.object(store, "KernelKeys", return_value=self.kernel), patch.object(store, "other_login_sessions", return_value=False):
            store.pam_action("pam-lock", "Ocean")
        self.assertIsNone(self.kernel.values)

    def test_logout_preserves_keys_for_another_active_session(self):
        self.kernel.write(KEYS)
        with patch.object(store, "drop_to_user", return_value=True), patch.object(store, "credential_path", return_value=self.path), patch.object(store, "KernelKeys", return_value=self.kernel), patch.object(store, "other_login_sessions", return_value=True):
            store.pam_action("pam-lock", "Ocean")
        self.assertEqual(self.kernel.read(), KEYS)

    def test_interactive_password_entry_never_falls_back_to_visible_input(self):
        with patch.object(store.sys, "stdin") as input_stream, patch.object(store.getpass, "getpass") as prompt:
            input_stream.isatty.return_value = False
            with self.assertRaises(store.CredentialError):
                store.terminal_secret("Login password")
            prompt.assert_not_called()

    def test_password_entry_aborts_if_terminal_echo_cannot_be_disabled(self):
        with patch.object(store.sys, "stdin") as input_stream, patch.object(store.sys, "stderr") as output_stream, patch.object(store.getpass, "getpass", side_effect=store.getpass.GetPassWarning("Echo could not be disabled")):
            input_stream.isatty.return_value = True
            output_stream.isatty.return_value = True
            with self.assertRaises(store.CredentialError):
                store.terminal_secret("Login password")

    def test_rejected_pam_authentication_cannot_replace_store(self):
        self.save()
        before = self.path.read_bytes()
        with patch.object(store.subprocess, "run", return_value=subprocess.CompletedProcess([], 1, b"", b"")):
            with self.assertRaises(store.CredentialError):
                store.verify_login(PASSWORD)
        self.assertEqual(self.path.read_bytes(), before)

    def test_real_private_kernel_keyring_stores_and_revokes_keys(self):
        result = subprocess.run(["/usr/bin/keyctl", "newring", "Ocean-API-key-test", "@s"], capture_output=True)
        if result.returncode:
            self.skipTest("Kernel keyrings are unavailable in this environment")
        identifier = result.stdout.strip().decode("ascii")
        self.assertTrue(identifier.isdigit())
        self.addCleanup(lambda: subprocess.run(["/usr/bin/keyctl", "revoke", identifier], capture_output=True))
        keys = store.KernelKeys(identifier, "Ocean-private-credentials")
        keys.write(KEYS)
        self.assertEqual(keys.read(), KEYS)
        keys.clear()
        with self.assertRaises(store.CredentialError):
            keys.read()


if __name__ == "__main__":
    unittest.main()
