import os
from pathlib import Path
import stat
import tempfile
import unittest

from session_state import SessionState


class SessionStateTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory(prefix="oceans-session-", dir=os.environ.get("KEEPASSGO_TEST_TMPDIR"))
        self.addCleanup(self.temporary.cleanup)
        self.state = SessionState("Ocean-bus", self.temporary.name)
        self.owners = {"/org/freedesktop/secrets/session/s" + "a" * 32: ":1.11"}

    def test_metadata_round_trip_and_private_permissions(self):
        self.state.save(self.owners)
        self.assertEqual(self.state.load(), self.owners)
        self.assertEqual(stat.S_IMODE(self.state.path.stat().st_mode), 0o600)
        self.assertEqual(stat.S_IMODE(self.state.directory.stat().st_mode), 0o700)

    def test_session_bus_change_does_not_restore_old_clients(self):
        self.state.save(self.owners)
        other = SessionState("Benedict-bus", self.temporary.name)
        self.assertEqual(other.load(), {})

    def test_closed_session_is_not_restored(self):
        self.state.save(self.owners)
        self.state.save({})
        self.assertEqual(self.state.load(), {})

    def test_malformed_metadata_or_unsafe_paths_are_rejected(self):
        for owners in ({"/unrelated": ":1.11"}, {next(iter(self.owners)): "org.example.Ocean"}):
            with self.assertRaises(OSError):
                self.state.save(owners)
        self.state.save(self.owners)
        self.state.path.write_text("invalid")
        self.assertEqual(self.state.load(), {})
        self.state.path.chmod(0o644)
        with self.assertRaises(OSError):
            self.state.load()

    def test_user_service_preserves_the_login_user_namespace(self):
        import configparser
        configuration = configparser.ConfigParser()
        configuration.read(Path(__file__).with_name("keepassgo-secretservice.service"))
        service = configuration["Service"]
        self.assertFalse(service.getboolean("PrivateTmp", fallback=False))
        self.assertFalse(service.getboolean("PrivateUsers", fallback=False))
        self.assertTrue(service.getboolean("NoNewPrivileges"))


if __name__ == "__main__":
    unittest.main()
