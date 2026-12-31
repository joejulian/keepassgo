"""Retain plain-session handles across adapter restarts, without secret values."""
import json
import os
from pathlib import Path
import re
import stat
import tempfile


MAX_STATE_BYTES = 1024 * 1024
PATH = re.compile(r"/org/freedesktop/secrets/session/s[0-9a-f]{32}")
SENDER = re.compile(r":[0-9]+\.[0-9]+")


class SessionState:
    def __init__(self, bus_id, runtime=None):
        self.bus_id = str(bus_id)
        runtime = Path(runtime or os.environ.get("XDG_RUNTIME_DIR") or f"/run/user/{os.getuid()}")
        self.directory = runtime / "keepassgo-secretservice"
        self.directory.mkdir(mode=0o700, exist_ok=True)
        info = self.directory.lstat()
        if not stat.S_ISDIR(info.st_mode) or info.st_uid != os.getuid() or info.st_mode & 0o077:
            raise OSError("Unsafe session-state directory")
        self.path = self.directory / "plain-sessions.json"

    @staticmethod
    def valid(owners):
        return isinstance(owners, dict) and all(
            isinstance(path, str) and PATH.fullmatch(path)
            and isinstance(sender, str) and SENDER.fullmatch(sender)
            for path, sender in owners.items()
        )

    def load(self):
        try:
            descriptor = os.open(self.path, os.O_RDONLY | os.O_NOFOLLOW | os.O_CLOEXEC)
        except FileNotFoundError:
            return {}
        with os.fdopen(descriptor, "rb") as stream:
            info = os.fstat(stream.fileno())
            if not stat.S_ISREG(info.st_mode) or info.st_uid != os.getuid() or info.st_mode & 0o077:
                raise OSError("Unsafe session-state file")
            content = stream.read(MAX_STATE_BYTES + 1)
        try:
            if len(content) > MAX_STATE_BYTES:
                return {}
            state = json.loads(content)
            if state.get("version") != 1 or state.get("bus_id") != self.bus_id:
                return {}
            owners = state.get("owners")
            return owners if self.valid(owners) else {}
        except (ValueError, AttributeError, TypeError):
            return {}

    def save(self, owners):
        if not self.valid(owners):
            raise OSError("Invalid session ownership metadata")
        data = json.dumps({"version": 1, "bus_id": self.bus_id, "owners": owners}).encode()
        if len(data) > MAX_STATE_BYTES:
            raise OSError("Session ownership metadata is too large")
        descriptor, temporary = tempfile.mkstemp(prefix=".sessions-", dir=self.directory)
        try:
            with os.fdopen(descriptor, "wb") as stream:
                stream.write(data)
                stream.flush()
                os.fsync(stream.fileno())
            os.replace(temporary, self.path)
            directory = os.open(self.directory, os.O_RDONLY | os.O_DIRECTORY | os.O_CLOEXEC)
            try:
                os.fsync(directory)
            finally:
                os.close(directory)
        finally:
            if os.path.exists(temporary):
                os.unlink(temporary)
