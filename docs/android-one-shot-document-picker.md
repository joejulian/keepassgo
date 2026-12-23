# Android document read boundary

The [picker activity](../androidsrc/org/julianfamily/keepassgo/DocumentReadPickerActivity.java)
uses `ACTION_GET_CONTENT`. It accepts a `content:` URI with the result's read
flag and checks that the app UID currently has a read grant. Android does not
identify the operation that created that grant. An earlier grant can satisfy
the check. The transport opens the descriptor in mode `"r"` and leaves grant
lifetime to Android. It requests no write or persistable grant. It does not
take, release, or revoke grants. It sends the open descriptor and optional
display name to Go. Errors exclude provider messages, names, and URIs.

For stronger isolation from earlier grants, use a broker with a separate
Android app UID and a signature-protected Binder interface. Give that UID its
own picker flow and no existing grants for the request. Return an open
descriptor over Binder. A separate process with the same UID does not isolate
the grants. This design limits ambient grants; it does not add a platform
provenance check.

## Deadlines and ownership

The picker reports the first pause after it requests the child activity. This
marks a transition, not proof of visibility. Go allows 15 seconds for the
launch transition, five minutes for selection, and 45 seconds for the provider
to open the document. A resume without a result starts a two-second recovery
window. Home does not reset the selection deadline. The caller can cancel at
any stage.

Java has one provider worker and one Binder cancellation worker. Their queues
have zero capacity. The [Go reader](../internal/appui/platform/document_read_worker.go)
has one worker slot and a 32 KiB scratch buffer. It allows a 45-second wait per
read and a two-minute stream lifetime. A caller can close the logical stream
without waiting for the provider. The worker clears scratch data before reuse
and at exit.

Closing a pollable duplicate interrupts a pending read. Android and Linux
provide no equivalent guarantee for a regular file blocked in a kernel read.
The worker retains its slot and descriptor in that case. A later request fails
with a busy error until the worker closes the descriptor or the process exits.
The blocked syscall holds worker scratch, not the caller's buffer. A strict
physical cancellation requirement needs a pollable stream, such as a reliable
pipe supplied by the provider. A separate process can isolate a blocked read
from the caller, but process termination cannot force a kernel syscall to return.
