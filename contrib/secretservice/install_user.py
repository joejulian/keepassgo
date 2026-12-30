#!/usr/bin/env python3
"""Install user activation and bind GOA to the actual Secret Service lifecycle."""
import os
from pathlib import Path
import subprocess
import tempfile

import dbus


def install(source, target):
    target.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
    if target.exists():
        backup = target.with_name(target.name + ".before-pam-credentials")
        if not backup.exists():
            backup.write_bytes(target.read_bytes())
            backup.chmod(0o600)
    descriptor, temporary = tempfile.mkstemp(prefix=".keepassgo-", dir=target.parent)
    with os.fdopen(descriptor, "wb") as stream:
        stream.write(source.read_bytes())
        stream.flush()
        os.fsync(stream.fileno())
    os.replace(temporary, target)


def main():
    if os.getuid() == 0:
        raise SystemExit("Run user activation setup as the desktop user")
    source = Path(__file__).resolve().parent
    bus = dbus.SessionBus(private=True)
    old_goa_unit = None
    if bus.name_has_owner("org.gnome.OnlineAccounts"):
        manager = dbus.Interface(bus.get_object("org.freedesktop.DBus", "/org/freedesktop/DBus"), "org.freedesktop.DBus")
        pid = int(manager.GetConnectionUnixProcessID("org.gnome.OnlineAccounts"))
        candidate = Path(f"/proc/{pid}/cgroup").read_text().strip().rsplit("/", 1)[-1]
        if candidate.endswith(".service") and ("OnlineAccounts" in candidate or candidate == "goa-daemon.service"):
            old_goa_unit = candidate
        else:
            raise SystemExit("The active GOA process is outside a restartable user service")
    home = Path.home()
    for name in ("keepassgo-secretservice.service", "goa-daemon.service"):
        install(source / name, home / ".config/systemd/user" / name)
    for name in ("org.freedesktop.secrets.service", "org.gnome.OnlineAccounts.service"):
        install(source / name, home / ".local/share/dbus-1/services" / name)
    subprocess.run(["systemctl", "--user", "daemon-reload"], check=True)
    if old_goa_unit:
        subprocess.run(["systemctl", "--user", "stop", old_goa_unit], check=True)
    subprocess.run(["systemctl", "--user", "enable", "keepassgo-secretservice.service"], check=True)
    subprocess.run(["systemctl", "--user", "restart", "keepassgo-secretservice.service"], check=True)
    if old_goa_unit:
        subprocess.run(["systemctl", "--user", "start", "goa-daemon.service"], check=True)
    print("User activation installed. KeePassGO and the Settings window were preserved.")


if __name__ == "__main__":
    main()
