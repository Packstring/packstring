<script lang="ts">
  // The live telemetry row on every GPU card (Lanes, Performance): load,
  // temperature with a hotspot tag, power, and clocks with a gated tag. One
  // component so both pages look the same.
  import type { Sample } from '../bindings/github.com/packstring/packstring/internal/gpu/models';
  import { clockText, gatedLabel, gatedTitle } from './clocks';

  let { sample, name, vendor = '' }: { sample: Sample; name: string; vendor?: string } = $props();
  const unavailable = (intel: boolean) => intel ? 'not available' : '–';
</script>

<div class="telemetry" aria-label="{name} live telemetry">
  <div><small>Load</small><span>{sample.utilAvailable ? `${sample.utilPct}%` : '–'}</span></div>
  <div>
    <small>Temp</small>
    <span>{sample.tempAvailable ? `${sample.tempC}°C` : unavailable(vendor === 'intel')}{#if sample.hotspotC > 0}<span class="tag" title="Hotspot (junction) temperature: the hottest point on the GPU chip">hotspot {sample.hotspotC.toFixed(0)}°C</span>{/if}</span>
  </div>
  <div><small>Power</small><span>{sample.powerAvailable ? `${sample.powerW.toFixed(0)} W` : unavailable(vendor === 'intel')}</span></div>
  <div title="GPU core / memory clock">
    <small>Clocks</small>
    <span>{#if sample.clocksAvailable}{@const label = gatedLabel(sample.gpuClockMHz, sample.memoryClockMHz)}{clockText(sample.gpuClockMHz, sample.memoryClockMHz)}{#if label}<span class="tag" title={gatedTitle}>{label}</span>{/if}{:else}–{/if}</span>
  </div>
</div>
{#if vendor === 'intel' && !sample.tempAvailable && !sample.powerAvailable}
  <p class="muted small note">Intel temperature and power are not available from Windows' dependency-free GPU counters.</p>
{/if}
{#if sample.throttling}<p class="warn small throttle">Possible thermal throttling: clocks are down while the GPU is hot and busy.</p>{/if}

<style>
  .telemetry { display: flex; flex-wrap: wrap; gap: 6px 20px; padding: 6px 10px; border-radius: var(--r-md); background: var(--surface-2); font-size: var(--fs-md); font-variant-numeric: tabular-nums; }
  .telemetry > div { display: flex; flex-direction: column; gap: 1px; min-width: 0; }
  .telemetry small { color: var(--subtle); font-size: 10px; font-weight: 600; text-transform: uppercase; letter-spacing: 0.05em; }
  .telemetry span { white-space: nowrap; }
  .tag { color: var(--muted); margin-left: 6px; font-size: 10px; padding: 0 6px; border-radius: var(--r-pill); border: 1px solid var(--border-strong); text-transform: uppercase; vertical-align: 1px; }
  .warn { color: var(--warn); }
  .small { font-size: var(--fs-sm); }
  .throttle { margin: 0; }
</style>
