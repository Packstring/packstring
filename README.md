# Packstring

**Packstring is a Windows desktop GUI for [llama-swap](https://github.com/mostlygeek/llama-swap), built for machines with more than one GPU, including mixed NVIDIA + AMD. Run separate models on each GPU at the same time, or split one big model across them.**

> Status: **pre-release.** It's used daily on its developer's own mixed-GPU machine (RX 7900 XTX + RTX 4070 Ti SUPER). Test builds are on [Releases](https://github.com/fredheathcote007/packstring/releases), but there's no installer yet. What's next: [docs/ROADMAP.md](docs/ROADMAP.md).
>
> Not affiliated with llama-swap, llama.cpp or LM Studio.

## Why

llama-swap is a great model-swapping proxy, but it is configured by hand-editing YAML. On a machine with two GPUs, which card each model runs on lives in free-text command lines (`--device`, `-ts`, `-sm`, `CUDA_VISIBLE_DEVICES`), and the rules for which models may run together live somewhere else. LM Studio's GUI is easy to use, but on multi-GPU machines it offers only "split evenly" or "priority order". With its CUDA runtime it can't see an AMD card at all.

Packstring treats *"this model runs on the 4070 with CUDA, that one on the 7900 XTX with ROCm, and loading one must not unload the other"* as something you set up by dragging models onto cards. It writes the llama-swap config for you and shows whether a model will fit before you load it.

## What works today

**GPU lanes** (the home screen)
- One column per GPU with live VRAM, the models placed on it, and which are loaded. A model split across cards is shown spanning both.
- Each card can run its own model at the same time, on its own backend, e.g. CUDA on the NVIDIA card and ROCm or Vulkan on the AMD card. Loading a model on one card doesn't unload the other's (Packstring sets up llama-swap's capacity router with a pool per GPU, minus the VRAM other apps are using).
- Drag a model to another card, or use **Move to…**. Packstring re-targets the command, switches to a build that can see the new card, and re-estimates VRAM. Models stay on the right card when Windows reorders its GPUs.
- Live load for every card, plus temperature (edge and hotspot), board power and clocks for NVIDIA and AMD cards, with a warning when a card looks thermally throttled.
- Load progress while a model starts, and a plain-words reason when it fails (for example, out of VRAM or a missing DLL).

**Models**
- A library of your GGUF files from folders you choose (LM Studio's models folder too, optionally). Files that can't run are hidden, with the reason.
- Each model shows LM Studio-style fit badges per card: fits now, fits when the card is free, needs a split, or too big. Estimates come from the file's metadata ([gguf-parser-go](https://github.com/gpustack/gguf-parser-go)) for the context, KV cache type and vision projector you choose. They're calibrated against what loads actually used on your machine.
- **+ Add model** recommends a placement (which card, or a split), with the context and settings, previews the result, and adds it to the config (optionally loading it straight away).
- Presets and per-model llama-server settings, with **Tune settings** on a configured model. Flags are checked against what the selected build supports.

**Benchmarks and tuning**
- Benchmark a model with `llama-bench` across the builds you have (CUDA, ROCm, Vulkan, SYCL), and let Packstring choose each model's build from the results.
- A split-ratio sweep for models spread across two cards, and a settings sweep that finds each model's fastest llama-bench settings.
- For MoE models too big for the GPU, Packstring suggests how many expert layers to keep on the CPU.

**Performance and history**
- A Performance page with prompt-processing and generation speed per model, requests in progress, and GPU charts.
- Request history: what each client asked for, which model answered, and how long it took. Optionally it captures request bodies too.
- Persistent, searchable logs (kept 30 days), and a redacted diagnostic bundle for bug reports.

**Workload profiles**
- Save a set of loaded models as a profile (for example, "coding" or "night batch") and switch with a preview of what will load and unload. If requests are running, you're asked before they're cut off.
- Switch profiles automatically on a schedule.

**llama.cpp builds**
- Finds llama.cpp builds already on the machine (including LM Studio's), and checks with `--list-devices` which GPUs each one sees. If a build sees none, it says why (e.g. a missing DLL and which runtime it comes from).
- Downloads official llama.cpp releases (Vulkan, CUDA with its matching runtime, ROCm/HIP, SYCL for Intel) with SHA-256 checks. Downloads can be paused and resumed. It offers updates, shows disk usage, and removes builds no model uses. The ROCm build needs [AMD's HIP SDK](https://www.amd.com/en/developer/resources/rocm-hub/hip-sdk.html) installed; Packstring finds it and adds it to that model's PATH. The SYCL build carries its own oneAPI runtime and needs only a recent Intel graphics driver.
- Default backend per card: CUDA for NVIDIA, ROCm for AMD (faster prompt processing in our tests), Vulkan for Intel and for models split across vendors. Benchmark results override the default.

**Explore** (Hugging Face)
- Search GGUF models by trending, downloads, likes or recently updated, and filter by task (chat, vision, embeddings, speech…) or MoE. See each quant's size and whether it fits your cards, with the best fit suggested, plus the model's README.
- Resumable downloads, checked against Hugging Face's SHA-256, into a models folder of your choice. Vision models get their projector too.
- An optional Hugging Face token for gated models, stored encrypted with Windows DPAPI.

**llama-swap and config**
- Finds `llama-swap.exe` (PATH, winget, `%LOCALAPPDATA%\Programs\llama-swap`, or a path you set), creates a starter `config.yaml` in `%APPDATA%\Packstring`, and runs it with hot reload. Start, stop and restart from the window or the tray. It runs inside a Windows Job Object, so llama-swap and every model it started shut down with Packstring, even if Packstring crashes. The models that were loaded are loaded again after a restart.
- Optional **Windows service mode** installs an admin-only copy of the executable as an automatic, crash-restarting service. It runs as its own low-rights virtual account (`NT SERVICE\PackstringLlamaSwap`), which Windows creates and removes with the service, so there is no account to set up. Install grants that account read access to the llama-swap, build and model folders the config uses; the GUI adds folders as the config changes. The GUI becomes a named-pipe client, so llama-swap, the LAN gateway and its logs keep running after the GUI closes or the user logs out. Installation asks for administrator permission once.
- A YAML editor for `config.yaml`, checked against llama-swap's schema (v274) as you type, with autocomplete and hover docs. Every change is previewed as a diff, checked with `llama-swap -validate`, backed up (last 10) and written safely, with a one-click rollback if llama-swap rejects it. Saves no longer stop models on other GPUs. Changes made in another editor are picked up.

**LAN access**
- An optional LAN gateway (port 8081 by default) that exposes only the OpenAI-style endpoints (`/v1/chat/completions`, `/v1/completions`, `/v1/embeddings`, `/v1/models`), never llama-swap's management API. Each client gets its own API key; keys are stored only as salted verifiers.
- A Windows Firewall rule limited to private networks and the local subnet.
- Per-key priority and in-flight limits. Requests are queued so that two clients asking for different models on the same GPU swap a few times a minute rather than on every request.

**Window**
- Tray icon; closing the window keeps Packstring running in the tray.
- Adjustable text size (Ctrl + / Ctrl − / Ctrl 0, or Ctrl + mouse wheel).

## Known limitations

- **Splitting one model across two cards** works but hasn't passed its full end-to-end acceptance test yet ([#5](https://github.com/fredheathcote007/packstring/issues/5)).
- **Failure recovery and unattended service operation** (reboot with nobody logged in, logout) are still being tested on real hardware ([#13](https://github.com/fredheathcote007/packstring/issues/13), [#14](https://github.com/fredheathcote007/packstring/issues/14)).
- **Intel GPUs** are supported in code but haven't been tested on Intel hardware yet ([#35](https://github.com/fredheathcote007/packstring/issues/35)).
- **One machine only.** Managing several hosts ([#25](https://github.com/fredheathcote007/packstring/issues/25)) and remote administration from another PC or a phone ([#30](https://github.com/fredheathcote007/packstring/issues/30)) are at the design stage.
- Windows only. The exe isn't signed yet.

All of these are on the [roadmap](docs/ROADMAP.md).

## Download

Download the zip for Windows from [Releases](https://github.com/fredheathcote007/packstring/releases). You also need [llama-swap](https://github.com/mostlygeek/llama-swap/releases). Check the zip's SHA-256 against the matching `.sha256` file:

```powershell
Get-FileHash .\packstring-0.1.11-windows-amd64.zip -Algorithm SHA256
```

Windows SmartScreen will warn because the exe is unsigned for now. Choose **More info** → **Run anyway**. Signing comes later; see [docs/REPO-SETUP.md](docs/REPO-SETUP.md).

## Build from source

Requirements: Windows 10/11, Go 1.26+, Node 22+, and [llama-swap](https://github.com/mostlygeek/llama-swap/releases) installed.

```powershell
go install github.com/wailsapp/wails/v3/cmd/wails3@v3.1.0
go install github.com/go-task/task/v3/cmd/task@v3.53.1
wails3 dev       # run with hot reload
wails3 build     # produces bin\packstring.exe
go test ./internal/...
```

## Making a release

Maintainers tag the desired commit as `vX.Y.Z` and push the tag. The release workflow builds the exe, creates the zip and checksum, and publishes the GitHub Release.

## Layout

```
main.go, *service.go     Wails app, tray, and the services the UI calls
frontend/                Svelte 5 + TypeScript UI
internal/lanes           parse llama-server commands, build the lanes view, re-target models
internal/placement       placement → llama-server cmd/env (+ validation)
internal/configstore     config.yaml load/validate/save/watch, comment-preserving edits, capacity pools
internal/capacity        llama-swap capacity pools vs. VRAM actually free
internal/estimator       per-GPU VRAM estimates (gguf-parser-go), local and from Hugging Face
internal/calibration     measured VRAM samples that correct the estimates
internal/presets         llama-server setting presets
internal/flags           llama-server --help parser: flag catalogue and unsupported-flag checks
internal/gpu             GPU discovery and telemetry (DXGI, perf counters, nvidia-smi, AMD ADL)
internal/devices         llama-server --list-devices, matched to physical GPUs
internal/library         find GGUF models and llama.cpp builds
internal/builds          official llama.cpp release downloads
internal/bench           llama-bench commands and results
internal/hf              Hugging Face search, details, README, downloads
internal/supervisor      run llama-swap as a child process (Job Object, health, logs)
internal/service         optional Windows service, named-pipe protocol and client state
internal/swapclient      llama-swap HTTP API client
internal/loadstage       model loading progress from llama-server output
internal/diagnose        plain-words reasons a model failed to load
internal/diagbundle      redacted diagnostic bundle for bug reports
internal/logstore        persistent operational log
internal/perf            per-request speed from llama-server timings
internal/history         request history
internal/langateway      LAN gateway: API keys, allowed routes, request queueing
internal/firewall        the narrow Windows Firewall rule for the gateway
internal/procs           process tree and command lines (for other apps' VRAM)
internal/secret          DPAPI-encrypted storage (HF token)
docs/                    spec, roadmap, repo setup checklist and design proposals
```

## Contributing

Please read [CONTRIBUTING.md](CONTRIBUTING.md) first. In short: open an issue before a PR, sign off your commits (`git commit -s`), and write your own issue and PR text (AI-assisted code is fine).

## Licence

[Apache-2.0](LICENSE). See also [NOTICE](NOTICE) and [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md). The Packstring name and logo are covered by [TRADEMARKS.md](TRADEMARKS.md).
