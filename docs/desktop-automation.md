# Desktop Automation Decision

## Decision

KeePassGO will not implement KeePass-style auto-type as its primary desktop automation mechanism.
The secure gRPC API is the replacement integration surface for trusted desktop automation, browser extensions, and local helper tools.

## Why

- The gRPC API gives a narrower and more explicit trust boundary than synthetic key injection.
- Browser and local automation clients can request exactly the credential operation they need:
  - list entries
  - list groups
  - list templates
  - create and mutate entries
  - copy fields
  - manage attachments
  - generate passwords
- A typed authenticated API is easier to test and reason about than fake keystroke delivery to arbitrary windows.
- Synthetic typing is platform-specific, fragile, and substantially harder to make safe across Linux, Windows, and future Android support.
- The product requirement is integration capability comparable in purpose to KeePass auto-type, not literal keystroke emulation.

## Product Consequences

- Trusted desktop automation should be implemented as clients of the gRPC service.
- Browser integrations should target the gRPC API rather than ad hoc local protocols.
- UI workflows may still provide copy-to-clipboard behavior for direct human use.
- If a future use case demonstrates that gRPC plus clipboard is insufficient, native desktop automation can be reconsidered as a secondary capability, not as the baseline integration model.

## Discovering the API with grpcurl

KeePassGO serves the standard gRPC reflection API. `grpcurl` and other dynamic
clients can discover the service and load its protobuf descriptors directly
from the running app; a repository checkout, `keepassgo.proto`, `-proto`, and
`-import-path` are not required.

On Linux, the default socket is normally under the user runtime directory. The
exact active endpoint is also shown in KeePassGO's API Audit view.

```bash
socket_path="${XDG_RUNTIME_DIR:-/run/user/$(id -u)}/keepassgo/keepassgo-grpc.sock"
grpcurl -plaintext -unix "$socket_path" list
grpcurl -plaintext -unix "$socket_path" describe keepassgo.v1.VaultService
```

Reflection exposes service definitions, not vault data. KeePassGO RPCs still
require a scoped API token. Issue one in the API Tokens view, grant only the
operations and resources the client needs, then read the one-time secret into
an environment variable without placing it in shell history:

```bash
read -rsp 'KeePassGO API token: ' KEEPASSGO_TOKEN && echo
export KEEPASSGO_TOKEN
grpcurl -plaintext -unix -expand-headers \
  -rpc-header 'authorization: Bearer ${KEEPASSGO_TOKEN}' \
  -d '{}' \
  "$socket_path" \
  keepassgo.v1.VaultService/GetSessionStatus
```

For a loopback TCP override, omit `-unix` and use the configured `host:port`.
The built-in listener does not provide TLS, so do not bind it to a non-loopback
interface or send API tokens over an untrusted network.

## Exit-Criteria Impact

This document is the explicit resolution of the desktop automation requirement from [`AGENTS.md`](../AGENTS.md) and [`TODO.md`](../TODO.md):
- desktop automation is resolved by design
- the secure gRPC interface is the superseding trusted integration surface
