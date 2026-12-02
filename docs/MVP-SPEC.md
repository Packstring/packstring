# Packstring MVP Spec — Windows desktop GUI for llama-swap

> **Status:** Draft v0.1 · 2026-11-20, updated 2026-11-23 · Name: **Packstring**
> **Licence:** Apache-2.0 · **Backend:** unmodified [llama-swap](https://github.com/mostlygeek/llama-swap) · **Platform:** Windows 10/11 x64, NVIDIA, AMD and Intel
>
> This is the original design. What's built and what's next now live in [ROADMAP.md](ROADMAP.md) and its GitHub issues. Where the build went beyond this spec (Hugging Face downloads, llama.cpp build downloads, a backend per GPU), the sections below are updated or marked.

---

## 1. Problem

People running local LLMs on Windows machines with two GPUs have no good GUI:

- **LM Studio** is easy to use, but its multi-GPU options are limited to "split evenly", "priority order" or tensor parallelism. It has no split ratio, no headroom reserve and no deliberate placement of MoE experts, and users report dual-GPU load failures.
- **llama-swap** has the power (mixed backends, groups/matrix/capacity routing, TTLs, hot reload), but setting it up means hand-editing YAML. Today GPU placement lives in two unrelated places:
  1. free text inside each model's `cmd`/`env` (`CUDA_VISIBLE_DEVICES`, `-ts`, `-sm`, `-mg`);
  2. the routing rules that say which models may run together (`groups`, `matrix` or capacity pools).

  Nothing keeps these two in step. Users describe maintaining them as "daunting" ([#1004](https://github.com/mostlygeek/llama-swap/issues/1004)) and "a headache" ([#1117](https://github.com/mostlygeek/llama-swap/issues/1117)), and the maintainer confirms GPU allocation is just the hard-coded `CUDA_VISIBLE_DEVICES` value ([#1331](https://github.com/mostlygeek/llama-swap/issues/1331)).

**Mixed vendors make it harder.** The maintainers' own machine pairs an **RX 7900 XTX (24 GB)** with an **RTX 4070 Ti SUPER (16 GB)**, and also has a Ryzen iGPU. CUDA, and therefore LM Studio's CUDA runtime, can't see the Radeon at all. Using both cards for one model means a **Vulkan** build of llama.cpp (`--device Vulkan0,Vulkan2` on that machine, where the iGPU is `Vulkan1`), or CUDA plus an RPC server running a ROCm/HIP build on the AMD card. No existing GUI helps with this.

**Two equally important ways to use two GPUs:**

1. **Separate:** each GPU runs **its own models at the same time**, e.g. a chat model on the 7900 XTX and a coding model on the 4070 Ti SUPER, both loaded and answering at once, with swapping happening *per GPU*. Loading a new model on one GPU must not unload the other GPU's model.
2. **Split:** one model too big for either card is spread across both.

The same machine moves between the two (separate during the day, split for a big model in the evening). In llama-swap this means per-GPU capacity pools (or groups) that match each model's device pinning. Today that has to be kept consistent by hand.

**What this app does:** treat "this model runs on GPU0+GPU1 at 60/40, keeps 1.5 GB headroom on GPU0, and may run next to model X" as **one object**. From it the app generates the `cmd`, the `env`, the capacity entries and a VRAM-fit preview together.

## 2. Goals and non-goals

### Goals (MVP)

| # | Goal | How we'll know |
|---|---|---|
| G1 | Run llama-swap on Windows without a terminal | Install, start, stop and restart from the tray; optional Windows service |
| G2 | Edit `config.yaml` safely through forms | Every save is checked against `config-schema.json`; user comments and formatting survive; a backup is written first |
| G3 | First-class dual-GPU placement per model | Choose devices, split mode, ratio, main GPU and headroom; see the exact generated command line before saving |
| G3b | **Separate models per GPU, running at once** | Pin models to a GPU; a model on GPU A stays loaded while GPU B swaps; the app generates the matching per-GPU capacity pools |
| G4 | Know whether it fits before loading | Per-GPU VRAM estimate (from gguf-parser-go) next to live free VRAM |
| G5 | Diagnose failures | Live logs; when a model fails to start, show the actual error output plainly |

### Non-goals (MVP), with where users get each instead

| Not in MVP | Instead |
|---|---|
| Chat / playground | Link to llama-swap's `/ui` playground |
| ~~Hugging Face model download~~ | **Built** (Explore tab): search, quant picker with fit per GPU, README, resumable SHA-checked downloads, optional token for gated models |
| Benchmarking / automatic split tuning | Roadmap Stage 3–4 (#17, #27) |
| ~~Building or managing llama.cpp versions~~ | **Downloading is built:** official Vulkan / CUDA / ROCm / SYCL releases, SHA-checked, plus finding existing builds. Building from source stays out of scope |
| Vendor-specific extras (AMD ADLX/ROCm telemetry, Intel temperature and power) | MVP covers NVIDIA, AMD and Intel discovery and VRAM through vendor-neutral Windows APIs (§6.4). Intel temperature and power remain unavailable unless Windows exposes a documented dependency-free source |
| macOS / Linux | Not blocked, but untested; llama-dash already covers servers |
| Forking or patching llama-swap | Never; any upstream need goes through an issue |

## 3. Users

- **P1, the dual-GPU enthusiast (main user):** Windows 11 with two discrete GPUs, possibly **from different vendors** (e.g. RX 7900 XTX + RTX 4070 Ti SUPER) and of different sizes, plus perhaps an iGPU. One card drives the desktop. Has run llama.cpp from the command line at least once and wants LM Studio's ease plus full control.
- **P2, the small-team operator:** runs llama-swap on a shared Windows workstation as a service so others can call the OpenAI-compatible endpoint. Cares about service mode, restart reliability and logs.
- **P3, the contributor:** wants to add a GPU vendor, a settings field or a backend template without understanding the whole app.

## 4. Key user stories (MVP)

1. **First run.** As P1, I install the app. It finds `llama-swap.exe` (or offers to download the official release via winget or GitHub), finds or creates a `config.yaml`, detects both GPUs, and starts llama-swap. I see a green tray icon within 2 minutes, without opening a terminal.
2. **Add a model.** I pick a `.gguf` file. The app reads its metadata (architecture, layer count, size, context length) and suggests a placement (for example "fits on GPU1 alone at 32k context"). I adjust it and save. The model appears in llama-swap with no restart, thanks to hot reload.
3. **Split a big model.** For a 70B model I choose GPU0+GPU1, drag a ratio slider to 40/60, and set 2 GB headroom on GPU0 because it drives my monitors. Per-GPU bars show estimated use against free VRAM and turn red if it won't fit. The generated `cmd` updates live.
4. **One GPU, one job (separate mode).** I pin my chat model to the 7900 XTX and my coding model to the 4070 Ti SUPER. Both stay loaded and answer at the same time. When I ask for a different chat model, only the 7900 XTX swaps; the coding model on the 4070 keeps running. The **GPU lanes** view (§7) shows one column per GPU with the models pinned there, which one is loaded now, and the VRAM left. I can drag a model from one lane to the other to move it.
5. **Switch between separate and split.** When I load the big split model (story 3), the app shows that it will unload both lanes' models, and asks first if I've marked any as "keep loaded". When I unload it, my usual per-GPU models can come back automatically (optional).
6. **Make two models share one GPU.** I mark the code model and the embedding model to run at the same time. The app updates the capacity pools (or group membership) so llama-swap won't evict one when the other loads, and warns me if their combined VRAM is more than the cards have.
7. **See what failed.** A model shows "exited before becoming healthy". The model card shows the last 50 lines of its error output, with the likely cause highlighted (out of memory, unknown argument, file missing).
8. **Hand edits are respected.** I add comments and a custom macro in Notepad. The app picks up the change, keeps my comments when it next saves, and never rewrites a `cmd` it doesn't manage (see §6.2).
9. **Service mode.** As P2, I switch on "Run as Windows service" (admin prompt). llama-swap now starts at boot, and the tray app becomes a client that talks to it.

## 5. Architecture

```
┌─────────────────────────── Desktop app (Wails v3, Go) ────────────────────────────┐
│  Svelte 5 + Tailwind 4 frontend (WebView2)                                        │
│   ├─ Models list / model detail / placement panel                                 │
│   ├─ Config editor (forms + Monaco raw YAML, schema-aware)                        │
│   ├─ GPUs view (live VRAM)          ├─ Logs view          ├─ Settings             │
│  ─────────────────────────────── Wails bindings ───────────────────────────────── │
│  Go backend                                                                       │
│   ├─ supervisor   : start/stop llama-swap child, or control the Windows service   │
│   ├─ configstore  : load / validate / comment-preserving write / backup / watch   │
│   ├─ placement    : placement model → cmd/env/capacities generator + parser       │
│   ├─ estimator    : gguf-parser-go per-GPU VRAM estimate                          │
│   ├─ gpu          : DXGI + perf counters (any vendor); nvidia-smi extras          │
│   ├─ flags        : llama-server flag catalogue (parsed from --help per binary)   │
│   └─ swapclient   : llama-swap HTTP API (/running, /api/events, /logs, /metrics)  │
│  System tray (Wails v3 systray) · single-instance lock · auto-start option        │
└───────────────────────────────────────────────────────────────────────────────────┘
          │ child process or Windows service            │ HTTP :8080 (configurable)
          ▼                                             ▼
   llama-swap.exe (unmodified) ──spawns──► llama-server.exe / other backends
          ▲
          └── reads config.yaml (hot reload on change)
```

**Principles**

- **llama-swap stays the source of truth.** The app writes `config.yaml` and relies on llama-swap's own hot reload. It never sends requests to models itself, except for health checks.
- **No upstream changes needed.** Everything works against the latest llama-swap release. Nice-to-haves become upstream issues (§10).
- **Driven by the schema.** Validation and forms come from llama-swap's `config-schema.json`, vendored and pinned to the supported llama-swap version, so new upstream fields work without hand-coding.
- **Windows-native.** Tray, installer, service, WebView2. Nothing here needs WSL or Docker.

### Stack decisions

| Area | Choice | Reason / alternative |
|---|---|---|
| Shell | Wails v3 (stable since 2026-10-26) | Go, the same language as llama-swap; tray and multi-window built in. Alternative: Tauri (would add Rust) |
| UI | Svelte 5 (plain CSS; Tailwind was planned but not needed) | Matches llama-swap `/ui`, so components can move either way. Alternative: React (bigger contributor pool) |
| YAML (Go) | `gopkg.in/yaml.v3` node API (comment-preserving) | Go side owns writes; frontend sends structured edits. `goccy/go-yaml` was the first plan |
| Raw editor | Monaco + `monaco-yaml` | Schema-aware completion and error markers |
| Schema validation | `santhosh-tekuri/jsonschema` v6 | Same behaviour as llama-swap |
| Hugging Face | Its REST API directly (`/api/models`, `resolve/`), no SDK | Small surface; remote GGUF headers read with gguf-parser-go |
| Secrets | Windows DPAPI (`CryptProtectData`) | HF token stored encrypted per user |
| VRAM estimate | `gpustack/gguf-parser-go` | Estimates each GPU under `--tensor-split`. Note: use `-ngl -2` for all layers (v0.28.2+) |
| GPU telemetry | DXGI adapter list + Windows "GPU Adapter Memory" perf counters, joined by adapter LUID; `nvidia-smi` for NVIDIA extras | Works the same for AMD and NVIDIA; NVIDIA's go-nvml is Linux-only |
| Device mapping | `llama-server --list-devices` | Maps physical cards to llama.cpp device names (`Vulkan0`, `CUDA0`, `ROCm0`) |
| Service | `kardianos/service` | Pure Go, Zlib licence. Alternative: WinSW |
| Installer | Inno Setup or NSIS (Wails supports NSIS) | Must include an uninstaller (SignPath requirement) |

## 6. Feature specs

### 6.1 Supervisor (G1)

- **Discover the binary:** the path from settings, then `PATH`, then winget's install location, then the app's own `bin\`. Show the version (`llama-swap --version`) and warn if it is older than the supported minimum.
- **Child-process mode (default):** start llama-swap with `--config <path> --listen 127.0.0.1:<port> --watch-config`. Flag names are unverified; check them against the current release's `--help` before coding. Use a Windows Job Object so llama-swap and every backend it spawned are killed when the app exits; this avoids leftover processes, a known problem on Windows.
- **Service mode:** install, update, uninstall, start and stop through `kardianos/service` (needs admin rights, so prompt for elevation). The tray app then only talks to llama-swap over HTTP. An update compares the Packstring build in the running service with the app, then reuses one elevated `--install-service` operation to stop, replace and restart it; service data, models and LAN gateway state remain in place.
- **Health:** poll `/health` (or the equivalent) every 2 s. The tray icon colour shows the state: grey = stopped, amber = starting or reloading, green = healthy, red = crashed. On crash, offer "Show log" and "Restart".
- **Ports:** detect a conflict before starting and suggest a free port.
- **Acceptance:** cold start to healthy takes ≤ 5 s, excluding model load. Closing the app in child mode leaves no `llama-swap.exe` or `llama-server.exe` running.

### 6.2 Config store and editor (G2)

**Loading**

- Parse `config.yaml` into an AST (keeping comments) plus a typed view.
- Validate against the pinned `config-schema.json`, and show errors in the problems panel with line numbers.
- Watch the file. If it changes on disk while there are unsaved edits, offer three choices: reload, merge, or keep mine.

**Saving**

1. Apply edits to the AST. Never re-serialise from the typed struct, so comments, key order and anchors survive.
2. Validate. Refuse to write an invalid config, unless "save anyway" is chosen from the raw editor.
3. Write a backup to `config.yaml.bak-<timestamp>` and keep the last 10.
4. Write atomically (temp file, then rename).
5. llama-swap's file watcher hot-reloads. Confirm the reload through `/api/events` or by polling `/running`.

**Managed vs unmanaged models (critical for respecting hand edits)**

- A model is **managed** if the GUI generated its `cmd`. The marker is stored in the model's `metadata` field if the schema allows one, otherwise in a sidecar file `config.gui.yaml` (see open question Q3).
- Managed models are edited through forms; the `cmd` is regenerated from the placement plus settings.
- Unmanaged models can only be edited in the raw editor, which is still schema-checked. An **"Adopt"** action parses the existing `cmd` into the form, shows a diff, and on confirmation switches the model to managed.
- The GUI **never** silently rewrites an unmanaged `cmd`.

**Form coverage for MVP**

- Global settings: `healthCheckTimeout`, `logLevel`, `startPort`, `globalTTL`, `macros`.
- Model fields: `cmd`, `env`, `proxy`, `ttl`, `aliases`, `checkEndpoint`, `unlisted`, `useModelName`.
- Routing: `groups` (swap/exclusive/persistent) and capacity pools. The `matrix` router, `profiles`, `peers` and `hooks` stay raw-editor-only for MVP.

**Acceptance:** opening and saving any of llama-swap's `config.example.yaml` files with no edits produces a byte-identical file.

### 6.3 Placement panel (G3, G4) — the core feature

**The placement model, one per managed model:**

```yaml
placement:
  backend: llama-server            # MVP: llama-server only; others raw
  binary: C:\llama.cpp\b11337-vulkan\llama-server.exe
  model: D:\models\Qwen3-72B-Q4_K_M.gguf
  devices: [Vulkan0, Vulkan1]      # llama.cpp device names from --list-devices, ordered
  splitMode: layer                 # none | layer | row | tensor
  tensorSplit: [60, 40]            # only when >1 device (24 GB XTX : 16 GB 4070 Ti S)
  mainDevice: Vulkan0
  headroomMiB: { Vulkan0: 2048, Vulkan1: 512 } # reserve per GPU (display GPU needs more)
  gpuLayers: all                   # all | N
  ctx: 32768
  kvCache: { k: q8_0, v: q8_0 }
  flashAttn: auto
  overrideTensor: []               # -ot rules (MoE expert placement)
  extraArgs: "--jinja"             # free text, appended verbatim
  coResident: [nomic-embed]        # models allowed to run alongside
```

**What it generates (shown live, read-only, with a copy button):**

- `cmd`: `<binary> --port ${PORT} -m <model> --device Vulkan0,Vulkan1 -ngl 999 -sm layer -ts 60,40 -mg 0 -c 32768 -ctk q8_0 -ctv q8_0 -fa auto --jinja`
- `env`: none by default. Devices are chosen with `--device`, which works across backends and vendors, instead of `CUDA_VISIBLE_DEVICES`. `-mg` is the index into the `--device` list (to verify against current llama.cpp). Extra env vars pass through unchanged.
- **Backend awareness:** the GUI reads `--list-devices` from each configured binary. The device picker therefore only offers devices that binary can actually use; for example, a CUDA build won't offer the Radeon. If the selected devices span two backends (`CUDA0` + `Vulkan1`), it warns that this needs a build containing both.
- **Backend per GPU (separate mode).** Each model is its own `llama-server` process, so models on different GPUs can use different builds at the same time, e.g. the **CUDA build for 4070 models** and the **Vulkan or ROCm/HIP build for 7900 XTX models**.
  - Settings keep a **backends registry**: named llama.cpp builds (path, backend type, version, and the devices it reports via `--list-devices`).
  - Each GPU lane has a **default backend**. A new model pinned to that lane uses it unless overridden.
  - **Always emit `--device`**, even for single-GPU models. A Vulkan build sees every GPU (both discrete cards and the iGPU), so without pinning an AMD-lane model could spill onto the NVIDIA card.
  - Split models need one build that sees all their devices: Vulkan for NVIDIA + AMD, or CUDA + RPC (Q9). The placement panel offers only the builds that qualify.
- **Backend comparison and build pins.** The lane view can compare every installed eligible flavour (Vulkan for all selected GPUs; CUDA, ROCm/HIP or SYCL when the selected GPUs support it) with the same model, context and offload settings. Each result records prompt and generation tok/s and must pass a fixed, temperature-zero short reply check before it can win. Missing or unusable builds are listed as skipped. Choosing a result opens the normal config preview; it never changes a model silently.
  - A model may follow the lane's current build or pin an exact installed build number and flavour. A successful load plus quality check records that build as the model's last good build. If a pinned build fails, the model keeps its pin and the UI reports the last good build for review.
  - Tune and benchmark results include the build, selected GPU identities and available driver versions. A changed fingerprint is marked stale (old and current build tags are shown) and can only be re-checked after the user clicks. Results from older files with no fingerprint are unknown, not stale.
- **Routing:** capacity entries per GPU (`gpu0`, `gpu1` in MiB = estimated use + headroom), or group membership if the config uses the group router. `coResident` turns into the matching groups or capacity rules.
  - **Separate mode works through capacity pools.** Each GPU is a pool sized to its VRAM minus headroom. A model pinned to one GPU uses only that pool, so llama-swap evicts only models on the same GPU, and models on the other GPU keep running. A split model uses both pools, so loading it frees both GPUs. With the group router, the equivalent is one swap group per GPU, with groups non-exclusive to each other.
  - To verify on the dev machine: that the capacity router evicts per pool exactly like this, and how llama-swap handles a request for a model whose pool is busy with another in-flight request.

**UI**

- A device picker showing each GPU's name, total VRAM, VRAM used by other processes (live), and which card drives the display (if detectable).
- A ratio slider that appears when two or more devices are selected; ratios always add up to 100.
- **Per-GPU fit bars:** estimate (weights + KV + compute buffer) + headroom against free VRAM, coloured green, amber (< 10 % spare) or red (won't fit). A "Suggest" button picks the split ratio that balances the spare VRAM on both cards.
- Context slider that recalculates the KV estimate live.

**Validation rules (warnings, errors, and where each comes from)**

| Rule | Level | Source |
|---|---|---|
| `splitMode: tensor` with a quantized KV cache | Error | llama.cpp multi-gpu.md |
| `splitMode: tensor` with auto-fit | Error | llama.cpp multi-gpu.md |
| `tensorSplit` length ≠ number of devices | Error | — |
| Estimate + headroom > free VRAM on any GPU | Error (override allowed) | estimator |
| Split across GPUs when the model fits on one | Info ("one GPU is often faster") | llama.cpp multi-gpu.md |
| `mainGpu` not in `devices` | Error | — |
| Flag not in this binary's `--help` | Warning | flags catalogue |
| Co-resident models exceed total VRAM | Error | estimator |

**Acceptance**

- On the maintainers' mixed machine (RX 7900 XTX + RTX 4070 Ti SUPER, Vulkan build), a model too large for either card alone, placed at 60/40, loads successfully. Actual per-GPU VRAM after load (from the Windows counters) is within ±15 % of the estimate. The same test also passes on an all-NVIDIA dual-GPU machine with a CUDA build.
- The generated `cmd` runs identically when pasted into a terminal.

### 6.4 GPUs view (G4)

- Polls every 1–2 s. Per GPU: name, vendor, total/used/free VRAM; utilisation, temperature and power where the vendor provides them. VRAM used by llama-swap models and by other processes is shown separately (by matching process IDs via the "GPU Process Memory" counters).
- **Provider interface:** `type Provider interface { Name() string; List() ([]GPU, error); Sample() ([]Sample, error) }`.
  - MVP `windows` provider (any vendor): DXGI `EnumAdapters1`/`QueryVideoMemoryInfo` for the adapter list and budgets, plus `\GPU Adapter Memory(*)\Dedicated Usage` counters, joined by adapter LUID.
  - MVP `nvidia` provider: `nvidia-smi` for utilisation, temperature and power.
  - Help wanted: an `amd` provider (ADLX) for AMD utilisation, temperature and power.
- **Intel telemetry:** the dependency-free Windows collector reports Intel VRAM and engine usage where available, but does not invent temperature or power readings. The UI shows those fields as not available.
- **iGPUs** (e.g. Ryzen "AMD Radeon(TM) Graphics" or "Intel(R) Graphics") are detected and hidden from placement by default, with a toggle to show them. An Intel Arc card is discrete and remains eligible for placement.
- **Mapping to llama.cpp:** match `VulkanN` and `SYCLN` entries to physical adapters by normalized name, then the saved stable adapter identity; never use the device index as identity. If there is any doubt, ask the user once and remember the answer.

### 6.4.1 Power profiles and scoring

- Power changes are off by default and happen only after the user confirms. NVIDIA caps use the Windows service's lazy no-cgo NVML binding; the Linux agent uses `nvidia-smi` for NVIDIA and writable DRM hwmon `power1_cap` files for AMD. Both match by UUID or PCI identity, clamp to the reported driver range, and persist an applied-limit record.
- Max restores the driver's default. Efficient and Custom are saved per stable GPU identity. The GUI can select a profile for a GPU; the pure profile choice supplies Max for agent/batch work and Efficient for chat. Automatic application is an explicit toggle for GUI model/lane loads; service-owned remembered-model restore still needs the same profile mapping.
- The power sweep runs the short benchmark at stock and 90/80/70/60% of the default cap, measures the NVML energy counter when available (otherwise measured power), stops after a generation drop over 15%, and records tok/s, tok/W, percentage of stock and the benchmark fingerprint. The suggested cap must remain within 5% of stock generation speed.
- Two identical cards that report no UUID or PCI location can't be told apart, so power changes on them are refused. A second cap keeps the first recorded stock value.
- The service and Linux agent restore stock on exit, startup recovery, a driver reset, or when profiles are disabled. Quitting the GUI restores every GPU Packstring capped; limits set by other tools are left alone. AMD Windows shows current telemetry and says: “AMD power limits need the ADLX helper (planned)”. Intel is monitoring and advice only.
- UI safety note: “Packstring restores stock limits when it exits.”

**Intel backend support**

- Official `llama-bNNNN-bin-win-sycl-x64.zip` releases appear beside Vulkan, CUDA and ROCm builds.
- Vulkan is the default backend for Intel GPUs because it needs no oneAPI runtime. SYCL is offered when its `ggml-sycl.dll` dependencies can be found, using `ONEAPI_ROOT` or `%ProgramFiles(x86)%\Intel\oneAPI`; those runtime folders are added to the model's `env` PATH. If they are missing, the diagnosis names Intel's oneAPI Base Toolkit and the Intel graphics driver without inventing a download link.
- Fixture coverage includes Level Zero-style `Intel(R) Arc(TM) A770 Graphics` and `Intel(R) Graphics` entries from a SYCL build, with the Arc card not treated as an integrated GPU.

### 6.5 Models list and logs (G5)

### 6.6 Chat templates and Gaming mode

- Each managed llama-server model may keep the model default chat template, pass a built-in name with `--chat-template`, or pass a selected `.jinja` file with `--chat-template-file`. A template file also emits `--jinja`; the preview notes explain this.
- Template edits use the normal config preview and preserve quoted Windows paths, including paths with spaces.
- **Test tool calling** loads the model when needed (after the same unload confirmation used by other measured actions), then sends one deterministic `/v1/chat/completions` request with `get_weather(city)`, `tool_choice: auto`, temperature `0`, and a short request timeout. It passes only for a matching `tool_calls` function and JSON arguments containing `city`; otherwise it shows a short reply and points to the template or `--jinja`.
- **Gaming mode** remembers the currently running local models, gates Packstring's LAN inference routes with `503`, `Retry-After`, and "Packstring is in Gaming mode", unloads the models, and restores them when turned off. Turning it off always lifts the hold; a model that fails to come back is named in the message. The state and model list survive an app or service restart. Direct clients that bypass Packstring and call llama-swap's loopback listener are not held; the UI says so.
- The mode is available from the GPU lanes page and tray. An installed Windows service handles it through an additive named-pipe action; an older service disables the control with an update message.
- **LAN usage and quotas** count accepted inference requests per key, model, and local day, plus the prompt and generated token counts reported by the response `usage` object. SSE usage is observed from the final chunk while the stream passes through. Missing usage is never estimated: it adds nothing and marks the day's total as "at least"; tokens reported later still count. The metadata-only `/v1/models` route has no model usage row, while request and concurrency quotas still apply to allowed gateway routes; admin and health routes are not exposed or counted. Counters are stored atomically for 90 days in a body-free JSON file in the app or service data directory and appear in LAN status. Optional per-key limits cover tokens per day, requests per minute, and concurrent requests; a limit returns `429`, `Retry-After`, and an OpenAI-style error. The token check uses the reported total before forwarding, so an in-flight request may overshoot it, and a reply without `usage` (for example a stream the client dropped early) is not counted.

- **Model list:** shows each model's state (from `/running` and `/api/events`: stopped, starting, ready, stopping or failed), its GPUs, ttl, and Load and Unload buttons. Load sends a minimal request through `/upstream/{model}` (llama-swap has no explicit load endpoint).
- **Logs:** a live stream from `/logs/stream` (proxy) and the per-model upstream logs, with filtering and a pause button.
- **Failure card:** when a model goes to failed, show the last 50 lines of its log, with simple pattern matches for `out of memory`, `unknown argument`, `failed to load model` and `No such file`, each with a short suggested fix.

### 6.6 Flags catalogue

- For each configured `llama-server.exe`, run `--help` once and cache the result, keyed by binary hash. Parse it into `{flag, aliases, envVar, type, default, description}`.
- Use it for flag autocomplete in "extra args" and the "flag not supported" warning. This keeps the GUI correct as llama.cpp adds flags, without needing a new app release.
- The parser lives in its own package with golden-file tests against saved `--help` outputs. This is a good first contribution area.

### 6.7 Deep tuning

- The Tune page has Quick tune and a background Deep tune. Deep tune warns before unloading models on the same lanes, shows progress and an estimate, and can be cancelled.
- It screens one factor at a time from the current placement for tensor split, main GPU, MoE CPU layers, batch and ubatch, threads, prompt cache RAM, KV cache, flash attention, and configured speculative decoding. Effects inside twice the standard deviation of three baseline runs are dropped. Search randomises run order, uses a warm-up, three-run medians, coarse-to-fine grid refinement, and the existing fit check.
- It replays Agent, Chat and Serve N profiles built from request history, with a thin-history Agent fallback. Each profile is scored by effective tok/s for its shape (prompt plus reply tokens over the time to read and write them), so Agent favours prompt speed and Chat favours generation. Results show all profiles, gains, dropped knobs, maximum context, run count and elapsed time. The maximum context is reported, not applied. The context probe uses a repeated plain-text prompt and stops at the trained and fit limits.
- Every proposed candidate passes `QualityCheck`; models with an explicit chat template also pass the existing deterministic tool-call check. When the same build includes `llama-perplexity`, a changed KV or flash-attention setting must keep mean KLD at or below 0.02 and top-1 agreement at or above 95%; missing perplexity is a warning. A fixed plain-English corpus is used and temporary logits are removed afterward. The proposed context runs needle-in-a-haystack checks at 10%, 50% and 90%; the reported maximum context is lowered if its needle check fails. An optional 0–60 minute soak records generation speed, errors and the lowest free VRAM, warns when the last third is more than 10% slower, and the final candidate is confirmed against the current settings with a prediction error. If the build supports `--fit`, its current-settings baseline is shown beside the result. Candidates that fail KLD, needle or soak are not offered for preview.
- Deep results carry the same build, model and stable GPU fingerprint as other measurements and become stale when it changes. Applying a result still goes through the config preview. **Export llama.cpp router INI** uses the native save dialog and writes one preset section per configured llama-server model.

### 6.8 Settings

The llama-swap binary path, config path, listen address and port, child or service mode, start with Windows, theme, and default model folders (scanned for `.gguf` files).

## 7. Screens (MVP)

1. **GPU lanes** (home): one column per GPU, with live VRAM at the top and the models pinned to that GPU below (loaded or idle). Split models span the columns. Drag a model between lanes to re-pin it; "+ Add model" on each lane. This is the main view for separate mode.
1b. **Models:** a flat list of model cards with state, GPUs and fit indicator, for search and bulk actions.
2. **Model detail:** tabs for Placement, Settings, Generated (cmd/env/routing preview) and Logs.
3. **GPUs:** live per-GPU panels.
4. **Config:** form view with a toggle to the raw Monaco editor, and a problems panel.
5. **Logs:** proxy and upstream logs.
6. **Settings.**
7. **Tray menu:** status · Open · Start/Stop/Restart llama-swap · Open llama-swap UI (`/ui`) · Quit.

## 8. Quality bar

- **Tests:** unit tests for `placement` (generate ↔ parse round-trip), `configstore` (byte-identical round-trip for upstream example configs), `flags` (golden files) and `estimator` (against recorded nvidia-smi values).
- **CI:** GitHub Actions on `windows-latest`: lint, test and build the installer on every PR. On a tag: build, publish a release draft, then update winget.
- **Telemetry:** none. The app makes no outbound network calls except the opt-in "check for updates" and "download llama-swap".
- **Accessibility:** keyboard-navigable, works in light and dark themes, and colour is never the only signal on fit bars (icons and text too).

**Intel real-hardware acceptance still required**

The remaining test on Windows hardware is exactly: load a model on an Intel Arc card with the Vulkan build, then with the SYCL build when oneAPI is installed, while a model on a neighboring NVIDIA or AMD card remains running. Confirm that the models use the intended physical cards after desktop and service `--list-devices` ordering differs, that the Arc card is not hidden as an iGPU, that oneAPI runtime PATH handling works, and that Intel temperature and power are shown as unavailable rather than guessed.

## 9. Milestones

The version-based plan this section had is replaced by [ROADMAP.md](ROADMAP.md): four stages (Stabilise, Dependable, Measurably better, Beyond one machine), each a GitHub milestone with its issues.

What happened to the original plan:

- **v0.0 vertical slice:** done, and well past it (GPU lanes, drag-and-drop, Models library, Add model).
- **v0.1 MVP:** most of §6 is built. Still open: service mode (#9), the flag catalogue (#12), failure diagnosis (#7), a split model tested end to end (#5), an installer and releases (#2).
- **v0.3 HF browse/download and llama.cpp builds:** built early, because finding models and builds that fit was the first thing needed to replace LM Studio.
- **v0.2 and Later** items are spread over Stages 3–4.

## 10. Upstream asks (each one an issue first, written by a human)

1. Is a per-model `metadata` field (or similar) a supported place for third-party tools to store data? (Q3)
2. A read-only `GET /api/config` (effective config after macros), so the GUI can show what llama-swap actually resolved.
3. An explicit load endpoint (`POST /api/models/load/:id`) instead of sending a dummy request.
4. Publishing `config-schema.json` as a versioned release asset.
5. **A reload that keeps unchanged models running** (found in the #4 hardware test, #31). Notes for whoever writes it:
   - In v274, any change to `config.yaml` stops every running model, so requests in progress on all GPUs are cut. The client's stream just ends: no error, no `finish_reason`, no `[DONE]`. Clients that don't check for `[DONE]` treat the partial answer as complete.
   - Ask: on reload, keep a model's process running when its `cmd`, `env` and other settings are unchanged, and only stop the ones that changed or were removed. Failing that, end cut streams with an error event, so clients know.
   - Also ask whether an in-flight count could be exposed (`/api/inflight/` appears in the v274 binary but returns 404). Packstring currently asks each llama-server's `/slots` instead.
   - Pause (`/api/models/pause`) doesn't help here: it rejects new requests rather than holding them.

None of these blocks the MVP. Packstring works around #5 by asking before it saves while requests are running.

## 11. Open questions

| # | Question | Owner | Default if unanswered |
|---|---|---|---|
| Q1 | ~~Project name~~ **Decided 2026-11-20: Packstring.** GitHub org/user, npm and winget names were free; .dev domain taken | Maintainer | Register the GitHub org `packstring` and a domain soon |
| Q2 | Does LM Studio 0.4.24+ "llama.cpp argument overrides" accept `-ts` and `-ot`? | Maintainer (hands-on test) | Affects how we position the project, not its scope |
| Q3 | Where to store GUI metadata: the model `metadata` field or a sidecar `config.gui.yaml`? | Ask mostlygeek | Sidecar file (zero schema risk) |
| Q4 | ~~Should the GUI write capacity pools, groups, or follow whichever router the config already uses?~~ **Decided:** capacity pools, one per GPU. New configs get the `capacity` router; Packstring won't add models to a config that uses another router, and says so | Team | — |
| Q5 | Svelte vs React | Team, after hearing from early contributors | Svelte (matches upstream) |
| Q6 | Can the display GPU be detected reliably on Windows (DXGI adapter used by the desktop)? | Spike | Ask the user on first run |
| Q7 | Minimum supported llama-swap version | Team | The latest release at v0.1 time, then N-10 releases |
| Q8 | How should it relate to llama-dash (shared schema/YAML library?) | Talk to ndom91 | Stay separate and link to each other |
| Q9 | **Mixed NVIDIA + AMD strategy *for split models*:** a single Vulkan build for both cards, or CUDA on the 4070 plus `rpc-server` (ROCm/HIP build) on the 7900 XTX? (Separate mode is settled: CUDA build for the 4070, ROCm or Vulkan for the 7900 XTX.) | Benchmark on the maintainers' machine | **Vulkan for now** (one process, simplest), which is what Packstring picks for cross-vendor splits. RPC still to benchmark, as part of #5 and #17 |
| Q11 | ~~For 7900 XTX-only models, which build is the default: Vulkan or ROCm/HIP?~~ **Decided 2026-11-22: ROCm** when installed (needs AMD's HIP SDK), else Vulkan. decider-4b on the XTX: ROCm pp512 5878 / tg128 162 tok/s vs Vulkan 4508 / 185, so ROCm is much faster at prompt processing, a little slower at generation | Benchmark | — |
| Q10 | Does LM Studio's **Vulkan** runtime already split across both cards on this machine? | Maintainer (hands-on test) | Affects how we position the project, not its scope |

## 12. Risks

| Risk | Mitigation |
|---|---|
| Upstream ships its own web config editor | Focus on Windows desktop and dual-GPU placement; build from the schema; offer pieces upstream (MIT, same Svelte stack) |
| Config schema changes often (about 2 releases/week) | Pin the schema per supported version; CI test against the latest upstream release weekly |
| VRAM estimates are off on mixed cards | Show the estimate next to actual VRAM after load; allow per-GPU headroom; record the error so estimates can be calibrated |
| Comment-preserving writes corrupt unusual YAML (anchors, merges) | Byte-identical round-trip tests on real configs; always back up; refuse to save if the round-trip check fails |
| Vulkan is slower than CUDA on the NVIDIA card | Done: each model has its own build, CUDA for NVIDIA-only models, ROCm for AMD-only, Vulkan for split ones; moving a model picks the right build. Measured comparisons in #17 |
| Matching llama.cpp devices to physical adapters is ambiguous | Match by name and VRAM; ask once and remember |
| Leftover processes on Windows | Job Objects in child mode; "kill leftover llama-server" tool in Settings |
| SmartScreen warnings on unsigned v0.1 | Explain in README; apply to SignPath after v0.1 |
