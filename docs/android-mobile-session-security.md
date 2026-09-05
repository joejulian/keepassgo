# Android Mobile Session Security

KeePassGO automatically quick-locks an open Android vault after five minutes
without keyboard, touch, or editor activity. Time spent in the background counts
toward the same deadline.

While a vault session is open, Android shows a low-priority, ongoing KeePassGO
notification. The notification keeps the quick-unlock session less likely to be
discarded by Android, shows whether the vault is unlocked or locked, and offers
a **Lock now** action. The foreground session remains active when Android removes
the KeePassGO activity from its recent-apps task; only an explicit lock or the
security conditions below stop it. Android may still stop the process under
memory pressure; when that happens, KeePassGO requires the full master key again.

## Quick Unlock Options

- **Biometrics:** KeePassGO wraps a random, process-scoped session token with an
  Android Keystore key. The private-key operation requires a strong biometric
  for every unlock. The master password and KDBX key are not stored in Android
  preferences or passed through the biometric prompt.
- **Last 3 password characters:** This option is off by default. Enable it in
  **Settings → Mobile Quick Unlock**. The suffix and a suffix verifier are never
  saved. One incorrect suffix immediately destroys Quick Unlock, after which the
  full master key is required.

Biometric and suffix quick unlock are convenience gates around key material
retained only by the running KeePassGO process. They are not equivalent to a
full lock against an attacker who can read that process's memory. An explicit
**Lock**, a process exit, a reboot, a master-key change, or a failed suffix
attempt ends the quick-unlock session. A process exit also invalidates any
previously wrapped biometric session token.

When the five-minute deadline is reached in the background, the foreground
service changes the notification to locked and immediately clears KeePassGO's
Android autofill cache. The app applies the same lock gate before rendering the
vault again.
