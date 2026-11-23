# Packstring roadmap

**Goal:** the most reliable way to run a multi-GPU local LLM server on Windows, with separate models per card at the same time, or one model split across cards.

Packstring manages llama-swap and llama.cpp. It doesn't replace them, and it isn't a chat, RAG or agent app: clients such as OpenCode or Open WebUI connect to its API.

Each item below is a GitHub issue. The stages are [milestones](https://github.com/fredheathcote007/packstring/milestones). Priority labels:
- **P0**: needed before Packstring can replace LM Studio.
- **P1**: makes it better than the current setup.
- **P2**: later.

## Where things stand (2026-11-23)

**Built and tested on the dev machine:**
- GPU lanes: one model per card, with CUDA on the RTX 4070 Ti SUPER and ROCm (or Vulkan) on the RX 7900 XTX at the same time, plus drag-and-drop moves between cards.
- Models library with fit badges.
- Explore: Hugging Face search, quant picker, README, resumable downloads, and an HF token for gated models.
- Official llama.cpp build downloads, including ROCm with AMD's HIP SDK.
- Config editor with backups.
- Live llama-swap log (in memory only).

**Not done yet:**
- service mode
- logs that persist across restarts
- failure diagnosis beyond missing DLLs
- safe LAN access
- the flag catalogue
- split models tested end to end
- config saves without cutting off running requests

Separate lanes passed their hardware test on 2026-11-23 ([#4](https://github.com/fredheathcote007/packstring/issues/4)).

## Stage 1: Stabilise

Docs that match the code, real releases, CI enforced, and the core promise proven on real hardware.

| # | Issue | Priority |
|---|---|---|
| [#1](https://github.com/fredheathcote007/packstring/issues/1) | Update README and MVP-SPEC to match what is built | P0 |
| [#2](https://github.com/fredheathcote007/packstring/issues/2) | Versioned releases: tag to GitHub Release with the exe | P0 |
| [#3](https://github.com/fredheathcote007/packstring/issues/3) | Protect main: require CI to pass | P1 |
| [#4](https://github.com/fredheathcote007/packstring/issues/4) | ~~Acceptance test: independent lanes on mixed hardware~~ (passed 2026-11-23) | P0 |
| [#5](https://github.com/fredheathcote007/packstring/issues/5) | Acceptance test: one model split across both GPUs | P0 |
| [#33](https://github.com/fredheathcote007/packstring/issues/33) | Remove or fix the early-preview placement tab | P1 |

## Stage 2: Dependable

Inference that keeps running without the GUI and explains itself when something fails. **Exit:** LM Studio can be retired.

| # | Issue | Priority |
|---|---|---|
| [#6](https://github.com/fredheathcote007/packstring/issues/6) | Persistent, searchable logs | P0 |
| [#7](https://github.com/fredheathcote007/packstring/issues/7) | Model failure diagnostics | P0 |
| [#8](https://github.com/fredheathcote007/packstring/issues/8) | Diagnostic bundle export | P1 |
| [#9](https://github.com/fredheathcote007/packstring/issues/9) | Windows service mode | P0 |
| [#10](https://github.com/fredheathcote007/packstring/issues/10) | Safe LAN API access | P0 |
| [#11](https://github.com/fredheathcote007/packstring/issues/11) | Config snapshots, preview and rollback | P0 |
| [#12](https://github.com/fredheathcote007/packstring/issues/12) | Runtime compatibility checks and flag catalogue | P0 |
| [#13](https://github.com/fredheathcote007/packstring/issues/13) | Acceptance test: failure and recovery | P0 |
| [#14](https://github.com/fredheathcote007/packstring/issues/14) | Acceptance test: unattended operation | P0 |
| [#31](https://github.com/fredheathcote007/packstring/issues/31) | Config saves cut off in-flight requests on every GPU | P0 |
| [#32](https://github.com/fredheathcote007/packstring/issues/32) | Capacity pools ignore VRAM used by other apps | P1 |

Suggested order: #31, #6 and #7 first, then #9 and #10, then the acceptance tests (#13, #14).

## Stage 3: Measurably better

Decisions based on measurements, not assumptions.

| # | Issue | Priority |
|---|---|---|
| [#15](https://github.com/fredheathcote007/packstring/issues/15) | Live performance dashboard | P1 |
| [#16](https://github.com/fredheathcote007/packstring/issues/16) | Request history | P1 |
| [#17](https://github.com/fredheathcote007/packstring/issues/17) | Model benchmarking across backends | P1 |
| [#18](https://github.com/fredheathcote007/packstring/issues/18) | Smart placement recommendations | P1 |
| [#19](https://github.com/fredheathcote007/packstring/issues/19) | VRAM estimate calibration | P1 |
| [#20](https://github.com/fredheathcote007/packstring/issues/20) | Model presets | P1 |
| [#21](https://github.com/fredheathcote007/packstring/issues/21) | Workload profiles with safe switching | P1 |
| [#22](https://github.com/fredheathcote007/packstring/issues/22) | Model loading progress | P1 |
| [#23](https://github.com/fredheathcote007/packstring/issues/23) | GPU temperature and power for all vendors | P1 |
| [#24](https://github.com/fredheathcote007/packstring/issues/24) | Download and build management polish | P1 |

## Stage 4: Beyond one machine

| # | Issue | Priority |
|---|---|---|
| [#25](https://github.com/fredheathcote007/packstring/issues/25) | Multiple inference hosts | P2 |
| [#26](https://github.com/fredheathcote007/packstring/issues/26) | Automatic backend selection | P2 |
| [#27](https://github.com/fredheathcote007/packstring/issues/27) | Split-ratio auto-tuning | P2 |
| [#28](https://github.com/fredheathcote007/packstring/issues/28) | Agent-aware workload scheduling | P2 |
| [#29](https://github.com/fredheathcote007/packstring/issues/29) | Time-based profile scheduling | P2 |
| [#30](https://github.com/fredheathcote007/packstring/issues/30) | Remote administration UI | P2 |

## Principles

- **Reuse llama-swap.** Use its log streams, activity database, metrics, groups and routing. Don't build a second proxy, scheduler or request store.
- **Measured beats estimated.** Recommendations say whether they rest on a benchmark, an estimate or nothing yet.
- **Never reconfigure running models silently.** Every change that unloads something is previewed first.
- **Private by default.** The API listens on loopback only; LAN sharing is a deliberate step; request bodies are never logged unless turned on.
