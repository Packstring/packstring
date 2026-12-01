# Design documents

- [multi-host.md](multi-host.md): managing several inference hosts from one Packstring (#25).
- [remote-admin.md](remote-admin.md): administering a host from another PC or a phone (#30).
- [ui.md](ui.md): the desktop UI's design tokens, shared components and navigation.

The first two are approved for implementation, with the decisions and the shared mechanism below.

## Where the two disagree

Each document says #25 and #30 must share one pairing, credential and API
mechanism, but they were written in parallel and propose different ones:

| | multi-host.md (#25) | remote-admin.md (#30) |
|---|---|---|
| API prefix | `/api/v1/agent/...` | `/admin/api/v1/...` |
| Client identity | Client certificates issued at pairing (mutual TLS) | A random per-device credential stored as a salted HMAC verifier; browser cookie sessions; passkeys for control |
| Roles | read-only / control | `view` / `control` |

Adopted resolution (confirmed 2026-11-28):

- **One API, one prefix:** `/admin/api/v1`, served by the host agent (the
  Windows service, or `packstring-agent` on Linux). #25's read-only endpoints
  become `/admin/api/v1/info`, `/admin/api/v1/health`, `/admin/api/v1/gpus`,
  `/admin/api/v1/lanes`, `/admin/api/v1/models` and `/admin/api/v1/logs`.
- **Pairing window:** both designs keep the admin listener on loopback until
  pairing, which a remote client can't reach. Instead, the local user opens a
  short pairing window (about ten minutes) during which the agent also listens
  on the selected private interface and serves only the enrollment endpoint.
  For a headless Linux host the same can be done over SSH port forwarding.
- **One device store with two credential kinds:** every paired client is a
  device record with a label, scope (`view` or `control`), created and last-used
  times, and a revoked flag. A browser authenticates with #30's cookie session
  (browsers can't practically use client certificates); a Packstring desktop or
  a federating agent authenticates with a client certificate pinned at pairing,
  as in #25. Both are created by the same one-time pairing code and revoked from
  the same list.
- **The host certificate** is pinned by every client at pairing in both designs;
  that part already agrees.

## Decisions (2026-11-28)

The owner's answers to the open questions in both documents. Where a
document's text disagrees with these, these win.

### multi-host.md (#25)

1. **Linux packaging:** the same `packstring-agent` binary with a systemd
   unit, installed by a script. No distro package first.
2. **Operators:** a single trusted owner. No multi-admin roles for now.
3. **Inference URL:** the first usable release shows a combined model catalog
   in the GUI with each host's own URL. A federated `/v1` endpoint comes later,
   after #28's scheduling policy.
4. **Federation gateway:** any agent the owner designates (Desk-PC to start). If
   it's down, clients use the direct per-host URLs; there is no silent failover.
5. **Provisioning:** remote download of llama.cpp builds and models is in scope.
   The desktop can tell an agent to download them (a `control` action).
6. **Networks:** private IPv4 (plus loopback) only for now, never on a public or
   metered network profile. VPN interfaces (e.g. Tailscale, WireGuard) are to
   be added later.
7. **Unavailable models:** a federated `/v1/models` keeps models whose host is
   down, with an extension status field.
8. **Aggregated logs and history:** body-free, as today. The desktop fetches
   redacted logs and summaries live and doesn't store them.

### remote-admin.md (#30)

1. **Passkeys:** not required at first. A local one-time code plus an explicit
   local approval of the scope is enough; passkeys come in a later phase.
2. **Listener:** the proposed default (loopback-only until local approval, then
   one selected private IPv4 address, with a firewall rule only after UAC) on
   port **8091**, which the owner can change.
3. **Key store:** in service mode the service owns inference-key metadata and
   verifiers, and the GUI becomes a client. Remote key management depends on
   this migration.
4. **History:** `control` devices can view body-free request-history summaries
   (time, model, status, tokens). Bodies and captures stay local and off.
5. **Raw config:** local-only for now. A later issue may add a reviewed remote
   snapshot / preview / apply / rollback workflow, never arbitrary file access.
6. **Desktop scope:** a Packstring desktop managing other hosts pairs like any
   device, with the same `view` / `control` choice. No special scope.
