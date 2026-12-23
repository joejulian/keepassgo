# Change Master Key for a local vault

## Scope

The frame consumes a Change Master Key click, but the UI renders no matching control.
The [legacy session method](../internal/session/session.go) changes the in-memory key and clears the baseline before a separate save.
Keep the current UI unchanged until the replacement transaction is ready.
The new dialog must call that transaction instead of the legacy action.

Support Linux and Windows with the same workflow.
Support password, key file, and password plus key file.
Android key-file input depends on #123. Both selection and confirmation need the system document picker.

## User flow

1. Start from an unlocked vault with an existing local file. Show which vault the action affects.
2. Resolve an unsaved entry with Save and Continue, Discard Changes, or Keep Editing.
   Keep Editing closes the flow. Save and Continue preserves the edit in the vault model.
   The final confirmation explains that the transaction also saves pending vault changes.
3. Confirm the current key against the persisted revision. Use the vault's current password, key file, or both.
   This authorizes a change from an unattended unlocked session or one opened by passkey.
   Use the existing KDBX decoder. If the user cannot supply the current key, leave the vault unchanged.
4. Select the new key type. Enter the password twice if required, and select the key file independently for confirmation.
   Compare passwords exactly and compare key-file bytes rather than paths.
   Use the [isolated confirmation check](../internal/appui/lifecycle/master_key_confirmation.go) before preparing the change.
5. Explain that the new key opens this file and that existing backups still use their previous keys.
   If passkeys are enrolled, explain that they remain enrolled and can still open this vault.
   Offer Cancel and Change Master Key. Cancel remains available until publication starts.
6. Report success after durable replacement and verification. A pre-publication error leaves the old key active.
   Clear dialog secrets on completion, cancel, vault change, or lock. Never save them in recent settings or logs.

Check eligibility at entry and again under the transaction reservation.
Block direct WebDAV sessions, saved remote bindings even in manual or offline mode, and other known remote associations.
Check the active file's identity as well as the binding path so an alias cannot bypass this gate.
Treat unresolved association state as ineligible. A remote profile alone does not identify this file as a bound target.
Block sessions with a hosted owner until the #131/#134 cutover covers rotation.
Do not infer eligibility from the presence of a local cache or from the currently selected sync controls.

## Transaction

1. Reserve the active session and capture its lifetime, model revision, target identity, and exact persisted bytes.
   Serialize changes to the model, path, key, and bindings through publication and apply.
   A stale reservation before publication cancels the change. A late completion must never update another session.
2. Verify the current key against the captured baseline. Reject an unchanged effective key using the KDBX codec.
   For example, if the proposed key already opens the verified baseline, request a different key.
3. Encode the current persistence model and config with the new key using the [existing KDBX codec](../internal/vault/kdbx.go).
   Preserve KDBX version, cipher, KDF, vault data, and passkey enrollment.
   The [passkey codec](../internal/vault/passkey.go) wraps the new key for the existing enrollments during encode.
4. Write a private sibling stage and flush it. Reopen the stage with the new key and verify its contents.
   Keep a private, durable encrypted recovery copy of the old revision through the commit point.
   Persist enough recovery state to identify both revisions after a restart. Store no key material in recovery metadata.
5. Recheck target identity, exact persisted bytes, and the reservation. Replace the file through the shared platform publisher.
   Reopen the final path, verify its identity and exact staged revision, and decode it with the new key.
6. After durable verification, apply the verified config, new key, and persisted baseline together on the session owner.
   Clear quick-unlock material and reset mobile unlock state. Mark the vault clean only for the captured model revision.
   Remove the recovery copy after success. Tell the user if cleanup leaves a copy that opens with the old key.

If replacement becomes visible but its durability or verification is uncertain, enter recovery and block writes.
Retain the old session key and recovery copy. Report uncertainty instead of reporting success or an unchanged file.
On restart or reconciliation, inspect the target against the recorded revisions before offering recovery.
Finish the change only if durability and verification can be established.
Restore the old revision only after verifying that the target is still the transaction's revision.
Preserve both images if the target changed unexpectedly. Never overwrite an unrelated revision during recovery.

## Dependency before UI integration

Use the hosted-owner draft at `d939de0` as the basis for the shared path and publication layer:
`resolveLocalVaultTarget`, `checkLocalSaveFile`, `stageVaultFile`, and `filecommit.Replace`.
Reuse the `PreparedLocalSave` reservation lifecycle. Keep key selection and KDBX verification in the rotation caller.
Use the remote-detach draft at `c7cbf8c` for the staged identity handoff across Windows replacement.
Consolidate these primitives before adding rotation, rather than copying either implementation.
The encrypted-copy draft's rooted staging informs parent identity checks. Its no-clobber publisher serves a different contract.

Extend the shared layer to validate and publish in the same pinned parent where the platform supports it.
Define supported aliases, links, local filesystems, and Windows path classes. Reject cases the implementation cannot verify.
Add recovery and post-publication verification to the contract.
The existing draft distinguishes visible replacement from confirmed durability, but does not retain the old revision for recovery.
Its check and replace are separate operations. App-level reservations do not exclude external writers.
Specify the supported writer model before wiring the dialog. Do not claim filesystem compare-and-swap from a preflight check.

## Verification before exposure

Use synthetic vaults to check cancellation, stale sessions, editor decisions, and remote and hosted denial at commit.
Inject stage, replacement, flush, reopen, and recovery failures. Verify the original remains usable on pre-publication failure.
Test both platform publishers and crash recovery before and after replacement.
On success, verify the new key opens the target and the old key fails on that target.
Verify the next ordinary save and reopen, quick unlock invalidation, and continued passkey access.
Check Linux and Windows parity, and add Android picker and reachability checks with #123.
