# KeePassGO Secret Service and PAM credentials

The Secret Service adapter uses an already running KeePassGO gRPC listener.
It stores credentials under `dbus-secrets/<login-user>` and uses its own API key,
separate from Codex. It never requests `ListGroups` or `CreateGroup` on Root:
KeePassGO materializes the entry's group during the scoped upsert and save.

The adapter key needs `list_entries`, `read_entry`, and `mutate_entry` access to
that user path. KeePassGO currently uses the vault-wide `manage_vault` operation
for `SaveVault`; saving is distinct from allowing entry mutations elsewhere.
API permissions remain subject to KeePassGO's own authorization interface.

Plain Secret Service session ownership is retained as private runtime metadata
across adapter restarts. Only clients still connected to the same D-Bus are
restored; sender checks remain enforced. This file contains no credential values.

## Encrypted API keys

The Codex and Secret Service keys live in one password-encrypted file at
`~/.config/keepassgo-credentials/keys.enc`. It uses the cryptography library's
Fernet format, with a random salt and a scrypt-derived key from the login
password. Plaintext API keys are held in the Linux user keyring after unlock.
The adapter has no fallback to Codex's key or to a plaintext token file.

The user service must remain in the login user namespace. In particular,
`PrivateTmp=yes` implicitly creates a user namespace for a user unit and makes
the PAM-unlocked kernel keys invisible to that service.

The optional PAM module caches the authentication token in the PAM handle,
unlocks after successful authentication when the session opens, and checks
logout cleanup when the session closes. Other active login sessions retain
access; the last session revokes the key even if the user manager lingers.
The module never supplies a successful authentication decision on its own.

Successful PAM password changes rewrap both API keys at `pam_end`; a failed
password change leaves the existing encrypted store intact. A root password
reset with neither the old password nor unlocked keys cannot decrypt the old
store. The encrypted file is preserved in that case. Passwordless login alone
does not unlock the keys; `keepassgo-credentials unlock` authenticates through
PAM when an explicit unlock is needed.

`keepassgo-credentials enroll` verifies a newly issued Secret Service token,
authenticates the login password through PAM, encrypts both keys, checks the
encrypted data, unlocks the kernel keyring, and then removes the old plaintext
Codex token file. Keys and passwords are never passed in command-line arguments.

Consumers can run a command with the Codex bearer token in its environment:

```sh
keepassgo-credentials exec codex -- grpcurl ...
```

`keepassgo-credentials status` reports only enrollment and unlock state.

## Secret Service persistence

Unsaved vault changes do not block keyring reads or writes. Reads use the live
vault and do not save it. A credential write calls `SaveVault` before reporting
success. This saves the whole vault, including other pending edits. Retrying an
unchanged write retries a pending save without creating another entry/history.
Failed saves remain errors; their live in-memory changes may still be readable.
An absent item remains `NoSuchObject` after a failed delete save.

## Installation and checks

Run `make test`, commit the source, then `make` and `sudo make install`.
Run `python3 install_user.py` as the desktop user to install activation units.
The GOA unit follows the Secret Service lifecycle, preventing a cached proxy to
a dead keyring owner after a backend restart. KeePassGO itself is not restarted.

The PAM installer preserves existing authentication decisions and local GDM
customizations, disables competing GNOME/oo7 keyring startup in GDM, and installs
a pacman hook to refresh vendor-based configuration after package upgrades.
Original PAM files are backed up under `/etc/keepassgo-credentials/backups`.

Tests use fictional vault contents, a private D-Bus, a private kernel keyring,
and a private PAM configuration. They do not change real passwords or logins.
