<script lang="ts">
  import GpuTelemetry from './GpuTelemetry.svelte';
  import VendorTag from './VendorTag.svelte';
  import { onMount } from 'svelte';
  import { GPUService, PerfService } from '../bindings/github.com/packstring/packstring';
  import type { PerfModel, PerfView, PerfWindow } from '../bindings/github.com/packstring/packstring/models';
  import type { GPU, Sample, TelemetryPoint } from '../bindings/github.com/packstring/packstring/internal/gpu/models';
  import SpeedChart from './SpeedChart.svelte';

  let view = $state<PerfView | null>(null);
  let gpus: GPU[] = $state([]);
  let samples: Record<number, Sample> = $state({});
  let error = $state('');
  let firstLoad = $state(true);
  let refreshing = false; // skip a tick rather than pile up calls when the backend is slow
  let nowMs = $state(Date.now()); // the charts' "now", moved on each refresh

  async function refresh() {
    if (refreshing) return;
    refreshing = true;
    try {
      const [next, reading] = await Promise.all([PerfService.Get(), GPUService.Sample()]);
      view = next;
      nowMs = next?.now ? Date.parse(String(next.now)) : Date.now();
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

  const generationPoints = (model: PerfModel) => (model.series ?? []).map((p) => ({ at: String(p.at), value: p.generationTokensPerSecond }));
  const promptPoints = (model: PerfModel) => (model.series ?? []).map((p) => ({ at: String(p.at), value: p.promptTokensPerSecond }));
  const telemetryPoints = (sample: Sample | undefined, field: keyof TelemetryPoint) =>
    (sample?.history ?? []).map((p) => ({ at: String(p.at), value: Number(p[field]) || 0 }));
  const current = (value: number, available = value > 0, suffix = '') => (available ? `${Math.round(value)}${suffix}` : '–');
</script>

<section class="panel intro">
  <div class="row between">
    <div>
      <h2>Performance</h2>
      <p class="muted small">Requests running now and finished in the last 15 minutes, from llama-server's timing lines. Refreshes every 2 seconds.</p>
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
          {:else if model.state === 'starting'}
            <span class="tag">loading…</span>
          {:else if model.state === 'stopping'}
            <span class="tag">stopping…</span>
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
        {:else if model.live?.length}
          <p class="muted empty-request">The first request is still running. Its full figures appear when it finishes.</p>
        {:else}
          <p class="muted empty-request">No completed requests yet. Numbers appear after the first request.</p>
        {/if}

        <!-- Always shown, so the axes are there before the first request ends. -->
        <div class="charts">
          <div class="chart">
            <div class="row between small"><span>Generation speed</span><strong>{number(model.lastRequest?.generationTokensPerSecond ?? 0)} tok/s</strong></div>
            <SpeedChart points={generationPoints(model)} {nowMs} label="Generation speed" />
          </div>
          <div class="chart">
            <div class="row between small"><span>Prompt speed</span><strong>{number(model.lastRequest?.promptTokensPerSecond ?? 0)} tok/s</strong></div>
            <SpeedChart points={promptPoints(model)} {nowMs} label="Prompt speed" />
          </div>
        </div>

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

{#if view?.llamaSwapGPUs?.length}
  <section class="panel llama-gpus">
    <div class="row between"><h2>llama-swap GPU gauges</h2><span class="muted small">v278+</span></div>
    <p class="muted small">Optional readings from llama-swap's Prometheus endpoint. They stay separate because its PCI/UUID labels are not reliably available in every Packstring Windows adapter inventory; Packstring's own collector remains the chart source below.</p>
    <div class="gpus">
      {#each view.llamaSwapGPUs as gpu (gpu.id)}
        <div class="gpu">
          <div class="row between"><strong>{gpu.name || gpu.id}</strong><code>{gpu.id}</code></div>
          <div class="metrics">
            {#if gpu.temperatureAvailable}<span><small>Temperature</small>{gpu.temperatureC.toFixed(1)} °C</span>{/if}
            {#if gpu.vramTemperatureAvailable}<span><small>VRAM temperature</small>{gpu.vramTemperatureC.toFixed(1)} °C</span>{/if}
            {#if gpu.utilAvailable}<span><small>Utilisation</small>{gpu.utilPercent.toFixed(1)}%</span>{/if}
            {#if gpu.memoryUsedAvailable}<span><small>Memory used</small>{gib(gpu.memoryUsedBytes / 1024 / 1024)} GiB</span>{/if}
            {#if gpu.memoryTotalAvailable}<span><small>Memory total</small>{gib(gpu.memoryTotalBytes / 1024 / 1024)} GiB</span>{/if}
            {#if gpu.memoryUtilAvailable}<span><small>Memory utilisation</small>{gpu.memoryUtilPercent.toFixed(1)}%</span>{/if}
            {#if gpu.fanAvailable}<span><small>Fan</small>{gpu.fanPercent.toFixed(1)}%</span>{/if}
            {#if gpu.powerAvailable}<span><small>Power</small>{gpu.powerWatts.toFixed(1)} W</span>{/if}
          </div>
        </div>
      {/each}
    </div>
  </section>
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
          <div class="row between"><strong>{gpu.name}</strong><VendorTag vendor={gpu.vendor} integrated={gpu.integrated} /></div>
          <div class="bar" role="meter" aria-valuenow={percent(gpu)} aria-valuemin="0" aria-valuemax="100" aria-label="{gpu.name} VRAM used">
            <div class="fill" style="width:{percent(gpu)}%"></div>
          </div>
          <div class="muted small">{sample ? gib(sample.usedMiB) : '–'} / {gib(gpu.totalMiB)} GiB used · {sample ? gib(sample.freeMiB) : '–'} GiB free</div>
          {#if sample && (sample.tempAvailable || sample.powerAvailable || sample.clocksAvailable || sample.utilAvailable)}
            <GpuTelemetry {sample} name={gpu.name} />
            <div class="telemetry-charts">
              <div class="chart"><div class="row between small"><span>Temperature</span><strong>{current(sample.tempC, sample.tempAvailable, '°C')}</strong></div><SpeedChart points={telemetryPoints(sample, 'tempC')} {nowMs} label="GPU temperature" unit="°C" windowMinutes={10} empty="no readings" /></div>
              <div class="chart"><div class="row between small"><span>Power</span><strong>{current(sample.powerW, sample.powerAvailable, ' W')}</strong></div><SpeedChart points={telemetryPoints(sample, 'powerW')} {nowMs} label="GPU power" unit="W" windowMinutes={10} empty="no readings" /></div>
              <div class="chart"><div class="row between small"><span>Utilisation</span><strong>{current(sample.utilPct, sample.utilAvailable, '%')}</strong></div><SpeedChart points={telemetryPoints(sample, 'utilPct')} {nowMs} label="GPU utilisation" unit="%" windowMinutes={10} empty="no readings" /></div>
              <div class="chart"><div class="row between small"><span>GPU clock</span><strong>{sample.clocksAvailable ? `${sample.gpuClockMHz} MHz` : '–'}</strong></div><SpeedChart points={telemetryPoints(sample, 'gpuClockMHz')} {nowMs} label="GPU clock" unit="MHz" windowMinutes={10} empty="no readings" /></div>
            </div>
          {:else}
            <p class="muted small">Temperature, power, clocks and utilisation are not available from this driver.</p>
          {/if}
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
  .windows { display: grid; grid-template-columns: 1fr 1fr; gap: 10px; }
  .window { border-top: 1px solid var(--border); padding-top: 10px; }
  .metrics { display: grid; grid-template-columns: 1fr 1fr; gap: 8px; margin-top: 9px; font-variant-numeric: tabular-nums; }
  .metrics span { display: grid; gap: 1px; }
  .metrics small { color: var(--muted); font-size: 11px; }
  .empty-request { padding: 16px 0; }
  .queue-note { border-top: 1px solid var(--border); padding-top: 10px; }
  .gpus { display: grid; grid-template-columns: repeat(auto-fill, minmax(280px, 1fr)); gap: 12px; margin-top: 12px; }
  .gpu { border: 1px solid var(--border); border-radius: 8px; padding: 12px; display: grid; gap: 8px; }
  .telemetry-charts { display: grid; grid-template-columns: repeat(2, 1fr); gap: 7px; }
  .chart { min-width: 0; border: 1px solid var(--border); border-radius: 7px; padding: 5px; }
  .bar { height: 10px; border-radius: 5px; background: var(--code-bg); overflow: hidden; }
  .fill { height: 100%; background: var(--accent); transition: width 0.4s; }
  @media (max-width: 700px) {
    .cards, .windows, .charts, .telemetry-charts { grid-template-columns: 1fr; }
  }
</style>
