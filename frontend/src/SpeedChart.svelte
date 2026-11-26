<script lang="ts">
  // A small speed-over-time chart: x is the last `windowMinutes` minutes
  // (by when each request finished), y is tokens per second from 0.
  let {
    points,
    nowMs,
    label,
    windowMinutes = 15,
    unit = 'tok/s',
    empty = 'no requests',
  }: { points: { at: string; value: number }[]; nowMs: number; label: string; windowMinutes?: number; unit?: string; empty?: string } = $props();

  // Plot area inside the viewBox; the margins hold the axis labels.
  const W = 320, H = 130;
  const left = 40, right = 8, top = 8, bottom = 30;
  const plotW = W - left - right, plotH = H - top - bottom;
  const spanMs = $derived(windowMinutes * 60_000);

  // Round the top of the y axis up to 1, 2 or 5 × a power of ten.
  function niceMax(v: number) {
    if (v <= 0) return 10;
    const p = 10 ** Math.floor(Math.log10(v));
    for (const m of [1, 2, 5, 10]) if (v <= m * p) return m * p;
    return 10 * p;
  }

  const shown = $derived(
    points
      .map((p) => ({ t: Date.parse(p.at), v: p.value }))
      .filter((p) => p.v > 0 && p.t >= nowMs - spanMs && p.t <= nowMs)
      .sort((a, b) => a.t - b.t),
  );
  const yMax = $derived(niceMax(Math.max(0, ...shown.map((p) => p.v))));
  const x = (t: number) => left + ((t - (nowMs - spanMs)) / spanMs) * plotW;
  const y = (v: number) => top + plotH - (v / yMax) * plotH;
  const path = $derived(shown.map((p, i) => `${i ? 'L' : 'M'}${x(p.t).toFixed(1)},${y(p.v).toFixed(1)}`).join(' '));

  const xTicks = $derived([windowMinutes, (windowMinutes * 2) / 3, windowMinutes / 3, 0].map((m) => Math.round(m)));
  const yTicks = $derived([0, yMax / 2, yMax]);
  const fmt = (v: number) => (v >= 1000 ? `${+(v / 1000).toFixed(1)}k` : `${+v.toFixed(1)}`);
</script>

<svg viewBox="0 0 {W} {H}" role="img" aria-label="{label} in {unit} over the last {windowMinutes} minutes">
  {#each yTicks as v}
    <line class="grid" x1={left} x2={W - right} y1={y(v)} y2={y(v)} />
    <text class="tick" x={left - 5} y={y(v) + 3} text-anchor="end">{fmt(v)}</text>
  {/each}
  {#each xTicks as m}
    <text class="tick" x={x(nowMs - m * 60_000)} y={top + plotH + 12} text-anchor="middle">{m === 0 ? 'now' : `−${m}`}</text>
  {/each}
  <line class="axis" x1={left} x2={left} y1={top} y2={top + plotH} />
  <line class="axis" x1={left} x2={W - right} y1={top + plotH} y2={top + plotH} />
  <text class="title" x={left + plotW / 2} y={H - 3} text-anchor="middle">minutes ago</text>
  <text class="title" transform="translate(10 {top + plotH / 2}) rotate(-90)" text-anchor="middle">{unit}</text>

  {#if shown.length > 1}<path d={path} />{/if}
  {#each shown as p}
    <circle cx={x(p.t)} cy={y(p.v)} r="2.5"><title>{p.v.toFixed(1)} {unit}</title></circle>
  {/each}
  {#if shown.length === 0}
    <text class="tick" x={left + plotW / 2} y={top + plotH / 2} text-anchor="middle">{empty} in the last {windowMinutes} minutes</text>
  {/if}
</svg>

<style>
  svg { display: block; width: 100%; height: auto; margin-top: 6px; overflow: visible; }
  .grid { stroke: var(--border); stroke-width: 1; }
  .axis { stroke: var(--muted); stroke-width: 1; }
  .tick { fill: var(--muted); font-size: 9px; font-variant-numeric: tabular-nums; }
  .title { fill: var(--muted); font-size: 9.5px; }
  path { fill: none; stroke: var(--accent); stroke-width: 1.75; }
  circle { fill: var(--accent); }
</style>
