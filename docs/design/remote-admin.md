# Remote administration UI

Status: design proposal for issue #30. This is not an approved security or
implementation decision yet.

The first implemented cut, model load/unload/swap from the desktop to a
paired Linux agent, is described in [remote-admin-v1.md](remote-admin-v1.md).

The goal is to let an operator manage a Packstring host from another PC or a
phone on the private LAN. It is deliberately separate from the OpenAI-
compatible inference API. Remote administration should be built only after
service mode, persistent logs, and the current LAN key model are dependable.

## 1. Scope and user stories

### Remote user stories

An authenticated remote administrator can:

- See which host they are connected to, whether the Packstring service and
  llama-swap are running, the llama-swap PID/version, restore state, GPUs,
  VRAM, and loaded models.
- Browse recent and persistent Packstring, llama-swap, and model logs, with
  model, level, time, and cursor filters.
- Load a configured model and unload a configured model. The UI shows the
  expected effect on other lanes and asks for confirmation if a model is
  busy or capacity rules may evict another model.
- Start, stop, or restart llama-swap. These operations visibly warn that
  inference will be interrupted and are always audited.
- List inference API keys as label, last-four characters, creation/last-used
  metadata, create a key, and revoke or rotate a key. The new plaintext is
  shown once and is never returned by a later list operation.
- View an audit trail of remote logins, pairing, key changes, model actions,
  service actions, failures, and revocations.

The remote UI may expose health, model state, GPU telemetry, and safe request
history summaries. Request and response bodies stay disabled by default, as
they already do in `HistoryService.GetCapture` and `HistoryService.BodiesEnabled`.
If bodies are ever made available remotely, that should be a separate,
explicitly enabled permission and not part of the first version.

### Intentionally local-only

These operations require the local Packstring app, an elevated prompt, or
physical/local approval:

- Installing, uninstalling, or repairing `PackstringLlamaSwap`, changing its
  service account, granting its file ACLs, or changing the copied service
  executable.
- Changing which `llama-swap.exe`, `config.yaml`, model/build folders, or
  environment files the service can read. `internal/service.checkReload`
  already rejects binary/config-path changes over the named pipe; remote
  administration must not weaken that boundary.
- Editing raw `config.yaml`, arbitrary model commands, macros, environment
  variables, backend paths, profiles, downloads, or build selection. Those
  choices can cause arbitrary process/file access under the service account
  and are outside the small remote control surface.
- Adding, changing, or removing Windows Firewall rules; changing the
  admin-listener address/profile; and any other UAC-protected action. A remote
  user may be shown the requested local change, but the local user must approve
  it.
- Updating Packstring or llama.cpp, changing the service's recovery policy, or
  changing the host's Windows/network/security settings.

Remote key management is allowed because it is a defined Packstring object,
not arbitrary service configuration. Changing where that gateway listens or
opening a firewall rule remains local-only.

## 2. Client options and recommendation

### Options

**A. A web UI served by the service.** This is the best fit for a phone and
for an occasional operator: no installation is required on the client. The
service can serve static assets on an admin port separate from the inference
gateway. It also has the authoritative service state when the desktop GUI is
closed.

The current frontend is not directly portable to this endpoint. `main.go`
embeds `frontend/dist`, but Wails normally supplies the generated bindings and
the desktop app starts a local Wails window. Service mode exits into
`service.Run()` and does not start Wails. The Svelte components can be shared
after their data access is moved behind a small transport interface: a Wails
adapter for the desktop app and an HTTPS/JSON adapter for a browser. The
existing `Server` option in `main.go` is a loopback development/browser
server, not an authenticated remote admin server.

**B. The Packstring desktop app connects to a remote host.** This can reuse
the existing Wails bindings and gives the richest editing experience. A host
picker, per-host state, and certificate pinning also fit issue #25. It does
not meet the phone/browser goal by itself and requires Packstring on every
operator machine.

**C. Both clients sharing one API.** This gives the phone a small web client,
the desktop app a full remote-host client, and issue #25 a stable host
connection contract. It costs more than one client, but prevents two
incompatible remote-control protocols.

### Recommendation

Choose C, delivered in this order:

1. A versioned HTTPS admin API, initially read-only and reachable only on
   loopback while it is tested.
2. A responsive web UI served by the service, with pairing and view/control
   scopes.
3. A desktop remote-host adapter using the same API and the same pairing
   records.

The web shell and presentational Svelte components should be reused where
that reduces duplication, but the Wails binding layer should not be treated
as the API. The service may serve the same compiled frontend assets, or a
smaller admin-specific entry point; either way, browser code must call only
the new admin API. It must never receive a route that is a general proxy to
llama-swap.

Rejected for the first version: exposing llama-swap's `/api`, `/ui`, or
management endpoints through the existing LAN gateway. `internal/langateway`
has an explicit allowlist for only `/v1/chat/completions`,
`/v1/completions`, `/v1/embeddings`, and `/v1/models`; bypassing it would
collapse the inference and administration trust boundaries.

## 3. Admin API

### Shape and versioning

Use HTTPS JSON under `/admin/api/v1`. The version is part of the URL, and the
server also advertises `apiVersion`, `minClientVersion`, and capabilities from
`GET /admin/api/v1/capabilities`. Additive fields are allowed; a removed or
changed meaning requires `/v2`. Clients must fail closed if the server
requires a newer version. Every request carries a server-issued request ID or
an explicit client request ID for audit correlation.

This is a new HTTP contract. The Windows named-pipe `ProtocolVersion` and
messages in `internal/service/protocol.go` remain compatible and are extended
only additively when the desktop GUI needs a service capability that does not
exist yet.

### Read-only views

| Admin view | Existing source or mapping | Remote treatment |
|---|---|---|
| Host/service status | `SupervisorService.Info`; named-pipe `ActionStatus` | Safe with view scope; redact local paths where practical |
| Recent/durable logs | `SupervisorService.Logs`, `remoteLinesSince`, `LogService.Query`/`Since`; `ActionLogs` and `ActionLinesSince` | Cursor-based, bounded pages; do not stream unlimited data |
| Models and lanes | `LanesService.Get`, `RunningIDs`, `configstore.Models` | Return configured IDs, state, placement, and safe display names; redact commands, env, and absolute paths |
| GPUs/devices | `GPUService.List`/`Sample`; `LanesService.listDevicesWith`; `ActionListDevices` | Accept only a server-side registered build/model context, never arbitrary executable and env from the network |
| Inference gateway | `LANService.Status`, key metadata, and service `ActionGateway` status | Show address/running/error and key metadata, never plaintext or verifiers |
| Request history | `HistoryService.Get` and `BodiesEnabled` | Summary only in v1; no captures or bodies |
| Audit history | New service-owned audit store | Filter by device, actor, action, result, and time; append-only from the admin handler |

The service should be the source of remote status in service mode. The desktop
GUI currently reads config and polls the service through `service.Client`,
while `LogService.importRemote` imports service journal lines by sequence.
The admin API should use the same service-owned state and sequence semantics,
not make a remote client call the loopback management port directly.

### Actions

| Admin action | Existing operation | Policy |
|---|---|---|
| `POST /service/start` | `ActionStart`, `SupervisorService.Start` | Control scope; confirmation; audit; safe to retry only with an operation ID |
| `POST /service/stop` | `ActionStop`, `SupervisorService.Stop` | Control scope; strong confirmation because all models stop; audit |
| `POST /service/restart` | `ActionRestart`, `SupervisorService.Restart` | Control scope; strong confirmation and busy warning; audit |
| `POST /models/{id}/load` | `LanesService.Load`, which requests `/upstream/{id}/health` | Control scope; model ID must exist in current config; preview/confirm; never accept a URL or command |
| `POST /models/{id}/unload` | `LanesService.Unload`, which uses llama-swap's unload operation | Control scope; check busy/unknown state; preview/confirm; audit |
| `POST /gateway/keys` | `LANService.GenerateKey`, `langateway.HashKey`, and service gateway apply | Control scope; show plaintext once; audit metadata only |
| `DELETE /gateway/keys/{id}` | `LANService.RevokeKey` and gateway apply | Control scope; explicit confirmation; revoke before reporting success; audit |
| `POST /gateway/keys/{id}/rotate` | Revoke plus generate as one audited operation | Control scope; return the replacement once; old key must stop working before success |

`ActionReload` is not a remote endpoint. Even though `checkReload` limits the
named-pipe reload to the existing executable/config path and permits a listen
address change, it is service configuration and can affect availability. A
future, narrowly defined remote “reload current config” action could be added
only after a preview, conflict check, busy-model check, and explicit approval.
`ActionSyncRunning` is an internal consistency operation, not a user action.
`ActionListDevices` is exposed only through a validated, server-selected
context. No admin endpoint forwards arbitrary HTTP to llama-swap, and no
endpoint exposes its management API.

### Key-store compatibility

Today child mode keeps plaintext inference keys in the GUI's DPAPI-protected
`lan-api-keys.bin`; service mode sends only salted HMAC verifiers in
`service.GatewayConfig` and stores them in `%ProgramData%\Packstring\lan-gateway.json`.
`LANService.gatewayConfigLocked` derives the verifiers, and
`internal/service.protectGatewayFile` removes the installing user's inherited
read ACE. Remote key creation therefore needs an explicit service-mode
canonical store decision:

- In service mode, the service owns the verifier set and safe metadata. It
  generates the key, returns plaintext once over the authenticated admin
  session, and the GUI reads metadata through an additive pipe message.
- In child mode, the local GUI remains the owner; remote administration is
  unavailable unless a future host agent is running.

This avoids trying to make a service account decrypt a user DPAPI blob. A
compatibility migration must be one-way and audited: existing GUI keys are
imported as verifiers, and no plaintext is sent over the named pipe.

## 4. Security model

Security is the primary design constraint. Remote administration credentials
must never be accepted by `internal/langateway`, and inference bearer keys
must never grant admin access.

### Pairing and authentication

Proposed first pairing:

1. The local GUI starts pairing and asks the service to create a short-lived,
   high-entropy one-time code and open a pairing window: for its lifetime the
   admin listener also binds the selected private interface, but serves only
   the pairing endpoint until a device is paired. It displays the host name/address, a QR code,
   expiry, and the SHA-256 fingerprint of the service's admin TLS certificate.
2. The remote browser opens the HTTPS admin URL, verifies the fingerprint (or
   the local user confirms the one-time browser certificate exception), and
   submits the code. The code is single-use, expires after about ten minutes,
   is bound to the intended host, and is rate-limited. It is not an inference
   key.
3. The local user chooses `view` or `control` for the new device. The service
   issues a random per-device credential and stores only a salted HMAC
   verifier, device label, scope, creation time, last use, and revocation
   state. It never stores a browser password or bearer credential in plaintext.
4. For a browser, the credential is an opaque, `Secure`, `HttpOnly`,
   `SameSite=Strict` session/refresh cookie. Refresh tokens rotate and old
   tokens are invalidated. For a desktop client, the same record is used with
   a pinned certificate and a protected device credential. WebAuthn/passkeys
   should be offered during pairing and required for control actions once the
   browser flow is stable, but only where they can work: browsers refuse
   WebAuthn on a raw IP address, so passkeys need the admin UI served under a
   host name (for example a local DNS name) with a certificate the browser
   trusts. On a plain-IP setup, control re-authentication falls back to a
   per-device PIN, checked by the service with rate limiting and stored only
   as a slow salted hash.

The initial recommendation is that view-only pairing may use the one-time
code plus the device cookie, while control pairing requires a local approval
and a passkey or equivalent re-authentication. The user can revoke one device
without rotating all others. A “revoke all devices” action remains available
locally and to an already authenticated control device.

The admin TLS certificate and private key are generated per host and stored
under an administrator/service-only directory in `%ProgramData%\Packstring`.
The exact ACL should follow `secureDataDir` and `protectGatewayFile` in
`internal/service/acl_windows.go`: SYSTEM, Administrators, and the service
account as needed; no normal-user inherited read access to service secrets.
The service account is still `NT SERVICE\PackstringLlamaSwap`, with the reduced
privileges enforced by `requirePrivileges`; adding an HTTP listener must not
turn it into LocalSystem or grant it `SeImpersonatePrivilege`.

### Network boundary and browser protections

- The admin listener is a separate port from the inference gateway and from
  llama-swap's loopback port. It defaults to loopback. A local pairing window
  binds the selected private IPv4 interface for the pairing endpoint only; the
  full admin API is served there only after the first device is paired and
  the local user enables it.
- If a firewall rule is needed, it is a separate, narrow private-profile,
  local-subnet rule. `internal/firewall.AddArgs` is the model: private profile,
  TCP only, and `remoteip=localsubnet`. Adding/removing it is local/UAC-only.
  There is no public profile or “all networks” default.
- TLS is mandatory after the listener is enabled. There is no HTTP fallback,
  and the server refuses protocol downgrades below its minimum API version.
- The web UI is same-origin with the admin API and uses a strict Content
  Security Policy, no dynamic script injection, escaped log text, and no
  secret in a URL, `localStorage`, or referrer. Mutating requests require a
  CSRF token plus `Origin`/`Referer` and Fetch Metadata checks.
- Every response is bounded. Logs, history, and audit records paginate with
  cursors. Error responses do not echo commands, environment variables,
  secrets, or arbitrary filesystem input.

### Authorisation, audit, and abuse controls

There are two scopes: `view` and `control`. View can read status, bounded
logs, model/GPU state, gateway metadata, and audit records permitted to that
device. Control can perform the listed model, lifecycle, and key actions. It
cannot install software, alter paths, edit raw config, or change Windows
firewall state.

Every remote request is audited before and after execution with device ID,
scope, source IP, timestamp, request ID, API version, action, target, result,
and error class. Never record inference keys, admin credentials, pairing
codes, request bodies, or full command lines. The service owns a durable
append-only admin journal in its protected data directory; the desktop app
may import it alongside the existing `LogService` service journal.

Apply limits per source IP and device: connection/read timeouts, concurrent
request limits, login and pairing backoff, bounded log responses, and stricter
limits for key creation and failed authentication. Use an operation ID for
mutating requests so a client retry cannot start two restarts or rotate a key
twice. A stale or revoked session returns an unambiguous authentication error
without revealing whether a device ID exists.

### Threat model and residual risk

| Threat | Required response |
|---|---|
| Another LAN device scans or attacks the host | Private binding/firewall, TLS, pairing, rate limits, no unauthenticated metadata |
| A phone is stolen | Short sessions, passkey (or device PIN on plain-IP setups) for control, device-specific revocation, local “revoke all” |
| A paired client is compromised | Treat its scope as compromised; revoke that device; audit makes actions visible; do not give it arbitrary command/config access |
| CSRF or XSS in the browser | SameSite cookies, CSRF/Origin checks, strict CSP, escaped logs, no token in storage/URL |
| Replay of a pairing code or mutation | TLS, single-use expiring code, nonce/request ID, idempotency, rotating refresh tokens |
| TLS/API downgrade or rogue service | Pinned fingerprint at pairing, minimum API version, protected service executable/state, re-pair on certificate replacement |
| Malicious or modified config/model files | Keep the virtual-account service and existing file grants; remote API accepts model IDs only and cannot choose an executable |
| Inference key theft | Separate ports, credential stores, salted verifiers in service mode, one-time display, independent revocation |

The residual risk is that a user who grants `control` to a compromised client
can stop inference, unload models, or revoke keys. That is why control is an
explicit pairing choice, dangerous actions require confirmation, and the
remote API remains intentionally narrower than the local Config page.

## 5. Consistency with issue #25

Issue #25 should use this same host identity, pairing, certificate, device
credential, scope, and API version. A primary Packstring instance is then
just another client of the host admin API, with a host record containing:

- stable host ID and display name;
- pinned admin certificate fingerprint;
- per-device credential reference, scope, capabilities, and last contact;
- last known status and an explicit disconnected/stale state.

The primary app must not reuse a host's inference API key as its management
credential. The same pairing operation can add a host to either a browser or
the primary desktop app; the host sees both as separate revocable devices.
The `/admin/api/v1` contract should be designed before #25 invents a second
host-control protocol. Host discovery, if added later, must be opt-in and
must not replace certificate verification.

## 6. UI sketch

Every remote page has a persistent banner such as “REMOTE · Office GPU host
· 192.168.1.20 · control · certificate fingerprint …”. The local Packstring
desktop title and the browser tab title should also include the host name, so
an operator cannot mistake a remote action for the local machine.

Remote pages:

- **Overview:** service/llama-swap state, uptime/PID, restore state, gateway
  state, GPU cards, VRAM, and a compact recent audit list.
- **Models / lanes:** one card per GPU lane plus split models, state and load
  progress, Load/Unload actions, and a read-only placement explanation.
- **Logs:** searchable/paginated logs with a pause button; log lines are text,
  never interpreted as markup.
- **Inference keys:** labels, last four, status, last use, Create, Revoke,
  and Rotate. The one-time plaintext display has copy-and-dismiss controls
  and a warning that it cannot be recovered.
- **Security:** paired devices, scopes, certificate fingerprint, pairing,
  revoke, and audit log. Firewall/listener changes link to local instructions
  rather than offering a remote elevation button.

On a phone, navigation becomes a bottom bar or compact menu, cards stack
vertically, and logs use a filter drawer. A dangerous confirmation is a
separate modal containing the host banner, exact target, current busy models,
and the consequence (for example “stop llama-swap: 2 models and 1 active
request will be interrupted”). For stop/restart and busy unloads, require a
second confirmation such as typing the model/host name. The server repeats
the safety check at execution time; the browser confirmation is not the
authorisation boundary.

## 7. Phased plan

Each phase is intended to be independently shippable and issue-sized.

1. **Contract and service seam.** Define the `/admin/api/v1` schemas,
   capability response, redaction rules, operation IDs, and an internal
   service adapter over today’s supervisor/log/model methods. Done when a
   loopback-only test server returns status, capabilities, and bounded logs
   without exposing llama-swap management routes.
2. **Read-only authenticated endpoint.** Add TLS, local pairing, view-only
   device records, certificate fingerprinting, rate limits, and audit events.
   Done when a paired browser can view status and logs over HTTPS and an
   unpaired LAN client receives no useful data.
3. **Responsive read-only web UI.** Serve a minimal admin shell from the
   service and add the remote host banner, overview, models, GPUs, and logs.
   Done when it works on a phone and no Wails-only binding is needed.
4. **Model control.** Add validated model inventory, load/unload previews,
   busy checks, confirmations, idempotency, and audit records. Done when a
   paired control device can load/unload a configured model without any
   arbitrary URL, command, or path reaching the service.
5. **Lifecycle control.** Add start/stop/restart with strong confirmation,
   concurrency handling, and recovery-state display. Done when each action is
   auditable, retry-safe, and its interruption warning matches actual state.
6. **Inference-key management.** Choose the service-mode canonical store,
   migrate existing verifiers safely, add create/revoke/rotate, and keep
   plaintext one-time. Done when revocation takes effect before success is
   reported and neither admin nor inference credentials cross boundaries.
7. **Desktop remote-host client.** Add a transport adapter and host list for
   the Wails app, using the same API and device credentials. Done when the
   desktop client and browser show the same host state and revoking one device
   does not revoke unrelated devices.
8. **Hardening and #25 integration.** Run LAN threat tests, browser security
   tests, restart/reconnect tests, certificate-rotation tests, and multi-host
   acceptance tests. Done when the release gates cover private binding,
   downgrade rejection, audit completeness, and service low-privilege
   operation.

## 8. Open questions for the user

1. Should control pairing require a passkey from the first release, or should
   the local one-time code plus an explicit local scope approval be sufficient
   initially?
2. Is the proposed default acceptable: loopback-only until local approval,
   then one selected private IPv4 address, with a private/local-subnet
   firewall rule only after local UAC approval? What admin port should be the
   default?
3. Should service mode make the service the canonical owner of inference-key
   metadata/verifiers, with the GUI becoming a client, or should remote key
   management wait until that ownership migration is implemented?
4. Should a control device be allowed to view request-history summaries, or
   should history remain local even for control users? The proposal keeps
   bodies/captures local and disabled.
5. Is raw config editing permanently local-only, or should a later issue add a
   reviewed remote snapshot/preview/rollback workflow without arbitrary file
   access?
6. For #25, should the primary desktop app receive the same `view`/`control`
   choice as a browser, or should a trusted primary app get a distinct scope?

## Recommendation summary

Build both a responsive service-hosted web UI and a later desktop remote-host
client over one new, versioned HTTPS admin API. Pair devices locally with a
one-time code and pinned host certificate; keep admin credentials completely
separate from inference keys; use view/control scopes, passkeys for control,
protected service-only secret files, private-network binding, strict browser
protections, rate limits, and an audit record for every remote action. Keep
service installation, paths, arbitrary config/commands, and firewall changes
local-only, and reuse the same host identity and pairing model for #25.

The decisions most in need of user approval are passkey timing, listener and
firewall defaults, service-mode key-store ownership, remote history scope, the
future config-preview boundary, and #25's primary-client authorisation scope.
