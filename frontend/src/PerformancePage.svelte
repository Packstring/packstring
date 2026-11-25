<script lang="ts">
  import { onMount } from 'svelte';
  import { GPUService, PerfService } from '../bindings/github.com/packstring/packstring';
  import type { PerfModel, PerfView, PerfWindow } from '../bindings/github.com/packstring/packstring/models';
  import type { GPU, Sample } from '../bindings/github.com/packstring/packstring/internal/gpu/models';

  let view = $state<PerfView | null>(null);
  let gpus: GPU[] = $state([]);
  let samples: Record<number, Sample> = $state({});
  let error = $state('');
  let firstLoad = $state(true);
  let refreshing = false; // skip a tick rather than pile up calls when the backend is slow

  async function refresh() {
    if (refreshing) return;
    refreshing = true;
    try {
      const [next, reading] = await Promise.all([PerfService.Get(), GPUService.Sample()]);
      view = next;
      samples = Object.fromEntries((reading ?? []).map((x) => [x.index, x]));
      error = next?.error || '';
    } catch (e) {
      error = String(e);
    } finally {
      firstLoad = false;
      refreshing = false;
    }
  }

  onMount(() => {
    GPUService.List().then((list) => (gpus = list ?? [])).catch((e) => (error = String(e)));
    refresh();
    const timer = setInterval(refresh, 2000);
    return () => clearInterval(timer);
  });

  const gib = (mib: number) => (mib / 1024).toFixed(1);
  const percent = (g: GPU) => {
    const sample = samples[g.index];
    return sample && g.totalMiB ? Math.min(100, (sample.usedMiB / g.totalMiB) * 100) : 0;
  };
  const number = (value: number) => value > 0 ? value.toFixed(1) : '–';
  const milliseconds = (value: number) => value > 0 ? `${value.toFixed(1)} ms` : '–';
  const requests = (window: PerfWindow) =>
    `${window.requests}${window.running ? ` (${window.running} running)` : ''} · ${window.requestsPerMinute.toFixed(1)}/min`;

  function sparkPath(values: number[]) {
    if (values.length === 0) return '';
    const max = Math.max(...values, 1);
    return values.map((value, i) => {
      const x = values.length === 1 ? 80 : (i / (values.length - 1)) * 160;
      const y = 34 - (value / max) * 30;
      return `${i ? 'L' : 'M'}${x.toFixed(1)},${y.toFixed(1)}`;
    }).join(' ');
  }

  const generationPath = (model: PerfModel) => sparkPath((model.series ?? []).map((point) => point.generationTokensPerSecond));
  const promptPath = (model: PerfModel) => sparkPath((model.series ?? []).map((point) => point.promptTokensPerSecond));
</script>

<section class="panel intro">
  <div class="row between">
    <div>
      <h2>Performance</h2>
      <p class="muted small">Recent completed requests from llama-server timing lines. Refreshes every 2 seconds.</p>
    </div>
    <span class="muted small">15 minute window</span>
  </div>
  {#if error}<p class="err">{error}</p>{/if}
</section>

{#if firstLoad}
  <section class="panel"><p class="muted">Reading running models…</p></section>
{:else if !(view?.models?.length)}
  <section class="panel empty">
    <h3>No running models</h3>
    <p class="muted">Load a model and send a request. Numbers appear after the first request completes.</p>
  </section>
{:else}
  <div class="cards">
    {#each view?.models ?? [] as model (model.id)}
      <section class="panel model-card">
        <div class="row between title">
          <div>
            <h3>{model.name || model.id}</h3>
            {#if model.name}<p class="muted small">{model.id}</p>{/if}
          </div>
          {#if model.slotsKnown}
            <span class="tag">{model.busySlots} / {model.totalSlots} busy</span>
          {:else}
            <span class="tag">slots unavailable</span>
          {/if}
        </div>

        {#if model.live?.length}
          {#each model.live as now (now.slot + ':' + now.task)}
            <div class="now">
              <span class="dot" aria-hidden="true"></span>
              <strong>Generating{model.totalSlots > 1 ? ` (slot ${now.slot})` : ''}</strong>
              <span><b>{number(now.tokensPerSecond)}</b> tok/s now</span>
              <span class="muted">{number(now.averageTokensPerSecond)} avg</span>
              <span class="muted">{now.generated.toLocaleString()} tokens so far</span>
            </div>
          {/each}
        {/if}
        <!-- Busy slots without progress yet (another slot may be generating). -->
        {#if model.slotsKnown && model.busySlots > (model.live?.length ?? 0)}
          <div class="now">
            <span class="dot" aria-hidden="true"></span>
            <strong>Working</strong>
            <span class="muted">reading the prompt or just started; speed shows after a few seconds of generating</span>
          </div>
        {/if}

        {#if model.lastRequest}
          <div class="last">
            <strong>Last request</strong>
            <span>{number(model.lastRequest.promptTokensPerSecond)} prompt tok/s</span>
            <span>{number(model.lastRequest.generationTokensPerSecond)} generation tok/s</span>
            <span>{milliseconds(model.lastRequest.promptProcessingMs)} prompt processing</span>
          </div>
          <div class="charts">
            <div class="chart">
              <div class="row between small"><span>Generation speed</span><strong>{number(model.lastRequest.generationTokensPerSecond)} tok/s</strong></div>
              <svg viewBox="0 0 160 36" role="img" aria-label="Generation speed over the last 15 minutes">
                <path d={generationPath(model)} />
              </svg>
            </div>
            <div class="chart">
              <div class="row between small"><span>Prompt speed</span><strong>{number(model.lastRequest.promptTokensPerSecond)} tok/s</strong></div>
              <svg viewBox="0 0 160 36" role="img" aria-label="Prompt speed over the last 15 minutes">
                <path d={promptPath(model)} />
              </svg>
            </div>
          </div>
        {:else}
          <p class="muted empty-request">No completed requests yet. Numbers appear after the first request.</p>
        {/if}

        <div class="windows">
          {#each [{ label: 'Last minute', value: model.oneMinute }, { label: 'Last 15 minutes', value: model.fifteenMinutes }] as period}
            <div class="window">
              <div class="row between"><strong>{period.label}</strong><span class="muted small">{requests(period.value)}</span></div>
              <div class="metrics">
                <span><small>Prompt avg</small>{number(period.value.promptAverageTokensPerSecond)} tok/s</span>
                <span><small>Prompt p50 / p95</small>{number(period.value.promptP50TokensPerSecond)} / {number(period.value.promptP95TokensPerSecond)}</span>
                <span><small>Generation avg</small>{number(period.value.generationAverageTokensPerSecond)} tok/s</span>
                <span><small>Generation p50 / p95</small>{number(period.value.generationP50TokensPerSecond)} / {number(period.value.generationP95TokensPerSecond)}</span>
                <span><small>Prompt processing avg</small>{milliseconds(period.value.promptProcessingAverageMs)}</span>
              </div>
            </div>
          {/each}
        </div>
        <p class="muted small queue-note">Concurrent requests: {model.slotsKnown ? `${model.busySlots} / ${model.totalSlots} slots` : 'unavailable'}. Queue depth is not exposed by llama-server.</p>
      </section>
    {/each}
  </div>
{/if}

<section class="panel">
  <div class="row between"><h2>GPU VRAM</h2><span class="muted small">live sample</span></div>
  {#if gpus.length === 0}
    <p class="muted">No GPUs found.</p>
  {:else}
    <div class="gpus">
      {#each gpus as gpu (gpu.luid)}
        {@const sample = samples[gpu.index]}
        <div class="gpu">
          <div class="row between"><strong>{gpu.name}</strong><span class="muted small">{gpu.vendor}</span></div>
          <div class="bar" role="meter" aria-valuenow={percent(gpu)} aria-valuemin="0" aria-valuemax="100" aria-label="{gpu.name} VRAM used">
            <div class="fill" style="width:{percent(gpu)}%"></div>
          </div>
          <div class="muted small">{sample ? gib(sample.usedMiB) : '–'} / {gib(gpu.totalMiB)} GiB used · {sample ? gib(sample.freeMiB) : '–'} GiB free</div>
        </div>
      {/each}
    </div>
  {/if}
</section>

<style>
  .panel { background: var(--panel); border: 1px solid var(--border); border-radius: 10px; padding: 16px; }
  .row { display: flex; align-items: center; gap: 8px; }
  .between { justify-content: space-between; }
  h2 { font-size: 16px; }
  h3 { font-size: 15px; }
  p { margin: 4px 0 0; }
  .muted { color: var(--muted); }
  .small { font-size: 12px; }
  .err { color: var(--err); }
  .empty { text-align: center; padding: 36px 16px; }
  .cards { display: grid; grid-template-columns: repeat(auto-fit, minmax(420px, 1fr)); gap: 16px; }
  .model-card { display: grid; gap: 14px; }
  .title { align-items: flex-start; }
  .tag { color: var(--accent); border: 1px solid currentColor; border-radius: 999px; padding: 2px 8px; font-size: 11px; white-space: nowrap; }
  .last { display: flex; flex-wrap: wrap; gap: 8px 16px; align-items: baseline; }
  .last strong { width: 100%; }
  .now { display: flex; flex-wrap: wrap; gap: 6px 14px; align-items: baseline; padding: 8px 10px; border: 1px solid var(--accent); border-radius: 7px; font-variant-numeric: tabular-nums; }
  .now b { font-size: 16px; }
  .dot { width: 8px; height: 8px; border-radius: 50%; background: var(--ok); align-self: center; animation: pulse 1.2s ease-in-out infinite; }
  @keyframes pulse { 50% { opacity: 0.3; } }
  @media (prefers-reduced-motion: reduce) { .dot { animation: none; } }
  .charts { display: grid; grid-template-columns: 1fr 1fr; gap: 12px; }
  .chart { border: 1px solid var(--border); border-radius: 7px; padding: 8px; }
  svg { display: block; width: 100%; height: 42px; margin-top: 5px; }
  path { fill: none; stroke: var(--accent); stroke-width: 2; vector-effect: non-scaling-stroke; }
  .windows { display: grid; grid-template-columns: 1fr 1fr; gap: 10px; }
  .window { border-top: 1px solid var(--border); padding-top: 10px; }
  .metrics { display: grid; grid-template-columns: 1fr 1fr; gap: 8px; margin-top: 9px; font-variant-numeric: tabular-nums; }
  .metrics span { display: grid; gap: 1px; }
  .metrics small { color: var(--muted); font-size: 11px; }
  .empty-request { padding: 16px 0; }
  .queue-note { border-top: 1px solid var(--border); padding-top: 10px; }
  .gpus { display: grid; grid-template-columns: repeat(auto-fill, minmax(280px, 1fr)); gap: 12px; margin-top: 12px; }
  .gpu { border: 1px solid var(--border); border-radius: 8px; padding: 12px; display: grid; gap: 8px; }
  .bar { height: 10px; border-radius: 5px; background: var(--code-bg); overflow: hidden; }
  .fill { height: 100%; background: var(--accent); transition: width 0.4s; }
  @media (max-width: 700px) {
    .cards, .windows, .charts { grid-template-columns: 1fr; }
  }
</style>
