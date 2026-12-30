#!/usr/bin/python3 -I
"""Password-encrypted API keys, released into the user keyring after PAM login."""

import base64
from contextlib import contextmanager
import fcntl
import getpass
import json
import os
from pathlib import Path
import pwd
import resource
import stat
import struct
import subprocess
import sys
import tempfile
import warnings

from cryptography.fernet import Fernet, InvalidToken
from cryptography.hazmat.primitives.kdf.scrypt import Scrypt


DESCRIPTION = "keepassgo:api-keys:v1"
NAMES = frozenset(("codex", "secret-service"))
MAX_BYTES = 65536
SCRYPT_N = 2**17
AUTHENTICATOR = "/usr/local/libexec/keepassgo-credentials-authenticate"


class CredentialError(Exception):
    pass


def validate(values):
    if not isinstance(values, dict) or not values or not set(values) <= NAMES:
        raise CredentialError("Invalid credential store")
    if any(not isinstance(value, str) or not value or len(value) > 4096
           or any(character in value for character in "\0\r\n")
           for value in values.values()):
        raise CredentialError("Invalid credential store")
    return values


def credential_path():
    return Path(pwd.getpwuid(os.getuid()).pw_dir) / ".config/keepassgo-credentials/keys.enc"


def derive(password, salt):
    if not password or len(password) > 4096 or len(salt) != 16:
        raise CredentialError("A nonempty login password is required")
    return base64.urlsafe_b64encode(Scrypt(salt=salt, length=32, n=SCRYPT_N, r=8, p=1).derive(password))


def encrypt(values, password):
    salt = os.urandom(16)
    payload = json.dumps(validate(values), separators=(",", ":")).encode()
    token = Fernet(derive(password, salt)).encrypt(payload).decode("ascii")
    return json.dumps({"version": 1, "salt": base64.b64encode(salt).decode("ascii"), "data": token}).encode()


def decrypt(content, password):
    try:
        if len(content) > MAX_BYTES:
            raise ValueError
        envelope = json.loads(content)
        if envelope["version"] != 1:
            raise ValueError
        salt = base64.b64decode(envelope["salt"], validate=True)
        payload = Fernet(derive(password, salt)).decrypt(envelope["data"].encode("ascii"))
        return validate(json.loads(payload))
    except (ValueError, KeyError, TypeError, UnicodeError, InvalidToken):
        raise CredentialError("The API credential store could not be unlocked") from None


def read_private(path):
    descriptor = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_CLOEXEC)
    with os.fdopen(descriptor, "rb") as stream:
        information = os.fstat(stream.fileno())
        if (not stat.S_ISREG(information.st_mode) or information.st_uid != os.getuid()
                or information.st_mode & 0o077):
            raise CredentialError("Credential file ownership or permissions are invalid")
        data = stream.read(MAX_BYTES + 1)
    if len(data) > MAX_BYTES:
        raise CredentialError("Credential file is too large")
    return data


@contextmanager
def store_lock(path):
    path.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
    information = path.parent.stat()
    if information.st_uid != os.getuid() or information.st_mode & 0o077:
        raise CredentialError("Credential directory ownership or permissions are invalid")
    descriptor = os.open(path.parent / ".lock", os.O_CREAT | os.O_RDWR | os.O_NOFOLLOW | os.O_CLOEXEC, 0o600)
    try:
        fcntl.flock(descriptor, fcntl.LOCK_EX)
        yield
    finally:
        os.close(descriptor)


def write_encrypted(path, values, password):
    data = encrypt(values, password)
    if decrypt(data, password) != values:
        raise CredentialError("Credential encryption verification failed")
    descriptor, temporary = tempfile.mkstemp(prefix=".keys-", dir=path.parent)
    try:
        with os.fdopen(descriptor, "wb") as stream:
            stream.write(data)
            stream.flush()
            os.fsync(stream.fileno())
        os.replace(temporary, path)
        directory = os.open(path.parent, os.O_RDONLY | os.O_DIRECTORY | os.O_CLOEXEC)
        try:
            os.fsync(directory)
        finally:
            os.close(directory)
    finally:
        if os.path.exists(temporary):
            os.unlink(temporary)


class KernelKeys:
    def __init__(self, keyring="@u", description=DESCRIPTION):
        self.keyring = str(keyring)
        self.description = description

    def command(self, *arguments, input=None):
        result = subprocess.run(["/usr/bin/keyctl", *map(str, arguments)], input=input,
                                capture_output=True, timeout=3)
        if result.returncode:
            raise CredentialError("API credentials are locked; unlock them through PAM")
        return result.stdout

    def identifier(self, name):
        identifier = self.command("search", self.keyring, "user", self.description + ":" + name).strip()
        if not identifier.isdigit():
            raise CredentialError("Invalid kernel credential identifier")
        return identifier.decode("ascii")

    def get(self, name):
        if name not in NAMES:
            raise CredentialError("Unknown API credential")
        try:
            data = self.command("pipe", self.identifier(name)).decode()
            return validate({name: data})[name]
        except (ValueError, UnicodeError):
            raise CredentialError("Invalid kernel credential payload") from None

    def read(self):
        return {name: self.get(name) for name in sorted(NAMES)}

    def write(self, values):
        for name, value in sorted(validate(values).items()):
            data = value.encode()
            try:
                identifier = self.identifier(name)
            except CredentialError:
                identifier = self.command("padd", "user", self.description + ":" + name, self.keyring, input=data).strip().decode("ascii")
                if not identifier.isdigit():
                    raise CredentialError("Invalid kernel credential identifier")
            else:
                self.command("pupdate", identifier, input=data)
            self.command("setperm", identifier, "0x3f3f0000")

    def clear(self):
        for name in sorted(NAMES):
            try:
                identifier = self.identifier(name)
            except CredentialError:
                continue
            self.command("revoke", identifier)


def read_token(name):
    if name not in NAMES:
        raise CredentialError("Unknown API credential")
    try:
        return KernelKeys().get(name)
    except KeyError:
        raise CredentialError("The requested API credential is not enrolled") from None
    except (OSError, subprocess.SubprocessError):
        raise CredentialError("API credentials are locked; unlock them through PAM") from None


def unlock(path, password, keys):
    keys.write(decrypt(read_private(path), password))


def rekey(path, old_password, new_password, keys):
    with store_lock(path):
        content = read_private(path)
        if old_password:
            values = decrypt(content, old_password)
        else:
            values = keys.read()
        write_encrypted(path, values, new_password)


def read_frame(stream):
    header = stream.read(4)
    if len(header) != 4:
        raise CredentialError("Invalid PAM credential input")
    size = struct.unpack("!I", header)[0]
    if size > 4096:
        raise CredentialError("Invalid PAM credential input")
    data = stream.read(size)
    if len(data) != size:
        raise CredentialError("Invalid PAM credential input")
    return data


def frame(value):
    return struct.pack("!I", len(value)) + value


def drop_to_user(name):
    if os.geteuid() != 0:
        raise CredentialError("PAM credential hooks require administrative access")
    account = pwd.getpwnam(name)
    if account.pw_uid < 1000:
        return False
    os.setgroups([])
    os.setgid(account.pw_gid)
    os.setuid(account.pw_uid)
    os.environ.clear()
    os.environ.update(PATH="/usr/bin:/bin", HOME=account.pw_dir, LANG="C.UTF-8")
    return True


def other_login_sessions():
    result = subprocess.run(["/usr/bin/loginctl", "list-sessions", "--json=short"], capture_output=True, timeout=3, check=True)
    for session in json.loads(result.stdout):
        if session.get("uid") != os.getuid() or session.get("class") not in ("user", "user-early", "user-light"):
            continue
        state = subprocess.run(["/usr/bin/loginctl", "show-session", str(session["session"]), "-p", "State", "--value"], capture_output=True, timeout=3, check=True).stdout.strip()
        if state != b"closing":
            return True
    return False


def pam_action(action, name):
    if not drop_to_user(name):
        return
    path = credential_path()
    if action != "pam-lock" and not path.exists():
        return
    keys = KernelKeys()
    if action == "pam-unlock":
        unlock(path, read_frame(sys.stdin.buffer), keys)
    elif action == "pam-rekey":
        old_password = read_frame(sys.stdin.buffer)
        new_password = read_frame(sys.stdin.buffer)
        rekey(path, old_password, new_password, keys)
    elif action == "pam-lock":
        try:
            active = other_login_sessions()
        except (subprocess.SubprocessError, OSError, ValueError, KeyError):
            active = False
        if not active:
            keys.clear()


def verify_login(password):
    result = subprocess.run([AUTHENTICATOR], input=frame(password), capture_output=True, timeout=60)
    if result.returncode:
        raise CredentialError("PAM did not authenticate the login password")


def valid_api_key(token):
    socket = f"unix:///run/user/{os.getuid()}/keepassgo/keepassgo-grpc.sock"
    result = subprocess.run([
        "/usr/bin/grpcurl", "-plaintext", "-max-time", "3", "-d", "{}", "-expand-headers",
        "-rpc-header", "authorization: Bearer ${KEEPASSGO_BEARER_TOKEN}",
        socket, "keepassgo.v1.VaultService/GetSessionStatus",
    ], env=dict(os.environ, KEEPASSGO_BEARER_TOKEN=token), capture_output=True, timeout=5)
    return result.returncode == 0


def terminal_secret(prompt):
    if not sys.stdin.isatty() or not sys.stderr.isatty():
        raise CredentialError("Run credential enrollment or unlock in your local terminal")
    with warnings.catch_warnings():
        warnings.simplefilter("error", getpass.GetPassWarning)
        try:
            return getpass.getpass(prompt)
        except getpass.GetPassWarning:
            raise CredentialError("Secure password entry is unavailable on this terminal") from None


def enroll():
    print("Create an API token in KeePassGO named Secret Service for the keyring adapter.")
    print("Its entry permissions should target dbus-secrets / " + pwd.getpwuid(os.getuid()).pw_name + ".")
    adapter_key = terminal_secret("Secret Service API key (hidden): ").strip()
    if not valid_api_key(adapter_key):
        raise CredentialError("KeePassGO did not recognize the dedicated adapter key")
    password = terminal_secret("Login password (hidden; also used to encrypt the keys): ").encode()
    verify_login(password)
    path = credential_path()
    legacy = Path(pwd.getpwuid(os.getuid()).pw_dir) / ".config/keepassgo-grpc/token"
    legacy_data = None
    with store_lock(path):
        values = decrypt(read_private(path), password) if path.exists() else {}
        if legacy.exists():
            legacy_data = read_private(legacy)
            values["codex"] = legacy_data.decode().strip()
        if "codex" not in values or not valid_api_key(values["codex"]):
            raise CredentialError("The Codex API key is missing or invalid")
        if values["codex"] == adapter_key:
            raise CredentialError("The adapter must have a different key from Codex")
        values["secret-service"] = adapter_key
        write_encrypted(path, values, password)
        unlock(path, password, KernelKeys())
        if legacy_data is not None:
            if read_private(legacy) != legacy_data:
                raise CredentialError("The Codex key changed during enrollment; its original file was preserved")
            legacy.unlink()
    print("Both API keys are encrypted on disk and unlocked in the kernel keyring.")


def main(arguments):
    resource.setrlimit(resource.RLIMIT_CORE, (0, 0))
    if not arguments:
        raise CredentialError("Use enroll, unlock, status, lock, or exec KEY -- COMMAND")
    action = arguments[0]
    if action.startswith("pam-") and len(arguments) == 2:
        pam_action(action, arguments[1])
    elif action == "enroll" and len(arguments) == 1:
        enroll()
    elif action == "unlock" and len(arguments) == 1:
        password = terminal_secret("Login password (hidden): ").encode()
        verify_login(password)
        unlock(credential_path(), password, KernelKeys())
        print("API credentials unlocked.")
    elif action == "status" and len(arguments) == 1:
        try:
            names = sorted(KernelKeys().read())
        except CredentialError:
            names = []
        print(json.dumps({"encrypted_store_present": credential_path().exists(), "unlocked_credentials": names}))
    elif action == "lock" and len(arguments) == 1:
        KernelKeys().clear()
    elif action == "exec" and len(arguments) >= 4 and arguments[1] in NAMES and arguments[2] == "--":
        environment = dict(os.environ, KEEPASSGO_BEARER_TOKEN=read_token(arguments[1]))
        os.execvpe(arguments[3], arguments[3:], environment)
    else:
        raise CredentialError("Invalid credential command")


if __name__ == "__main__":
    try:
        main(sys.argv[1:])
    except CredentialError as error:
        print("KeePassGO credentials: " + str(error), file=sys.stderr)
        raise SystemExit(1)
    except (OSError, ValueError, subprocess.SubprocessError):
        print("KeePassGO credentials: operation failed; credentials remain protected.", file=sys.stderr)
        raise SystemExit(1)
