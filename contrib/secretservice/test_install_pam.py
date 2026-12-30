import importlib.util
import os
from pathlib import Path
import tempfile
import unittest

import install_pam


class PAMInstallTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory(prefix="oceans-pam-config-", dir=os.environ.get("KEEPASSGO_TEST_TMPDIR"))
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name)
        for directory in ("etc/pam.d", "usr/lib/pam.d"):
            (self.root / directory).mkdir(parents=True)
        (self.root / "etc/pam.d/system-login").write_text(
            "auth required pam_shells.so\nauth include system-auth\nsession optional pam_systemd.so\n")
        (self.root / "etc/pam.d/system-auth").write_text(
            "auth required pam_unix.so\npassword required pam_unix.so\n")
        for name in install_pam.GDM:
            (self.root / "usr/lib/pam.d" / name).write_text(
                "auth include system-local-login\n-auth optional pam_gnome_keyring.so\n"
                "session include system-local-login\n-session optional pam_oo7.so auto_start\n")

    def test_keeps_authentication_and_removes_competing_keyring_startup(self):
        install_pam.apply(self.root)
        login = (self.root / "etc/pam.d/system-login").read_text()
        self.assertIn("auth required pam_shells.so", login)
        self.assertIn("auth include system-auth\nauth optional " + install_pam.MODULE, login)
        self.assertGreater(login.index("session optional " + install_pam.MODULE), login.index("pam_systemd.so"))
        for name in install_pam.GDM:
            text = (self.root / "etc/pam.d" / name).read_text()
            self.assertIn("auth include system-local-login", text)
            self.assertNotIn("pam_gnome_keyring", text)
            self.assertNotIn("pam_oo7", text)

    def test_package_upgrade_refreshes_vendor_defaults_without_duplicate_hooks(self):
        install_pam.apply(self.root)
        vendor = self.root / "usr/lib/pam.d/gdm-password"
        vendor.write_text(vendor.read_text() + "account required pam_permit.so\n")
        install_pam.apply(self.root)
        self.assertIn("account required pam_permit.so", (self.root / "etc/pam.d/gdm-password").read_text())
        self.assertEqual((self.root / "etc/pam.d/system-login").read_text().count("auth optional " + install_pam.MODULE), 1)
        self.assertTrue((self.root / "etc/pacman.d/hooks/keepassgo-credentials-pam.hook").exists())

    def test_preserves_preexisting_local_pam_customizations(self):
        target = self.root / "etc/pam.d/gdm-password"
        target.write_text("auth required pam_oath.so\n-auth optional pam_gnome_keyring.so\n")
        install_pam.apply(self.root)
        (self.root / "usr/lib/pam.d/gdm-password").write_text("auth required pam_deny.so\n")
        install_pam.apply(self.root)
        self.assertIn("pam_oath.so", target.read_text())
        self.assertNotIn("pam_deny.so", target.read_text())

    def test_unrecognized_common_pam_layout_is_left_unchanged(self):
        login = self.root / "etc/pam.d/system-login"
        original = "auth required pam_oath.so\n"
        login.write_text(original)
        with self.assertRaises(RuntimeError):
            install_pam.apply(self.root)
        self.assertEqual(login.read_text(), original)

    def test_required_keyring_authentication_is_not_silently_removed(self):
        target = self.root / "usr/lib/pam.d/gdm-password"
        target.write_text("auth required pam_gnome_keyring.so\n")
        with self.assertRaises(RuntimeError):
            install_pam.apply(self.root)
        self.assertFalse((self.root / "etc/pam.d/gdm-password").exists())


if __name__ == "__main__":
    unittest.main()
