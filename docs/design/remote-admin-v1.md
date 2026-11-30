# Remote model control: first cut (#30)

Status: implemented for the Linux agent (`packstring-agent`). This is phase 4
("Model control") of [remote-admin.md](remote-admin.md), narrowed to what the
desktop needs to load, unload and swap models on a paired host. Everything
else in that proposal (service lifecycle, inference keys, web UI, config
editing) stays out.

## Allowed actions

One endpoint, `POST /admin/api/v1/actions`, with a small JSON body:

| `action` | Fields | Effect on llama-swap |
|---|---|---|
| `load` | `model` | `GET /upstream/{model}/health`, which makes llama-swap start it (and evict whatever its groups say must go) |
| `unload` | `model` | `POST /api/models/unload/{model}` |
| `swap` | `model`, `from` | unload `from`, then load `model` |

Every request also carries a client `requestId` (1–64 characters,
`[A-Za-z0-9._-]`), echoed in the response and the audit record.

Rules the agent enforces on every request, whatever the client shows:

- `model` and `from` must be IDs in the agent's own `config.yaml` *right now*
  (re-read per request). There is no field for a URL, path, command, or
  arbitrary llama-swap route.
- The body is at most 4 KiB, must be `application/json`, and unknown fields
  are refused.
- One action at a time per agent. A second concurrent request gets `409`.
- `load` returns `202` as soon as llama-swap accepted the request; the model
  then shows as `loading`, then `ready` or `failed`, in the normal snapshots,
  as the local Lanes page does. A load of a model that is already loading is
  a no-op `202`.

Not in this cut: start/stop/restart of llama-swap itself, inference keys,
config editing (the agent can't write `~/llama-swap/config.yaml` anyway; see
the sandbox below), and moving models between GPUs.

## Authorisation

The existing mTLS pairing is the identity; the device record's **scope** is
the authorisation. `adminapi` already had `view` and `control` scopes, with
`control` refused everywhere. Now:

- Pairing (`packstring-agent enroll`, `--admin-enroll-ssh`) still issues
  `view` only. Pairing never grants control.
- Control is a separate, host-local step:
  `packstring-agent grant <device-id> control` (or `view` to take it back),
  over the agent's control socket. That socket only admits root, the agent's
  user, and members of the `packstring-agent` group, the same trust that
  pairing uses. `packstring-agent devices` lists IDs and scopes.
- `view` and `control` devices can both read snapshots. Only `control` can
  call `/actions`; a `view` device gets `403` and the attempt is audited.
- Revocation still beats everything: a revoked device gets `403` on every
  route.
- `GET /admin/api/v1/session` tells the client its own device ID, label and
  scope, so the desktop can show "read-only" or "control" and only offer
  buttons that will work. The agent repeats the check per request; the UI is
  not the boundary.
- Agents from before this change refuse a `control` device outright
  (`ErrInvalidScope`), so a downgrade fails closed.
- The Windows service's admin API has no controller, so `/actions` answers
  `501` there.

The desktop sends actions from the host view's lane cards, or from the CLI:
`packstring.exe --admin-action --host <ssh-host> --action swap --model B --from A`
(add `--url https://127.0.0.1:<port>` to go through an SSH tunnel you opened).

Confirmation: the desktop asks for a second click before `unload` and `swap`
(they cut off any request in progress). `load` needs none, as locally.

## Audit

Every `/actions` request that passed mTLS is audited, including refused ones
(`403` scope, `400` validation, `409` busy):

- one JSON line in `<stateDir>/audit.jsonl` (mode 0600, rotated to
  `audit.jsonl.1` at 4 MiB): time, device ID and label, scope, request ID,
  action, model, from, result (`accepted`, `ok`, `refused`, `failed`) and the
  error text;
- one line in the agent's normal log store, so it also appears in the
  desktop's Recent logs for that host.

Background completions (a load becoming ready or failing, a swap rollback)
get their own audit lines with the same request ID. Request bodies are never
logged beyond these fields; there are no secrets in them.

## How the agent changes llama-swap

Through llama-swap's HTTP API at `llamaSwapURL`, exactly the calls the local
`LanesService.Load` and `Unload` make. The agent never edits `config.yaml`
and never restarts llama-swap.

## systemd sandbox

Nothing in the unit needs to change:

- `RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6` already allows the HTTP
  calls to llama-swap (192.168.50.40:8080 on GPU-Host, which the
  firewall allows from the host itself).
- `ProtectHome=read-only` keeps `config.yaml` read-only to the agent, which
  is what we want: it reads model IDs from it and never writes it.
- `StateDirectory=` (`/var/lib/packstring-agent`) is writable, so the audit
  file lives there.

The unit's description changes from "read-only host agent" to "host agent".

## Failure and rollback

- llama-swap down or answering an error: the action fails with `502` and the
  llama-swap status/body text (trimmed), audited as `failed`. Nothing to undo.
- `unload` failing: reported, nothing to undo.
- `load` failing after `202` (the model process exits, health never comes
  up): the model shows as `failed` in Models/Lanes with the error, and the
  failure is audited and logged. A later `load` or `unload` clears it.
- `swap`: if unloading `from` fails, the load isn't attempted (`502`). If the
  load of `model` fails afterwards, the agent reloads `from` once, best
  effort, and audits the rollback and its result. It does not retry further.
- The desktop's tunnel dropping mid-request: the action may or may not have
  reached the agent. Load and unload are idempotent, so the user can repeat
  it; the next snapshot shows the real state.

## Testing

- `adminapi`: scope checks (view refused, control allowed, revoked refused),
  validation (unknown model, bad request ID, unknown fields, oversize body,
  wrong method/content type), busy `409`, `501` without a controller, audit
  records for every outcome, and the session endpoint. Over real mTLS too.
- Device store: `SetScope`, persistence, and an old-scope-only store still
  loading.
- The llama-swap controller against an `httptest` llama-swap: load, unload,
  swap, and swap rollback.
- Desktop: `RemoteHostsService.Act` through the same tunnel/session code,
  against a real mTLS agent.
