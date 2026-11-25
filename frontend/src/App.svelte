<script lang="ts">
  import { onMount } from 'svelte';
  import LlamaSwapPanel from './LlamaSwapPanel.svelte';
  import ConfigPage from './ConfigPage.svelte';
  import LanesPage from './LanesPage.svelte';
  import ModelsPage from './ModelsPage.svelte';
  import ExplorePage from './ExplorePage.svelte';
  import SaveGuard from './SaveGuard.svelte';
  import LogsPage from './LogsPage.svelte';
  import PerformancePage from './PerformancePage.svelte';

  // "#config" / "#overview" / "#models" / "#explore" / "#logs" / "#performance" in the URL opens that tab directly; GPU lanes is home.
  type Tab = 'lanes' | 'models' | 'explore' | 'overview' | 'config' | 'logs' | 'performance';
  const hashTab = location.hash.slice(1);
  const startTab: Tab = (['config', 'overview', 'models', 'explore', 'logs', 'performance'] as const).find((t) => t === hashTab) ?? 'lanes';
  let exploreMounted = $state(startTab === 'explore');
  let tab = $state<Tab>(startTab);
  let configMounted = $state(startTab === 'config');
  const openConfig = () => { tab = 'config'; configMounted = true; };
  // "+ Add model" on a lane opens Models with that GPU chosen.
  let preselect = $state<number | null>(null);
  let modelsKey = $state(0);
  const openModels = (gpu: number | null) => { preselect = gpu; modelsKey++; tab = 'models'; };
  // A diagnosis's "Show in Logs" opens Logs filtered to that model.
  let logsModel = $state('');
  let logsKey = $state(0);
  const openLogs = (model: string) => { logsModel = model; logsKey++; tab = 'logs'; };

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
  import { GPUService, UIService } from '../bindings/github.com/packstring/packstring';
  import type { GPU, Sample } from '../bindings/github.com/packstring/packstring/internal/gpu/models';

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
      .then((l) => (gpus = l ?? []))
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
</script>

<main class:wide={tab === 'config' || tab === 'models' || tab === 'explore' || tab === 'logs'}>
  <header>
    <h1>Packstring</h1>
    <nav>
      <button class:active={tab === 'lanes'} onclick={() => (tab = 'lanes')}>GPU lanes</button>
      <button class:active={tab === 'performance'} onclick={() => (tab = 'performance')}>Performance</button>
      <button class:active={tab === 'models'} onclick={() => openModels(null)}>Models</button>
      <button class:active={tab === 'explore'} onclick={() => { tab = 'explore'; exploreMounted = true; }}>Explore</button>
      <button class:active={tab === 'overview'} onclick={() => (tab = 'overview')}>llama-swap</button>
      <button class:active={tab === 'config'} onclick={openConfig}>Config</button>
      <button class:active={tab === 'logs'} onclick={() => openLogs('')}>Logs</button>
    </nav>
    <span class="muted">early preview</span>
    <div class="zoom" role="group" aria-label="Text size">
      <button onclick={() => zoomBy(-1)} disabled={zoom <= 0.5} title="Smaller text (Ctrl+−)" aria-label="Smaller text">A−</button>
      <button class="pct" onclick={() => zoomBy(0)} title="Reset text size (Ctrl+0)">{Math.round(zoom * 100)}%</button>
      <button onclick={() => zoomBy(1)} disabled={zoom >= 2} title="Larger text (Ctrl++)" aria-label="Larger text">A+</button>
    </div>
  </header>

  {#if tab === 'lanes'}
    <div class="tab"><LanesPage onOpenConfig={openConfig} onAddModel={openModels} onOpenLogs={openLogs} /></div>
  {/if}
  {#if tab === 'performance'}
    <div class="tab"><PerformancePage /></div>
  {/if}
  {#if tab === 'logs'}
    {#key logsKey}<div class="tab"><LogsPage initialModel={logsModel} /></div>{/key}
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
  </div>
</main>

<SaveGuard />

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
  button { padding: 5px 12px; border: 1px solid var(--border); border-radius: 6px; background: var(--bg); cursor: pointer; }
</style>
