<script lang="ts">
  import { onMount, untrack } from 'svelte';
  import { Browser, Events } from '@wailsio/runtime';
  import { errText } from './errText';
  import { BenchService, ConfigService, ModelsService, PresetsService } from '../bindings/github.com/packstring/packstring';
  import { BenchProgress } from '../bindings/events';
  import { guardSave } from './saveGuardState.svelte';
  import { formatBytes, gib } from './format';
  import ConfigDiff from './ConfigDiff.svelte';
  import TuneSettings from './TuneSettings.svelte';
  import type {
    BackendView,
    LibraryModel,
    LibraryView,
    PlacePlan,
    PlaceRequest,
  } from '../bindings/github.com/packstring/packstring/models';
  import type { ModelSummary } from '../bindings/github.com/packstring/packstring/internal/configstore/models';
  import type { Preset } from '../bindings/github.com/packstring/packstring/internal/presets/models';
  import type { GPU } from '../bindings/github.com/packstring/packstring/internal/gpu/models';
  import type { Release } from '../bindings/github.com/packstring/packstring/internal/builds/models';
  import type { Download } from '../bindings/github.com/packstring/packstring/models';
  import type { ConfigPreview } from '../bindings/github.com/packstring/packstring/models';
  import type { BenchSweepOptions, BenchSweepPlan, BenchSplitPlan } from '../bindings/github.com/packstring/packstring/models';
  import type { BenchProgress as BenchProgressModel } from '../bindings/github.com/packstring/packstring/models';
  import type { Record as BenchRecord } from '../bindings/github.com/packstring/packstring/internal/bench/models';
  import type { Recommendation } from '../bindings/github.com/packstring/packstring/internal/placement/models';
  import type { Tuning } from '../bindings/github.com/packstring/packstring/internal/lanes/models';

  // preselect: GPU index chosen from a lane's "+ Add model"; null = none.
  let { preselect = null, onAdded }: { preselect?: number | null; onAdded?: (id: string) => void } = $props();

  let lib = $state<LibraryView | null>(null);
  let builds = $state<BackendView[]>([]);
  let buildsLoad: Promise<void> | null = null;
  let buildsAgain = false;
  let loading = $state(true);
  let error = $state('');

  let query = $state('');
  let fitsOnly = $state(false);
  let selectedPath = $state('');
  let showHidden = $state(false);
  let showBuilds = $state(false);
  let presets = $state<Preset[]>([]);
  let configured = $state<ModelSummary[]>([]);
  let buildPins = $state<Record<string, boolean>>({});
  let buildPinPaths = $state<Record<string, string>>({});
  let switchOptions = $state<Record<string, BackendView[]>>({});
  let switchLoading = $state(false);
  let switchError = $state('');
  let switchPreview = $state<ConfigPreview | null>(null);
  let switchPreviewPin = $state<string | null>(null);
  let showPresets = $state(false);
  let presetName = $state('Chat');
  let presetViewName = $state('Chat');
  let presetDialog = $state<'save' | 'copy' | 'rename' | null>(null);
  let presetDialogSource = $state('');
  let presetDialogName = $state('');
  let presetDialogDescription = $state('');
  let presetDialogModelPath = $state('');
  let presetDialogOptions = $state<Preset['options']>([]);
  let presetDialogError = $state('');
  let presetDialogBusy = $state(false);
  let deletePresetName = $state('');
  let tuningModelID = $state<string | null>(null);

  let benchGPU = $state<number | null>(null);
  let benchMode = $state<'single' | 'sweep' | 'power' | 'split'>('single');
  let benchBuilds = $state<string[]>([]);
  let splitBuildPath = $state('');
  let splitPlan = $state<BenchSplitPlan | null>(null);
  let benchPreset = $state('quick');
  let benchResults = $state<BenchRecord[]>([]);
  let benchProgress = $state<BenchProgressModel | null>(null);
  let rechecking = $state('');
  let benchError = $state('');
  let benchCPUMoE = $state(0); // MoE layers whose experts stay on the CPU (-ncmoe)
  let loadCPUMoE = $state(0); // CPU expert layers for the placement form
  let benchSuggestNote = $state('');
  let suggesting = $state(false);
  let recommendations = $state<Recommendation[]>([]);
  let recommendationLoading = $state(false);
  let chosenRecommendation = $state(-1);
  let movePreview = $state<ConfigPreview | null>(null);
  let moveModelID = $state('');
  let moveGPU = $state(0);
  let moveBusy = $state(false);
  let splitPreview = $state<ConfigPreview | null>(null);
  let splitModelID = $state('');
  let splitBusy = $state(false);
  let sweepBuildPath = $state('');
  let sweepPlan = $state<BenchSweepPlan | null>(null);
  let sweepBatch = $state(false);
  let sweepKV = $state(false);
  let sweepFlash = $state(false);
  let sweepCPU = $state(false);
  let sweepThreads = $state(false);
  let sweepSort = $state<'tg' | 'pp'>('tg');
  let winnerPreview = $state<ConfigPreview | null>(null);
  let winnerBusy = $state(false);

  async function loadLibrary() {
    try {
      lib = await ModelsService.Library();
      error = '';
    } catch (e) {
      error = errText(e);
    } finally {
      loading = false;
    }
  }
  async function loadPresets() {
    try {
      presets = (await PresetsService.List()) ?? [];
      if (!presets.some((p) => p.name === presetName)) presetName = 'Chat';
      if (!presets.some((p) => p.name === presetViewName)) presetViewName = 'Chat';
    } catch (e) {
      error = errText(e);
    }
  }
  async function loadConfigured() {
    try {
      configured = (await ConfigService.Load()).models ?? [];
      const pins = await Promise.all(configured.map(async (m) => [m.id, await ModelsService.BuildPinned(m.id), await ModelsService.ModelBuildPin(m.id)] as const));
      buildPins = Object.fromEntries(pins.map(([id, pinned]) => [id, pinned]));
      buildPinPaths = Object.fromEntries(pins.map(([id, _pinned, pin]) => [id, pin?.buildPath || '']));
      void loadSwitchOptions(configured.map((m) => m.id));
    } catch {
      // The model library remains useful when config.yaml is not ready yet.
    }
  }
  async function loadBenchResults(path = selectedPath) {
    if (!path) {
      benchResults = [];
      return;
    }
    try {
      benchResults = (await BenchService.Results(path)) ?? [];
    } catch (e) {
      benchError = errText(e);
    }
  }
  // One Backends() call at a time. A call made while one is running doesn't
  // overlap it and isn't dropped either: it marks "again" and waits for that
  // load, which then fetches once more. So a refresh after Remove or Add
  // always sees the new list, even if a background poll was mid-flight.
  async function loadBuilds(): Promise<void> {
    if (buildsLoad) {
      buildsAgain = true;
      return buildsLoad;
    }
    buildsLoad = (async () => {
      try {
        do {
          buildsAgain = false;
          builds = (await ModelsService.Backends()) ?? [];
        } while (buildsAgain);
      } catch (e) {
        // The poll doesn't await this, so show the error rather than leave
        // an unhandled rejection; the next poll or refresh tries again.
        buildError = errText(e);
      } finally {
        buildsLoad = null;
      }
    })();
    return buildsLoad;
  }

  // ---- official llama.cpp builds ------------------------------------------
  let release = $state<Release | null>(null);
  let releaseError = $state('');
  let releaseLoading = $state(false);
  let downloads = $state<Download[]>([]);
  let buildError = $state('');

  async function checkRelease() {
    releaseLoading = true;
    releaseError = '';
    try {
      release = await ModelsService.LatestBuilds();
    } catch (e) {
      releaseError = errText(e);
    } finally {
      releaseLoading = false;
    }
  }
  async function refreshDownloads() {
    const before = downloads.filter((d) => d.state === 'running').length;
    downloads = (await ModelsService.Downloads()) ?? [];
    const now = downloads.filter((d) => d.state === 'running').length;
    if (now < before) await loadBuilds(); // one finished: list the new build
  }
  async function install(id: string) {
    buildError = '';
    try {
      await ModelsService.InstallBuild(id);
      await refreshDownloads();
    } catch (e) {
      buildError = errText(e);
    }
  }
  async function removeBuild(path: string) {
    buildError = '';
    try {
      await ModelsService.RemoveBuild(path);
      await loadBuilds();
    } catch (e) {
      buildError = errText(e);
    }
  }

  async function askRemoveBuild(b: BackendView) {
    // b.path is the build's llama-server.exe; the whole folder is removed.
    const parts = b.path.split(/[\\/]/).filter(Boolean);
    const folder = parts.length > 1 ? parts[parts.length - 2] : b.path;
    if (!window.confirm(`Remove ${folder} (${formatBytes(b.sizeBytes)})? No model in config.yaml uses it. The folder goes to the Recycle Bin, so you can restore it from there.`)) return;
    await removeBuild(b.path);
  }

  async function loadSwitchOptions(modelIDs: string[]) {
    switchLoading = true;
    switchError = '';
    try {
      const rows = await Promise.all(modelIDs.map(async (id) => [id, (await ModelsService.CompatibleBuilds(id)) ?? []] as const));
      switchOptions = Object.fromEntries(rows);
    } catch (e) {
      switchError = errText(e);
      switchOptions = {};
    } finally {
      switchLoading = false;
    }
  }

  async function previewSwitch(modelID: string, path: string) {
    switchError = '';
    switchPreviewPin = null;
    try {
      switchPreview = await ModelsService.PreviewSwitchBuild(modelID, path);
    } catch (e) {
      switchError = errText(e);
    }
  }

  async function saveSwitch() {
    const p = switchPreview;
    if (!p) return;
    try {
      if (!(await guardSave(`Switch ${p.id || 'the model'}'s build`))) return;
      const r = await ModelsService.SaveSwitchBuild(p.id || '', p);
      if (!r.switched) {
        switchError = r.error;
        return;
      }
      switchPreview = null;
      if (switchPreviewPin !== null) {
        await ModelsService.SetModelBuildPin(p.id || '', switchPreviewPin);
        buildPinPaths = { ...buildPinPaths, [p.id || '']: switchPreviewPin };
        buildPins = { ...buildPins, [p.id || '']: switchPreviewPin !== '' };
        switchPreviewPin = null;
      }
      await Promise.all([loadLibrary(), loadConfigured(), loadBuilds()]);
      if (selected?.inConfig?.length) await loadSwitchOptions(selected.inConfig);
    } catch (e) {
      switchError = errText(e);
    }
  }

  async function setBuildPin(modelID: string, pinned: boolean) {
    switchError = '';
    try {
      await ModelsService.SetBuildPin(modelID, pinned);
      buildPins = { ...buildPins, [modelID]: pinned };
    } catch (e) {
      switchError = errText(e);
    }
  }

  async function setExactBuildPin(modelID: string, path: string) {
    switchError = '';
    try {
      if (!path) {
        await ModelsService.SetModelBuildPin(modelID, '');
        buildPinPaths = { ...buildPinPaths, [modelID]: '' };
        buildPins = { ...buildPins, [modelID]: false };
        return;
      }
      switchPreviewPin = path;
      switchPreview = await ModelsService.PreviewUseBackend(modelID, path);
    } catch (e) {
      switchError = errText(e);
      switchPreviewPin = null;
    }
  }
  // An older build of the same type, e.g. "b12627" when b12631 is newest.
  const olderTag = (id: string) => {
    const re = new RegExp(`\\\\(b\\d+)-${id.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}\\\\llama-server\\.exe$`, 'i');
    for (const b of builds) {
      const m = b.source === 'Packstring' ? b.path.match(re) : null;
      if (m && m[1] !== release?.tag) return m[1];
    }
    return '';
  };
  const installedPath = (id: string) =>
    release ? builds.find((b) => b.source === 'Packstring' && b.path.toLowerCase().includes(`\\${release!.tag}-${id}\\`.toLowerCase()))?.path : undefined;
  const dl = (id: string) => (release ? downloads.find((d) => d.tag === release!.tag && d.flavor === id) : undefined);
  const mib = (b: number) => Math.round(b / 1048576);
  function openBuilds() {
    showBuilds = true;
    if (!release && !releaseLoading) checkRelease();
  }

  onMount(() => {
    loadLibrary();
    loadPresets();
    loadConfigured();
    loadBuilds();
    refreshDownloads();
    // Builds are checked in the background, downloads run in the background:
    // poll while either is in progress.
    const off = Events.On(BenchProgress, (event) => {
      const p = event.data as BenchProgressModel;
      if (p.modelPath !== selectedPath) return;
      benchProgress = p;
      benchError = p.error || ''; // clear a failed build's error when the next one runs
      if (p.result || p.state === 'finished' || p.state === 'failed' || p.state === 'cancelled') loadBenchResults(p.modelPath);
    });
    const t = setInterval(() => {
      if (builds.some((b) => !b.checked)) loadBuilds();
      if (downloads.some((d) => d.state === 'running')) refreshDownloads();
    }, 700);
    return () => { off(); clearInterval(t); };
  });

  const gpus = $derived(lib?.gpus ?? []);
  const hasIntelGPU = $derived(gpus.some((g) => g.vendor === 'intel'));
  const gpuBy = $derived(Object.fromEntries(gpus.map((g) => [g.index, g])) as Record<number, GPU>);
  const short = (g: GPU | undefined) => {
    if (!g) return '?';
    const m = g.name.match(/\b(?:RTX|GTX|RX|Arc)\s+(.*)$/i);
    return m ? m[1] : g.name;
  };
  const flavorHint = (framework: string) => {
    if (!hasIntelGPU) return '';
    if (framework === 'Vulkan') return 'Recommended for Intel GPUs';
    if (framework === 'SYCL') return 'Alternative for Intel GPUs';
    return '';
  };

  const fitRank: Record<string, number> = { loaded: -1, fits: 0, tight: 1, 'fits-when-free': 2, 'other-apps': 3, split: 4, 'wont-fit': 5 };
  const fitText: Record<string, string> = {
    loaded: 'Loaded',
    fits: 'Fits',
    tight: 'Tight',
    'fits-when-free': 'Fits when free',
    'other-apps': 'Close other apps',
    split: 'Split only',
    'wont-fit': "Won't fit",
  };

  const shown = $derived.by(() => {
    const q = query.trim().toLowerCase();
    return (lib?.models ?? [])
      .filter((m) => !q || `${m.name} ${m.folder} ${m.arch} ${m.quant}`.toLowerCase().includes(q))
      .filter((m) => !fitsOnly || m.overall === 'loaded' || m.overall === 'fits' || m.overall === 'tight' || m.overall === 'fits-when-free')
      .sort((a, b) => fitRank[a.overall] - fitRank[b.overall] || a.name.localeCompare(b.name));
  });
  const selected = $derived(lib?.models?.find((m) => m.path === selectedPath) ?? null);
  const viewedPreset = $derived(presets.find((p) => p.name === presetViewName) ?? null);

  const benchGPUModel = $derived(gpuBy[benchGPU ?? -1]);
  const benchOptions = $derived.by(() => {
    const index = benchGPU;
    return index === null ? [] : builds.filter((b) => b.checked && !b.error && !!b.benchPath && (b.gpus ?? []).includes(index));
  });
  const sweepOptions = $derived.by((): BenchSweepOptions => ({
    batch: sweepBatch ? [512, 1024, 2048] : [],
    ubatch: sweepBatch ? [256, 512] : [],
    flashAttn: sweepFlash ? ['on', 'off'] : [],
    cacheTypeK: sweepKV ? ['f16', 'q8_0'] : [],
    cacheTypeV: sweepKV ? ['f16', 'q8_0'] : [],
    cpuMoe: sweepCPU && selected?.experts ? [...new Set([0, 1, 2, 3].map((n) => Math.min(n, selected.layers || n)))] : [],
    threads: sweepThreads ? [8, 16] : [],
  }));
  const benchSplitOptions = $derived.by(() => {
    const indexes = gpus.map((g) => g.index);
    return builds.filter((b) => b.checked && !b.error && b.framework === 'Vulkan' && !!b.benchPath && indexes.length === 2 && indexes.every((i) => (b.gpus ?? []).includes(i)));
  });
  // Single-GPU results, matched to a GPU by name: GPU numbers can change
  // between runs (the 4070 Ti SUPER was GPU 2 when benchmarked, GPU 1 later).
  // Unnamed records fall back to the number. Split results are listed apart.
  const benchRowsFor = (gpu: number) => {
    const name = gpuBy[gpu]?.name ?? '';
    return benchResults.filter((r) => !r.splitRatio && (r.gpuName && name ? r.gpuName.trim().toLowerCase() === name.trim().toLowerCase() : r.gpu === gpu) && r.preset === benchPreset);
  };
  const benchSplitRows = $derived(benchResults.filter((r) => !!r.splitRatio && r.preset === benchPreset && (!splitBuildPath || r.buildPath === splitBuildPath)));
  const sweepRows = $derived.by(() => {
    if (!selected || benchGPU === null || !sweepBuildPath) return [];
    const name = gpuBy[benchGPU]?.name?.trim().toLowerCase() ?? '';
    return benchResults.filter((r) => !r.splitRatio && r.preset === benchPreset && r.buildPath === sweepBuildPath &&
      (r.gpuName?.trim().toLowerCase() === name || (!r.gpuName && r.gpu === benchGPU)))
      .sort((a, b) => (sweepSort === 'tg' ? b.tgTokS - a.tgTokS : b.ppTokS - a.ppTokS));
  });
  const powerRows = $derived.by(() => {
    if (!selected || benchGPU === null || !sweepBuildPath) return [];
    const name = gpuBy[benchGPU]?.name?.trim().toLowerCase() ?? '';
    return benchResults.filter((r) => (r.powerLimitW ?? 0) > 0 && r.preset === benchPreset && r.buildPath === sweepBuildPath &&
      (r.gpuName?.trim().toLowerCase() === name || (!r.gpuName && r.gpu === benchGPU)))
      .sort((a, b) => (a.powerLimitW ?? 0) - (b.powerLimitW ?? 0));
  });
  const powerSuggested = $derived.by(() => {
    const stock = powerRows.find((r) => r.powerStock)?.tgTokS ?? powerRows[0]?.tgTokS ?? 0;
    return powerRows.filter((r) => stock > 0 && r.tgTokS >= stock * 0.95).sort((a, b) => (b.tokPerWatt ?? 0) - (a.tokPerWatt ?? 0))[0] ?? null;
  });
  const fastest = (rows: BenchRecord[], field: 'ppTokS' | 'tgTokS') => Math.max(...rows.map((r) => r[field]), 0);
  // Name a result's build so CUDA, Vulkan and ROCm runs of the same llama.cpp
  // version can be told apart: the installed build's label ("b12627 CUDA
  // 12.4"), else its folder ("b12627-vulkan"). Older records stored
  // "llama-server" as the flavor, so the path is used, not buildFlavor.
  const benchBuildName = (r: BenchRecord) => {
    if (!r.buildPath) return r.buildTag || '';
    const key = (p: string) => (p || '').replace(/\//g, '\\').toLowerCase();
    const b = builds.find((x) => key(x.path) === key(r.buildPath));
    if (b?.label) return b.label.replace(/^llama\.cpp\s+/i, '');
    const parts = r.buildPath.split(/[\\/]/).filter(Boolean);
    return parts.length > 1 ? parts[parts.length - 2] : r.buildTag || r.buildPath;
  };

  $effect(() => {
    const options = benchSplitOptions;
    if (!options.some((b) => b.path === splitBuildPath)) splitBuildPath = options[0]?.path ?? '';
  });

  $effect(() => {
    const options = benchOptions;
    if (!options.some((b) => b.path === sweepBuildPath)) sweepBuildPath = options[0]?.path ?? '';
  });

  $effect(() => {
    const path = selectedPath;
    const gpu = benchGPU;
    const build = sweepBuildPath;
    if (benchMode !== 'sweep' || !path || gpu === null || !build) {
      sweepPlan = null;
      return;
    }
    let active = true;
    const t = setTimeout(async () => {
      try {
        const next = await BenchService.SweepPlan(path, gpu, build, benchPreset, sweepOptions);
        if (active) sweepPlan = next;
      } catch (e) {
        if (active) {
          sweepPlan = null;
          benchError = errText(e);
        }
      }
    }, 150);
    return () => { active = false; clearTimeout(t); };
  });

  $effect(() => {
    const path = selectedPath;
    const build = splitBuildPath;
    if (benchMode !== 'split' || !path || !build) {
      splitPlan = null;
      return;
    }
    let active = true;
    const t = setTimeout(async () => {
      try {
        const next = await BenchService.SplitPlan(path, build);
        if (active) splitPlan = next;
      } catch (e) {
        if (active) {
          splitPlan = null;
          benchError = errText(e);
        }
      }
    }, 150);
    return () => { active = false; clearTimeout(t); };
  });

  $effect(() => {
    const path = selectedPath;
    if (!path) {
      benchResults = [];
      return;
    }
    loadBenchResults(path);
  });
  $effect(() => {
    const options = benchOptions.map((b) => b.path);
    if (!options.length) {
      benchBuilds = [];
      return;
    }
    const kept = benchBuilds.filter((p) => options.includes(p));
    benchBuilds = kept.length ? kept : options;
  });

  // ---- load form ----------------------------------------------------------
  let selGPUs: number[] = $state([]);
  let share = $state(60);
  let backend = $state('');
  let backendManual = $state(false);
  let ctx = $state(8192);
  let kv = $state('f16');
  let flashAttn = $state('on');

  // Picking a preset fills the form's own fields, so the form shows what will
  // be written; the backend then applies only the preset's other options.
  function presetPicked() {
    const opts = presets.find((p) => p.name === presetName)?.options ?? [];
    const val = (f: string) => opts.find((o) => o.flag === f && o.hasValue)?.value;
    const c = Number(val('--ctx-size'));
    if (c > 0) ctx = selected?.maxCtx ? Math.min(c, selected.maxCtx) : c;
    const k = val('--cache-type-k');
    if (k) kv = k;
    const fa = val('--flash-attn');
    if (fa) flashAttn = fa;
  }
  let vision = $state(true);
  let extraArgs = $state('--jinja');
  let id = $state('');
  let name = $state('');
  let plan = $state<PlacePlan | null>(null);
  let busy = $state(false);
  let result = $state('');
  let addPreview = $state<ConfigPreview | null>(null);
  let addPreviewLoad = false;

  let recommendationRequest = 0;
  async function loadRecommendations(path: string, applyTop: boolean) {
    const mine = ++recommendationRequest;
    recommendationLoading = true;
    try {
      const next = (await ModelsService.Recommendations(path)) ?? [];
      if (mine !== recommendationRequest || selectedPath !== path) return;
      recommendations = next;
      chosenRecommendation = -1;
      if (applyTop && next[0]) applyRecommendation(next[0], 0);
    } catch (e) {
      if (mine === recommendationRequest) recommendations = [];
    } finally {
      if (mine === recommendationRequest) recommendationLoading = false;
    }
  }

  function applyRecommendation(r: Recommendation, index: number) {
    selGPUs = [...(r.gpus ?? [])];
    if (selGPUs.length === 2 && r.split?.length === 2) share = r.split[0];
    ctx = r.context || ctx;
    loadCPUMoE = r.cpuExpertLayers || 0;
    backend = r.buildPath || '';
    chosenRecommendation = index;
  }

  // Choosing a model resets the form to sensible defaults (like LM Studio).
  function choose(m: LibraryModel) {
    selectedPath = m.path;
    result = '';
    id = '';
    name = '';
    ctx = Math.min(lib?.defaultCtx ?? 8192, m.maxCtx || 8192);
    vision = !!m.mmproj;
    if (preselect !== null && gpuBy[preselect]) {
      selGPUs = [preselect];
    } else {
      const fit = (m.fits ?? []).find((f) => f.status === 'fits') ?? (m.fits ?? []).find((f) => f.status === 'tight') ?? (m.fits ?? []).find((f) => f.status === 'fits-when-free');
      selGPUs = fit ? [fit.gpu] : m.overall === 'split' ? gpus.map((g) => g.index) : gpus.length ? [gpus[0].index] : [];
    }
    if (selGPUs.length === 2) share = defaultShare();
    backend = '';
    backendManual = false;
    presetName = 'Chat';
    loadSwitchOptions(m.inConfig ?? []);
    benchGPU = (m.fits ?? []).find((f) => f.status === 'fits')?.gpu ?? (m.fits ?? [])[0]?.gpu ?? gpus[0]?.index ?? null;
    benchMode = 'single';
    benchBuilds = [];
    splitBuildPath = '';
    splitPlan = null;
    benchProgress = null;
    benchError = '';
    benchCPUMoE = 0;
    loadCPUMoE = 0;
    benchSuggestNote = '';
    sweepBuildPath = '';
    sweepPlan = null;
    sweepBatch = false;
    sweepKV = false;
    sweepFlash = false;
    sweepCPU = false;
    sweepThreads = false;
    recommendations = [];
    chosenRecommendation = -1;
    loadRecommendations(m.path, preselect === null);
  }

  function defaultShare() {
    const [a, b] = selGPUs.map((i) => gpuBy[i]);
    return a && b ? Math.round((a.totalMiB / (a.totalMiB + b.totalMiB)) * 100) : 50;
  }

  function toggleGPU(i: number) {
    selGPUs = selGPUs.includes(i) ? selGPUs.filter((x) => x !== i) : [...selGPUs, i];
    if (selGPUs.length === 2) share = defaultShare();
    backend = '';
    backendManual = false;
  }

  // Builds that can see every selected GPU. The Go plan chooses the automatic
  // build from benchmark records; this list remains the manual override.
  const usable = $derived(builds.filter((b) => b.checked && !b.error && selGPUs.every((g) => (b.gpus ?? []).includes(g))));
  const checking = $derived(builds.some((b) => !b.checked));

  const request = $derived.by(() => {
    // Build checks finish asynchronously; keep the plan reactive to them even
    // while the automatic backend value is still blank.
    void builds.length;
    return selected
      ? {
          model: selected.path,
          mmproj: vision && selected.mmproj ? selected.mmproj : '',
          gpus: selGPUs,
          split: selGPUs.length === 2 ? [share, 100 - share] : null,
          backend: backendManual ? backend : '',
          ctx,
          kv,
          flashAttn,
          extraArgs,
          cpuExpertLayers: loadCPUMoE,
          id,
          name,
          preset: presetName,
        }
      : null;
  });

  $effect(() => {
    const r = request;
    if (!r) {
      plan = null;
      return;
    }
    let active = true;
    const t = setTimeout(async () => {
      const nextPlan = await ModelsService.Plan(r);
      if (active) {
        plan = nextPlan;
        if (!backendManual && nextPlan.backend) backend = nextPlan.backend;
      }
    }, 200);
    return () => {
      active = false;
      clearTimeout(t);
    };
  });

  async function add(load: boolean) {
    if (!request) return;
    const req = request;
    busy = true;
    result = '';
    try {
      addPreview = await ModelsService.PreviewAdd(req);
      addPreviewLoad = load;
    } catch (e) {
      result = errText(e);
    } finally {
      busy = false;
    }
  }

  async function saveAdd() {
    const p = addPreview;
    if (!p || !request) return;
    if (!(await guardSave(`Adding ${request.name || request.id || 'the model'}`))) return;
    busy = true;
    try {
      const r = await ModelsService.SaveAdd(p, addPreviewLoad);
      addPreview = null;
      if (r.saved) {
        result = addPreviewLoad ? `Added ${r.id}; loading it now.` : `Added ${r.id} to llama-swap.`;
        await loadLibrary();
        await loadConfigured();
        onAdded?.(r.id);
      } else {
        result = r.error || 'Not saved';
        for (const problem of r.problems ?? []) result += `\n${problem.line ? 'line ' + problem.line + ': ' : ''}${problem.message}`;
      }
    } catch (e) {
      result = errText(e);
    } finally {
      busy = false;
    }
  }

  function cancelAdd() {
    addPreview = null;
  }

  async function addFolder() {
    if (await ModelsService.AddFolder()) await loadLibrary();
  }
  async function removeFolder(p: string) {
    await ModelsService.RemoveFolder(p);
    await loadLibrary();
    await loadBuilds();
  }
  async function addBuild() {
    if (await ModelsService.AddBackend()) await loadBuilds();
  }

  async function runBenchmark() {
    if (!selected) return;
    benchError = '';
    if (benchMode === 'split') {
      if (!splitBuildPath) return;
      const total = splitPlan?.candidates?.filter((c) => c.fits).length ?? 0;
      benchProgress = { modelPath: selected.path, state: 'running', buildPath: splitBuildPath, buildLabel: splitPlan?.buildLabel ?? '', completed: 0, total, message: 'Starting split benchmark…', error: '' };
      try {
        await BenchService.RunSplit(selected.path, splitBuildPath, benchPreset);
      } catch (e) {
        benchProgress = null;
        benchError = errText(e);
      }
      return;
    }
    if (benchMode === 'sweep') {
      if (benchGPU === null || !sweepBuildPath || !sweepPlan) {
        benchError = 'Choose a GPU and a sweep build with at least one fitting combination.';
        return;
      }
      benchProgress = { modelPath: selected.path, state: 'running', buildPath: sweepBuildPath, buildLabel: sweepPlan.buildLabel, completed: 0, total: sweepPlan.selectedCount, message: 'Starting settings sweep…', error: '' };
      try {
        await BenchService.RunSweep(selected.path, benchGPU, sweepBuildPath, benchPreset, sweepOptions);
      } catch (e) {
        benchProgress = null;
        benchError = errText(e);
      }
      return;
    }
    if (benchMode === 'power') {
      if (benchGPU === null || !sweepBuildPath) {
        benchError = 'Choose a GPU and a checked build with llama-bench.exe.';
        return;
      }
      benchProgress = { modelPath: selected.path, state: 'running', buildPath: sweepBuildPath, buildLabel: '', completed: 0, total: 5, message: 'Starting power sweep…', error: '' };
      try {
        await BenchService.PowerSweep(selected.path, benchGPU, sweepBuildPath, benchPreset);
      } catch (e) {
        benchProgress = null;
        benchError = errText(e);
      }
      return;
    }
    if (benchGPU === null || !benchBuilds.length) return;
    let cpuMoE = selected.experts > 0 ? Math.max(0, Math.floor(Number(benchCPUMoE) || 0)) : 0;
    if (selected.experts > 0) {
      // Too few CPU layers would just fail the fit check (or, on NVIDIA,
      // spill into shared memory); use the fewest that fit instead.
      // Ask the service directly so the box isn't touched unless it must rise.
      const asked = cpuMoE;
      try {
        const fewest = await BenchService.SuggestCPUMoE(selected.path, benchGPU);
        if (fewest >= 0 && fewest > asked) {
          cpuMoE = benchCPUMoE = fewest;
          benchSuggestNote = `Raised from ${asked} to ${fewest} CPU layers: fewer don't fit the free VRAM.`;
        }
      } catch {
        // Run anyway; its own fit check reports the problem.
      }
    }
    benchProgress = { modelPath: selected.path, state: 'running', buildPath: '', buildLabel: '', completed: 0, total: benchBuilds.length, message: 'Starting benchmark…', error: '' };
    try {
      await BenchService.Run(selected.path, benchGPU, benchBuilds, benchPreset, cpuMoE);
    } catch (e) {
      benchProgress = null;
      benchError = errText(e);
    }
  }

  /** Fills in the fewest CPU expert layers that fit the chosen GPU and says
   * why. Returns the number, or null if it couldn't be worked out. */
  // Only the latest request may update the panel: an earlier one finishing
  // late (the choice changed meanwhile) must not clear "suggesting" or
  // overwrite the newer answer.
  let suggestRequest = 0;
  async function suggestCPUMoE(): Promise<number | null> {
    if (!selected || benchGPU === null) return null;
    const path = selected.path, gpu = benchGPU, gpuName = benchGPUModel?.name ?? 'this GPU';
    const mine = ++suggestRequest;
    suggesting = true;
    benchSuggestNote = 'Working out how many layers fit…';
    try {
      const n = await BenchService.SuggestCPUMoE(path, gpu);
      if (mine !== suggestRequest || selectedPath !== path || benchGPU !== gpu) return null;
      if (n < 0) {
        benchSuggestNote = `Doesn't fit ${gpuName} even with every layer's experts on the CPU.`;
        return null;
      }
      benchCPUMoE = n;
      benchSuggestNote = n === 0
        ? `Fits ${gpuName} without any CPU layers.`
        : `${n} is the fewest that fit ${gpuName}'s free VRAM now. Fewer can spill into shared memory, which is much slower; more fit but run slower too.`;
      return n;
    } catch (e) {
      if (mine === suggestRequest) benchSuggestNote = `Couldn't work out the CPU layers: ${errText(e)}`;
      return null;
    } finally {
      if (mine === suggestRequest) suggesting = false;
    }
  }

  // For a MoE model, fill in the CPU expert layers whenever the model or GPU
  // changes, so it doesn't take a failed run and a click to find them.
  // Keyed on model + GPU only: a library reload mustn't overwrite a number the
  // user typed.
  let suggestedFor = '';
  $effect(() => {
    const key = selected && selected.experts > 0 && benchGPU !== null ? `${selected.path}|${benchGPU}` : '';
    if (key === suggestedFor) return;
    suggestedFor = key; // also when empty, so returning to a MoE model suggests again
    if (key) untrack(() => suggestCPUMoE());
  });

  async function cancelBenchmark() {
    try {
      await BenchService.Cancel();
    } catch (e) {
      benchError = errText(e);
    }
  }

  const configuredFor = (r: BenchRecord) => (selected?.inConfig ?? []).find((id) => {
    const model = configured.find((m) => m.id === id);
    return !!model && model.cmd.toLowerCase().includes(r.buildPath.toLowerCase());
  });

  async function useBenchmarkBuild(r: BenchRecord) {
    const id = selected?.inConfig?.[0];
    if (!id) return;
    benchError = '';
    try {
      movePreview = await ModelsService.PreviewMoveToBuild(id, r.gpu, r.buildPath);
      moveModelID = id;
      moveGPU = r.gpu;
    } catch (e) {
      benchError = errText(e);
    }
  }

  async function recheckBenchmark(r: BenchRecord) {
    const id = selected?.inConfig?.[0];
    if (!id) {
      benchError = 'Add this model to llama-swap before re-checking it.';
      return;
    }
    rechecking = `${r.buildPath}|${r.date}`;
    benchError = '';
    try {
      if (r.splitRatio) await BenchService.CompareBackends(id);
      else await BenchService.Recheck(selectedPath, id, r.gpu, r.buildPath);
    } catch (e) {
      benchError = errText(e);
    } finally {
      rechecking = '';
    }
  }

  function splitNumbers(raw: string): number[] | null {
    const values = raw.split('/').map((x) => Number(x));
    return values.length === 2 && values.every((x) => Number.isFinite(x) && x > 0) ? values.map((x) => Math.round(x)) : null;
  }

  async function useBenchmarkSplit(r: BenchRecord) {
    const id = selected?.inConfig?.[0];
    const split = splitNumbers(r.splitRatio || '');
    // Without a split plan (One GPU mode), use the two discrete GPUs, so a
    // saved split result can be applied from either mode.
    const gpuIndexes = splitPlan?.gpus?.length ? splitPlan.gpus : gpus.filter((g) => !g.integrated).map((g) => g.index);
    if (!id || !split || gpuIndexes.length !== 2) {
      if (id && split) benchError = 'Applying a split needs exactly two GPUs.';
      return;
    }
    benchError = '';
    try {
      splitPreview = await ModelsService.PreviewSplit(id, gpuIndexes, split, r.buildPath);
      splitModelID = id;
    } catch (e) {
      benchError = errText(e);
    }
  }

  async function saveSplit() {
    const p = splitPreview;
    if (!p) return;
    if (!(await guardSave(`Using the ${p.notes?.[0] || 'measured split'}`))) return;
    splitBusy = true;
    try {
      const r = await ModelsService.SaveSplit(splitModelID, p);
      splitPreview = null;
      if (!r.moved) benchError = r.error || 'The split was not selected.';
      await loadConfigured();
      await loadLibrary();
    } catch (e) {
      benchError = errText(e);
    } finally {
      splitBusy = false;
    }
  }

  function tuningForResult(r: BenchRecord): Tuning {
    const s = r.settings ?? {};
    return {
      ctx: '', gpuLayers: '', parallel: '', temp: '', topP: '', repeatPenalty: '', cacheRam: '',
      batch: s.batch ? String(s.batch) : '', ubatch: s.ubatch ? String(s.ubatch) : '',
      kv: s.cacheTypeK ?? '', kvV: s.cacheTypeV ?? '', flashAttn: s.flashAttn ?? '',
      cpuMoe: s.cpuMoe !== undefined ? String(s.cpuMoe) : '', threads: s.threads ? String(s.threads) : '',
      chatTemplate: '', chatTemplateFile: '', jinja: false,
    };
  }

  async function applySweepWinner(r: BenchRecord) {
    const id = selected?.inConfig?.[0];
    if (!id) {
      benchError = 'Add this model to llama-swap before applying benchmark settings.';
      return;
    }
    benchError = '';
    try {
      winnerPreview = await ModelsService.PreviewTune(id, tuningForResult(r));
    } catch (e) {
      benchError = errText(e);
    }
  }

  async function saveSweepWinner() {
    const p = winnerPreview;
    if (!p) return;
    const id = selected?.inConfig?.[0] ?? 'model';
    if (!(await guardSave(`Apply the measured settings to ${id}`))) return;
    winnerBusy = true;
    try {
      const result = await ModelsService.SaveTune(id, p);
      if (!result.tuned) {
        benchError = result.error || 'The measured settings were not saved.';
        return;
      }
      winnerPreview = null;
      await loadConfigured();
    } catch (e) {
      benchError = errText(e);
    } finally {
      winnerBusy = false;
    }
  }

  async function saveSweepWinnerPreset(r: BenchRecord) {
    if (!selected) return;
    const s = r.settings ?? {};
    try {
      await PresetsService.Save({
        name: `${selected.name} measured winner`, description: `Best measured settings from ${benchBuildName(r)}`,
        modelPath: selected.path, builtIn: false,
        options: [
          s.batch ? { flag: '--batch-size', value: String(s.batch), hasValue: true } : null,
          s.ubatch ? { flag: '--ubatch-size', value: String(s.ubatch), hasValue: true } : null,
          s.cacheTypeK ? { flag: '--cache-type-k', value: s.cacheTypeK, hasValue: true } : null,
          s.cacheTypeV ? { flag: '--cache-type-v', value: s.cacheTypeV, hasValue: true } : null,
          s.flashAttn ? { flag: '--flash-attn', value: s.flashAttn, hasValue: true } : null,
          s.cpuMoe !== undefined ? { flag: '--n-cpu-moe', value: String(s.cpuMoe), hasValue: true } : null,
          s.threads ? { flag: '--threads', value: String(s.threads), hasValue: true } : null,
        ].filter((x): x is { flag: string; value: string; hasValue: true } => !!x),
      });
      await loadPresets();
    } catch (e) {
      benchError = errText(e);
    }
  }

  async function saveMove() {
    const p = movePreview;
    if (!p) return;
    if (!(await guardSave(`Using the faster build for ${moveModelID}`))) return;
    moveBusy = true;
    try {
      const r = await ModelsService.SaveMove(moveModelID, moveGPU, p);
      movePreview = null;
      if (!r.moved) benchError = r.error || 'The build was not selected.';
      await loadConfigured();
      await loadLibrary();
    } catch (e) {
      benchError = errText(e);
    } finally {
      moveBusy = false;
    }
  }

  async function saveAsPreset(model: ModelSummary) {
    try {
      const p = await PresetsService.FromCommand(model.cmd);
      const tuned = await ModelsService.Tune(model.id);
      presetDialog = 'save';
      presetDialogSource = '';
      presetDialogModelPath = tuned.modelPath;
      presetDialogName = `${model.name || model.id} settings`;
      presetDialogDescription = `Settings from ${model.id}`;
      presetDialogOptions = p.options ?? [];
      presetDialogError = '';
    } catch (e) {
      error = errText(e);
    }
  }

  function copyPreset(p: Preset) {
    presetDialog = 'copy';
    presetDialogSource = p.name;
    presetDialogModelPath = p.modelPath ?? '';
    presetDialogName = `${p.name} copy`;
    presetDialogDescription = p.description;
    presetDialogOptions = p.options ?? [];
    presetDialogError = '';
  }

  function renamePreset(p: Preset) {
    presetDialog = 'rename';
    presetDialogSource = p.name;
    presetDialogModelPath = p.modelPath ?? '';
    presetDialogName = p.name;
    presetDialogDescription = p.description;
    presetDialogOptions = p.options ?? [];
    presetDialogError = '';
  }

  async function finishPresetDialog() {
    const name = presetDialogName.trim();
    if (!name) {
      presetDialogError = 'Enter a preset name.';
      return;
    }
    presetDialogBusy = true;
    presetDialogError = '';
    try {
      if (presetDialog === 'rename') {
        await PresetsService.Rename(presetDialogSource, name);
      } else {
        await PresetsService.Save({ name, description: presetDialogDescription.trim(), modelPath: presetDialogModelPath, options: presetDialogOptions, builtIn: false });
      }
      presetDialog = null;
      await loadPresets();
      presetViewName = name;
    } catch (e) {
      presetDialogError = errText(e);
    } finally {
      presetDialogBusy = false;
    }
  }

  async function deletePreset(name: string) {
    if (deletePresetName !== name) {
      deletePresetName = name;
      return;
    }
    presetDialogBusy = true;
    try {
      await PresetsService.Delete(name);
      deletePresetName = '';
      await loadPresets();
    } catch (e) {
      error = errText(e);
    } finally {
      presetDialogBusy = false;
    }
  }

  const barPct = (need: number, total: number) => Math.min(100, (need / Math.max(total, 1)) * 100);
  const modelBytes = $derived((lib?.models ?? []).reduce((sum, m) => sum + m.fileMiB * 1048576, 0));
  const buildBytes = $derived(builds.reduce((sum, b) => sum + b.sizeBytes, 0));
</script>

<header class="page-head">
  <div>
    <h1>Library</h1>
    <p>The .gguf files in your model folders, which GPU each one fits on, and adding them to llama-swap.</p>
  </div>
  <div class="actions">
    <input class="search" placeholder="Search models" bind:value={query} />
    <label class="check"><input type="checkbox" bind:checked={fitsOnly} /> Fits only</label>
    <button onclick={addFolder}>Add folder…</button>
  </div>
</header>

<section class="library">
  <section class="card preset-box">
    <div class="row between wrap">
      <div>
        <h3>Presets</h3>
        <span class="muted small">Reusable llama-server settings for different kinds of work.</span>
      </div>
      <button class="sm" onclick={() => (showPresets = !showPresets)}>{showPresets ? 'Hide presets' : 'Manage presets'}</button>
    </div>
    {#if showPresets}
      <div class="preset-layout">
        <div class="preset-list">
          {#each presets as p (p.name)}
            <button class="preset-item" class:sel={p.name === presetViewName} onclick={() => { presetViewName = p.name; deletePresetName = ''; }}>
              <span class="row between"><strong>{p.name}</strong>{#if p.builtIn}<span class="muted small">built-in</span>{/if}</span>
              <span class="muted small ellipsis">{p.description}</span>
            </button>
          {/each}
        </div>
        {#if viewedPreset}
          <div class="preset-detail">
            <div class="row between wrap">
              <div><h3>{viewedPreset.name}</h3><p class="muted small">{viewedPreset.description}</p></div>
              <div class="row">
                <button class="sm" onclick={() => copyPreset(viewedPreset!)}>Copy…</button>
                {#if !viewedPreset.builtIn}
                  <button class="sm" onclick={() => renamePreset(viewedPreset!)}>Rename…</button>
                  <button class="danger sm" disabled={presetDialogBusy} onclick={() => deletePreset(viewedPreset!.name)}>{deletePresetName === viewedPreset.name ? 'Delete?' : 'Delete'}</button>
                {/if}
              </div>
            </div>
            <div class="option-list">
              {#each viewedPreset.options ?? [] as option}
                <code>{option.flag}{option.hasValue ? ` ${option.value}` : ''}</code>
              {:else}<span class="muted small">No preset options.</span>{/each}
            </div>
          </div>
        {/if}
      </div>
      {#if configured.length}
        <div class="configured-presets">
          <span class="lbl">Configured models</span>
          {#each configured as model (model.id)}
            {@const pinPath = buildPinPaths[model.id] ?? ''}
            <div class="row between wrap configured-row">
              <span><strong>{model.id}</strong>{#if model.name} <span class="muted small">{model.name}</span>{/if}</span>
              <div class="row wrap">
                <button class="link" onclick={() => (tuningModelID = model.id)}>Tune settings</button>
                <button class="link" onclick={() => saveAsPreset(model)}>Save as preset…</button>
                <label class="small"><input type="checkbox" checked={buildPins[model.id] ?? false} onchange={(e) => setBuildPin(model.id, (e.currentTarget as HTMLInputElement).checked)} /> Keep this build</label>
                <select class="small" aria-label="Build pin for {model.id}" value={pinPath} onchange={(e) => setExactBuildPin(model.id, e.currentTarget.value)}>
                  <option value="">Follow lane build</option>
                  {#if pinPath && !(switchOptions[model.id] ?? []).some((b) => b.path === pinPath)}<option value={pinPath}>Pinned build</option>{/if}
                  {#each switchOptions[model.id] ?? [] as b (b.path)}<option value={b.path}>{b.label}</option>{/each}
                </select>
              </div>
              {#if switchOptions[model.id]?.length}
                <div class="row wrap switch-row small">
                  <span class="muted">Switch build:</span>
                  <select aria-label="Switch build for {model.id}" onchange={(e) => previewSwitch(model.id, (e.currentTarget as HTMLSelectElement).value)}>
                    <option value="">Choose an installed compatible build…</option>
                    {#each switchOptions[model.id] as b (b.path)}<option value={b.path}>{b.label} · {formatBytes(b.sizeBytes)}</option>{/each}
                  </select>
                </div>
              {:else if switchLoading}
                <span class="muted small">Checking compatible builds…</span>
              {/if}
            </div>
          {/each}
        </div>
      {/if}
    {/if}
  </section>

  {#if tuningModelID}
    <TuneSettings modelID={tuningModelID} onClose={() => (tuningModelID = null)} onSaved={loadConfigured} />
  {/if}

  <div class="dirs small">
    {#each lib?.dirs ?? [] as d (d.path)}
      <span class="chip" class:missing={!d.exists} title={d.path}>
        {d.source === 'LM Studio' ? 'LM Studio: ' : ''}{d.path}
        <button class="x" aria-label="Stop scanning {d.path}" onclick={() => removeFolder(d.path)}>×</button>
      </span>
    {:else}
      <span class="muted">No model folders yet. Add the folder where your .gguf files are.</span>
    {/each}
  </div>
  <p class="muted small storage">Storage: {formatBytes(modelBytes)} in model files · {formatBytes(buildBytes)} in llama-server builds · {formatBytes(modelBytes + buildBytes)} total</p>

  {#if error}<p class="err">{error}</p>{/if}
  {#if switchError}<p class="err small">{switchError}</p>{/if}

  <p class="muted small fit-note">“Fits when free”: llama-swap will unload its other models to make room. “Close other apps”: it fits the card, but not beside the VRAM other apps (LM Studio, games) are using, which llama-swap can’t free.</p>

  <div class="split-view">
    <div class="list" role="listbox" aria-label="Models">
      {#if loading}
        <p class="muted pad">Reading model files…</p>
      {/if}
      {#each shown as m (m.path)}
        <button class="item" class:sel={m.path === selectedPath} role="option" aria-selected={m.path === selectedPath} onclick={() => choose(m)}>
          <div class="row between">
            <strong class="ellipsis">{m.name}</strong>
            <span class="fit {m.overall}">{fitText[m.overall]}</span>
          </div>
          <div class="muted small ellipsis">{m.folder || m.root}</div>
          <div class="row wrap small meta">
            {#if m.params}<span>{m.params}</span>{/if}
            {#if m.quant}<span>{m.quant}</span>{/if}
            <span>{m.arch}</span>
            <span>{gib(m.fileMiB)} GiB</span>
            {#if m.mmproj}<span class="tag">vision</span>{/if}
            {#if m.inConfig?.length}<span class="tag on">in llama-swap</span>{/if}
          </div>
          <div class="row wrap small">
            {#each m.fits ?? [] as f}
              <span class="dot {f.status}" title="{gpuBy[f.gpu]?.name}: {fitText[f.status]} (~{gib(f.needMiB)} GiB; {gib(f.marginMiB)} GiB margin; {f.source})">{short(gpuBy[f.gpu])}</span>
            {/each}
          </div>
        </button>
      {:else}
        {#if !loading}<p class="muted pad">No models match.</p>{/if}
      {/each}
      {#if lib?.hidden?.length}
        <button class="link pad" onclick={() => (showHidden = !showHidden)}>
          {lib.hidden.length} file{lib.hidden.length === 1 ? '' : 's'} hidden {showHidden ? '▴' : '▾'}
        </button>
        {#if showHidden}
          <ul class="hidden small">
            {#each lib.hidden as h}<li title={h.path}><strong>{h.name}</strong>: {h.reason}</li>{/each}
          </ul>
        {/if}
      {/if}
    </div>

    <div class="detail card">
      {#if !selected}
        <p class="muted pad">Pick a model to see where it fits and load it onto a GPU.</p>
      {:else}
        <h3 class="ellipsis" title={selected.path}>{selected.name}</h3>
        <p class="muted small ellipsis" title={selected.path}>{selected.path}</p>
        {#each selected.inConfig ?? [] as modelID}
          {@const configuredModel = configured.find((m) => m.id === modelID)}
          {#if configuredModel}
            <button class="link" onclick={() => saveAsPreset(configuredModel)}>Save {modelID}'s settings as preset…</button>
          {/if}
        {/each}

        <section class="benchmark-box">
          <div class="row between wrap">
            <div>
              <h3>Benchmark</h3>
              <p class="muted small">Compare llama-bench throughput, or tune a split across both GPUs.</p>
            </div>
            {#if benchProgress?.state === 'running'}
              <button onclick={cancelBenchmark}>Cancel</button>
            {/if}
          </div>
          <div class="grid2">
            <label class="field">
              <span class="lbl">Mode</span>
              <select bind:value={benchMode}>
                <option value="single">One GPU</option>
                <option value="sweep">Settings sweep</option>
                <option value="power">Power sweep</option>
                <option value="split" disabled={gpus.length !== 2}>Split across both GPUs</option>
              </select>
            </label>
            <label class="field">
              <span class="lbl">Preset</span>
              <select bind:value={benchPreset}>
                <option value="quick">Quick · pp512 / tg128</option>
                <option value="long context">Long context · depth 8192</option>
              </select>
            </label>
          </div>
          {#if benchMode === 'split'}
            <div class="field">
              <span class="lbl">Vulkan build</span>
              <select bind:value={splitBuildPath} disabled={!benchSplitOptions.length}>
                {#each benchSplitOptions as b (b.path)}<option value={b.path}>{b.label}</option>{/each}
              </select>
              {#if !benchSplitOptions.length}<span class="muted small">No checked Vulkan build with llama-bench.exe can see both GPUs.</span>{/if}
            </div>
            {#if splitPlan}
              {#if splitPlan.correction}<p class="muted small">VRAM estimate adjusted {splitPlan.correction}.</p>{/if}
              <div class="bench-results">
                <p class="muted small">Ratios are checked against current free VRAM; skipped ratios are explained before the run.</p>
                <table class="bench-table small">
                  <thead><tr><th>Split</th><th>{splitPlan.gpuNames?.[0] ?? 'GPU 1'}</th><th>{splitPlan.gpuNames?.[1] ?? 'GPU 2'}</th><th>Status</th></tr></thead>
                  <tbody>
                    {#each splitPlan.candidates ?? [] as c (c.ratio)}
                      <tr>
                        <td>{c.ratio}</td>
                        {#each c.needs ?? [] as n}<td>{gib(n.needMiB)} / {gib(n.freeMiB)} GiB</td>{/each}
                        <td class:fastest-cell={c.fits}>{c.fits ? 'Ready' : c.reason}</td>
                      </tr>
                    {/each}
                  </tbody>
                </table>
              </div>
            {/if}
          {:else}
          <div class="grid2">
            <label class="field">
              <span class="lbl">GPU</span>
              <select bind:value={benchGPU}>
                {#each gpus as g (g.index)}<option value={g.index}>{g.name}</option>{/each}
              </select>
            </label>
          </div>
          {#if benchMode === 'sweep' || benchMode === 'power'}
            <div class="field">
              <span class="lbl">llama-bench build</span>
              <select bind:value={sweepBuildPath} disabled={!benchOptions.length}>
                {#each benchOptions as b (b.path)}<option value={b.path}>{b.label}</option>{/each}
              </select>
              {#if !benchOptions.length}<span class="muted small">No checked build with llama-bench.exe can use {benchGPUModel?.name ?? 'this GPU'}.</span>{/if}
            </div>
            {#if benchMode === 'sweep'}
            <div class="field">
              <span class="lbl">Settings to vary</span>
              <div class="sweep-choices">
                <label class="check"><input type="checkbox" bind:checked={sweepBatch} /> Batch sizes (512 / 1024 / 2048)</label>
                <label class="check"><input type="checkbox" bind:checked={sweepKV} /> KV cache types (f16 / q8_0)</label>
                <label class="check"><input type="checkbox" bind:checked={sweepFlash} /> Flash attention (on / off)</label>
                {#if selected.experts > 0}<label class="check"><input type="checkbox" bind:checked={sweepCPU} /> CPU expert layers (0–3)</label>{/if}
                <label class="check"><input type="checkbox" bind:checked={sweepThreads} /> Threads (8 / 16)</label>
              </div>
            </div>
            {#if sweepPlan}
              <div class="sweep-summary">
                <span>{sweepPlan.selectedCount} of {sweepPlan.combinationCount} combinations will run</span>
                <span>Estimated time: about {sweepPlan.estimatedSeconds}s</span>
                {#if sweepPlan.correction}<span class="muted">VRAM estimate adjusted {sweepPlan.correction}.</span>{/if}
              </div>
              {#if sweepPlan.candidates?.some((c) => !c.fits)}
                <details class="small"><summary>Skipped combinations</summary><div class="sweep-skipped">{#each sweepPlan.candidates ?? [] as c}{#if !c.fits}<span><code>b {c.settings?.batch || 'default'} · {c.settings?.cacheTypeK || 'f16'}/{c.settings?.cacheTypeV || 'f16'} · {c.settings?.cpuMoe ?? 0} CPU layers</code>: {c.reason}</span>{/if}{/each}</div></details>
              {/if}
              {#if sweepPlan.selectedCount < sweepPlan.combinationCount}<p class="warn small">Some combinations are skipped because the calibrated VRAM estimate leaves too little safety margin. On NVIDIA under Windows, a barely over-capacity run can spill into shared memory and be much slower.</p>{/if}
            {/if}
            {/if}
          {:else}
          {#if selected.experts > 0}
            <div class="field">
              <span class="lbl">CPU expert layers</span>
              <div class="row wrap">
                <input class="num" type="number" min="0" max={selected.layers || undefined} bind:value={benchCPUMoE} aria-label="CPU expert layers" />
                <button disabled={benchGPU === null || suggesting} onclick={suggestCPUMoE}>Fewest that fit</button>
                <span class="muted small">of {selected.layers} layers · keeps those layers' experts in system RAM (llama.cpp <code>-ncmoe</code>) so a MoE model too big for the GPU can still run there</span>
              </div>
              {#if benchSuggestNote}<span class="muted small">{benchSuggestNote}</span>{/if}
            </div>
          {/if}
          <div class="field">
            <span class="lbl">Builds to compare</span>
            <div class="bench-builds">
              {#each benchOptions as b (b.path)}
                <label class="check"><input type="checkbox" value={b.path} bind:group={benchBuilds} /> <span>{b.label}</span></label>
              {:else}
                <span class="muted small">No checked build with llama-bench.exe can use {benchGPUModel?.name ?? 'this GPU'} yet.</span>
              {/each}
            </div>
          </div>
          {/if}
          {/if}
          <div class="row wrap">
            <button class="primary" disabled={(benchMode === 'split' ? !splitBuildPath : benchMode === 'sweep' ? !sweepBuildPath || !sweepPlan?.selectedCount : benchMode === 'power' ? !sweepBuildPath || benchGPU === null : !benchBuilds.length || benchGPU === null) || benchProgress?.state === 'running'} onclick={runBenchmark}>{benchMode === 'sweep' ? 'Run settings sweep' : benchMode === 'power' ? 'Run power sweep' : 'Run benchmark'}</button>
            {#if benchProgress?.state === 'running'}<span class="muted small">{benchProgress.message} · {benchProgress.completed}/{benchProgress.total}</span>{/if}
            {#if benchProgress?.state === 'finished'}<span class="ok small">Benchmark complete.</span>{/if}
          </div>
          {#if powerRows.length}
            <div class="bench-results">
              <h4>Power sweep results</h4>
              {#if powerSuggested}<p class="ok small">Suggested cap: {(powerSuggested.powerLimitW ?? 0).toFixed(0)} W ({(powerSuggested.powerPercent ?? 0).toFixed(0)}% of stock), {(powerSuggested.tokPerWatt ?? 0).toFixed(3)} tok/W.</p>{/if}
              <table class="bench-table small">
                <thead><tr><th>Limit</th><th>Generation tok/s</th><th>tok/W</th><th>of stock</th></tr></thead>
                <tbody>{#each powerRows as r (r.date + r.powerLimitW)}<tr><td>{(r.powerLimitW ?? 0).toFixed(0)} W</td><td>{r.tgTokS.toFixed(2)}</td><td>{(r.tokPerWatt ?? 0).toFixed(3)}</td><td>{r.powerStock ? 'Stock' : `${(r.tgTokS / (powerRows.find((x) => x.powerStock)?.tgTokS || r.tgTokS) * 100).toFixed(0)}%`}</td></tr>{/each}</tbody>
              </table>
            </div>
          {/if}
          {#if benchError}<p class="err small">{benchError}</p>{/if}
          {#if sweepRows.length}
            {@const ppFast = fastest(sweepRows, 'ppTokS')}
            {@const tgFast = fastest(sweepRows, 'tgTokS')}
            <div class="bench-results">
              <div class="row between wrap"><h4>Settings sweep results</h4><div class="row small"><button class:active-sort={sweepSort === 'tg'} onclick={() => (sweepSort = 'tg')}>Generation tok/s</button><button class:active-sort={sweepSort === 'pp'} onclick={() => (sweepSort = 'pp')}>Prompt tok/s</button></div></div>
              <table class="bench-table small">
                <thead><tr><th>Settings</th><th>Prompt tok/s</th><th>Generation tok/s</th><th>Note</th><th></th></tr></thead>
                <tbody>
                  {#each sweepRows as r (r.date + r.buildPath + JSON.stringify(r.settings))}
                    <tr class:fastest-row={r.tgTokS === tgFast}>
                      <td><code>b {r.settings?.batch || 'default'} · ub {r.settings?.ubatch || 'default'} · {r.settings?.cacheTypeK || 'f16'}/{r.settings?.cacheTypeV || 'f16'} · fa {r.settings?.flashAttn || 'default'} · {r.settings?.cpuMoe ?? 0} CPU layers · t {r.settings?.threads || 'auto'}</code></td>
                      <td class:fastest-cell={r.ppTokS === ppFast}>{r.ppTokS.toFixed(1)} ± {r.ppStddev.toFixed(1)}</td>
                      <td class:fastest-cell={r.tgTokS === tgFast}>{r.tgTokS.toFixed(1)} ± {r.tgStddev.toFixed(1)}</td>
                      <td>{r.possiblySpilled ? 'Possibly spilled' : ''}</td>
                      <td class="row wrap">{#if r.tgTokS === tgFast}<button class="link" onclick={() => saveSweepWinnerPreset(r)}>Save preset</button>{#if selected.inConfig?.length}<button class="link" onclick={() => applySweepWinner(r)}>Apply…</button>{/if}{/if}</td>
                    </tr>
                  {/each}
                </tbody>
              </table>
              <p class="muted small">The highlighted row is fastest for generation. A “possibly spilled” result was much slower than nearby settings and should not be treated as a winner.</p>
            </div>
          {/if}
          {#if benchSplitRows.length}
            {@const ppFast = fastest(benchSplitRows, 'ppTokS')}
            {@const tgFast = fastest(benchSplitRows, 'tgTokS')}
            <div class="bench-results">
              <h4>Split results · {benchSplitRows[0].buildTag || benchSplitRows[0].buildFlavor || 'Vulkan'}</h4>
              <table class="bench-table small">
                <thead><tr><th>Split</th><th>Prompt tok/s</th><th>Generation tok/s</th><th>When</th><th></th></tr></thead>
                <tbody>
                  {#each benchSplitRows as r (r.date + r.splitRatio)}
                    <tr class:fastest-row={r.tgTokS === tgFast}>
                      <td>{r.splitRatio}</td>
                      <td class:fastest-cell={r.ppTokS === ppFast}>{r.ppTokS.toFixed(1)} ± {r.ppStddev.toFixed(1)}</td>
                      <td class:fastest-cell={r.tgTokS === tgFast}>{r.tgTokS.toFixed(1)} ± {r.tgStddev.toFixed(1)}</td>
                      <td>{#if r.stale}<span class="warn">Measured on {r.buildTag}; now {r.currentBuildTag || 'a newer build'}</span>{:else}{new Date(r.date).toLocaleString()}{/if}</td>
                      <td>{#if r.stale && selected.inConfig?.length}<button class="link" disabled={!!rechecking} onclick={() => recheckBenchmark(r)}>{rechecking === `${r.buildPath}|${r.date}` ? 'Re-checking…' : 'Re-check'}</button>{:else if r.tgTokS === tgFast && selected.inConfig?.length}<button class="link" onclick={() => useBenchmarkSplit(r)}>Use this split</button>{/if}</td>
                    </tr>
                  {/each}
                </tbody>
              </table>
            </div>
          {/if}
          {#each gpus as g (g.index)}
            {@const rows = benchRowsFor(g.index)}
            {@const ppFast = fastest(rows, 'ppTokS')}
            {@const tgFast = fastest(rows, 'tgTokS')}
            {#if rows.length}
              <div class="bench-results">
                <h4>{g.name}</h4>
                <table class="bench-table small">
                  <thead><tr><th>Build</th>{#if rows.some((r) => r.settings?.cpuMoe)}<th>CPU layers</th>{/if}<th>Prompt tok/s</th><th>Generation tok/s</th><th>When</th><th></th></tr></thead>
                  <tbody>
                    {#each rows as r (r.date + r.buildPath)}
                      <tr class:fastest-row={r.tgTokS === tgFast}>
                        <td title={r.buildPath}>{benchBuildName(r)} <span class="muted">· {r.device}</span></td>
                        {#if rows.some((x) => x.settings?.cpuMoe)}<td>{r.settings?.cpuMoe || '–'}</td>{/if}
                        <td class:fastest-cell={r.ppTokS === ppFast}>{r.ppTokS.toFixed(1)} ± {r.ppStddev.toFixed(1)}</td>
                        <td class:fastest-cell={r.tgTokS === tgFast}>{r.tgTokS.toFixed(1)} ± {r.tgStddev.toFixed(1)}</td>
                        <td>{#if r.stale}<span class="warn">Measured on {r.buildTag}; now {r.currentBuildTag || 'a newer build'}</span>{:else}{new Date(r.date).toLocaleString()}{/if}</td>
                        <td>
                          {#if r.stale && selected.inConfig?.length}
                            <button class="link" disabled={!!rechecking} onclick={() => recheckBenchmark(r)}>{rechecking === `${r.buildPath}|${r.date}` ? 'Re-checking…' : 'Re-check'}</button>
                          {/if}
                          <!-- Not for CPU-layer runs: the model's config doesn't keep experts on the CPU, so switching build alone wouldn't match. -->
                          {#if !r.stale && r.tgTokS === tgFast && !r.settings?.cpuMoe && selected.inConfig?.length && !configuredFor(r)}
                            <button class="link" onclick={() => useBenchmarkBuild(r)}>Use faster build</button>
                          {/if}
                        </td>
                      </tr>
                    {/each}
                  </tbody>
                </table>
              </div>
            {/if}
          {/each}
        </section>

        <section class="recommendation-box">
          <div class="row between wrap">
            <div>
              <h3>Placement recommendation</h3>
              <p class="muted small">Based on free VRAM, calibrated estimates, and saved benchmarks. Choosing one only fills the form.</p>
            </div>
            {#if recommendationLoading}<span class="muted small">Calculating…</span>{/if}
          </div>
          {#each recommendations as r, i (i)}
            <button class="recommendation" class:chosen={chosenRecommendation === i} onclick={() => applyRecommendation(r, i)}>
              <div class="row between wrap">
                <strong>{i === 0 ? 'Recommended' : 'Alternative'} · {(r.gpus ?? []).map((g) => short(gpuBy[g])).join(' + ')}</strong>
                <span class="confidence {r.confidence}">{r.confidence}</span>
              </div>
              <div class="muted small">
                {r.context.toLocaleString()} context
                {#if r.split?.length === 2} · split {r.split[0]}% / {r.split[1]}%{/if}
                {#if r.cpuExpertLayers} · {r.cpuExpertLayers} CPU expert layers{/if}
                {#if r.generationTokS} · ~{r.generationTokS.toFixed(1)} generation tok/s{/if}
                {#if r.buildLabel} · {r.buildLabel}{/if}
              </div>
              {#if r.unload?.length}
                <div class="warn small">Would displace {r.unload.join(', ')} to make room when you explicitly load it.</div>
              {:else}
                <div class="muted small">Keeps the currently loaded models.</div>
              {/if}
            </button>
          {/each}
          {#if !recommendationLoading && !recommendations.length}
            <p class="muted small">No placement fits the current VRAM state. Lower the context or close another app.</p>
          {/if}
        </section>

        <div class="field">
          <span class="lbl">Load on</span>
          <div class="row wrap">
            {#each gpus as g (g.index)}
              {@const f = selected.fits?.find((x) => x.gpu === g.index)}
              <button class="gpu-btn" class:on={selGPUs.includes(g.index)} onclick={() => toggleGPU(g.index)}>
                <span class="dot {f?.status}"></span>{g.name}
              </button>
            {/each}
          </div>
          {#if selGPUs.length === 2}
            <label class="lbl">
              Split: {share}% {short(gpuBy[selGPUs[0]])} / {100 - share}% {short(gpuBy[selGPUs[1]])}
              <input type="range" min="5" max="95" bind:value={share} />
            </label>
          {/if}
        </div>

        {#if selected.recommendedSplit?.length && selected.splitFits?.length}
          <div class="small fit-detail">
            <strong>Recommended split: {selected.recommendedSplit[0]}% / {selected.recommendedSplit[1]}%</strong>
            <div class="muted">{(selected.splitFits ?? []).map((f) => `${gpuBy[f.gpu]?.name ?? `GPU ${f.gpu}`}: ${fitText[f.status] ?? f.status} · ${gib(f.needMiB)} GiB needed · ${gib(f.marginMiB)} GiB margin (${f.source})`).join(' · ')}</div>
          </div>
        {/if}

        <label class="field">
          <span class="lbl">llama-server build</span>
          <select bind:value={backend} onchange={() => (backendManual = true)} disabled={!usable.length}>
            {#each usable as b (b.path)}
              <option value={b.path}>{b.label} — {(b.devices ?? []).filter((d) => selGPUs.includes(d.gpu)).map((d) => d.name).join(', ')}</option>
            {/each}
          </select>
          {#if plan?.buildReason}<span class="muted small">Automatic choice: {plan.buildReason}</span>{/if}
          {#if checking}<span class="muted small">Checking builds…</span>{/if}
          {#if !checking && !usable.length}
            <span class="warn small">No build can use {selGPUs.length > 1 ? 'all of these GPUs' : 'this GPU'}. <button class="link" onclick={openBuilds}>Download an official build</button> or <button class="link" onclick={addBuild}>add your own…</button></span>
          {/if}
        </label>

        <div class="grid2">
          <label class="field wide">
            <span class="lbl">Preset</span>
            <select bind:value={presetName} onchange={presetPicked}>
              {#each presets as p (p.name)}<option value={p.name}>{p.name}{p.builtIn ? ' · built-in' : ''}</option>{/each}
            </select>
          </label>
          <label class="field">
            <span class="lbl">Context: {ctx.toLocaleString()} tokens{selected.maxCtx ? ` (max ${selected.maxCtx.toLocaleString()})` : ''}</span>
            <input type="range" min="2048" max={selected.maxCtx || 131072} step="1024" bind:value={ctx} />
          </label>
          {#if selected.experts > 0}
            <label class="field">
              <span class="lbl">CPU expert layers</span>
              <input class="num" type="number" min="0" max={selected.layers || undefined} bind:value={loadCPUMoE} />
              <span class="muted small">keeps these MoE layers' experts in system RAM</span>
            </label>
          {/if}
          <label class="field">
            <span class="lbl">KV cache</span>
            <select bind:value={kv}><option>f16</option><option>q8_0</option><option>q4_0</option></select>
          </label>
          <label class="field">
            <span class="lbl">Flash attention</span>
            <select bind:value={flashAttn}><option>on</option><option>auto</option><option>off</option></select>
          </label>
          {#if selected.mmproj}
            <label class="field check"><input type="checkbox" bind:checked={vision} /> Vision (mmproj)</label>
          {/if}
          <label class="field">
            <span class="lbl">Model ID (what clients request)</span>
            <input bind:value={id} placeholder={plan?.id ?? ''} />
          </label>
          <label class="field">
            <span class="lbl">Display name</span>
            <input bind:value={name} placeholder={selected.name} />
          </label>
          <label class="field wide">
            <span class="lbl">Extra llama-server args</span>
            <input bind:value={extraArgs} />
          </label>
        </div>

        {#if plan}
          <div class="needs">
            {#each plan.needs ?? [] as n (n.gpu)}
              {@const usedPct = barPct(n.totalMiB - n.freeMiB, n.totalMiB)}
              <div class="need">
                <div class="row between small">
                  <span>{gpuBy[n.gpu]?.name} <code>{n.device}</code></span>
                  <span class="fit {n.status}">{fitText[n.status] ?? ''}</span>
                </div>
                <div class="bar" title="needs {gib(n.needMiB)} of {gib(n.poolMiB)} GiB pool; {gib(n.freeMiB)} GiB free now">
                  <div class="used" style="width:{usedPct}%"></div>
                  <div class="need-fill {n.status}" style="left:{n.status === 'fits' ? usedPct : 0}%; width:{Math.min(barPct(n.needMiB, n.totalMiB), n.status === 'fits' ? 100 - usedPct : 100)}%"></div>
                </div>
                <div class="muted small">needs ~{gib(n.needMiB)} GiB · {gib(n.availableMiB)} available · {gib(n.headroomMiB)} headroom · {gib(n.marginMiB)} margin{n.source ? ` · ${n.source}` : ''}</div>
              </div>
            {/each}
          </div>
          {#if plan.correction}<p class="muted small">VRAM estimate adjusted {plan.correction}.</p>{/if}
          {#each plan.issues ?? [] as i}
            <p class="issue {i.level}">{i.message}</p>
          {/each}
          {#if plan.cmd}
            <details>
              <summary class="small">Command llama-swap will run</summary>
              <pre>{plan.cmd}{#each plan.env ?? [] as e}{'\n'}env: {e}{/each}</pre>
            </details>
          {/if}
          <div class="row">
            <button class="primary" disabled={!plan.canAdd || busy} onclick={() => add(true)}>Add and load</button>
            <button disabled={!plan.canAdd || busy} onclick={() => add(false)}>Add to llama-swap</button>
          </div>
        {/if}
        {#if result}<p class="result">{result}</p>{/if}
      {/if}
    </div>
  </div>

  {#if addPreview}
    <ConfigDiff
      original={addPreview.current}
      modified={addPreview.text}
      title="Review added model"
      notes={addPreview.notes ?? []}
      warnings={addPreview.warnings ?? []}
      busy={busy}
      onDecision={(save) => (save ? saveAdd() : cancelAdd())}
    />
  {/if}

  {#if switchPreview}
    <ConfigDiff
      original={switchPreview.current}
      modified={switchPreview.text}
      title="Review build switch"
      notes={switchPreview.notes ?? []}
      warnings={switchPreview.warnings ?? []}
      busy={busy}
      onDecision={(save) => (save ? saveSwitch() : (switchPreview = null))}
    />
  {/if}

  {#if movePreview}
    <ConfigDiff
      original={movePreview.current}
      modified={movePreview.text}
      title="Review faster benchmark build"
      notes={movePreview.notes ?? []}
      warnings={movePreview.warnings ?? []}
      busy={moveBusy}
      onDecision={(save) => (save ? saveMove() : (movePreview = null))}
    />
  {/if}

  {#if splitPreview}
    <ConfigDiff
      original={splitPreview.current}
      modified={splitPreview.text}
      title="Review measured split"
      notes={splitPreview.notes ?? []}
      warnings={splitPreview.warnings ?? []}
      busy={splitBusy}
      onDecision={(save) => (save ? saveSplit() : (splitPreview = null))}
    />
  {/if}

  {#if winnerPreview}
    <ConfigDiff
      original={winnerPreview.current}
      modified={winnerPreview.text}
      title="Review measured settings"
      notes={winnerPreview.notes ?? []}
      warnings={winnerPreview.warnings ?? []}
      busy={winnerBusy}
      onDecision={(save) => (save ? saveSweepWinner() : (winnerPreview = null))}
    />
  {/if}

  {#if presetDialog}
    <div class="backdrop" role="presentation">
      <div class="dialog" role="dialog" aria-modal="true" aria-labelledby="preset-dialog-title">
        <h2 id="preset-dialog-title">{presetDialog === 'rename' ? 'Rename preset' : presetDialog === 'copy' ? 'Copy preset' : 'Save as preset'}</h2>
        <label class="field"><span class="lbl">Name</span><input bind:value={presetDialogName} /></label>
        {#if presetDialog !== 'rename'}
          <label class="field"><span class="lbl">Short description</span><input bind:value={presetDialogDescription} /></label>
          <div class="option-list">
            {#each presetDialogOptions as option}<code>{option.flag}{option.hasValue ? ` ${option.value}` : ''}</code>{/each}
          </div>
        {/if}
        {#if presetDialogError}<p class="err">{presetDialogError}</p>{/if}
        <div class="buttons">
          <button class="primary" disabled={presetDialogBusy} onclick={finishPresetDialog}>{presetDialog === 'rename' ? 'Rename' : 'Save'}</button>
          <button disabled={presetDialogBusy} onclick={() => (presetDialog = null)}>Cancel</button>
        </div>
      </div>
    </div>
  {/if}

  <button class="link builds-toggle" onclick={() => (showBuilds ? (showBuilds = false) : openBuilds())}>llama-server builds ({builds.length} · {formatBytes(buildBytes)}) {showBuilds ? '▴' : '▾'}</button>
  {#if showBuilds}
    <div class="card official">
      <div class="row between wrap">
        <h3>Official llama.cpp builds</h3>
        {#if release}
          <span class="muted small">
            Newest: <a href={release.url} onclick={(e) => { e.preventDefault(); Browser.OpenURL(release!.url); }}>{release.tag}</a>,
            {new Date(release.published).toLocaleString()} · from github.com/ggml-org/llama.cpp, checked against GitHub's SHA-256
          </span>
        {/if}
      </div>
      {#if releaseLoading}<p class="muted small">Asking GitHub for the newest build…</p>{/if}
      {#if releaseError}<p class="err small">{releaseError} <button class="link" onclick={checkRelease}>Try again</button></p>{/if}
      {#if release}
        <div class="flavors">
          {#each release.flavors ?? [] as f (f.id)}
            {@const d = dl(f.id)}
            {@const have = installedPath(f.id)}
            {@const hint = flavorHint(f.framework)}
            <div class="flavor">
              <div class="row between">
                <strong>{f.label}</strong>
                <span class="muted small">{f.totalMiB.toLocaleString()} MiB</span>
              </div>
              {#if hint}<span class="ok small">{hint}</span>{/if}
              <span class="muted small">{f.for}</span>
              {#if have}
                <span class="ok small">Installed</span>
              {:else if d?.state === 'running'}
                <div class="bar"><div class="need-fill fits" style="left:0; width:{d.total ? (d.done / d.total) * 100 : 0}%"></div></div>
                <div class="row between small"><span class="muted">{d.stage} · {mib(d.done)} / {mib(d.total)} MiB</span><button class="link" onclick={() => ModelsService.CancelBuildDownload(f.id)}>Cancel</button></div>
              {:else}
                {#if d?.state === 'failed' || d?.state === 'cancelled'}<span class="err small">{d.error}</span>{/if}
                {@const older = olderTag(f.id)}
                <button onclick={() => install(f.id)}>{d?.state === 'failed' || d?.state === 'cancelled' ? 'Retry' : older ? `Update (you have ${older})` : 'Download'}</button>
              {/if}
            </div>
          {/each}
        </div>
      {/if}
      {#if buildError}<p class="err small">{buildError}</p>{/if}
    </div>

    <table class="table builds small">
      <thead><tr><th>Build</th><th>From</th><th>Size</th><th>Devices</th><th></th></tr></thead>
      <tbody>
        {#each builds as b (b.path)}
          <tr title={b.path}>
            <td>{b.label}</td>
            <td>{b.source}</td>
            <td>{formatBytes(b.sizeBytes)}</td>
            <td>
              {#if !b.checked}<span class="muted">checking…</span>
              {:else if b.error}<span class="err">{b.error}</span>
              {:else}{(b.devices ?? []).map((d) => `${d.name} ${short(gpuBy[d.gpu]) === '?' ? d.description : short(gpuBy[d.gpu])}`).join(', ')}{/if}
            </td>
            <td>{#if b.source === 'Packstring'}<button class="link" onclick={() => askRemoveBuild(b)}>Remove</button>{/if}</td>
          </tr>
        {/each}
      </tbody>
    </table>
    <button class="add-build" onclick={addBuild}>Add your own llama-server build…</button>
  {/if}
</section>

<style>
  .library { display: grid; gap: var(--sp-3); }
  h3 { font-size: var(--fs-lg); }
  h4 { font-size: var(--fs-md); }
  p { margin: 0; }
  .row { display: flex; align-items: center; gap: var(--sp-2); }
  .wrap { flex-wrap: wrap; }
  .pad { padding: var(--sp-3); }
  .ellipsis { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; min-width: 0; }
  code { font-size: var(--fs-xs); }
  input:not([type='checkbox']):not([type='range']), select { min-width: 0; }
  .search { width: 220px; }
  .check { display: flex; gap: 6px; align-items: center; color: var(--muted); font-size: var(--fs-sm); white-space: nowrap; }

  .preset-box { display: grid; gap: 10px; }
  .preset-box h3 { margin: 0; }
  .preset-layout { display: grid; grid-template-columns: minmax(180px, 1fr) 2fr; gap: 10px; }
  @media (max-width: 700px) { .preset-layout { grid-template-columns: 1fr; } }
  .preset-list, .preset-detail { border: 1px solid var(--border); border-radius: var(--r-md); min-width: 0; }
  .preset-list { overflow: hidden auto; max-height: 220px; }
  .preset-item { display: grid; gap: 2px; width: 100%; text-align: left; border: none; border-bottom: 1px solid var(--border); border-radius: 0; background: none; }
  .preset-item:last-child { border-bottom: 0; }
  .preset-item.sel { background: var(--accent-soft); box-shadow: inset 3px 0 0 var(--accent); }
  .preset-item .row { min-width: 0; }
  .preset-detail { padding: 10px; display: grid; gap: 10px; align-content: start; }
  .option-list { display: flex; flex-wrap: wrap; gap: 5px; }
  .option-list code { border-radius: var(--r-sm); padding: 3px 6px; background: var(--code-bg); }
  .configured-presets { display: grid; gap: 5px; }
  .configured-row { border-top: 1px solid var(--border); padding-top: 5px; }
  .switch-row { width: 100%; }
  .storage { margin-top: calc(-1 * var(--sp-1)); }
  .backdrop { position: fixed; inset: 0; background: rgb(0 0 0 / 0.35); display: grid; place-items: center; z-index: 50; padding: var(--sp-4); }
  .dialog { background: var(--surface); color: var(--text); border: 1px solid var(--border); border-radius: var(--r-lg); padding: var(--sp-4) var(--sp-5); width: min(520px, 100%); display: grid; gap: 10px; box-shadow: var(--shadow-lg); }
  .dialog h2 { margin: 0; }
  .buttons { display: flex; gap: var(--sp-2); justify-content: flex-end; flex-wrap: wrap; margin-top: var(--sp-1); }

  .dirs { display: flex; flex-wrap: wrap; gap: 6px; }
  .chip { display: inline-flex; align-items: center; gap: var(--sp-1); border-radius: var(--r-pill); padding: 2px var(--sp-1) 2px 10px; max-width: 100%; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; background: var(--surface); border: 1px solid var(--border); }
  .chip.missing { color: var(--err); background: var(--err-soft); border-color: transparent; }
  .chip .x { border: none; background: none; padding: 0 6px; color: var(--muted); }
  .chip .x:hover { color: var(--err); }

  .split-view { display: grid; grid-template-columns: minmax(260px, 2fr) 3fr; gap: var(--sp-3); min-height: 360px; }
  @media (max-width: 860px) { .split-view { grid-template-columns: 1fr; } }
  .list { border: 1px solid var(--border); border-radius: var(--r-lg); overflow: hidden auto; max-height: 62vh; background: var(--surface); min-width: 0; box-shadow: var(--shadow-sm); }
  .item { display: grid; grid-template-columns: minmax(0, 1fr); gap: 3px; width: 100%; text-align: left; border: none; border-bottom: 1px solid var(--border); border-radius: 0; padding: 10px var(--sp-3); background: none; }
  .item:hover { background: var(--surface-2); }
  .item .row { min-width: 0; }
  .item .fit { flex: none; }
  .item.sel { background: var(--accent-soft); box-shadow: inset 3px 0 0 var(--accent); }
  .meta { gap: 2px 10px; color: var(--muted); }
  .tag { border-radius: var(--r-pill); padding: 0 6px; background: var(--surface-2); }
  .tag.on { color: var(--ok); background: var(--ok-soft); }

  .fit { font-size: var(--fs-xs); padding: 1px var(--sp-2); border-radius: var(--r-pill); white-space: nowrap; background: var(--surface-2); color: var(--muted); }
  .fit.fits, .fit.loaded { color: var(--ok); background: var(--ok-soft); }
  .fit.tight { color: var(--warn); background: var(--warn-soft); }
  .fit.fits-when-free { color: var(--warn); background: var(--warn-soft); }
  .fit.split { color: var(--accent); background: var(--accent-soft); }
  .fit.wont-fit { color: var(--err); background: var(--err-soft); }
  .fit.too-big { color: var(--err); background: var(--err-soft); }
  .dot { display: inline-flex; align-items: center; gap: var(--sp-1); }
  .dot::before { content: ''; width: 8px; height: 8px; border-radius: 50%; background: var(--subtle); }
  .dot.fits::before, .dot.loaded::before { background: var(--ok); }
  .dot.tight::before { background: var(--warn); }
  .dot.fits-when-free::before { background: var(--warn); }
  .dot.wont-fit::before { background: var(--err); }
  .dot.too-big::before { background: var(--err); }
  .hidden { margin: 0 var(--sp-3) var(--sp-3); padding-left: var(--sp-4); color: var(--muted); display: grid; gap: 2px; }

  /* max-content rows: otherwise the grid squashes the clipped title rows to 0 to fit max-height. */
  .detail { display: grid; grid-auto-rows: max-content; gap: var(--sp-3); align-content: start; overflow-y: auto; max-height: 62vh; min-width: 0; }
  button.link { text-align: left; }
  .detail > button.link { justify-self: start; }
  .field { display: grid; gap: var(--sp-1); }
  .field.check { display: flex; align-items: center; gap: var(--sp-2); }
  .lbl { font-size: var(--fs-sm); color: var(--muted); }
  .grid2 { display: grid; grid-template-columns: repeat(auto-fill, minmax(200px, 1fr)); gap: var(--sp-3); }
  .grid2 .wide { grid-column: 1 / -1; }
  .gpu-btn { display: inline-flex; align-items: center; gap: 6px; }
  .gpu-btn.on { border-color: var(--accent); background: var(--accent-soft); color: var(--accent); }

  .benchmark-box, .recommendation-box { border: 1px solid var(--border); border-radius: var(--r-md); padding: var(--sp-3); display: grid; gap: 10px; background: var(--surface-2); }
  .recommendation-box { gap: var(--sp-2); }
  .benchmark-box h3, .recommendation-box h3 { margin: 0; }
  .bench-builds { display: grid; gap: 5px; }
  .sweep-choices { display: grid; gap: 5px; grid-template-columns: repeat(auto-fit, minmax(210px, 1fr)); }
  .sweep-summary { display: flex; gap: 10px; flex-wrap: wrap; border: 1px solid var(--border); border-radius: var(--r-md); padding: var(--sp-2); background: var(--surface); }
  .sweep-skipped { display: grid; gap: var(--sp-1); margin-top: 6px; color: var(--muted); }
  .active-sort { border-color: var(--accent); color: var(--accent); background: var(--accent-soft); }
  input.num { width: 5em; }
  .bench-results { overflow-x: auto; }
  .bench-results h4 { margin: var(--sp-2) 0 var(--sp-1); }
  .bench-table { border-collapse: collapse; width: 100%; background: var(--surface); }
  .bench-table th, .bench-table td { text-align: left; padding: 5px 7px; border-bottom: 1px solid var(--border); vertical-align: top; white-space: nowrap; }
  .bench-table th { color: var(--muted); font-weight: 600; font-size: var(--fs-xs); text-transform: uppercase; letter-spacing: .03em; }
  .bench-table .fastest-row { background: var(--ok-soft); }
  .bench-table .fastest-cell { color: var(--ok); font-weight: 600; }

  .recommendation { display: grid; gap: 3px; width: 100%; text-align: left; background: var(--surface); }
  .recommendation.chosen { border-color: var(--accent); box-shadow: inset 0 0 0 1px var(--accent); }
  .confidence { font-size: var(--fs-xs); padding: 1px 7px; border-radius: var(--r-pill); background: var(--surface-2); }
  .confidence.measured { color: var(--ok); background: var(--ok-soft); }
  .confidence.estimated { color: var(--accent); background: var(--accent-soft); }
  .confidence.untested { color: var(--muted); }

  .needs { display: grid; gap: 10px; }
  .need { display: grid; gap: var(--sp-1); }
  .bar { position: relative; height: 8px; border-radius: var(--r-pill); background: var(--surface-2); overflow: hidden; }
  .bar .used { position: absolute; inset: 0 auto 0 0; background: var(--border-strong); }
  .bar .need-fill { position: absolute; top: 0; bottom: 0; opacity: 0.85; background: var(--ok); }
  .need-fill.tight { background: var(--warn); }
  .need-fill.wont-fit { background: var(--err); }
  .need-fill.fits-when-free { background: var(--warn); }
  .need-fill.too-big { background: var(--err); }
  .fit-detail { border: 1px solid var(--border); border-radius: var(--r-md); padding: 6px var(--sp-2); display: grid; gap: 3px; }
  .issue { font-size: var(--fs-sm); }
  .issue.error { color: var(--err); }
  .issue.warning { color: var(--warn); }
  .issue.info { color: var(--muted); }
  pre { background: var(--code-bg); border: 1px solid var(--border); border-radius: var(--r-md); padding: 10px; white-space: pre-wrap; word-break: break-all; margin: 6px 0 0; font: var(--fs-sm)/1.4 var(--mono); }
  .result { white-space: pre-wrap; }

  .builds-toggle { justify-self: start; }
  .official { display: grid; gap: 10px; }
  .official h3 { margin: 0; }
  .flavors { display: grid; grid-template-columns: repeat(auto-fill, minmax(220px, 1fr)); gap: 10px; }
  .flavor { border: 1px solid var(--border); border-radius: var(--r-md); padding: 10px; display: grid; gap: 6px; align-content: start; }
  .flavor button { justify-self: start; }
  a { color: var(--accent); }
  /* separate + overflow so the rounded corners survive the table border. */
  .builds { background: var(--surface); border: 1px solid var(--border); border-radius: var(--r-md); border-collapse: separate; border-spacing: 0; overflow: hidden; }
  .builds td { vertical-align: top; }
  .add-build { justify-self: start; }
</style>
