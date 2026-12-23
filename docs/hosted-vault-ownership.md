# Linux hosted vault ownership handoff

This is a prerequisite, not a change to History Restore or the running app.
`internal/vaultowner` publishes snapshots, arbitrates writes and queues short
calls. It does not call Gio, gRPC, the session manager, or storage.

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
   to that dispatcher and its snapshots. Remove
   [`syncHostedAPI`](../internal/appui/app.go) and the RPC-to-UI dirty
   callback when this adapter takes over. Hosted reads and authorization must
   start from the same publication. Across prompts or approvals retain the
   version and target, then revalidate before applying a mutation or returning
   sensitive results. The current
   [`authenticateRequest`](../internal/api/server.go) reads tokens even when
   locked; decide how to preserve authorized locked status/unlock without
   keeping the old decoded vault or weakening authorization. Do not point only
   some RPCs at the new owner while others can still touch the live manager.
3. Split lifecycle/persistence operations at the
   [session prepare/apply seam](../internal/session/session.go). From the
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
