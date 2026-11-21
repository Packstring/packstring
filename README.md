# Packstring

**Packstring is a Windows desktop GUI for [llama-swap](https://github.com/mostlygeek/llama-swap), built for machines with more than one GPU, including mixed NVIDIA + AMD. Run separate models on each GPU at the same time, or split one big model across them.**

> Status: **early skeleton**. Not usable yet. See [docs/MVP-SPEC.md](docs/MVP-SPEC.md) for what we're building.
>
> Not affiliated with llama-swap, llama.cpp or LM Studio.

## Why

llama-swap is a great model-swapping proxy, but it is configured by hand-editing YAML. On a machine with two GPUs, where each model runs lives in free-text command lines (`--device`, `-ts`, `-sm`, `CUDA_VISIBLE_DEVICES`), and the rules for which models may run together live somewhere else. LM Studio's GUI is easy to use, but on multi-GPU machines it offers only "split evenly" or "priority order". With its CUDA runtime it can't see an AMD card at all.

This app treats *"this model runs on both GPUs at 60/40, keeps 2 GB free on the display GPU, and may run next to my embedding model"* as **one thing you edit**. It generates the llama-swap config for you and shows whether the model will fit before you load it.

## What works today

- Detects GPUs from any vendor via Windows DXGI and performance counters, with live VRAM use. iGPUs are hidden by default.
- Placement preview: pick devices, split mode, split ratio, context and KV cache, and see the exact `llama-server` command line. Known-bad combinations are flagged.
- **Runs llama-swap for you:** finds `llama-swap.exe` (PATH, winget, `%LOCALAPPDATA%\Programs\llama-swap`, or a path you set), creates a starter `config.yaml` in `%APPDATA%\Packstring`, and starts it with hot reload. Start/Stop/Restart from the window or the tray, and view live logs. It runs inside a Windows Job Object, so llama-swap and every model it launched shut down with Packstring, even if Packstring crashes.
- **Config editor:** edit `config.yaml` in a YAML editor that checks it against llama-swap's own schema as you type, with autocomplete and hover docs. A problems list jumps to the line, and a list of models shows what's defined. Save checks with `llama-swap -validate`, keeps a backup (last 10 in `backups\`), writes the file safely, and llama-swap reloads it automatically. If the file is changed in another editor, Packstring reloads it, or asks you first if you have unsaved edits.
- Tray icon; closing the window keeps the app running in the tray.

## Planned for v0.1

Windows service mode · form-based model editing (comment-preserving edits are built; forms next) · per-GPU VRAM-fit estimates (gguf-parser-go) · logs and clear errors when a model fails to load. Details: [docs/MVP-SPEC.md](docs/MVP-SPEC.md).

## Build from source

Requirements: Windows 10/11, Go 1.26+, Node 22+.

```powershell
go install github.com/wailsapp/wails/v3/cmd/wails3@v3.1.0
go install github.com/go-task/task/v3/cmd/task@latest
wails3 dev       # run with hot reload
wails3 build     # produces bin\packstring.exe
go test ./internal/...
```

## Layout

```
main.go, services.go     Wails app, tray, services exposed to the UI
internal/placement       placement model → llama-server cmd/env (+ validation)
internal/gpu             GPU discovery/telemetry (Windows DXGI + perf counters, nvidia-smi)
internal/configstore     config.yaml load/validate/save/watch, comment-preserving edits
internal/supervisor      run llama-swap as a child process (Job Object, health, logs)
internal/estimator       per-GPU VRAM estimate (stub)
internal/flags           llama-server --help parser (stub, good first issue)
internal/swapclient      llama-swap HTTP API client (stub)
frontend/                Svelte 5 + TypeScript UI
docs/                    spec and repo setup checklist
```

## Contributing

Please read [CONTRIBUTING.md](CONTRIBUTING.md) first. In short: open an issue before a PR, sign off your commits (`git commit -s`), and write your own issue and PR text (AI-assisted code is fine).

## Licence

[MIT](LICENSE)
