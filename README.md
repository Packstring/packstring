# Packstring: a Windows GUI for llama-swap and llama.cpp

Run a different model on each GPU, including mixed NVIDIA, AMD and Intel cards, from one Windows app on top of llama-swap.

![Two GPU lanes running different models](docs/media/lanes.png)

Packstring is for people running llama-swap or llama.cpp on a Windows PC with more than one GPU. It also helps when a few machines need one view of their models and inference endpoints. It manages GPU lanes, official llama.cpp builds, service mode, and a keyed LAN API without becoming the chat client.

Packstring does not replace llama-swap. It is not a chat app. Use a client such as Open WebUI or OpenCode for chat and other workflows.

> Pre-release. The first releases are unsigned Windows builds. Packstring is not affiliated with llama-swap, llama.cpp, or LM Studio.

## What it does

- Shows one lane per GPU. Pin separate models to different cards, or split one model across cards.
- Works with mixed NVIDIA, AMD and Intel GPUs. Devices are matched by name and stable identity, not by a Windows, SYCL or Vulkan index.
- Finds existing llama.cpp builds and downloads official CUDA, ROCm/HIP, Vulkan and SYCL (Intel) Windows releases with SHA-256 checks.
- ROCm builds may need AMD's HIP SDK. Packstring adds its runtime folder to the model's PATH when it finds the SDK.
- SYCL builds may need Intel's oneAPI Base Toolkit. Packstring finds `ONEAPI_ROOT` or the default `%ProgramFiles(x86)%\Intel\oneAPI` install and adds its runtime folders to the model's PATH. The Intel graphics driver still provides the Level Zero loader.
- Estimates VRAM use, recommends placements, benchmarks backends, and provides per-model tuning.
- Offers explicit NVIDIA power profiles and a power sweep with tok/s and tok/W scoring. The service restores stock limits after a sweep, crash, driver reset or exit; AMD Windows limits need an ADLX helper that isn't written yet ([#12](https://github.com/Packstring/packstring/issues/12)).
- Lets each model use its default chat template, a built-in template name, or a `.jinja` file; the model card includes a small tool-call test.
- Has one-click Gaming mode: it unloads the remembered local models, holds Packstring gateway requests with a clear `503`, and restores those models when turned off. Direct clients sent straight to llama-swap are not held.
- Compares the installed Vulkan and vendor backends for a lane with the same settings and a short quality check. It shows skipped builds, and changing to the winner goes through a config preview.
- A model can follow its lane's build or pin an exact installed build. Pinned builds remember the last good load and quality check; measurements show when a build, GPU identity, or driver has made them stale and offer a re-check.
- Runs a roughly ten-minute Quick tune for a model's current multi-GPU placement, compares measured prompt and generation speed with the defaults, and applies a real win through a reviewed config diff. Applied tunes are fingerprinted, versioned per model, and can be rolled back. A candidate that fails to load or answer is skipped and reported; cancellation stops the tune.
- Runs a background Deep tune for overnight screening and coarse-to-fine search. It replays Agent, Chat and Serve workloads from request history, checks fit and quality (including KLD/top-1 agreement, needle retrieval, tool calls, and an optional soak), confirms the measured gain, records dropped knobs and fingerprints, and applies only candidates that pass through the same config preview. It can also export llama.cpp router-mode model presets as an INI file.
- Checks whether a model will fit before it loads, keeping a per-GPU headroom free (1.5 GiB by default). A load that clearly won't fit is refused with the numbers; integrated GPUs are left out unless you opt in.
- Saves workload profiles and switches between them by hand or on a schedule.
- Works with newer llama-swap features when they're available: shows llama-swap peers in the model catalogue, suggests `fit` and `spillover` selectors through the config preview, and shows llama-swap's own GPU readings. Each feature says which llama-swap version it needs.
- Runs llama-swap in the desktop app or as the optional `PackstringLlamaSwap` Windows service.
- Keeps logs and request history, diagnoses model failures, and previews config changes before saving.
- Exposes only OpenAI-compatible inference routes through its optional keyed LAN gateway. It never exposes llama-swap's management API.
- Tracks body-free daily requests and reported tokens per LAN key and model, with optional daily-token, per-minute-request, and concurrent-request limits.
- Pairs with Linux hosts running `packstring-agent`: see their GPUs and models, browse one model catalogue across hosts, and load, unload or swap models remotely.
- Includes an Explore page for Hugging Face GGUF models, with fit estimates and the model-card licence when Hugging Face provides one.

## Screenshots

<table>
  <tr>
    <td><img src="docs/media/lanes.png" width="280" alt="GPU lanes"></td>
    <td><img src="docs/media/performance.png" width="280" alt="Live speed of each loaded model"></td>
    <td><img src="docs/media/catalog.png" width="280" alt="Model catalogue across hosts"></td>
  </tr>
  <tr>
    <td align="center">GPU lanes</td>
    <td align="center">Live model speed</td>
    <td align="center">Model catalogue across hosts</td>
  </tr>
</table>

## How it compares

- Running llama-swap by hand gives the upstream configuration surface. Packstring adds GPU lanes, placement forms, build management, and previews around it.
- LM Studio is a polished chat app; Packstring is not a chat app. Packstring focuses on per-GPU lanes for llama-swap, including mixed NVIDIA and AMD cards.
- If you use Ollama, Packstring is a different layer: it manages llama-swap and llama.cpp, with explicit device placement and official Windows builds.
- Packstring can run llama-swap as a Windows service and expose a keyed LAN API that forwards only inference routes.

## Supported

| Area | Supported now |
| --- | --- |
| llama-swap | v274 config schema and tested API/log behaviour. Other versions may work, but are not guaranteed. |
| llama.cpp | Official Windows x64 release families named `bNNNNN`; Packstring selects builds that report usable devices. |
| Backends | CUDA for NVIDIA; ROCm/HIP for AMD; SYCL for Intel; Vulkan for all three and for mixed-vendor placement. |
| GPU vendors | NVIDIA and AMD, tested daily. Intel Arc and recent Intel integrated graphics are supported in code and fixture-tested; real Intel hardware testing is still pending. |
| Remote hosts | Linux hosts through `packstring-agent`; see the host design notes in [`docs/design/`](docs/design/). |

Packstring does not promise that a particular driver, runtime, llama.cpp build, or model will work on every machine. Check the diagnosis and logs when a model fails to start.

## Download and install

Download the Windows zip from [Releases](https://github.com/Packstring/packstring/releases). There is no installer yet. You also need a compatible [llama-swap release](https://github.com/mostlygeek/llama-swap/releases).

Or install it with [Scoop](https://scoop.sh), which checks the download's SHA-256 and adds a Start menu shortcut:

```powershell
scoop bucket add packstring https://github.com/Packstring/scoop-bucket
scoop install packstring/packstring
```

Update it with `scoop update packstring`. A copy installed by Scoop (or, later, winget) leaves updates to that package manager, so Packstring doesn't offer to install its own per-user copy.

<!-- Add the winget command here once microsoft/winget-pkgs#496660 is merged. -->

Always verify the download before running the app (see [Verify a download](#verify-a-download)). The Windows zip and the Linux agent tarball both include `LICENSE`, `NOTICE`, `THIRD_PARTY_NOTICES.md` and `THIRD_PARTY_LICENSES.txt`.

The first releases are unsigned. Windows SmartScreen may show **Windows protected your PC**. This is expected for an unsigned app: choose **More info**, then **Run anyway**. Packstring is applying to SignPath Foundation for free code signing; see the [code signing policy](CODE_SIGNING.md), which also covers privacy.

Unblock the zip before extracting it. In File Explorer, open the zip's **Properties**, select **Unblock**, and choose **Apply**. Or run:

```powershell
Unblock-File -Path .\packstring-*-windows-amd64.zip
```

On PCs with Smart App Control enabled, Windows may block an unsigned app outright. In that case, build Packstring from source as described below. Microsoft Defender can also report a false positive. Submit a file for review at [Microsoft's malware submission page](https://www.microsoft.com/en-us/wdsi/filesubmission).

### Verify a download

On Windows, check the zip against its `.sha256` file:

```powershell
$file = (Get-Item .\packstring-*-windows-amd64.zip).FullName
$expected = ((Get-Content "$file.sha256" -Raw).Trim() -split '\s+')[0]
$actual = (Get-FileHash $file -Algorithm SHA256).Hash.ToLowerInvariant()
if ($actual -ne $expected) { throw 'SHA-256 mismatch' } else { 'OK' }
```

On Linux, check the agent tarball:

```bash
sha256sum -c packstring-agent-*-linux-amd64.tar.gz.sha256
```

Releases built in this public repository also carry a build attestation, which proves the file was built here by GitHub Actions. With the [GitHub CLI](https://cli.github.com/):

```text
gh attestation verify <file> --repo Packstring/packstring
```

### Uninstall

1. If you installed the Windows service: **Settings → Uninstall Windows service**.
2. If you turned on LAN sharing with a firewall rule: **Settings → LAN sharing → Remove rule**.
3. If you used the in-app install: **Settings → Installation → Uninstall Packstring**. It removes the installed copy and the shortcuts Packstring created; if that copy is the one running, Packstring quits and the copy is deleted once it has closed. Otherwise, **Remove shortcuts** removes just the shortcuts.
4. Quit Packstring from the tray, then delete what you no longer need:
   - the app, if you ran it from the zip: the folder you unzipped it to;
   - settings: `%APPDATA%\Packstring`;
   - downloaded llama.cpp builds: `%LOCALAPPDATA%\Packstring`;
   - service data, if you used the service: `%ProgramData%\Packstring` (needs an administrator).

Your models and your llama-swap `config.yaml` stay where you put them. A Scoop install is removed with `scoop uninstall packstring` (steps 1 and 2 still apply; Packstring hides its own uninstall for Scoop and winget copies).

### Optional Windows service

The **Install Windows service** button on the **Settings** page asks for administrator permission. The service starts llama-swap at boot, keeps inference running after the GUI closes or the user logs out, captures logs, restores the last models after a restart, and runs the LAN gateway.

The service runs as the low-rights virtual account `NT SERVICE\PackstringLlamaSwap`, not as LocalSystem. It can read only the llama-swap, build, model, and config paths that Packstring grants during setup.

The service runs its own copy of Packstring from `%ProgramFiles%\Packstring\Service`. When the app reports that copy is older, choose **Update service** and approve one administrator prompt. Packstring stops the service, replaces its executable, reapplies the current launch settings, and starts it again. The service data directory is not reset, so your settings, models, remembered models, logs and LAN gateway state are kept.

To remove it, choose **Uninstall Windows service** on the same page, then approve the administrator prompt. This removes the `PackstringLlamaSwap` service and its executable under `%ProgramFiles%\Packstring\Service`. Windows removes the virtual service account with the service. The service's settings, logs, remembered models and host identity under `%ProgramData%\Packstring` are left behind. Packstring's user data also remains:

- `%APPDATA%\Packstring` — settings, config, encrypted Hugging Face token, LAN key metadata and usage counters, presets, and host data.
- `%LOCALAPPDATA%\Packstring` — downloaded builds, logs, history, benchmarks, and calibration data.
- `%ProgramData%\Packstring` — service-owned logs, LAN usage counters, and state.

Delete those folders by hand only after stopping the service and confirming that you no longer need the data. Removing a model or build from the app also asks for confirmation first.

## Build from source

Use Windows PowerShell 5.1 or PowerShell 7. Install:

- Go 1.26 or newer, matching `go.mod`.
- Node.js 22, including npm.
- Git for Windows.

From the repository root, run:

```powershell
.\scripts\build.ps1
```

If your execution policy blocks the script, run it with a process-only bypass:

```powershell
powershell -ExecutionPolicy Bypass -File .\scripts\build.ps1
```

The script checks the tool versions, installs the pinned Wails CLI v3.1.0 and Task v3.53.1, runs `npm ci` in `frontend`, generates TypeScript bindings, builds the app, and prints the path to `bin\packstring.exe`. To also build the Linux agent tarball:

```powershell
.\scripts\build.ps1 -Agent
```

The agent is written to `dist\packstring-agent-0.0.0-local-linux-amd64.tar.gz`. The script stops after every failed native command and prints an install hint when a prerequisite is missing.

For contributor checks and the project rules, see [`CONTRIBUTING.md`](CONTRIBUTING.md). Maintainer-only release notes and the internal layout are in [`docs/MAINTAINING.md`](docs/MAINTAINING.md).

## Disclaimers and support

Packstring downloads GPU runtimes and llama.cpp builds from upstream releases. NVIDIA CUDA, AMD's HIP SDK, Intel's oneAPI Base Toolkit and Intel graphics drivers come under their own terms. They are not covered by Packstring's Apache-2.0 licence.

Model licences are the user's responsibility. Check the model card before downloading or using a model. Explore shows the licence from Hugging Face model metadata when it is available, but that display is not legal advice.

Gated models require your own Hugging Face token. Packstring stores that token encrypted with Windows DPAPI for your Windows account and sends it only to Hugging Face.

Packstring is provided without warranty. See the [Apache-2.0 licence](LICENSE), [NOTICE](NOTICE), and [third-party notices](THIRD_PARTY_NOTICES.md).

Questions belong in [GitHub Discussions](https://github.com/Packstring/packstring/discussions); use [Issues](https://github.com/Packstring/packstring/issues) for bugs and feature requests.

Issues are welcome and are answered on a best-effort basis by one maintainer. There is no SLA. Report suspected security issues through [`SECURITY.md`](SECURITY.md), not in a public issue.

## Contributing

Please read [`CONTRIBUTING.md`](CONTRIBUTING.md) before opening a pull request. The [roadmap](docs/ROADMAP.md) describes shipped work and planned features.
