# Packstring

**Packstring is a Windows desktop GUI for [llama-swap](https://github.com/mostlygeek/llama-swap), built for machines with more than one GPU, including mixed NVIDIA + AMD. Run separate models on each GPU at the same time, or split one big model across them.**

> Status: **pre-release.** It's used daily on its developer's own mixed-GPU machine (RX 7900 XTX + RTX 4070 Ti SUPER), but there's no installer or published release yet. You build it from source. What's next: [docs/ROADMAP.md](docs/ROADMAP.md).
>
> Not affiliated with llama-swap, llama.cpp or LM Studio.

## Why

llama-swap is a great model-swapping proxy, but it is configured by hand-editing YAML. On a machine with two GPUs, which card each model runs on lives in free-text command lines (`--device`, `-ts`, `-sm`, `CUDA_VISIBLE_DEVICES`), and the rules for which models may run together live somewhere else. LM Studio's GUI is easy to use, but on multi-GPU machines it offers only "split evenly" or "priority order". With its CUDA runtime it can't see an AMD card at all.

Packstring treats *"this model runs on the 4070 with CUDA, that one on the 7900 XTX with ROCm, and loading one must not unload the other"* as something you set up by dragging models onto cards. It writes the llama-swap config for you and shows whether a model will fit before you load it.

## What works today

**GPU lanes** (the home screen)
- One column per GPU with live VRAM, the models placed on it, and which are loaded. A model split across cards is shown spanning both.
- Each card can run its own model at the same time, on its own backend, e.g. CUDA on the NVIDIA card and ROCm or Vulkan on the AMD card. Loading a model on one card doesn't unload the other's (Packstring sets up llama-swap's capacity router with a pool per GPU).
- Drag a model to another card, or use **Move to…**. Packstring re-targets the command, switches to a build that can see the new card, and re-estimates VRAM.
- VRAM used by other apps (games, browsers) is shown per card, so you can see what's really free.
- Load and unload from the lane. Saving the config reloads llama-swap, which stops running models; Packstring loads them again afterwards.

**Models**
- A library of your GGUF files from folders you choose (LM Studio's models folder too, optionally). Files that can't run are hidden, with the reason.
- Each model shows LM Studio-style fit badges per card: fits now, fits when the card is free, needs a split, or too big. Estimates come from the file's metadata ([gguf-parser-go](https://github.com/gpustack/gguf-parser-go)) for the context, KV cache type and vision projector you choose.
- **+ Add model** picks the card(s), context and split, previews the result, and adds it to the config (optionally loading it straight away).

**llama.cpp builds**
- Finds llama.cpp builds already on the machine (including LM Studio's), and checks with `--list-devices` which GPUs each one sees. If a build sees none, it says why (e.g. a missing DLL and which runtime it comes from).
- Downloads official llama.cpp releases (Vulkan, CUDA with its matching runtime, ROCm/HIP) with SHA-256 checks, offers updates, and removes builds no model uses. The ROCm build needs [AMD's HIP SDK](https://www.amd.com/en/developer/resources/rocm-hub/hip-sdk.html) installed; Packstring finds it and adds it to that model's PATH.
- Default backend per card: CUDA for NVIDIA, ROCm for AMD (faster prompt processing in our tests), Vulkan otherwise and for models split across vendors.

**Explore** (Hugging Face)
- Search GGUF models by trending, downloads, likes or recently updated. See each quant's size and whether it fits your cards, with the best fit suggested, plus the model's README.
- Resumable downloads, checked against Hugging Face's SHA-256, into a models folder of your choice. Vision models get their projector too.
- An optional Hugging Face token for gated models, stored encrypted with Windows DPAPI.

**llama-swap and config**
- Finds `llama-swap.exe` (PATH, winget, `%LOCALAPPDATA%\Programs\llama-swap`, or a path you set), creates a starter `config.yaml` in `%APPDATA%\Packstring`, and runs it with hot reload. Start, stop and restart from the window or the tray, and view its live log. It runs inside a Windows Job Object, so llama-swap and every model it started shut down with Packstring, even if Packstring crashes.
- Optional Windows service mode installs an admin-only copy of the executable as an automatic, crash-restarting service. It runs as its own low-rights virtual account (`NT SERVICE\PackstringLlamaSwap`), which Windows creates and removes with the service, so there is no account to set up. Install grants that account read access to the llama-swap, build and model folders the config uses; the GUI adds folders as the config changes. The GUI becomes a named-pipe client, so llama-swap keeps serving after the GUI closes or the user logs out. Installation asks for administrator permission once; GPU visibility from session 0 still needs checking on the target machine.
- A YAML editor for `config.yaml`, checked against llama-swap's schema (v274) as you type, with autocomplete and hover docs. Saves are checked with `llama-swap -validate`, backed up (last 10) and written safely. Changes made in another editor are picked up.

**Window**
- Tray icon; closing the window keeps Packstring running in the tray.
- Adjustable text size (Ctrl + / Ctrl − / Ctrl 0, or Ctrl + mouse wheel).

## Known limitations

- **Logs live in memory only** (the last 2,000 lines) and are lost when Packstring restarts. A failed model shows llama-swap's error, but not yet a plain diagnosis.
- **LAN access isn't managed**: llama-swap listens on `127.0.0.1:8080` by default and has no authentication of its own.
- **Splitting one model across two cards** is supported but hasn't been fully tested end to end yet.
- **No flag checking**: Packstring doesn't yet warn about `llama-server` flags a build doesn't support.
- Windows only; AMD cards show VRAM but not temperature or power.

All of these are on the [roadmap](docs/ROADMAP.md).

## Build from source

Requirements: Windows 10/11, Go 1.26+, Node 22+, and [llama-swap](https://github.com/mostlygeek/llama-swap/releases) installed.

```powershell
go install github.com/wailsapp/wails/v3/cmd/wails3@v3.1.0
go install github.com/go-task/task/v3/cmd/task@v3.53.1
wails3 dev       # run with hot reload
wails3 build     # produces bin\packstring.exe
go test ./internal/...
```

## Download

Download the zip for Windows from [Releases](https://github.com/fredheathcote007/packstring/releases). Check its SHA-256 against the matching `.sha256` file:

```powershell
Get-FileHash .\packstring-0.1.0-windows-amd64.zip -Algorithm SHA256
```

Windows SmartScreen will warn because the exe is unsigned for now. Choose **More info** → **Run anyway**. Signing comes later; see [docs/REPO-SETUP.md](docs/REPO-SETUP.md).

## Making a release

Maintainers tag the desired commit as `vX.Y.Z` and push the tag. The release workflow builds the exe, creates the zip and checksum, and publishes the GitHub Release.

## Layout

```
main.go, *service.go     Wails app, tray, and the services the UI calls
frontend/                Svelte 5 + TypeScript UI
internal/lanes           parse llama-server commands, build the lanes view, re-target models
internal/placement       placement → llama-server cmd/env (+ validation)
internal/configstore     config.yaml load/validate/save/watch, comment-preserving edits, capacity pools
internal/estimator       per-GPU VRAM estimates (gguf-parser-go), local and from Hugging Face
internal/gpu             GPU discovery and telemetry (DXGI, perf counters, nvidia-smi)
internal/devices         llama-server --list-devices, matched to physical GPUs
internal/library         find GGUF models and llama.cpp builds, diagnose missing DLLs
internal/builds          official llama.cpp release downloads
internal/hf              Hugging Face search, details, README, downloads
internal/supervisor      run llama-swap as a child process (Job Object, health, logs)
internal/service         optional Windows service, named-pipe protocol and client state
internal/procs           process tree and command lines (for other apps' VRAM)
internal/secret          DPAPI-encrypted storage (HF token)
internal/flags           llama-server --help parser (not started, good first issue)
internal/swapclient      llama-swap HTTP API client (not started)
docs/                    spec, roadmap and repo setup checklist
```

## Contributing

Please read [CONTRIBUTING.md](CONTRIBUTING.md) first. In short: open an issue before a PR, sign off your commits (`git commit -s`), and write your own issue and PR text (AI-assisted code is fine).

## Licence

[MIT](LICENSE)
