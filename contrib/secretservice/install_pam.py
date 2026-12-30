#!/usr/bin/python3 -I
"""Add credential hooks without changing the existing authentication decisions."""
import hashlib
import os
from pathlib import Path
import re
import tempfile


MARKER = "# Managed by keepassgo-credentials"
MODULE = "/usr/local/lib/security/pam_keepassgo.so"
GDM = ("gdm-password", "gdm-autologin", "gdm-fingerprint", "gdm-smartcard")


def add_line(text, kind, after=None):
    line = kind + " optional " + MODULE
    if any(item.split() == line.split() for item in text.splitlines()):
        return text
    lines = text.splitlines()
    if after:
        positions = [index for index, item in enumerate(lines) if re.fullmatch(after, item)]
        if len(positions) != 1:
            raise RuntimeError("The existing PAM layout needs an explicit merge")
        lines.insert(positions[0] + 1, line)
    else:
        lines.append(line)
    return "\n".join(lines) + "\n"


def plan(root=Path("/")):
    changes = {}
    login = root / "etc/pam.d/system-login"
    text = add_line(login.read_text(), "auth", r"\s*auth\s+include\s+system-auth\s*")
    changes[login] = add_line(text, "session")
    authentication = root / "etc/pam.d/system-auth"
    changes[authentication] = add_line(authentication.read_text(), "password")
    for name in GDM:
        vendor = root / "usr/lib/pam.d" / name
        if not vendor.exists():
            continue
        target = root / "etc/pam.d" / name
        saved_base = root / "etc/keepassgo-credentials/pam" / (name + ".base")
        if saved_base.exists():
            base = saved_base.read_text()
        elif target.exists() and not target.read_text().startswith(MARKER):
            base = target.read_text()
            changes[saved_base] = base
        else:
            base = vendor.read_text()
        lines = []
        for line in base.splitlines():
            if re.search(r"\bpam_(?:gnome_keyring|oo7)\.so\b", line):
                if not line.lstrip().startswith("#") and line.split()[1] != "optional":
                    raise RuntimeError("A keyring PAM module participates in authentication; an explicit merge is needed")
            else:
                lines.append(line)
        changes[target] = MARKER + "; base authentication policy is preserved\n" + "\n".join(lines) + "\n"
    service = root / "etc/pam.d/keepassgo-credentials"
    if service.exists() and not service.read_text().startswith(MARKER):
        raise RuntimeError("A separate credential authentication service already exists")
    changes[service] = MARKER + "\nauth include system-auth\naccount include system-auth\n"
    hook = root / "etc/pacman.d/hooks/keepassgo-credentials-pam.hook"
    if hook.exists() and not hook.read_text().startswith(MARKER):
        raise RuntimeError("A separate credential package hook already exists")
    changes[hook] = MARKER + "\n" + """[Trigger]
Operation = Install
Operation = Upgrade
Type = Package
Target = gdm
Target = pambase

[Action]
Description = Refresh KeePassGO PAM integration
When = PostTransaction
Exec = /usr/bin/python3 -I /usr/local/lib/keepassgo-secretservice/install_pam.py
"""
    return changes


def atomic(path, data, mode=0o644):
    path.parent.mkdir(parents=True, exist_ok=True, mode=0o755)
    descriptor, temporary = tempfile.mkstemp(prefix=".keepassgo-", dir=path.parent)
    try:
        os.fchmod(descriptor, mode)
        with os.fdopen(descriptor, "wb") as stream:
            stream.write(data)
            stream.flush()
            os.fsync(stream.fileno())
        os.replace(temporary, path)
    finally:
        if os.path.exists(temporary):
            os.unlink(temporary)


def apply(root=Path("/")):
    changes = plan(root)
    for path, text in changes.items():
        content = text.encode()
        if path.exists() and path.read_bytes() == content:
            continue
        if path.exists():
            original = path.read_bytes()
            digest = hashlib.sha256(original).hexdigest()[:16]
            backup = root / "etc/keepassgo-credentials/backups" / (path.name + "." + digest)
            if not backup.exists():
                atomic(backup, original, 0o600)
        atomic(path, content)


if __name__ == "__main__":
    if os.geteuid() != 0:
        raise SystemExit("Administrative access is required")
    apply()
    print("KeePassGO PAM hooks installed; the current session was preserved.")
