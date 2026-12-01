# Packstring roadmap

**Goal:** the most reliable way to run a multi-GPU local LLM server on Windows. Run separate models on each card at the same time, or split one model across cards.

Packstring manages llama-swap and llama.cpp. It doesn't replace them. It isn't a chat, RAG or agent app either: clients such as OpenCode or Open WebUI connect to its API.

Each item below is a GitHub issue, and the stages are [milestones](https://github.com/fredheathcote007/packstring/milestones). Priority labels:
- **P0**: needed before Packstring can replace LM Studio.
- **P1**: makes it better than the current setup.
- **P2**: later.

## Where things stand (2026-12-01)

Stages 1 to 4 are done. The only item still open is Intel GPU support ([#35](https://github.com/fredheathcote007/packstring/issues/35)). The latest release is **v0.1.30** (2026-11-30).

**Built and tested on the dev machine:**
- **GPU lanes.**
  - One model per card, with CUDA on the NVIDIA card and ROCm or Vulkan on the AMD card at the same time.
  - Drag-and-drop moves between cards.
  - One model split across both GPUs, which passed its acceptance test.
- **Windows service.** Inference keeps running with nobody logged in. The LAN gateway runs inside the service, and loaded models come back after llama-swap restarts.
- **Diagnosis.**
  - Persistent, searchable logs.
  - Diagnosis of model failures.
  - Diagnostic bundle export.
  - Crash detection that runs on every page.
- **Safe LAN API.** It needs keys, gives clear firewall and port errors, and schedules models for LAN clients.
- **Config.** Snapshots, preview and rollback. Saves no longer cut off requests in flight.
- **Builds and models.**
  - Official llama.cpp builds for CUDA, ROCm and Vulkan, with automatic backend selection.
  - Explore on Hugging Face, with task and MoE filters.
  - A models library with fit badges.
  - Presets.
- **Measurements.**
  - Live performance dashboard.
  - Request history.
  - Benchmarking across backends.
  - VRAM calibration.
  - Placement recommendations.
  - GPU temperature and power for all vendors.
  - Model loading progress.
- **Tuning.** Per-model llama-server settings, and a settings sweep ("overclocking") that finds each model's best settings.
- **Profiles.** Workload profiles with safe switching, time-based scheduling, and scheduling that's aware of agent workloads.
- **More than one machine.**
  - A Linux host agent.
  - A host contract and an admin API using mTLS.
  - A combined model catalog across hosts, with per-host LAN inference URLs.
  - Remote load, unload and swap.
- **Releases.** Versioned GitHub Releases with a Windows zip and a Linux agent tarball, and CI required on `main`.

**Not done yet:**
- Intel GPU support ([#35](https://github.com/fredheathcote007/packstring/issues/35)).
- Public release: see [Public release](#public-release).
- The auto-tuner, headroom fitter and llama-swap companion work in [Stage 5](#stage-5-tuner-and-companion-next).
- Deep tuning, power profiles, backend A/B, templates and quotas in [Stage 6](#stage-6-deep-tuning-and-power-later).

## Stage 1: Stabilise (done)

Docs that match the code, real releases, CI enforced, and the core promise proven on real hardware.

| # | Issue | Priority | Status |
|---|---|---|---|
| [#1](https://github.com/fredheathcote007/packstring/issues/1) | Update README and MVP-SPEC to match what is built | P0 | Done 2026-11-23 |
| [#2](https://github.com/fredheathcote007/packstring/issues/2) | Versioned releases: tag to GitHub Release with the exe | P0 | Done 2026-11-25 |
| [#3](https://github.com/fredheathcote007/packstring/issues/3) | Protect main: require CI to pass | P1 | Done 2026-11-24 |
| [#4](https://github.com/fredheathcote007/packstring/issues/4) | Acceptance test: independent lanes on mixed hardware | P0 | Passed 2026-11-23 |
| [#5](https://github.com/fredheathcote007/packstring/issues/5) | Acceptance test: one model split across both GPUs | P0 | Passed 2026-11-27 |
| [#33](https://github.com/fredheathcote007/packstring/issues/33) | Remove or fix the early-preview placement tab | P1 | Done 2026-11-23 |
| [#48](https://github.com/fredheathcote007/packstring/issues/48) | Path and file handling hardening from the code review | P1 | Done 2026-11-24 |

## Stage 2: Dependable (done)

Inference that keeps running without the GUI and explains itself when something fails. **Exit:** LM Studio can be retired.

| # | Issue | Priority | Status |
|---|---|---|---|
| [#6](https://github.com/fredheathcote007/packstring/issues/6) | Persistent, searchable logs | P0 | Done 2026-11-23 |
| [#7](https://github.com/fredheathcote007/packstring/issues/7) | Model failure diagnostics | P0 | Done 2026-11-23 |
| [#8](https://github.com/fredheathcote007/packstring/issues/8) | Diagnostic bundle export | P1 | Done 2026-11-24 |
| [#9](https://github.com/fredheathcote007/packstring/issues/9) | Windows service mode | P0 | Done 2026-11-26 |
| [#10](https://github.com/fredheathcote007/packstring/issues/10) | Safe LAN API access | P0 | Done 2026-11-25 |
| [#11](https://github.com/fredheathcote007/packstring/issues/11) | Config snapshots, preview and rollback | P0 | Done 2026-11-25 |
| [#12](https://github.com/fredheathcote007/packstring/issues/12) | Runtime compatibility checks and flag catalogue | P0 | Done 2026-11-24 |
| [#13](https://github.com/fredheathcote007/packstring/issues/13) | Acceptance test: failure and recovery | P0 | Passed 2026-11-27 |
| [#14](https://github.com/fredheathcote007/packstring/issues/14) | Acceptance test: unattended operation | P0 | Passed 2026-11-27 |
| [#31](https://github.com/fredheathcote007/packstring/issues/31) | Config saves cut off in-flight requests on every GPU | P0 | Done 2026-11-23 |
| [#32](https://github.com/fredheathcote007/packstring/issues/32) | Capacity pools ignore VRAM used by other apps | P1 | Done 2026-11-24 |
| [#47](https://github.com/fredheathcote007/packstring/issues/47) | Concurrency and hang fixes from the code review | P0 | Done 2026-11-23 |

## Stage 3: Measurably better (done)

Decisions based on measurements, not assumptions.

| # | Issue | Priority | Status |
|---|---|---|---|
| [#15](https://github.com/fredheathcote007/packstring/issues/15) | Live performance dashboard | P1 | Done 2026-11-25 |
| [#16](https://github.com/fredheathcote007/packstring/issues/16) | Request history | P1 | Done 2026-11-26 |
| [#17](https://github.com/fredheathcote007/packstring/issues/17) | Model benchmarking across backends | P1 | Done 2026-11-25 |
| [#18](https://github.com/fredheathcote007/packstring/issues/18) | Smart placement recommendations | P1 | Done 2026-11-25 |
| [#19](https://github.com/fredheathcote007/packstring/issues/19) | VRAM estimate calibration | P1 | Done 2026-11-25 |
| [#20](https://github.com/fredheathcote007/packstring/issues/20) | Model presets | P1 | Done 2026-11-24 |
| [#21](https://github.com/fredheathcote007/packstring/issues/21) | Workload profiles with safe switching | P1 | Done 2026-11-25 |
| [#22](https://github.com/fredheathcote007/packstring/issues/22) | Model loading progress | P1 | Done 2026-11-24 |
| [#23](https://github.com/fredheathcote007/packstring/issues/23) | GPU temperature and power for all vendors | P1 | Done 2026-11-26 |
| [#24](https://github.com/fredheathcote007/packstring/issues/24) | Download and build management polish | P1 | Done 2026-11-25 |
| [#67](https://github.com/fredheathcote007/packstring/issues/67) | Explore: filter by task and MoE | P1 | Done 2026-11-25 |

## Stage 4: Beyond one machine (done except Intel)

| # | Issue | Priority | Status |
|---|---|---|---|
| [#25](https://github.com/fredheathcote007/packstring/issues/25) | Multiple inference hosts | P2 | Done 2026-12-01 |
| [#26](https://github.com/fredheathcote007/packstring/issues/26) | Automatic backend selection | P2 | Done 2026-11-25 |
| [#27](https://github.com/fredheathcote007/packstring/issues/27) | Split-ratio auto-tuning | P2 | Closed 2026-11-25; continued in [#172](https://github.com/fredheathcote007/packstring/issues/172) |
| [#28](https://github.com/fredheathcote007/packstring/issues/28) | Agent-aware workload scheduling | P2 | Done 2026-11-26 |
| [#29](https://github.com/fredheathcote007/packstring/issues/29) | Time-based profile scheduling | P2 | Done 2026-11-25 |
| [#30](https://github.com/fredheathcote007/packstring/issues/30) | Remote administration UI | P2 | Done 2026-12-01 |
| [#35](https://github.com/fredheathcote007/packstring/issues/35) | Intel GPU support (SYCL and Vulkan builds) | P2 | Open |

**Also shipped outside the milestones:**
- **Tuning:**
  - per-model llama-server settings ([#82](https://github.com/fredheathcote007/packstring/issues/82))
  - the settings sweep, called "overclocking" ([#83](https://github.com/fredheathcote007/packstring/issues/83))
- **Service mode fixes:** [#99](https://github.com/fredheathcote007/packstring/issues/99), [#107](https://github.com/fredheathcote007/packstring/issues/107)–[#110](https://github.com/fredheathcote007/packstring/issues/110), [#124](https://github.com/fredheathcote007/packstring/issues/124)–[#126](https://github.com/fredheathcote007/packstring/issues/126)
- **Installer and LAN polish:** [#122](https://github.com/fredheathcote007/packstring/issues/122), [#123](https://github.com/fredheathcote007/packstring/issues/123), [#127](https://github.com/fredheathcote007/packstring/issues/127)–[#129](https://github.com/fredheathcote007/packstring/issues/129)
- **VRAM estimate:** the vision projector fix ([#130](https://github.com/fredheathcote007/packstring/issues/130))
- **Multi-host phases 1 and 2:** [#141](https://github.com/fredheathcote007/packstring/issues/141), [#143](https://github.com/fredheathcote007/packstring/issues/143)

## Stage 5: Tuner and companion (next)

These are the "Now" items from the must-have research (2026-12-01). The aim is to make Packstring the tuner and placement brain for llama-swap, not a second copy of what llama-swap now does itself.

| # | Issue | Size | Priority | Status |
|---|---|---|---|---|
| [#172](https://github.com/fredheathcote007/packstring/issues/172) | Quick auto-tuner with versioned apply and rollback to llama-swap | M | P1 (highest value) | Open |
| [#173](https://github.com/fredheathcote007/packstring/issues/173) | Per-GPU headroom fitter and "will it fit on GPU X" check before load; iGPU excluded by default | S–M | P1 | Open |
| [#174](https://github.com/fredheathcote007/packstring/issues/174) | Companion integration: read llama-swap peers and metrics, emit `fit` selectors and profiles | M | P1 | Open |

Suggested order: #173 first, because the tuner's seed stage uses it. Then #172, then #174.

## Stage 6: Deep tuning and power (later)

These are the "Next" items from the same research. They build on Stage 5.

| # | Issue | Size | Priority | Status |
|---|---|---|---|---|
| [#175](https://github.com/fredheathcote007/packstring/issues/175) | Deep tuner: screening, Bayesian search, speculative decoding and KV knobs, workload replay from request history, KLD/needle/tool-call gate, soak, router-mode INI export | L | P2 (high value) | Open |
| [#176](https://github.com/fredheathcote007/packstring/issues/176) | Power profiles: NVML caps (Windows and Linux agent), ADLX on AMD, energy-counter scoring, watchdog revert | M | P2 (high value: 16–45% more tok/W) | Open |
| [#177](https://github.com/fredheathcote007/packstring/issues/177) | Backend A/B per lane (Vulkan vs ROCm vs CUDA), build pinning per model, re-validation on build change | M | P2 (high value) | Open |
| [#178](https://github.com/fredheathcote007/packstring/issues/178) | Per-model chat-template override with a tool-call test; one-click "Gaming mode" | S | P2 (medium–high) | Open |
| [#179](https://github.com/fredheathcote007/packstring/issues/179) | Per-key usage accounting and quotas on the LAN API | M | P2 (medium) | Open |

## Public release

Tracked in [#168](https://github.com/fredheathcote007/packstring/issues/168). This private repo stays the working repo. `main` and the `v*` tags mirror automatically to the public repo, [Packstring/packstring](https://github.com/Packstring/packstring).

| # | Issue | Status |
|---|---|---|
| [#156](https://github.com/fredheathcote007/packstring/pull/156) | Relicense under Apache-2.0 | Done 2026-12-01 |
| [#157](https://github.com/fredheathcote007/packstring/issues/157) | Claim the org and create the public repo | Done 2026-12-01 |
| [#158](https://github.com/fredheathcote007/packstring/issues/158) | Scan and scrub the full git history | Done 2026-12-01 |
| [#159](https://github.com/fredheathcote007/packstring/issues/159) | Automatic mirror of main and tags | Live 2026-12-01; community-PR procedure still open |
| [#160](https://github.com/fredheathcote007/packstring/issues/160) | One workflow set for both repos via a `RUNNER` variable | In progress |
| [#161](https://github.com/fredheathcote007/packstring/issues/161) | Ship LICENSE, NOTICE and third-party licence texts in both archives | Open |
| [#162](https://github.com/fredheathcote007/packstring/issues/162) | Build attestations and verification instructions | Open |
| [#163](https://github.com/fredheathcote007/packstring/issues/163) | Unsigned first release: SmartScreen guidance and a one-command build | Open |
| [#164](https://github.com/fredheathcote007/packstring/issues/164) | SignPath Foundation code signing | Open |
| [#165](https://github.com/fredheathcote007/packstring/issues/165) | Security pass before going public | Open |
| [#166](https://github.com/fredheathcote007/packstring/issues/166) | Public README, disclaimers and positioning | Open |
| [#167](https://github.com/fredheathcote007/packstring/issues/167) | PR review without Gemini on the public repo | Open |

## Principles

- **Reuse llama-swap.** Use its log streams, activity database, metrics, peers, `fit` selectors, groups and routing. Don't build a second proxy, scheduler or request store.
- **Measured beats estimated.** Recommendations say whether they rest on a benchmark, an estimate or nothing yet.
- **Never reconfigure running models silently.** Every change that unloads something is previewed first, and every tuner result can be rolled back.
- **Private by default.** The API listens on loopback only, and LAN sharing is a deliberate step. Request bodies are never logged unless that's turned on.
