# Public repo setup checklist

The order matters: some steps unlock later ones. For the reasoning behind each choice, see `reports/Llama swap GUI landscape and reuse.md`.

## Before the repo goes public

- [ ] **Hands-on test:** do LM Studio 0.4.24+ argument overrides accept `-ts` and `-ot`? Record the result (spec Q2).
- [x] **Name chosen: Packstring** (2026-11-20). Free on GitHub, npm and winget; .dev domain taken.
- [x] **Claim the name:** the GitHub org `Packstring` exists (2026-12-01). A domain (for example packstring.app or .io) isn't registered yet.
- [ ] **Talk to mostlygeek, written by you, not AI.** Comment on [#761](https://github.com/mostlygeek/llama-swap/issues/761) or [#590](https://github.com/mostlygeek/llama-swap/issues/590), or start a Discussion. Cover:
  - what it is: a Windows companion focused on dual-GPU placement;
  - how it should relate to his planned web config;
  - whether the name works for him, and whether he'd add a README mention later;
  - the metadata-field question (spec Q3);
  - that we'll keep strict schema compatibility.
- [ ] **Note to ndom91 (llama-dash):** suggest dividing the work (llama-dash = servers, ours = Windows desktop) and offer to share schema/YAML code.

## Create the repo

- [ ] Create a **GitHub Organization** (not a personal repo) and add a **second admin** straight away.
- [ ] Require 2FA for org members (SignPath requires MFA anyway).
- [ ] Create the repo with these files:
  - [ ] `LICENSE` (Apache-2.0)
  - [ ] `README.md`: what it is and isn't, a screenshot/GIF (once one exists), install, how it relates to llama-swap, *"Not affiliated with llama-swap or LM Studio"*
  - [ ] `CONTRIBUTING.md`, mirroring upstream's rules: issue first; new contributors get one open PR; **AI-written code is fine, AI-written issues and PRs are not**; DCO sign-off (`git commit -s`)
  - [ ] `CODE_OF_CONDUCT.md` (Contributor Covenant 2.1)
  - [ ] `SECURITY.md`, and turn on **private vulnerability reporting**
  - [ ] `GOVERNANCE.md` (short): maintainers, how decisions get made, who breaks ties, scope/`wontfix` policy
  - [ ] `docs/MVP-SPEC.md` (this repo's spec)
  - [ ] `THIRD_PARTY_NOTICES.md`, started at the first dependency
- [ ] **Issue forms** (`.github/ISSUE_TEMPLATE/`):
  - bug: GPU models, driver version, Windows build, llama-swap version, app version, config snippet, logs
  - feature request: problem first, then proposal
  - `config.yml` that turns off blank issues and points questions to Discussions
- [ ] **PR template** with a linked-issue field and a DCO reminder.
- [ ] **Labels:** `good first issue`, `help wanted`, `wontfix`, `needs-repro`, `area:placement`, `area:config`, `area:gpu`, `area:supervisor`, `area:ui`, `vendor:amd`, `vendor:intel`.
- [ ] Turn on **Discussions** with Q&A, Ideas and Show & tell categories. Hold off on Discord.
- [x] **Rulesets** on the public `main` and tags: only the mirror's deploy key can write. PRs are reviewed on public and merged in private (see [MAINTAINING.md](MAINTAINING.md)). Still to add: the DCO GitHub App on the public repo.

## CI / releases

- [ ] GitHub Actions on `windows-latest`: lint, test and build on each PR.
- [ ] On a tag: build the installer and zip, then publish a GitHub Release.
- [ ] Ship **v0.1 unsigned** first, with a README note about SmartScreen.
- [x] Code signing policy page with roles and the privacy statement: [`CODE_SIGNING.md`](../CODE_SIGNING.md), linked from the README and every release's notes (2026-12-04). Uninstall steps are in the README.
- [x] The exe's file properties carry the release version (they said 0.1.0 up to v0.1.34); SignPath checks product name and version.
- [ ] Apply to **SignPath Foundation** at <https://signpath.org/apply>. The maintainer submits the form and accepts the terms.
- [ ] Once approved: add the signing step to `release.yml` (build → submit `packstring.exe` → manual approval → zip → attest) and `signtool verify /pa`, then update `CODE_SIGNING.md` and the release-notes header.
- [x] First winget submission: 0.1.34 (opened as 0.1.33, moved to 0.1.34 before review), from `internal/cmd/package-manifests` (2026-12-04; see [MAINTAINING.md](MAINTAINING.md#publishing-to-winget-and-scoop)).
- [ ] Automate later winget updates on each published release, for example with `wingetcreate update` or the Komac action.

## Seed issues for contributors (from the spec)

Open these before launch so newcomers have something to pick up:

- `good first issue`: golden-file tests for the `llama-server --help` parser (§6.6)
- `good first issue`: failure-pattern matcher entries (§6.5)
- `help wanted`: AMD `GPUProvider` (§6.4)
- `help wanted`: Intel `GPUProvider`
- `help wanted`: matrix-router visual editor (v0.2)
- `help wanted`: split-ratio auto-tuning benchmark (later)
- spike: detecting the display GPU on Windows (Q6)

## Launch (after maintainers have used it for a couple of weeks)

- [ ] A 30–60 s GIF: add a 70B model, drag the split slider, fit bars go green, it loads.
- [ ] r/LocalLLaMA post: the problem, the GIF, the download link, known limitations.
- [ ] Show HN, written plainly. Reply to every comment for the first day.
- [ ] Review first-time PRs **within 48 hours**.
