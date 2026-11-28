# Multi-host Packstring

**Status: proposed design for issue #25; not approved for implementation**

This document describes how one Packstring desktop could manage Desk-PC and
other inference hosts, including GPU-Host. It is deliberately a
design document: no code or wire contract is being changed by this issue.

The design fits the current boundaries in [MVP-SPEC.md](../MVP-SPEC.md) and
the Stage 4 position in [ROADMAP.md](../ROADMAP.md). In particular, llama-swap
remains the inference engine and source of truth for a host, and the existing
LAN gateway remains inference-only.

## 1. What the user can do

A user with Desk-PC and GPU-Host configured should be able to:

- See both hosts in one window, with host health, last contact time, and a
  clear offline or permission-error state.
- See each host's GPUs, free VRAM, telemetry where available, lanes, loaded
  models, model state, and load failures.
- Open one model list that says which host owns each model and which endpoint
  an API client should use.
- Load or unload a model on a selected host, with the same preview and warning
  rules as a local operation.
- Use a single optional federation endpoint for clients that need one model
  catalog, with each model mapped to exactly one host at a time.
- Keep local failures local: losing GPU-Host must not stop the
  models on Desk-PC, and a GUI disconnect must not stop either host.

For the known setup, Desk-PC is Windows 11 with an RX 7900 XTX, an RTX 4070 Ti
SUPER, and an AMD iGPU. GPU-Host is a Linux server reachable over
SSH, but its GPU inventory is intentionally unknown here. The protocol must
therefore report capabilities and observations instead of assuming NVIDIA,
AMD, Windows, DXGI, or a particular llama.cpp backend.

The first version is not:

- cross-host tensor or pipeline parallelism;
- an automatic model-file synchronizer or remote model downloader;
- a public-cloud, NAT-traversing, or Internet-facing control plane;
- a remote arbitrary YAML editor, binary installer, driver manager, or shell;
- a replacement scheduler, benchmark system, chat UI, or request-history
  database;
- a promise that every Linux vendor exposes the same temperature, power, or
  process-level VRAM data as Windows.

Remote administration UI is tracked separately by #30. This document defines
the shared authentication and authorization foundation that #30 must use.

## 2. Recommended architecture

### Recommendation: one headless Packstring agent per host, with an optional
federation role

Each host owns its own llama-swap, llama-server processes, configuration,
models, GPU observations, logs, and inference gateway. The desktop is a client
of several agents; it is not the owner of their processes.

```
                         Packstring desktop (Desk-PC or another PC)
                    ┌───────────────────────────────────────────┐
                    │ host registry · aggregate UI · credentials │
                    └───────────────┬───────────────────────────┘
                                    │ authenticated admin/status API
                       ┌────────────┴─────────────┐
                       │                           │
       Desk-PC          ▼                           ▼       GPU-Host
  ┌──────────────┐  Packstring agent          Packstring agent  ┌──────────────┐
  │ Windows svc  │── owns llama-swap          owns llama-swap ──│ Linux daemon │
  │ GPUs/builds  │  and local gateway          and local gateway │ GPUs/builds  │
  └──────┬───────┘                                             └──────┬───────┘
         │ inference-only /v1/*                                      │ inference-only /v1/*
         ▼                                                           ▼
       clients                                                     clients

       Optional later: a designated agent exposes a federation inference
       gateway. It routes a request to one downstream agent; it is not a
       second llama-swap and it is not the admin authority for that host.
```

The agent should be a shared Go core with platform adapters, not a Wails
window. On Windows the existing `PackstringLlamaSwap` service is the natural
host process. On Linux, a standalone `packstring-agent` run by systemd is the
smallest useful target. It needs to:

- start, stop, supervise, and health-check llama-swap;
- expose the host's configured model and placement view;
- run `llama-server --list-devices` for configured builds and report the raw
  result plus any mapping confidence;
- launch each configured backend with its required runtime environment (for
  example the HIP SDK path needed by an official ROCm build, as the current
  backend registry does on Windows ([internal/library/backends.go](../../internal/library/backends.go#L150-L175)));
- sample the platform's available GPU data, returning `available: false`
  rather than inventing a value;
- own the local inference gateway and its secrets;
- persist bounded logs and enough state to explain restarts;
- read absolute paths from its host configuration, with file permissions that
  prevent other users changing the agent's executable or secrets.

The Linux agent should not require a desktop session. It should support a
first-run setup over SSH or a local console, use systemd for startup and
restart, and default all listeners to loopback until the owner explicitly
enables a private-network address. GPU discovery is a capability: a server
with unknown or no supported telemetry is still a valid host if llama-swap
can run.

### Alternatives considered

**A. One Packstring agent per host; one GUI talks to several agents —
recommended.** Ownership is clear, failure domains are small, and a Linux
host can use the same API without pretending to be a Windows GUI. It also
matches the current service split: the service already owns llama-swap,
restores models, captures logs, and owns the gateway.

**B. A primary Packstring proxies directly to other hosts' llama-swap.** This
would avoid installing an agent on GPU-Host, but it would make the
primary responsible for remote process state, credentials, model identity,
health interpretation, and all compatibility differences in llama-swap's
management API. It would also recreate the management surface that the
current LAN gateway intentionally hides. It is rejected as the foundation.

**C. A new central scheduler/control plane.** This could eventually provide
strong global scheduling, but it creates another source of truth for models,
logs, and routing before the basic host contract is proven. It is deferred;
the first design composes per-host llama-swap and adds only the minimum
federation layer needed for a unified inference endpoint.

## 3. Agent network API

The existing LAN gateway must stay unchanged in purpose. It currently
allowlists only `POST /v1/chat/completions`, `POST /v1/completions`,
`POST /v1/embeddings`, and `GET /v1/models`, checks bearer keys, strips the
authorization header, and never exposes llama-swap's management API
([internal/langateway/gateway.go](../../internal/langateway/gateway.go#L233-L280)).
The new API is a separate HTTPS admin/status listener and namespace, not extra
routes added to that gateway.

### Read-only API, first

Use a versioned prefix such as `/api/v1/agent/`. Every response includes
`hostId`, `agentVersion`, `observedAt`, and a monotonically increasing
`snapshotGeneration` where useful. The initial read-only surface is:

| Endpoint | Purpose |
|---|---|
| `GET /api/v1/agent/info` | Stable host ID, display name, OS/agent versions, capabilities, API compatibility range. |
| `GET /api/v1/agent/health` | Agent reachability, llama-swap state, gateway state, and last error; these are separate states. |
| `GET /api/v1/agent/gpus` | Static GPU identity plus live samples and `available` flags. |
| `GET /api/v1/agent/lanes` | Host-local lanes, placement, loaded model state, fit/telemetry notes, and mapping confidence. |
| `GET /api/v1/agent/models` | Host-local model catalog, aliases, readiness, and the host-local inference base URL. |
| `GET /api/v1/agent/logs` | Bounded, redacted operational logs; no request bodies or secrets. |
| `GET /api/v1/agent/events` | Optional later SSE stream for status changes; polling is sufficient for the first slice. |

The status contract should model the current code rather than flattening it.
`SupervisorService.Info` distinguishes service/llama-swap state, while
`LanesService.Get` combines config, mapped devices, running models, load
errors, and diagnoses ([supervisorservice.go](../../supervisorservice.go#L151-L190),
[lanesservice.go](../../lanesservice.go#L132-L226)). A disconnected agent,
an agent whose service is stopped, and a host with a failed model must be
different UI states.

### Control API, after pairing and authorization

Control actions should be narrow and model-oriented:

- `POST /api/v1/agent/models/{id}/load`
- `POST /api/v1/agent/models/{id}/unload`
- `POST /api/v1/agent/supervisor/restart`
- later, reviewed config operations from #30, with preview, diff, and an
  explicit commit step.

No endpoint accepts an arbitrary executable path, environment, command line,
shell command, or raw llama-swap management request. A load/unload request
contains a host-local model ID, a client request ID, and an idempotency key;
the agent validates that the model exists in its own config. A control response
reports the operation ID and current state, not merely “HTTP 200”.

The current named-pipe actions are useful domain operations: start, stop,
restart, status, logs, reload, gateway, and list-devices
([internal/service/protocol.go](../../internal/service/protocol.go#L20-L100)).
They should not be sent over the network unchanged. The pipe is protected by
Windows ACLs and its `reload` path has service-specific assumptions. Instead,
extract shared typed command/result definitions and map two transports to
them:

- the existing additive named-pipe protocol remains compatible;
- the network adapter adds HTTPS, mTLS identity, role checks, request
  deadlines, audit fields, and stricter input validation.

`ProtocolVersion` remains the pipe protocol version. The network API has its
own URL version and capability negotiation. Unknown optional fields are
ignored; unknown required capabilities fail closed. The agent advertises a
minimum compatible client version and the GUI refuses unsafe downgrade or
write operations when the ranges do not overlap.

## 4. Security model

This is the highest-risk part of the design. The current named pipe is safe
because its ACL allows only the installing user and Administrators, rejects
remote pipe clients, and uses a first-instance check to resist pipe squatting
([internal/service/pipe_windows.go](../../internal/service/pipe_windows.go#L226-L262)).
That property does not transfer to a TCP listener.

### Pairing and authentication

Recommend one-time pairing followed by mutual TLS:

1. A new agent binds only to loopback. To pair, the user opens a short pairing
   window locally (or with a setup command over SSH): the host shows a
   short-lived pairing code and its certificate fingerprint and, for that
   window only, also listens on the selected private interface, serving
   nothing but the enrollment endpoint. A headless host can instead be paired
   through an SSH port forward to its loopback listener, with no LAN exposure
   at all.
2. The GUI creates a controller key pair and opens a temporary enrollment
   request using the code. The code is single-use, expires quickly, and is
   invalid after a successful enrollment or three failed attempts.
3. The agent issues a client certificate for that controller and records its
   fingerprint, role, creation time, and last use. The GUI pins the agent
   certificate or a small host CA fingerprint; later connections require
   mTLS and the pinned identity.
4. The pairing window closes. Only then may the owner enable the agent's
   full private-network listener and firewall rule.

The same mTLS/controller mechanism must be used by #30's remote
administration UI. There must not be a second “remote admin key” feature that
creates an incompatible trust store. Pairing is an enrollment ceremony, not a
long-lived password sent on every request.

### Authorization and secret separation

Use separate credentials and policy domains:

- **Inference credentials** are the existing 256-bit Packstring bearer keys.
  Packstring keeps their key material outside ordinary settings in a
  DPAPI-protected file; the service receives salted HMAC verifiers, labels,
  and last-four metadata
  ([lanservice.go](../../lanservice.go#L120-L151),
  [internal/langateway/gateway.go](../../internal/langateway/gateway.go#L25-L80)).
  They authorize only inference routes.
- **Admin credentials** are controller certificates, never bearer inference
  keys. The certificate role grants read-only status or control actions. A
  read-only controller cannot load, unload, restart, change gateway settings,
  or change pairings.
- **Federation credentials**, if enabled, are held by the federation agent and
  are scoped to the downstream host. They are not returned to the desktop or
  forwarded to llama-swap clients.

On Windows, protect controller private keys, host private keys, and any
downstream credentials with DPAPI and store service-owned copies in the same
administrator/service-protected area used for service state. This preserves
the current choice of the restricted virtual service account rather than
LocalSystem ([internal/service/service_windows.go](../../internal/service/service_windows.go#L30-L57)).
The existing secret abstraction uses DPAPI, purpose binding, atomic writes,
and restrictive file modes ([internal/secret/secret.go](../../internal/secret/secret.go#L15-L68)).
On Linux, store them in root-owned or agent-user-owned directories with
`0700` directories and `0600` files; a system service should use a dedicated
service account and an administrator-only enrollment command. Do not put
private keys or inference secrets in the model config or ordinary settings
JSON.

### Rotation, revocation, and network policy

- The UI lists paired controllers by name, fingerprint, role, created time,
  and last use. Revocation immediately removes the certificate serial from
  the agent trust store.
- Provide separate “rotate host identity” and “revoke controller” actions.
  Rotation requires the user to confirm the new fingerprint; it must not
  silently trust a new certificate after DNS or IP changes.
- Pairing codes, host certificates, controller certificates, and inference
  keys have independent lifetimes and revocation paths.
- Bind the admin listener only to explicitly selected private interfaces
  (RFC1918 and, when supported, private IPv6/VPN ranges). Default to
  loopback. Do not listen on public interfaces, use UPnP, or rely on a
  router's “trusted LAN” label.
- On Windows, add a firewall rule for the Private profile and selected local
  subnet only, following the existing gateway's explicit firewall flow. On
  Linux, document a firewalld/nftables rule and leave the port closed until
  pairing is complete. A firewall rule is defense in depth, not
  authentication.
- Audit successful and failed pairing, authorization, control, and revocation
  events without recording keys, private keys, prompts, or response bodies.

### Threats and failure behavior

- **Another LAN device:** cannot pair without the local/SSH ceremony, cannot
  authenticate without a trusted client certificate, and cannot use an
  inference key it does not possess. TLS prevents sniffing and tampering.
- **A compromised client PC:** should be treated as an admin compromise if it
  holds a controller private key. The agent must support rapid revocation;
  limiting the controller to read-only is the mitigation, not a claim that
  the host remains safe after a full GUI compromise.
- **Replay:** TLS protects the channel; mutating requests also carry a unique
  request/idempotency key and the agent rejects stale duplicates. Never make a
  control operation depend on an unauthenticated timestamp alone.
- **Downgrade or mixed versions:** require HTTPS and mTLS for all network API
  versions, negotiate capabilities before controls, and fail closed if the
  client and agent cannot agree on a safe version. Do not fall back to the
  inference bearer key or unauthenticated HTTP.
- **Host or link down:** return stale data marked with its observation time;
  never present it as live and never issue a control action to another host by
  accident.

## 5. Inference routing across hosts

There are two useful meanings of “combined model list”:

1. The desktop aggregates `GET /api/v1/agent/models` from every paired host.
   This is safe and should ship first.
2. An optional federation gateway exposes one inference base URL. Its
   `GET /v1/models` is the union of the configured host catalogs, and each
   record includes extension fields such as `packstring_host_id`,
   `packstring_host_name`, and `packstring_status`. The gateway maps a stable
   external model ID to `(host ID, host-local model ID)` and forwards only the
   permitted inference routes.

Model IDs must be host-qualified in the federated catalog, for example
`desk-pc/qwen-coder` and `gpu-host/nomic-embed`, even if the
host-local llama-swap IDs are both `qwen-coder`. Direct host endpoints may
continue to use the local ID. Aliases are explicit entries, never fuzzy
matches.

The federation gateway should not be part of the first read-only slice. When
it exists, it must have these rules:

- A request is routed only by the exact catalog entry selected by the model
  ID. It must never try a different host merely because the first host is
  down.
- A down or stale host is shown in the admin catalog as unavailable. The
  standard inference list may omit unavailable models for compatibility with
  ordinary clients, while the extended catalog explains why.
- A known model on a down host returns `503` with a `Retry-After` header and an
  OpenAI-style JSON error body (`{"error": {"message": ..., "type": ...,
  "code": ...}}`), since many clients fail on plain-text errors. It does not
  silently load a similarly named model elsewhere.
- Each downstream hop uses the federation agent's scoped mTLS identity or
  host-local inference credential. The end-user inference key is not an admin
  credential and is not accepted by the downstream admin API.
- Request bodies are streamed where possible, bounded like the current
  gateway, and excluded from logs by default. Request history keeps host ID,
  model, key label, and timing; it does not duplicate the full body.

Per-key scheduling from #28 must be applied at one clearly identified layer.
The initial safe rule is that a key is assigned a host/model policy by the
federation gateway, while each host's llama-swap continues to schedule its
own local work. Do not let both layers independently fail over or load models.
When #28 is designed, it should define whether policy follows the key or the
host, what happens when the preferred host is unavailable, and how queue
capacity is reported. Until then, direct host endpoints and the aggregated
GUI catalog avoid pretending that global scheduling already exists.

## 6. UI sketch

The current lanes page refreshes the local view and GPU samples every two
seconds, shows one lane per GPU, shows split models separately, and requires a
preview before placement changes ([frontend/src/LanesPage.svelte](../../frontend/src/LanesPage.svelte#L27-L49),
[frontend/src/LanesPage.svelte](../../frontend/src/LanesPage.svelte#L656-L760)).
Keep that interaction model, but add host context:

```
Hosts  [All ▾]   ● Desk-PC healthy       ● GPU-Host healthy

All hosts
┌─ Desk-PC · Windows 11 · last seen now ─────────────────────────────────────┐
│ RX 7900 XTX       RTX 4070 Ti SUPER       Split across Desk-PC GPUs         │
│ 24 GiB · 8 GiB free  16 GiB · 11 GiB free  qwen-72b · ready                │
│ qwen-chat · ready  qwen-coder · stopped                                    │
└───────────────────────────────────────────────────────────────────────────┘
┌─ GPU-Host · Linux · last seen 4 s ago ──────────────────────────┐
│ GPU information reported by agent; unavailable sensors are shown as “—”   │
│ coder-large · loading       embed · ready                                  │
└───────────────────────────────────────────────────────────────────────────┘
```

The host switcher is useful for focused work; “All” is the default for health
and inventory. Model cards show host name, host-local ID, state, endpoint,
and last observation. Load/unload buttons always name the target host and
show a host-specific confirmation. Dragging between hosts is disabled in the
first version: that would be migration, not a placement edit. GPU lanes and
device identities remain host-scoped; the current name/UUID/PCI matching
rules must never compare a GPU on one host with a GPU on another
([internal/gpu/gpu.go](../../internal/gpu/gpu.go#L34-L65)).

## 7. Phased plan

Each phase is intended to be an independently reviewable GitHub issue.

1. **Host contract and shared core.** Define host IDs, snapshots, capability
   negotiation, error/staleness semantics, and a headless agent boundary.
   *Done when a local agent can report its contract without the Wails UI and
   contract tests cover unknown capabilities and stale snapshots.*
2. **Windows read-only agent API.** Add the authenticated read-only API to the
   existing service, without remote controls or changes to the inference
   gateway. *Done when a local test client can read Desk-PC health, GPUs, lanes,
   models, and redacted logs while the named pipe remains compatible.*
3. **Linux read-only agent.** Package the headless agent for Project-
   Coordinator with systemd setup, SSH/local pairing, capability-based GPU
   reporting, and loopback-by-default networking. *Done when the real Linux
   host can be paired and reports its llama-swap health and whatever GPU data
   it actually supports.*
4. **Multi-host desktop inventory.** Add the host registry, mTLS credential
   storage, host switcher, all-host health, grouped lanes, and combined model
   catalog. *Done when one GUI shows Desk-PC and GPU-Host and marks
   an unplugged or stopped host accurately.*
5. **Remote control actions.** Add role checks, audit events, idempotency,
   load/unload, and restart with the same preview/confirmation behavior as
   local controls. *Done when a read-only controller is rejected and an
   authorized controller can load/unload a selected host-local model without
   affecting another host.*
6. **Shared remote administration foundation (#30).** Add controller listing,
   revoke/rotate, host identity rotation, and the agreed admin UI. *Done when
   #30 and #25 use one pairing, certificate, role, and revocation store.*
7. **Federated inference catalog and gateway.** Implement exact host-qualified
   IDs, combined `/v1/models`, direct routing, unavailable-host behavior, and
   scoped downstream credentials. *Done when an OpenAI client can list and
   call models on both hosts through one optional endpoint and receives a
   predictable `503` when an owner is down.*
8. **Agent-aware scheduling (#28).** Add per-key policies only after routing
   and failure semantics are measured. *Done when one documented scheduler
   owns cross-host decisions and local llama-swap owns local decisions, with
   no duplicate failover or request loops.*

## 8. Open questions for the user

1. Should the Linux deliverable be the same `packstring-agent` binary with a
   systemd unit, or a distro-specific package first? Which Linux distributions
   are in scope?
2. Is the first intended operator a single trusted owner, or should pairing
   and roles support multiple household/team administrators immediately?
3. Must the first usable release provide one federated inference URL, or is a
   combined GUI catalog plus clearly displayed per-host URLs enough until
   #28's scheduling policy exists?
4. Where should the federation gateway live when it is enabled: Desk-PC,
   GPU-Host, or any designated agent? What should happen if that
   gateway is down while direct host gateways are healthy?
5. Are model files and llama.cpp builds installed out of band over SSH, or is
   remote download/synchronization a future Packstring feature?
6. What private-network scope is acceptable: home/office IPv4 only, private
   IPv6, or a VPN interface? Should remote administration ever be enabled on
   a metered or untrusted Wi-Fi network?
7. Should unavailable models remain in the standard federated `/v1/models`
   response with an extension status, or be omitted for maximum client
   compatibility?
8. What retention and privacy rules should apply when one desktop aggregates
   logs and request history from several hosts? The current history is
   body-free by default and should remain so.

## Recommendation summary

Use one headless Packstring agent per host. Keep the existing LAN gateway
inference-only, add a separate versioned HTTPS admin/status API, and pair it
with a one-time local/SSH code followed by pinned mutual TLS. Keep admin
controller certificates separate from inference bearer keys. Start with
read-only status for GPU-Host, then add multi-host UI and narrowly
authorized controls. Add a designated-agent federation gateway only after the
host contract is proven; route exact host-qualified model IDs and do not
silently fail over.

The decisions needed before implementation are the Linux packaging target,
single-user versus multi-admin pairing, whether a unified inference URL is
required in the first usable release, where that gateway lives, the model/file
provisioning boundary, private-network policy, unavailable-model semantics,
and cross-host history retention.
