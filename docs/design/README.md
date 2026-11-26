# Design documents

- [multi-host.md](multi-host.md): managing several inference hosts from one Packstring (#25).
- [remote-admin.md](remote-admin.md): administering a host from another PC or a phone (#30).

Both are proposals and haven't been approved for implementation.

## Where the two disagree

Each document says #25 and #30 must share one pairing, credential and API
mechanism, but they were written in parallel and propose different ones:

| | multi-host.md (#25) | remote-admin.md (#30) |
|---|---|---|
| API prefix | `/api/v1/agent/...` | `/admin/api/v1/...` |
| Client identity | Client certificates issued at pairing (mutual TLS) | A random per-device credential stored as a salted HMAC verifier; browser cookie sessions; passkeys for control |
| Roles | read-only / control | `view` / `control` |

Suggested resolution, to confirm before either is built:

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
