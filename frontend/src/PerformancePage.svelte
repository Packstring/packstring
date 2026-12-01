<script lang="ts">
  import GpuTelemetry from './GpuTelemetry.svelte';
  import VendorTag from './VendorTag.svelte';
  import { onMount } from 'svelte';
  import { GPUService, PerfService, PowerService } from '../bindings/github.com/packstring/packstring';
  import type { PerfModel, PerfView, PerfWindow } from '../bindings/github.com/packstring/packstring/models';
  import type { GPU, Sample, TelemetryPoint } from '../bindings/github.com/packstring/packstring/internal/gpu/models';
  import { ProfileName } from '../bindings/github.com/packstring/packstring/internal/power/models';
  import SpeedChart from './SpeedChart.svelte';
  import { gib } from './format';

  let view = $state<PerfView | null>(null);
  let gpus: GPU[] = $state([]);
  let samples: Record<number, Sample> = $state({});
  let error = $state('');
  let firstLoad = $state(true);
  let refreshing = false; // skip a tick rather than pile up calls when the backend is slow
  let nowMs = $state(Date.now()); // the charts' "now", moved on each refresh
  let power = $state<any>(null);
  let powerBusy = $state(false);
  let powerError = $state('');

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

  async function refreshPower() {
    try { power = await PowerService.View(); } catch (e) { powerError = String(e); }
  }

  async function setPowerAutomatic(enabled: boolean) {
    powerBusy = true; powerError = '';
    try { await PowerService.SetAutomatic(enabled); await refreshPower(); } catch (e) { powerError = String(e); }
    finally { powerBusy = false; }
  }

  async function applyPower(device: any, watts: number) {
    if (!Number.isFinite(watts) || watts <= 0) return;
    powerBusy = true; powerError = '';
    try { await PowerService.Apply({ identity: device.identity, watts }); await refreshPower(); }
    catch (e) { powerError = String(e); }
    finally { powerBusy = false; }
  }

  async function restorePower(device: any) {
    powerBusy = true; powerError = '';
    try { await PowerService.Restore(device.identity); await refreshPower(); }
    catch (e) { powerError = String(e); }
    finally { powerBusy = false; }
  }

  async function saveEfficient(device: any, watts: number) {
    if (!Number.isFinite(watts) || watts <= 0) return;
    powerBusy = true; powerError = '';
    try { await PowerService.SaveProfile(device.identity, { efficientW: watts, selected: ProfileName.ProfileEfficient }); await refreshPower(); }
    catch (e) { powerError = String(e); }
    finally { powerBusy = false; }
  }

  async function applyEfficient(device: any) {
    powerBusy = true; powerError = '';
    try { await PowerService.ApplyProfile(device.identity, ProfileName.ProfileEfficient); await refreshPower(); }
    catch (e) { powerError = String(e); }
    finally { powerBusy = false; }
  }

  onMount(() => {
    GPUService.List().then((list) => (gpus = list ?? [])).catch((e) => (error = String(e)));
    refresh();
    refreshPower();
    const timer = setInterval(refresh, 2000);
    return () => clearInterval(timer);
  });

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
  const gauge = (value: number) => Math.max(0, Math.min(100, value));
</script>

<header class="page-head">
  <div>
    <h1>Performance</h1>
    <p>Live speed of each loaded model, plus GPU usage and telemetry. Refreshes every 2 seconds.</p>
  </div>
  <div class="actions"><span class="badge accent">15 minute window</span></div>
</header>

{#if error}<p class="err" role="alert">{error}</p>{/if}
{#if powerError}<p class="err" role="alert">{powerError}</p>{/if}

<section class="card power-card">
  <div class="card-head"><div><h2>Power profiles</h2><p>Optional NVIDIA caps for measured efficiency. Nothing changes until you apply it.</p></div><span class="badge accent">Advanced</span></div>
  <label class="check"><input type="checkbox" checked={power?.snapshot?.applyAutomatically ?? false} disabled={powerBusy} onchange={(e) => setPowerAutomatic((e.currentTarget as HTMLInputElement).checked)} /> Apply power profiles automatically</label>
  <p class="muted small">Packstring restores stock limits when it exits.</p>
  {#if power?.note}<p class="muted small">{power.note}</p>{/if}
  {#if power?.available && power.snapshot.devices?.length}
    <div class="power-grid">
      {#each power.snapshot.devices as device (device.identity.uuid || device.identity.pci || device.identity.name)}
        <div class="power-row">
          <div><strong>{device.identity.name}</strong><div class="muted small">{device.currentW.toFixed(1)} W now · {device.minW.toFixed(1)}–{device.maxW.toFixed(1)} W · stock {device.defaultW.toFixed(1)} W</div></div>
          <div class="power-actions"><input aria-label="Power limit for {device.identity.name}" type="number" min={device.minW} max={device.maxW} step="1" value={device.currentW} oninput={(e) => (device.currentW = Number((e.currentTarget as HTMLInputElement).value))} /><span>W</span><button disabled={powerBusy} onclick={() => applyPower(device, device.currentW)}>Apply</button><button disabled={powerBusy} onclick={() => saveEfficient(device, device.currentW)}>Save efficient</button><button disabled={powerBusy} onclick={() => applyEfficient(device)}>Apply efficient</button><button disabled={powerBusy} onclick={() => restorePower(device)}>Restore stock</button></div>
        </div>
      {/each}
    </div>
  {:else if gpus.some((g) => g.vendor === 'amd')}
    <p class="muted small">AMD power limits need the ADLX helper (planned).</p>
  {:else if gpus.some((g) => g.vendor === 'intel')}
    <p class="muted small">Intel power limits are monitoring and advice only.</p>
  {:else}
    <p class="muted small">Power caps can be applied only while the Windows service is installed and running.</p>
  {/if}
</section>

{#if firstLoad}
  <section class="card"><p class="muted">Reading running models…</p></section>
{:else if !(view?.models?.length)}
  <section class="card empty">
    <h3>No running models</h3>
    <p class="muted">Load a model and send a request. Numbers appear after the first request completes.</p>
  </section>
{:else}
  <div class="model-cards">
    {#each view?.models ?? [] as model (model.id)}
      <section class="card model-card">
        <div class="row between title">
          <div>
            <h3>{model.name || model.id}</h3>
            {#if model.name}<p class="muted small">{model.id}</p>{/if}
          </div>
          {#if model.slotsKnown}
            <span class="badge accent">{model.busySlots} / {model.totalSlots} busy</span>
          {:else if model.state === 'starting'}
            <span class="badge warn">loading…</span>
          {:else if model.state === 'stopping'}
            <span class="badge warn">stopping…</span>
          {:else}
            <span class="badge">slots unavailable</span>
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
                <span><small>Prompt average</small>{number(period.value.promptAverageTokensPerSecond)} tok/s</span>
                <span><small>Prompt p50 / p95</small>{number(period.value.promptP50TokensPerSecond)} / {number(period.value.promptP95TokensPerSecond)}</span>
                <span><small>Generation average</small>{number(period.value.generationAverageTokensPerSecond)} tok/s</span>
                <span><small>Generation p50 / p95</small>{number(period.value.generationP50TokensPerSecond)} / {number(period.value.generationP95TokensPerSecond)}</span>
                <span><small>Prompt processing average</small>{milliseconds(period.value.promptProcessingAverageMs)}</span>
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
  <section class="card llama-gpus">
    <div class="card-head"><div><h2>llama-swap GPU gauges</h2><p>Optional Prometheus readings, kept separate from Packstring's own GPU collector.</p></div><span class="badge accent">v278+</span></div>
    <div class="gpus">
      {#each view.llamaSwapGPUs as gpu (gpu.id)}
        <div class="gpu">
          <div class="row between"><strong>{gpu.name || gpu.id}</strong><code>{gpu.id}</code></div>
          <div class="metrics">
            {#if gpu.temperatureAvailable}<span><small>Temperature</small>{gpu.temperatureC.toFixed(1)} °C</span>{/if}
            {#if gpu.vramTemperatureAvailable}<span><small>VRAM temperature</small>{gpu.vramTemperatureC.toFixed(1)} °C</span>{/if}
            {#if gpu.memoryUsedAvailable}<span><small>Memory used</small>{gib(gpu.memoryUsedBytes / 1024 / 1024)} GiB</span>{/if}
            {#if gpu.memoryTotalAvailable}<span><small>Memory total</small>{gib(gpu.memoryTotalBytes / 1024 / 1024)} GiB</span>{/if}
            {#if gpu.powerAvailable}<span><small>Power</small>{gpu.powerWatts.toFixed(1)} W</span>{/if}
          </div>
          <div class="gauges">
            {#if gpu.utilAvailable}<div class="gauge"><div class="row between"><small>Utilisation</small><strong>{gpu.utilPercent.toFixed(1)}%</strong></div><div class="bar" role="meter" aria-valuenow={gauge(gpu.utilPercent)} aria-valuemin="0" aria-valuemax="100" aria-label="{gpu.name || gpu.id} utilisation"><div class="fill" style="width:{gauge(gpu.utilPercent)}%"></div></div></div>{/if}
            {#if gpu.memoryUtilAvailable}<div class="gauge"><div class="row between"><small>Memory utilisation</small><strong>{gpu.memoryUtilPercent.toFixed(1)}%</strong></div><div class="bar" role="meter" aria-valuenow={gauge(gpu.memoryUtilPercent)} aria-valuemin="0" aria-valuemax="100" aria-label="{gpu.name || gpu.id} memory utilisation"><div class="fill" style="width:{gauge(gpu.memoryUtilPercent)}%"></div></div></div>{/if}
            {#if gpu.fanAvailable}<div class="gauge"><div class="row between"><small>Fan</small><strong>{gpu.fanPercent.toFixed(1)}%</strong></div><div class="bar" role="meter" aria-valuenow={gauge(gpu.fanPercent)} aria-valuemin="0" aria-valuemax="100" aria-label="{gpu.name || gpu.id} fan"><div class="fill" style="width:{gauge(gpu.fanPercent)}%"></div></div></div>{/if}
          </div>
        </div>
      {/each}
    </div>
  </section>
{/if}

<section class="card">
  <div class="card-head"><div><h2>GPU VRAM</h2><p>Live sample from Packstring's GPU collector.</p></div><span class="badge accent">Live</span></div>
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
            <GpuTelemetry {sample} name={gpu.name} vendor={gpu.vendor} />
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
  .card-head { align-items: flex-start; }
  .card-head h2 { margin: 0; }
  .card-head p { margin: var(--sp-1) 0 0; }
  .empty { text-align: center; padding: var(--sp-6) var(--sp-4); }
  .model-cards { display: grid; gap: var(--sp-4); }
  .model-card { display: grid; gap: var(--sp-4); font-variant-numeric: tabular-nums; }
  .title { align-items: flex-start; }
  .last { display: flex; flex-wrap: wrap; gap: var(--sp-2) var(--sp-4); align-items: baseline; }
  .last strong { width: 100%; }
  .now { display: flex; flex-wrap: wrap; gap: var(--sp-1) var(--sp-3); align-items: baseline; padding: var(--sp-2) var(--sp-3); border: 1px solid var(--accent); border-radius: var(--r-md); font-variant-numeric: tabular-nums; }
  .now b { font-size: var(--fs-lg); }
  .dot { width: var(--sp-2); height: var(--sp-2); border-radius: var(--r-pill); background: var(--ok); align-self: center; animation: pulse 1.2s ease-in-out infinite; }
  @keyframes pulse { 50% { opacity: 0.3; } }
  @media (prefers-reduced-motion: reduce) { .dot { animation: none; } }
  .charts { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: var(--sp-3); }
  .chart { border: 1px solid var(--border); border-radius: var(--r-md); padding: var(--sp-2); min-width: 0; }
  .windows { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: var(--sp-3); }
  .window { border-top: 1px solid var(--border); padding-top: var(--sp-3); }
  .metrics { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: var(--sp-2); margin-top: var(--sp-2); font-variant-numeric: tabular-nums; }
  .metrics span { display: grid; gap: 1px; }
  .metrics small, .gauge small { color: var(--muted); font-size: var(--fs-xs); text-transform: uppercase; letter-spacing: 0.04em; }
  .empty-request { padding: var(--sp-4) 0; }
  .queue-note { border-top: 1px solid var(--border); padding-top: var(--sp-3); }
  .gpus { display: grid; grid-template-columns: repeat(auto-fill, minmax(280px, 1fr)); gap: var(--sp-3); margin-top: var(--sp-3); }
  .gpu { border: 1px solid var(--border); border-radius: var(--r-md); padding: var(--sp-3); display: grid; gap: var(--sp-2); min-width: 0; }
  .telemetry-charts { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: var(--sp-2); }
  .bar { height: 6px; border-radius: var(--r-pill); background: var(--surface-2); overflow: hidden; }
  .fill { height: 100%; background: var(--accent); border-radius: var(--r-pill); transition: width 0.4s; }
  .gauges { display: grid; gap: var(--sp-2); }
  .gauge { display: grid; gap: var(--sp-1); font-variant-numeric: tabular-nums; }
  .power-card { display: grid; gap: var(--sp-2); margin-bottom: var(--sp-4); }
  .power-grid { display: grid; gap: var(--sp-2); }
  .power-row { display: flex; justify-content: space-between; gap: var(--sp-3); align-items: center; border-top: 1px solid var(--border); padding-top: var(--sp-2); }
  .power-actions { display: flex; align-items: center; gap: var(--sp-1); }
  .power-actions input { width: 6rem; }
  @media (max-width: 700px) { .power-row { align-items: flex-start; flex-direction: column; } .power-actions { flex-wrap: wrap; } }
  @media (max-width: 700px) {
    .windows, .charts, .telemetry-charts { grid-template-columns: 1fr; }
  }
</style>
