# Android Passkey Vault Unlock

KeePassGO can use an Android OS-managed passkey or a compatible FIDO2 security
key to unlock a KDBX vault. The existing master password and key file remain
valid recovery methods.

## Requirements

- Android 14 or newer with Credential Manager enabled
- a platform passkey provider, or a FIDO2 key that implements the WebAuthn PRF
  extension / CTAP2 `hmac-secret`
- a KDBX vault that can be saved as KDBX4

Security keys can connect through any transport Android and the selected
credential provider support, including USB and NFC. An authenticator that can
create ordinary passkeys but cannot return PRF output cannot protect the vault
key and is rejected during enrollment.

## Use

Open and unlock the vault, open **Settings**, and find **Passkey Unlock**.
Give the authenticator a recognizable name, then choose **Add Phone Passkey**
or **Add Security Key / YubiKey**. More than one authenticator can be enrolled.
Use **Remove** next to a lost or retired authenticator; removing the final one
disables passkey unlock for that vault.

On the vault unlock screen, choose **Unlock with Passkey or Security Key**.
The authenticator releases credential-scoped PRF output after Android verifies
the user. KeePassGO uses that output to unwrap the vault's existing composite
master key and then performs the normal KDBX decryption.

## KDBX Storage and Compatibility

KeePassGO stores versioned wrapping metadata in KDBX4 public custom data and a
random vault-unlock key in encrypted KDBX custom data. The password, key-file
bytes, and vault-unlock key are never stored in the public header. A normal
lock clears both the composite master key and decrypted vault-unlock key from
the live session.

Enabling passkey unlock on a KDBX3 file migrates it to KDBX4 while preserving
its cipher, AES-KDF rounds when applicable, group identifiers, templates, and
recycle-bin metadata. KeePass 2 preserves the custom metadata when it opens
and saves the file.

## Android Relying-Party Association

Android binds native-app passkeys to a web relying party. KeePassGO uses
`keepassgo.com`, declares the association in its application metadata, and
keeps the canonical Digital Asset Links response in
[`android/assetlinks.json`](../android/assetlinks.json).

Production deployment must serve that file at:

`https://keepassgo.com/.well-known/assetlinks.json`

The endpoint must return HTTP 200 directly, without a redirect, with
`Content-Type: application/json`. Certificate rotation requires retaining all
signing-certificate fingerprints still used by supported APKs. CI compares
the canonical response against both certificates in the Android signing
lineage so a future signing-key change cannot silently break passkey access.
