# Linux hosted vault ownership handoff

This is an ownership prerequisite. The running app and its History Restore
UI still use the legacy runtime.
`internal/vaultowner` publishes snapshots, arbitrates writes and queues short
calls. It does not call Gio, gRPC, the session manager, or storage.

## Prepared local save

The [session transaction](../internal/session/prepared_local_save.go) is dormant.
On the dispatcher, reserve the current unlocked version and call
`CaptureLocalSave` on its manager. Give the transaction to one worker. The
worker calls `Stage`, `Commit`, and `Discard` (also on failure or retirement)
before reporting its actual outcome. If the worker never starts, discard the
capture and settle the reservation without starting I/O.

Stage matches an existing, writable regular file against the exact encrypted
session baseline and records its identity; capture itself does no disk I/O.
The resolver follows intermediate links before interpreting `..` and checks
that the resolved name and the original OS path identify the same file.
Commit resolves the original path again (including the current working
directory for relative names) and rejects a changed target even if its bytes
match. It also checks the file identity observed at Stage and the exact bytes,
then checks the reservation and version immediately before publication.
A same-bytes replacement *before* staging is indistinguishable from the
original session image. Replacement updates the resolved directory entry,
not every hard link to the old file. This is not a filesystem
compare-and-swap: a writer outside the owner can still
change the file or path between verification and rename. Retirement after
the last owner check can also race an already admitted rename; it prevents
applying the result, not the external effect.

The shared publisher uses rename followed by parent-directory sync on Unix,
and write-through replacement on Windows without opening or syncing a
directory handle. A prepublication error leaves the stage for Discard.
`ErrLocalSaveDurability` means replacement is visible but durability was not
confirmed. Keep dirty state and reconcile against disk before retrying or reopening the
target. On success, apply the encrypted result only after `FinishWrite`
accepts the completion, in that same dispatcher turn. This slice does not
handle creation, missing baselines, Save As, direct WebDAV, or synchronization.

Rebase onto the #135/#137 persistence work before wiring. Keep one
`session.resolveLocalVaultTarget` with the setup branch's OS identity check,
one `internal/filecommit.Replace` from the detach branch, and one staging
helper. Reuse the rebased session's local revision evidence where available;
do not replace a stronger recorded identity with a bytes-only Stage check.
Keep owner reservation and post-publication handling in the prepared-save
caller. Do not route create/import (which must not overwrite) or live save
callers through this seam as part of the rebase.

## Hosted API boundary

The dormant [API boundary](../internal/api/hosted.go) pairs model and authorization
data from one owner publication. The request continuation carries the full
version across an approval wait. The dispatcher must check that version again
at admission. The continuation's preflight check cannot fence a queued call.

A lock of the same attachment retains the token verifiers, token policies,
root mapping, and status count in process memory. It retains no decoded vault,
plaintext bearer, or master key. Detach and shutdown discard the authorization
view. Attach and unlock publish a fresh view from the new model.

[NewHostedServer](../internal/api/hosted_server.go) provides a separate service
for status, local open/save/lock/unlock, and browser login discovery and
credential retrieval. Browser token and policy checks, URL matching, and
per-field approval decisions start from one immutable publication. Credential
retrieval drops the decoded model across prompts and reads the selected entry
only from that publication or an exact successor produced by its own approval
write. Both browser RPCs recheck version, cancellation, and token expiry
before returning results.

The [read handlers](../internal/api/hosted_read.go) support `ListEntries`,
`ListGroups`, `ListEntryHistory`, `ListTemplates`, `ListAttachments`, and
`DownloadAttachment`. They plan authorization from one publication and drop
the decoded model before approval waits. They project results from the
checked publication or its exact approval-write successor. A final check
verifies the version, request cancellation, and token expiry.
Search prefers matches with existing allows. A search approval applies within
the prompted group and respects explicit denies on descendant groups.

The [entry handlers](../internal/api/hosted_entry.go) support `UpsertEntry`,
[`DeleteEntry`](../internal/api/hosted_entry_delete.go), `RestoreEntry`, and
`RestoreEntryHistory`. Create checks the destination group. An update checks
the source entry and also checks the destination group when the path changes.
Delete moves the entry to the recycle bin. Recycle restore uses the stored
path. History restore keeps the current path and records the previous state
in history.

The entry handlers reject ambiguous model IDs and keep token entries outside
this API family. Upsert requires a nonblank ID. It retains the legacy
full-entry replacement behavior: the previous version, including its
attachments, goes into history. The upsert payload has no attachments.
The entry handlers compare model IDs. The
[vault layer](../internal/vault/model.go) can repair IDs that resolve to the
same serialized UUID. Before cutover, define how hosted upsert rejects these
aliases and verify that accepted IDs survive save and reopen.

Entry approval retains the planned target and detached input. The adapter must
check the approved version or its exact successor from a remembered decision
on the same request. The entry edit checks
cancellation and token expiry on admission and again before returning the
edited model. The handler projects a response from the edit's exact
publication and checks eligibility again before returning it.

A remembered decision on an unlocked publication edits only the requesting
token's policy field through the version-checked mutation seam. This edit
marks the model dirty. The adapter returns the exact committed version to the
request. Remembered decisions on locked publications remain `Unimplemented`.
[StartHost](../internal/api/host.go) continues to use the legacy service.

The dormant service returns `Unimplemented` for these remaining RPCs:

- Remote lifecycle: `OpenRemoteVault`.
- Group changes: `CreateGroup`, `RenameGroup`, `DeleteGroup`.
- Template changes: `UpsertTemplate`, `DeleteTemplate`, `InstantiateTemplate`.
- Attachment changes: `UploadAttachment`, `DeleteAttachment`.
- Clipboard and generation: `CopyEntryField`, `GeneratePassword`.

Use the existing bearer checks for locked status and the existing manage-vault
policy for locked unlock. Apply expiry, revocation, deny rules, and prompts
without a locked-state exception. Keep the verifier view out of persistence and
logs. Never persist an approval rule by replacing the locked manager's model:
that replacement clears its locked flag. Before cutover, define the locked
prompt UI for remembered outcomes. Offer an explicit one-time decision instead
of silently treating a remembered decision as one-time. Preserve persistent
denial semantics wherever you offer a remembered denial.

## Next integration

1. In [the Gio event loop](../internal/appui/runtime.go), make the dispatcher
   the only code that touches the live manager and UI `Dirty`. Drain
   `Queue.RunNext` with a per-frame budget before layout, and connect `Wake` to
   window invalidation. Install a new epoch on the **actual** attachment or
   unlock, even when reusing the manager, and retire on lock or detach.
   Route every session replacement, including
   [`switchToLifecycleSelection`](../internal/appui/recent_state.go), and every
   UI mutation through this boundary. Do not publish from a blind frame poll.
2. In [`api.StartHost`](../internal/api/host.go), replace the captured startup
   lifecycle, `DirtyProvider`, and `lastModel` mirror with a hosted adapter
   to that dispatcher and its snapshots. The current constructor still uses
   the legacy path. Complete the hosted handler migration, including
   approval-rule writes and clipboard effects. Remove
   [`syncHostedAPI`](../internal/appui/app.go) and the RPC-to-UI dirty
   callback when this adapter takes over. Hosted reads and authorization must
   start from the same publication. Across prompts or approvals retain the
   version and target, then revalidate before applying a mutation or returning
   sensitive results. Recheck token expiry after a wait. Preserve target
   identity for remembered decisions when an approval-rule write advances the
   publication. Switch the runtime only after all UI and RPC paths use the
   dispatcher.
3. Wire the prepared local save above and split the remaining lifecycle and
   persistence operations at the [session prepare/apply seam](../internal/session/session.go). From the
   dispatcher, capture the checked version, reserve before starting an unlocked
   vault write, and prepare inputs that do not alias the live manager. Run
   file/WebDAV work off the dispatcher. Return the **actual** outcome through
   an event-loop completion path that cannot be rejected by queue saturation or
   canceled by the requesting RPC. Settle the reservation with `FinishWrite`
   and apply prepared manager/UI results in the same dispatcher turn, only for
   the checked current target. Prepare anything fallible before publication;
   acknowledge the operation only after its in-memory apply as well. Don't
   reserve merely for an approval wait. Also coordinate file-creating and
   lifecycle writes so they cannot overlap outstanding writes to the same
   target; a new epoch is not a storage fence. History Restore's editor and
   autosave can use these same mutation/persistence paths once they exist.

`FreezeModel` detaches mutable storage before publication; taking a snapshot
does not clone it. Only clone the model for work that needs it, and only retain
the model for that work's lifetime. Keep ordinary version checks and queued
continuations model-free where possible. No manager, master key, or remote
client belongs in a snapshot. Retiring a publication drops the owner's decoded
model; it cannot revoke copies already held by a caller.

An RPC cancellation stops waiting and can prevent undispatched work. It
doesn't establish that a dispatched write failed or release its reservation.
An error or stale/retired completion does not clear dirty state or publish over
a new attachment. It also does not roll back external side effects: the
adapter must handle uncertain persistence and reconcile before retrying or
reopening the same target. On teardown, shut down the queue and retire the
owner, then drain actual worker completion without blocking the dispatcher or
depending on one more frame. The owner's shutdown signal accounts for the
outstanding reservation, not unrelated worker lifetimes.
