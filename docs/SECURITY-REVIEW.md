# Security review

Date: 2026-12-01

## Scope and threat model

This review covers the LAN gateway, the remote-admin and host-agent boundary,
the optional Windows service and named pipe, build and Hugging Face downloads,
configuration writes, diagnostic bundles, and listener defaults. The reviewed
attackers are a host on the same LAN, a malicious model or Hugging Face
repository, and a host that has already been paired.

The review is source-based and was performed without network access or a real
Windows run. It does not treat a model file as trusted code: the llama.cpp
parser and runtime remain external attack surface.

## Findings

### LAN gateway

| Severity | Where | Finding | Status |
|---|---|---|---|
| — | `lanservice.go`, `internal/langateway/gateway.go` | Keys are generated from 256 bits of `crypto/rand`. The GUI stores plaintext keys in a DPAPI-protected file; service mode receives only salted HMAC-SHA-256 verifiers. Verification uses fixed-size constant-time comparisons across every configured verifier. | Accepted |
| — | `internal/langateway/gateway.go` | The gateway fails closed with no keys, accepts only the four intended paths and methods, removes authorization before forwarding, drops client-supplied `X-Forwarded-For`, and relies on `ReverseProxy` hop-by-hop header removal. | Accepted |
| Medium | `internal/langateway/gateway.go` | The HTTP server had a body size limit and a header timeout, but no maximum header size, idle timeout or body read deadline. A LAN peer could hold resources with slow or idle connections. Fixed with `MaxHeaderBytes`, `IdleTimeout` and a deadline on reading the request body only; a server-wide `ReadTimeout` would also cancel chat streams that run longer than it. | Fixed |
| Low | `internal/langateway/gateway.go` | No write timeout or server-wide read timeout is set, because chat completions use long-lived SSE responses. Request cancellation follows the client context; scheduling also bounds concurrent model work. | Accepted; verify long-stream behaviour on Windows |
| Low | `lanservice.go` | LAN sharing is disabled by default and cannot start without a key. An enabled gateway intentionally binds the selected IPv4 interface, including an all-interfaces choice if the user makes one. | Accepted; see firewall advice |
| — | `internal/langateway/usage.go`, `internal/langateway/usage_reader.go` | Usage persistence contains only key ID/label, model, local day, request counts and response-reported token counts. Request bodies are not copied into the store; a bounded parser observes JSON and SSE as the response passes through. Optional quotas are per authenticated key and are not an IP-based LAN abuse control. | Accepted; a reply without `usage` adds no tokens, so the daily token limit is a lower bound. A missing report no longer switches the limit off |

### Admin agent and remote hosts

| Severity | Where | Finding | Status |
|---|---|---|---|
| High | `internal/adminapi/http.go`, `internal/hostagent/agent.go` | The authenticated admin API now has `/admin/api/v1/power`. GET is available to paired devices; POST requires control scope and accepts only set/restore operations. | Accepted; verify mTLS control-scope behaviour on the packaged Linux agent |
| — | `internal/adminapi`, `adminclient.go` | Admin HTTPS requires TLS 1.3 and a client certificate signed by the host CA. Clients additionally verify the saved server-certificate SHA-256 fingerprint. The API and default service admin listener are loopback-only. | Accepted |
| — | `internal/adminapi/control.go`, `internal/hostapi/actions.go` | Pairing issues view scope only. Control scope is granted separately on the host; every action is allowlisted, model IDs are checked against the host config, and accepted/refused/failed action outcomes are audited on the Linux agent. | Accepted |
| — | `adminssh.go`, `remotehosts.go` | SSH uses an argument list, quotes the remote label, validates the saved host and loopback target, and uses `BatchMode` plus `ExitOnForwardFailure`; host aliases are not passed through a shell. | Accepted |
| — | `internal/adminapi/devices.go` | Revocation is checked on every request and immediately blocks the device. There is no guessable pairing-code protocol: enrollment is authorized by the local service pipe or the user's existing SSH trust. | Accepted |
| Medium | `internal/adminapi/identity.go` | Host and client certificates have a long lifetime. Revocation works while the host state is intact, but there is no certificate renewal/rotation or recovery workflow for a compromised host CA/private key. | Open; larger lifecycle design |
| Low | `internal/adminapi/authority.go`, `internal/service/runtime_windows.go` | Enrollment, scope changes, and revocation are local administrative operations and are not represented in the action audit stream. Remote model actions are audited. | Open; audit event design |
| Low | paired-host trust model | A malicious already-paired host can return false snapshots/log text and can exercise the scope it was granted; mTLS and pinning do not make a paired host honest. | Accepted; user must revoke/re-pair untrusted hosts |

### Windows service and local boundary

| Severity | Where | Finding | Status |
|---|---|---|---|
| Medium | `internal/service/protocol.go`, `internal/service/runtime_windows.go` | The local pipe now has additive power status, energy, set and restore actions. They are handled by the service account, clamped to the driver's reported range, and persisted for crash recovery; the GUI cannot apply them in child mode. | Accepted; verify the real service account can call NVML and that driver-reset recovery restores stock |
| — | `internal/service/pipe_windows.go` | The named pipe is protected to the installing user, Administrators, and the service itself, rejects remote clients, uses a first-instance flag, and caps one newline-delimited message at 1 MiB. | Accepted |
| Medium | `internal/service/state.go`, `internal/service/service_windows.go` | A pipe reload could change the service's llama-swap listen address without a loopback check, allowing the management API to become LAN-visible. | Fixed |
| Low | `internal/service/runtime_windows.go` | The installing user can start, stop, reload, and change LAN gateway settings through the pipe. This is the intended local owner boundary; the service account is a restricted virtual account and grants read/execute access only to paths referenced by the configured launch commands. | Accepted |
| Medium | `internal/service/runtime_windows.go`, `internal/devices` | A caller with the installing user's pipe access can ask the service account to probe an absolute `llama-server.exe` path with supplied environment entries. Restricting probes to a signed/registered build set needs a product decision because the GUI supports user-provided builds. | Open; larger trust-boundary change |

### Downloads, files, and diagnostics

| Severity | Where | Finding | Status |
|---|---|---|---|
| Medium | `internal/builds/builds.go` | Official build assets require HTTPS GitHub hosts and a published SHA-256. Zip paths are checked, but extraction needed explicit archive expansion and special-file limits. | Fixed |
| Medium | `internal/hf/download.go` | Repository IDs were constrained, but downloaded file paths should reject traversal components explicitly on both Windows and non-Windows hosts. Advertised sizes also need bounded validation (now 512 GiB per file; there is no total cap, because large models come in many parts). | Fixed |
| — | `internal/hf`, `exploreservice.go` | Production Hugging Face URLs use HTTPS; tokens are sent only to the Hugging Face origin and are not sent to signed CDN redirects. Completed files are size- and SHA-256-checked before rename. | Accepted |
| High | llama.cpp/gguf parser boundary | A malicious GGUF can target vulnerabilities in llama.cpp or the GGUF parser. Packstring does not sandbox that native/runtime code. | Open; requires sandboxing or upstream/runtime work |
| — | `configservice.go`, `internal/configstore` | GUI config changes use preview/validation, backups, conflict detection, and atomic writes. No direct GUI path writes `config.yaml` outside that flow. | Accepted |
| Medium | `internal/diagbundle`, `diagservice.go` | Logs and user-profile paths are redacted and the encrypted Hugging Face token is not read, but arbitrary key/value secrets in copied config or settings text needed a final redaction pass. | Fixed |

## Listener defaults

These are Packstring-controlled listeners in the source tree. The LAN row is
off until the user enables sharing. Model subprocess ports are allocated by
llama-swap from its config and are not additional Packstring defaults.

| Component | Default address | Default exposure |
|---|---|---|
| llama-swap child or Windows service | `127.0.0.1:8080` | Loopback only |
| Windows service admin HTTPS / Linux agent admin HTTPS | `127.0.0.1:8091` | Loopback only, mTLS |
| LAN inference gateway | Disabled; when enabled, selected IPv4 address and port `8081` | User opt-in; bearer key required |
| Windows service control | Named pipe `PackstringLlamaSwap` | Local ACL; remote clients rejected |
| Linux agent control | `/run/packstring-agent/control.sock` | Unix credentials and group ACL |
| Temporary SSH forwarding / quick-tune model probe | `127.0.0.1:<ephemeral>` | Created only for the operation, then closed |

No default configuration binds the llama-swap management API or admin API to a
LAN address. LAN sharing should expose only the gateway, never the
llama-swap management port or the admin port.

## Firewall advice for LAN sharing

Enable LAN sharing only on a private/trusted network. Allow inbound TCP only
to the configured gateway port, restrict the rule to the local subnet or an
explicit client allowlist, and keep the llama-swap management and admin ports
blocked from inbound LAN traffic. Do not forward the gateway port from the
internet. Treat the bearer key as a password: save it securely, do not paste
it into logs or issue trackers, and revoke it when a client is lost.

## Open

The certificate renewal/rotation lifecycle, audit records for local pairing
administration, service device-probe restriction, and sandboxing of native
model parsing/runtime remain open. They were not attempted because each needs
an interface or deployment decision beyond a small safe patch.
