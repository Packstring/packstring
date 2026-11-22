<script lang="ts">
  import { onMount } from 'svelte';
  import LlamaSwapPanel from './LlamaSwapPanel.svelte';
  import ConfigPage from './ConfigPage.svelte';
  import LanesPage from './LanesPage.svelte';
  import ModelsPage from './ModelsPage.svelte';
  import ExplorePage from './ExplorePage.svelte';

  // "#config" / "#overview" / "#models" / "#explore" in the URL opens that tab directly; GPU lanes is home.
  type Tab = 'lanes' | 'models' | 'explore' | 'overview' | 'config';
  const hashTab = location.hash.slice(1);
  const startTab: Tab = (['config', 'overview', 'models', 'explore'] as const).find((t) => t === hashTab) ?? 'lanes';
  let exploreMounted = $state(startTab === 'explore');
  let tab = $state<Tab>(startTab);
  let configMounted = $state(startTab === 'config');
  const openConfig = () => { tab = 'config'; configMounted = true; };
  // "+ Add model" on a lane opens Models with that GPU chosen.
  let preselect = $state<number | null>(null);
  let modelsKey = $state(0);
  const openModels = (gpu: number | null) => { preselect = gpu; modelsKey++; tab = 'models'; };

  // ---- Text size: WebView2 zoom, saved in settings ------------------------
  let zoom = $state(1);
  async function zoomBy(steps: number) {
    try {
      zoom = await UIService.ZoomBy(steps);
    } catch {
      /* keep the current size */
    }
  }
  onMount(() => {
    UIService.Zoom().then((z) => (zoom = z)).catch(() => {});
    const onKey = (e: KeyboardEvent) => {
      if (!(e.ctrlKey || e.metaKey) || e.altKey) return;
      if (e.key === '=' || e.key === '+') { e.preventDefault(); zoomBy(1); }
      else if (e.key === '-' || e.key === '_') { e.preventDefault(); zoomBy(-1); }
      else if (e.key === '0') { e.preventDefault(); zoomBy(0); }
    };
    const onWheel = (e: WheelEvent) => {
      if (!e.ctrlKey) return;
      e.preventDefault();
      zoomBy(e.deltaY < 0 ? 1 : -1);
    };
    window.addEventListener('keydown', onKey);
    window.addEventListener('wheel', onWheel, { passive: false });
    return () => {
      window.removeEventListener('keydown', onKey);
      window.removeEventListener('wheel', onWheel);
    };
  });
  import { GPUService, LanesService, PlacementService, UIService } from '../bindings/github.com/packstring/packstring';
  import type { Mapped } from '../bindings/github.com/packstring/packstring/internal/devices/models';
  import type { GPU, Sample } from '../bindings/github.com/packstring/packstring/internal/gpu/models';
  import { SplitMode } from '../bindings/github.com/packstring/packstring/internal/placement/models';
  import type { Preview } from '../bindings/github.com/packstring/packstring/models';

  // ---- GPUs ---------------------------------------------------------------
  let gpus: GPU[] = $state([]);
  let samples: Record<number, Sample> = $state({});
  let showIntegrated = $state(false);
  let gpuError = $state('');

  const visible = $derived(gpus.filter((g) => showIntegrated || !g.integrated));

  async function refresh() {
    try {
      const s = (await GPUService.Sample()) ?? [];
      samples = Object.fromEntries(s.map((x) => [x.index, x]));
      gpuError = '';
    } catch (e) {
      gpuError = String(e);
    }
  }

  onMount(() => {
    GPUService.List()
      .then((l) => {
        gpus = l ?? [];
        // Default selection: all discrete GPUs, ratio by VRAM size.
        selected = gpus.filter((g) => !g.integrated).map((g) => g.index);
      })
      .catch((e) => (gpuError = String(e)));
    refresh();
    const t = setInterval(refresh, 2000);
    return () => clearInterval(t);
  });

  const pct = (g: GPU) => {
    const s = samples[g.index];
    return s && g.totalMiB ? Math.min(100, (s.usedMiB / g.totalMiB) * 100) : 0;
  };
  const gib = (mib: number) => (mib / 1024).toFixed(1);

  // ---- Placement preview --------------------------------------------------
  // Device names come from `<binary> --list-devices`, matched to GPUs by name.
  // If the binary can't be run, names fall back to a "Vulkan<n>" guess.
  let selected: number[] = $state([]);
  let binary = $state('C:\\llama.cpp\\vulkan\\llama-server.exe');
  let devMap: Mapped[] = $state([]);
  let devError = $state('');
  $effect(() => {
    const b = binary;
    const t = setTimeout(() => {
      LanesService.Devices(b)
        .then((d) => { devMap = d ?? []; devError = ''; })
        .catch((e) => { devMap = []; devError = String(e); });
    }, 400);
    return () => clearTimeout(t);
  });
  let model = $state('D:\\models\\model.gguf');
  let splitMode: SplitMode = $state(SplitMode.SplitLayer);
  let firstShare = $state(-1); // % on the first selected GPU; -1 = by VRAM
  let ctx = $state(32768);
  let kv = $state('q8_0');
  let flashAttn = $state('auto');
  let extraArgs = $state('--jinja');
  let preview: Preview | null = $state(null);

  const discrete = $derived(gpus.filter((g) => !g.integrated || showIntegrated));
  const selGPUs = $derived(discrete.filter((g) => selected.includes(g.index)));
  const deviceName = (g: GPU) =>
    devMap.find((d) => d.gpu === g.index)?.name ?? `Vulkan${discrete.indexOf(g)}`;

  const share = $derived.by(() => {
    if (selGPUs.length !== 2) return [];
    const a =
      firstShare >= 0
        ? firstShare
        : Math.round((selGPUs[0].totalMiB / (selGPUs[0].totalMiB + selGPUs[1].totalMiB)) * 100);
    return [a, 100 - a];
  });

  $effect(() => {
    const p = {
      binary,
      model,
      devices: selGPUs.map(deviceName),
      splitMode,
      tensorSplit: share.length ? share : null,
      mainDevice: selGPUs.length ? deviceName(selGPUs[0]) : '',
      headroomMiB: null,
      gpuLayers: -1,
      ctx,
      kvCacheK: kv,
      kvCacheV: kv,
      flashAttn,
      extraArgs,
      env: null,
    };
    PlacementService.Preview(p).then((r) => (preview = r));
  });

  function toggle(i: number) {
    selected = selected.includes(i) ? selected.filter((x) => x !== i) : [...selected, i];
    firstShare = -1;
  }

  let copied = $state(false);
  async function copy() {
    if (!preview?.generated.cmd) return;
    await navigator.clipboard.writeText(preview.generated.cmd);
    copied = true;
    setTimeout(() => (copied = false), 1200);
  }
</script>

<main class:wide={tab === 'config' || tab === 'models' || tab === 'explore'}>
  <header>
    <h1>Packstring</h1>
    <nav>
      <button class:active={tab === 'lanes'} onclick={() => (tab = 'lanes')}>GPU lanes</button>
      <button class:active={tab === 'models'} onclick={() => openModels(null)}>Models</button>
      <button class:active={tab === 'explore'} onclick={() => { tab = 'explore'; exploreMounted = true; }}>Explore</button>
      <button class:active={tab === 'overview'} onclick={() => (tab = 'overview')}>llama-swap</button>
      <button class:active={tab === 'config'} onclick={openConfig}>Config</button>
    </nav>
    <span class="muted">early preview</span>
    <div class="zoom" role="group" aria-label="Text size">
      <button onclick={() => zoomBy(-1)} disabled={zoom <= 0.5} title="Smaller text (Ctrl+−)" aria-label="Smaller text">A−</button>
      <button class="pct" onclick={() => zoomBy(0)} title="Reset text size (Ctrl+0)">{Math.round(zoom * 100)}%</button>
      <button onclick={() => zoomBy(1)} disabled={zoom >= 2} title="Larger text (Ctrl++)" aria-label="Larger text">A+</button>
    </div>
  </header>

  {#if tab === 'lanes'}
    <div class="tab"><LanesPage onOpenConfig={openConfig} onAddModel={openModels} /></div>
  {/if}
  {#if tab === 'models'}
    {#key modelsKey}
      <div class="tab"><ModelsPage {preselect} /></div>
    {/key}
  {/if}
  <!-- Explore stays mounted once opened, so searches and downloads keep their place. -->
  {#if exploreMounted}
    <div class="tab" hidden={tab !== 'explore'}><ExplorePage onOpenModels={() => openModels(null)} /></div>
  {/if}

  <!-- Config stays mounted once opened so unsaved edits survive tab switches. -->
  {#if configMounted}
    <div class="tab" hidden={tab !== 'config'}><ConfigPage /></div>
  {/if}

  <div class="tab" hidden={tab !== 'overview'}>
  <LlamaSwapPanel />

  <section class="panel">
    <div class="row between">
      <h2>GPUs</h2>
      <label class="muted small"><input type="checkbox" bind:checked={showIntegrated} /> show integrated</label>
    </div>
    {#if gpuError}<p class="err">{gpuError}</p>{/if}
    <div class="gpus">
      {#each visible as g (g.luid)}
        {@const s = samples[g.index]}
        <div class="gpu">
          <div class="row between">
            <strong>{g.name}</strong>
            <span class="tag {g.vendor}">{g.vendor}{g.integrated ? ' · iGPU' : ''}</span>
          </div>
          <div class="bar" role="meter" aria-valuenow={pct(g)} aria-valuemin="0" aria-valuemax="100" aria-label="VRAM used">
            <div class="fill" style="width:{pct(g)}%"></div>
          </div>
          <div class="muted small">
            {s ? gib(s.usedMiB) : '–'} / {gib(g.totalMiB)} GiB used · {s ? gib(s.freeMiB) : '–'} GiB free
          </div>
        </div>
      {/each}
    </div>
  </section>

  <section class="panel">
    <h2>Placement preview</h2>
    <p class="muted small">
      Edit a placement and see the llama-server command llama-swap would run.
      {#if devMap.length}
        Device names are from this binary's <code>--list-devices</code>.
      {:else}
        <span class="warn">Device names are a guess: {devError || 'this binary reports no devices'}</span>
      {/if}
    </p>

    <div class="grid">
      <label>llama-server binary <input bind:value={binary} /></label>
      <label>Model (.gguf) <input bind:value={model} /></label>

      <fieldset>
        <legend>Devices</legend>
        {#each discrete as g (g.luid)}
          <label class="check">
            <input type="checkbox" checked={selected.includes(g.index)} onchange={() => toggle(g.index)} />
            {deviceName(g)} — {g.name} ({gib(g.totalMiB)} GiB)
          </label>
        {/each}
      </fieldset>

      <label>
        Split mode
        <select bind:value={splitMode} disabled={selGPUs.length < 2}>
          <option value={SplitMode.SplitLayer}>layer</option>
          <option value={SplitMode.SplitRow}>row</option>
          <option value={SplitMode.SplitTensor}>tensor</option>
        </select>
      </label>

      {#if share.length === 2}
        <label class="wide">
          Split ratio: {share[0]}% {selGPUs[0].name} / {share[1]}% {selGPUs[1].name}
          <input type="range" min="5" max="95" value={share[0]} oninput={(e) => (firstShare = +e.currentTarget.value)} />
        </label>
      {/if}

      <label>Context <input type="number" step="1024" bind:value={ctx} /></label>
      <label>
        KV cache
        <select bind:value={kv}>
          <option>f16</option><option>q8_0</option><option>q4_0</option>
        </select>
      </label>
      <label>
        Flash attention
        <select bind:value={flashAttn}>
          <option>auto</option><option>on</option><option>off</option>
        </select>
      </label>
      <label class="wide">Extra args <input bind:value={extraArgs} /></label>
    </div>

    {#if preview}
      {#each preview.issues ?? [] as i}
        <p class={i.level === 'error' ? 'err' : 'warn'}>{i.level}: {i.message}</p>
      {/each}
      {#if preview.generated.cmd}
        <div class="row between"><h3>Generated cmd</h3><button onclick={copy}>{copied ? 'Copied' : 'Copy'}</button></div>
        <pre>{preview.generated.cmd}</pre>
      {/if}
    {/if}
  </section>
  </div>
</main>

<style>
  main { max-width: 1100px; margin: 0 auto; padding: 20px 16px 40px; display: grid; gap: 16px; }
  main.wide { max-width: 1500px; }
  .tab { display: grid; gap: 16px; }
  .tab[hidden] { display: none; }
  header { display: flex; align-items: center; gap: 16px; }
  nav { display: flex; gap: 4px; }
  nav button { border: 1px solid transparent; background: none; padding: 5px 12px; border-radius: 6px; cursor: pointer; color: var(--muted); }
  nav button.active { border-color: var(--border); background: var(--panel); color: var(--text); }
  .zoom { margin-left: auto; display: flex; align-items: center; border: 1px solid var(--border); border-radius: 6px; overflow: hidden; }
  .zoom button { border: none; border-radius: 0; padding: 4px 9px; background: var(--panel); color: var(--muted); }
  .zoom button:hover:not(:disabled) { color: var(--text); }
  .zoom button:disabled { opacity: 0.4; cursor: default; }
  .zoom .pct { min-width: 52px; font-variant-numeric: tabular-nums; border-left: 1px solid var(--border); border-right: 1px solid var(--border); }
  h1 { font-size: 20px; }
  h2 { font-size: 16px; margin-bottom: 10px; }
  h3 { font-size: 14px; }
  .panel { background: var(--panel); border: 1px solid var(--border); border-radius: 10px; padding: 16px; }
  .row { display: flex; align-items: center; gap: 8px; }
  .between { justify-content: space-between; }
  .muted { color: var(--muted); }
  .small { font-size: 12px; }
  .err { color: var(--err); margin: 6px 0; }
  .warn { color: var(--warn); margin: 6px 0; }

  .gpus { display: grid; grid-template-columns: repeat(auto-fill, minmax(280px, 1fr)); gap: 12px; }
  .gpu { border: 1px solid var(--border); border-radius: 8px; padding: 12px; display: grid; gap: 8px; }
  .tag { font-size: 11px; padding: 2px 8px; border-radius: 999px; border: 1px solid currentColor; text-transform: uppercase; }
  .tag.amd { color: var(--amd); }
  .tag.nvidia { color: var(--nvidia); }
  .bar { height: 10px; border-radius: 5px; background: var(--code-bg); overflow: hidden; }
  .fill { height: 100%; background: var(--accent); transition: width 0.4s; }

  .grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(240px, 1fr)); gap: 12px; margin: 12px 0; }
  .grid label { display: grid; gap: 4px; font-size: 12px; color: var(--muted); }
  .grid .wide { grid-column: 1 / -1; }
  .grid fieldset { grid-column: 1 / -1; border: 1px solid var(--border); border-radius: 8px; }
  .grid legend { font-size: 12px; color: var(--muted); padding: 0 4px; }
  label.check { display: flex; gap: 8px; align-items: center; color: var(--text); font-size: 13px; }
  input:not([type='checkbox']):not([type='range']), select {
    padding: 6px 8px; border: 1px solid var(--border); border-radius: 6px; background: var(--bg);
  }
  button { padding: 5px 12px; border: 1px solid var(--border); border-radius: 6px; background: var(--bg); cursor: pointer; }
  pre { background: var(--code-bg); border: 1px solid var(--border); border-radius: 8px; padding: 12px; white-space: pre-wrap; word-break: break-all; margin: 8px 0 0; }
</style>
