<script lang="ts">
  import { onMount } from 'svelte';
  import { HistoryService } from '../bindings/github.com/packstring/packstring';
  import type { HistoryFilter, HistoryPage as HistoryView, HistoryRecord } from '../bindings/github.com/packstring/packstring/models';

  const RANGES = [
    { id: '1h', label: 'Last hour', ms: 3600e3 },
    { id: '24h', label: 'Last 24 hours', ms: 24 * 3600e3 },
    { id: '7d', label: 'Last 7 days', ms: 7 * 24 * 3600e3 },
    { id: '30d', label: 'Last 30 days', ms: 30 * 24 * 3600e3 },
    { id: 'all', label: 'Everything kept', ms: 0 },
  ];

  let view = $state<HistoryView | null>(null);
  let model = $state('');
  let client = $state('');
  let status = $state('');
  let range = $state('24h');
  let sort = $state('newest');
  let bodies = $state(false);
  let loading = $state(true);
  let refreshing = false;
  let error = $state('');
  let capture = $state<{ title: string; body: string; captureId: string } | null>(null);
  let saved = $state('');

  function filter(): HistoryFilter {
    const selected = RANGES.find((item) => item.id === range)!;
    return {
      model,
      client,
      status,
      from: selected.ms ? new Date(Date.now() - selected.ms).toISOString() : '0001-01-01T00:00:00Z',
      to: '0001-01-01T00:00:00Z',
      sort,
      limit: 5000,
    };
  }

  async function refresh() {
    if (refreshing) return;
    refreshing = true;
    try {
      view = await HistoryService.Get(filter());
      bodies = await HistoryService.BodiesEnabled();
      error = view?.error || '';
    } catch (e) {
      error = String(e);
    } finally {
      loading = false;
      refreshing = false;
    }
  }

  async function toggleBodies() {
    try {
      await HistoryService.SetBodiesEnabled(bodies);
    } catch (e) {
      bodies = !bodies;
      error = String(e);
    }
  }

  async function showCapture(record: HistoryRecord) {
    if (!record.captureId || !bodies) return;
    try {
      capture = { title: `${record.model} · ${when(record.timestamp)}`, body: await HistoryService.GetCapture(record.captureId), captureId: record.captureId };
      saved = '';
    } catch (e) {
      error = String(e);
    }
  }

  async function saveCapture() {
    if (!capture) return;
    try {
      const path = await HistoryService.SaveCapture(capture.captureId);
      saved = path ? `Saved: ${path}` : '';
    } catch (e) {
      error = String(e);
    }
  }

  let first = true;
  $effect(() => {
    const deps = [model, client, status, range, sort];
    void deps;
    if (first) {
      first = false;
      refresh();
      return;
    }
    const timer = setTimeout(refresh, 250);
    return () => clearTimeout(timer);
  });

  onMount(() => {
    const timer = setInterval(refresh, 2000);
    return () => clearInterval(timer);
  });

  const two = (value: number) => String(value).padStart(2, '0');
  function when(value: string) {
    const date = new Date(value);
    const time = `${two(date.getHours())}:${two(date.getMinutes())}:${two(date.getSeconds())}`;
    return new Date().toDateString() === date.toDateString() ? time : `${date.getFullYear()}-${two(date.getMonth() + 1)}-${two(date.getDate())} ${time}`;
  }
  function duration(value: number) {
    return value >= 1000 ? `${(value / 1000).toFixed(2)} s` : `${Math.round(value)} ms`;
  }
  function number(value: number) {
    return value >= 0 ? value.toFixed(1) : '–';
  }
</script>

<section class="panel history">
  <div class="heading">
    <div>
      <h2>Request history</h2>
      <p class="muted small">Completed requests kept by Packstring. Bodies are never stored here.</p>
    </div>
    <label class="check"><input type="checkbox" bind:checked={bodies} onchange={toggleBodies} /> Allow viewing captures</label>
  </div>

  <div class="filters">
    <select bind:value={model} aria-label="Filter by model">
      <option value="">All models</option>
      {#each view?.models ?? [] as value}<option value={value}>{value}</option>{/each}
    </select>
    <select bind:value={client} aria-label="Filter by client">
      <option value="">All clients</option>
      {#each view?.clients ?? [] as value}<option value={value}>{value}</option>{/each}
    </select>
    <select bind:value={status} aria-label="Filter by status">
      <option value="">All statuses</option>
      {#each view?.statuses ?? [] as value}<option value={String(value)}>{value}</option>{/each}
    </select>
    <select bind:value={range} aria-label="Filter by time range">
      {#each RANGES as item}<option value={item.id}>{item.label}</option>{/each}
    </select>
    <select bind:value={sort} aria-label="Sort requests">
      <option value="newest">Newest first</option>
      <option value="duration">Slowest first</option>
    </select>
  </div>

  {#if error}<p class="err">{error}</p>{/if}
  {#if loading}
    <p class="muted empty">Reading request history…</p>
  {:else if !(view?.records?.length)}
    <p class="muted empty">Nothing matches these filters.</p>
  {:else}
    <div class="table-wrap">
      <table>
        <thead><tr><th>Time</th><th>Model</th><th>Client</th><th>Status</th><th>Duration</th><th>Tokens</th><th>Prompt</th><th>Generation</th><th>Load</th><th></th></tr></thead>
        <tbody>
          {#each view?.records ?? [] as record (record.key)}
            <tr>
              <td class="time">{when(record.timestamp)}</td>
              <td class="model" title={record.model}>{record.model || '–'}</td>
              <td title={record.src}>{record.client || record.src || '–'}</td>
              <td class:bad={record.status >= 400} class:good={record.status >= 200 && record.status < 400}>{record.status || '–'}</td>
              <td class="num">{duration(record.durationMs)}</td>
              <td class="num">{record.tokens.inputTokens} in · {record.tokens.outputTokens} out</td>
              <td class="num">{number(record.tokens.promptTokensPerSecond)} tok/s</td>
              <td class="num">{number(record.tokens.tokensPerSecond)} tok/s</td>
              <td>
                {#if record.causedLoad}
                  <span class="load" title={`${record.causedLoad.name || record.causedLoad.model} · ${duration(record.causedLoad.durationMs)}`}>↻ {duration(record.causedLoad.durationMs)}</span>
                {:else}–{/if}
              </td>
              <td>{#if bodies && record.hasCapture}<button class="link" onclick={() => showCapture(record)}>View</button>{/if}</td>
            </tr>
          {/each}
        </tbody>
      </table>
    </div>
    <div class="foot muted small">{view?.total ?? 0} request{view?.total === 1 ? '' : 's'} · kept for 30 days or 50,000 rows</div>
  {/if}
</section>

{#if capture}
  <div class="backdrop" role="presentation" onclick={(event) => event.target === event.currentTarget && (capture = null)}>
    <div class="dialog" role="dialog" aria-modal="true" aria-labelledby="capture-title">
      <div class="row between"><h2 id="capture-title">Capture</h2><span class="row"><button onclick={saveCapture}>Save a copy</button><button onclick={() => (capture = null)}>Close</button></span></div>
      <p class="muted small">{capture.title}. This was fetched from llama-swap and is not stored by Packstring.</p>
      {#if saved}<p class="muted small">{saved}</p>{/if}
      <pre>{capture.body}</pre>
    </div>
  </div>
{/if}

<style>
  .history { display: grid; gap: 12px; }
  .heading, .filters, .row, .foot { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .heading { justify-content: space-between; }
  h2 { font-size: 16px; }
  p { margin: 2px 0 0; }
  .filters select { min-width: 130px; }
  select, button { padding: 5px 8px; border: 1px solid var(--border); border-radius: 6px; background: var(--bg); color: var(--text); }
  .check { display: flex; gap: 6px; align-items: center; color: var(--muted); font-size: 12px; }
  .table-wrap { overflow: auto; border: 1px solid var(--border); border-radius: 8px; }
  table { width: 100%; border-collapse: collapse; min-width: 1050px; font-size: 12px; }
  th, td { padding: 7px 9px; border-bottom: 1px solid var(--border); text-align: left; white-space: nowrap; }
  th { color: var(--muted); font-weight: 500; background: var(--code-bg); position: sticky; top: 0; }
  tbody tr:last-child td { border-bottom: 0; }
  .time, .num { font-variant-numeric: tabular-nums; }
  .time { color: var(--muted); }
  .model { max-width: 220px; overflow: hidden; text-overflow: ellipsis; }
  .good { color: var(--ok); }
  .bad { color: var(--err); }
  .load { color: var(--warn); }
  .link { border: 0; background: none; color: var(--accent); cursor: pointer; }
  .foot { justify-content: flex-end; }
  .empty { padding: 10px 0; }
  .backdrop { position: fixed; inset: 0; background: rgb(0 0 0 / .35); display: grid; place-items: center; z-index: 70; padding: 16px; }
  .dialog { background: var(--panel); border: 1px solid var(--border); border-radius: 10px; padding: 16px; max-width: min(900px, 100%); width: 100%; display: grid; gap: 10px; }
  .dialog h2 { margin: 0; }
  pre { max-height: 65vh; overflow: auto; padding: 10px; margin: 0; background: var(--code-bg); border-radius: 6px; white-space: pre-wrap; word-break: break-word; font: 12px/1.4 ui-monospace, Consolas, monospace; }
  .muted { color: var(--muted); }
  .small { font-size: 12px; }
  .err { color: var(--err); }
</style>
