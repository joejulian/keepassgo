# Android Autofill

## Setup And Fallback Order

Open **Android Filling Setup** from KeePassGO's initial vault screen or its
Settings dialog. The native setup screen reports the current state of all
three Android filling paths and links to the system-owned controls that enable
them:

1. Select **KeePassGO Autofill** first. This is the recommended, least
   privileged path and handles regular and multi-step login forms.
2. Enable **KeePassGO Accessibility Fill** only for apps that do not expose
   usable autofill fields. Filling still requires an explicit accessibility
   shortcut and credential choice.
3. Enable and temporarily select **KeePassGO Fill Keyboard** only as a last
   resort. Switch back to the normal keyboard after inserting the requested
   username or password.

Android requires the user to enable or select each privileged service in its
own system UI. KeePassGO cannot silently turn on Autofill, Accessibility, or an
input method.

## App Target Matching

User story:

- When an entry carries an Android-specific target such as
  `androidapp://com.blinknetwork.mobile2`, KeePassGO should treat that as a
  first-class autofill target on Android.
- If an exact app target exists, Android autofill should resolve that entry
  directly instead of falling back to a generic chooser for the whole cache.

Expected behavior:

- `AndroidApp*` custom fields exported into the autofill cache must match the
  Android package target used by the autofill and accessibility services.
- The Android-side matcher must normalize `androidapp://...` targets the same
  way the Go cache builder does.
- The chooser path should still collapse to a single direct result when there
  is one exact app-target match.

## Associate An App From Search

User story:

- When an Android login has no direct match, the user should be able to search
  all unlocked KeePassGO entries, choose the login that belongs to the app,
  and save that app association without separately editing the entry.
- A one-time fill must remain available when the user does not want to change
  the vault.

Expected behavior:

- Choosing an entry that does not already contain the verified
  `androidapp://<package>` target offers **Associate & Fill**, **Fill Once**,
  and **Cancel**.
- **Associate & Fill** adds the target to the next unused `ANDROIDAPPn` custom
  field, applies the vault's normal autosave policy, refreshes the private
  autofill cache, and fills the current login step. KeePassGO briefly comes to
  the foreground to perform the vault update, then returns to the requesting
  login automatically. Existing custom fields and Android app targets are
  preserved.
- **Fill Once** fills the current login step without modifying the vault or
  creating a persistent device-local binding.
- Entries that already contain the exact app target fill normally without an
  extra confirmation. Duplicate association requests do not create another
  field or history revision.

## Locked Vault Requests

- Locking removes the credential cache containing usernames and passwords.
  While the foreground vault session remains available for Quick Unlock,
  KeePassGO retains only an in-memory list of opaque records containing website
  hosts and Android package targets. Entry IDs, titles, usernames, passwords,
  group paths, URL paths, queries, and fragments are not retained in that
  locked-match list.
- When the locked-match list indicates that KeePassGO can handle a login,
  Android Autofill offers **Unlock KeePassGO**. Selecting it brings KeePassGO
  forward for full, suffix, or biometric unlock. A successful unlock rebuilds
  the private credential cache and automatically resumes the pending Autofill
  request; a single direct match fills immediately, while ambiguous or
  unrelated targets return to search.
- Successful Android Autofill requests and selections, Accessibility Fill,
  selected-text fill, and Fill Keyboard insertions reset both the Android
  foreground-service timer and the Go vault-session timer. Locked requests do
  not extend the timer until the vault is successfully unlocked.

## Field Detection And Keyboard Suggestions

User story:

- Login forms should remain discoverable when an app or embedded web view uses
  HTML attributes, Android autofill hints, or nonstandard view IDs instead of a
  conventional password widget.
- On Android 11 and newer, matching KeePassGO credentials should appear in the
  keyboard's inline suggestion strip when the active keyboard supports the
  Android inline-autofill V1 presentation.

Expected behavior:

- Username and password classification considers Android input variations,
  autofill hints, view hints and IDs, content descriptions, HTML tags, and HTML
  attributes such as `autocomplete`, `name`, `id`, `type`, `aria-label`, and
  `placeholder`.
- Numeric password fields are recognized, while one-time-code and verification
  fields are excluded so a stored password is not offered to a second-factor
  prompt.
- Username- or email-only first steps receive username datasets without
  requiring a password field to be visible. Password-only second steps receive
  password datasets, so apps can keep one autofill session across a multi-step
  login.
- A credential is offered only when it has a value for at least one field in
  the current login step.
- Inline suggestions show only the entry title and username. Password values
  remain fill payloads and are never rendered in the keyboard suggestion.
- Unsupported Android versions and keyboards continue to receive the existing
  menu presentation.

## Accessibility Fallback

User story:

- When an app does not cooperate with Android autofill, the user should be able
  to explicitly ask KeePassGO to fill its visible login form.
- Merely focusing or editing a field must never cause the accessibility service
  to choose or inject a credential automatically.

Expected behavior:

- Enable `KeePassGO Accessibility Fill` in Android accessibility settings and
  assign it to the device's accessibility shortcut/button.
- Open a login form, invoke the KeePassGO accessibility shortcut, and choose a
  credential from the KeePassGO picker. Nothing is filled before that choice.
- Accessibility fallback derives its match target from the web domain when one
  is available.
- If no web domain is available, accessibility fallback uses the active app
  package as `androidapp://<package>`.
- The selected credential is bound to the package and target that opened the
  picker, expires after 15 seconds, and can be used only once. Switching to a
  different app or form cannot consume it.
- Passwords are never displayed in the picker or written to logs. The service
  reads the selected entry from KeePassGO's private cache only when it performs
  the one-shot fill.
- If Android reports no password field, the vault has no cached candidates, or
  the target rejects accessibility text actions, KeePassGO shows a visible
  explanation instead of silently doing nothing.

## Selected-Text Fallback

User story:

- When Android offers text-processing actions for a writable field, the user
  should be able to replace selected placeholder text with one username or
  password chosen from KeePassGO.
- Choosing a username must never also insert a password, and choosing a
  password must never expose it in the credential picker.

Expected behavior:

- Select existing text in a writable field, long-press it, open the overflow
  menu if necessary, and choose **KeePassGO Username** or
  **KeePassGO Password**.
- KeePassGO shows an explicit credential picker tied to the calling app
  package. The selected value replaces only the text selection that launched
  the action.
- Read-only text, malformed requests, requests with no selected text, and
  requests without a verifiable calling package are rejected.
- The picker is private to KeePassGO, blocks screenshots and non-system
  overlays, never renders passwords, and re-reads the chosen entry from the
  live autofill cache before returning a value. A picker left open when the
  vault locks therefore cannot return its stale in-memory credential.

Android controls whether these actions appear. A target field must support
text selection and have a view ID. On Android 11 and newer, the target app's
package-visibility policy must also allow discovery of third-party
`ACTION_PROCESS_TEXT` handlers. Empty fields, password widgets that suppress
selection, custom views without IDs, and apps that hide process-text handlers
cannot expose these actions; use KeePassGO Accessibility Fill for those forms.

## Fill Keyboard Fallback

User story:

- When a writable field exposes neither usable Android autofill nor
  selected-text actions, the user should be able to opt into a small KeePassGO
  input method and explicitly insert one selected username or password.
- KeePassGO must not behave like a general keyboard, inspect surrounding text,
  retain keystrokes, use the clipboard, or insert a credential without a user
  choosing both the entry and the field.

Expected behavior:

- Open **KeePassGO Fill Keyboard Settings** from Android's keyboard settings,
  enable the input method, and choose it only when a fallback is needed.
  Android shows its standard third-party-keyboard warning because all input
  methods are trusted system components.
- Focus a writable field, choose a credential in the KeePassGO keyboard, then
  tap **Username** or **Password**. Use **Switch keyboard** to return to the
  normal typing keyboard.
- Candidate ordering uses the active app package as
  `androidapp://<package>`. The selection remains scoped to that package and is
  cleared when the input target moves to another app. KeePassGO verifies that
  Android's reported editor package belongs to the bound input client's UID
  before showing or inserting a credential.
- The keyboard never fills KeePassGO's own unlock screen. It never reads text
  through the input connection. After the explicit field button is tapped, it
  uses write-only select-all/clear commands and `commitText` so a credential
  replaces the current field instead of being appended at the cursor.
- Candidate labels can show entry titles, usernames, and paths, but passwords
  are never rendered or logged. The keyboard keeps only candidate metadata and
  re-reads the chosen entry from KeePassGO's private live cache immediately
  before insertion.
- Locking the vault clears that cache. A previously selected credential then
  becomes unavailable instead of allowing a stale password to be inserted.
- The IME window blocks screenshots and non-system overlays. Sensitive buttons
  also reject obscured touches on Android versions where overlay hiding is not
  available.

The Fill Keyboard intentionally has no letter or number keys. Leaving it as
the active keyboard would prevent ordinary typing, so its switch action remains
visible even when no KeePassGO credential is available.

## Share-Driven Lookup

User story:

- When Android shares a login URL or a text snippet containing a login URL into
  KeePassGO, the app should open into a credential lookup flow instead of only
  supporting shared `.kdbx` imports.
- If the vault is already open, the shared target should immediately narrow the
  entries view.
- If the vault is not open yet, the shared target should survive startup and
  apply as soon as the vault is unlocked.

Expected behavior:

- Android share intents can queue a pending lookup target in addition to shared
  vault file imports.
- KeePassGO normalizes the shared value into a search query that users can
  immediately act on.
- The pending lookup is consumed once and does not keep reappearing on later
  launches.

## Chooser Relevance

User story:

- When Android autofill cannot resolve a single direct match, KeePassGO should
  still keep the chooser focused on entries that are relevant to the current
  site or app.
- The picker should not fall back to an alphabetized dump of unrelated vault
  entries when KeePassGO already knows the current host or package target.

Expected behavior:

- If multiple entries exactly match the current web host or Android app target,
  the chooser shows only those relevant entries.
- If there are no exact matches but there are parent-host matches, the chooser
  shows only those related entries.
- KeePassGO falls back to the full chooser list only when it has no related
  host or app-target candidates at all.
