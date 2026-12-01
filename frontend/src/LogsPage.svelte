<script lang="ts">
  import { onMount, untrack } from 'svelte';
  import { LogService } from '../bindings/github.com/packstring/packstring';
  import type { Entry, Filter } from '../bindings/github.com/packstring/packstring/internal/logstore/models';

  // Live mode tails new entries every second; "since" picks how far back to read.
  const SOURCES = [
    { id: 'packstring', label: 'Packstring' },
    { id: 'proxy', label: 'llama-swap' },
    { id: 'upstream', label: 'Models' },
    { id: 'http', label: 'Requests' },
  ];
  const RANGES = [
    { id: '1h', label: 'Last hour', ms: 3600e3 },
    { id: '24h', label: 'Last 24 hours', ms: 24 * 3600e3 },
    { id: '7d', label: 'Last 7 days', ms: 7 * 24 * 3600e3 },
    { id: 'all', label: 'Everything kept', ms: 0 },
  ];
  const MAX_ROWS = 3000;

  let sources = $state<string[]>(['packstring', 'proxy', 'upstream']);
  let { initialModel = '' }: { initialModel?: string } = $props();
  let model = $state(untrack(() => initialModel));
  let minLevel = $state('');
  let text = $state('');
  let range = $state('24h');
  let live = $state(true);

  let entries = $state<Entry[]>([]);
  let lastSeq = 0;
  let models = $state<string[]>([]);
  let folder = $state('');
  let error = $state('');
  let exported = $state('');
  let exportTimer: number | undefined;
  let exporting = $state(false);
  let loading = $state(false);
  let scroller: HTMLDivElement | undefined = $state();
  let stick = true; // keep scrolled to the bottom while new lines arrive

  function filter(limit = 2000): Filter {
    const r = RANGES.find((x) => x.id === range)!;
    return {
      sources: sources.length === SOURCES.length ? [] : sources,
      model,
      minLevel,
      text,
      from: r.ms ? new Date(Date.now() - r.ms).toISOString() : '0001-01-01T00:00:00Z',
      to: '0001-01-01T00:00:00Z',
      limit,
    } as unknown as Filter;
  }

  async function reload() {
    loading = true;
    error = '';
    try {
      const page = await LogService.Query(filter());
      entries = page.entries ?? [];
      lastSeq = page.lastSeq;
      stick = true;
      scrollDown();
    } catch (e) {
      error = String(e);
    } finally {
      loading = false;
    }
  }

  async function exportBundle() {
    exporting = true;
    error = '';
    try {
      const path = await LogService.ExportBundle();
      if (path) {
        exported = path;
        window.clearTimeout(exportTimer);
        exportTimer = window.setTimeout(() => (exported = ''), 5000);
      }
    } catch (e) {
      error = String(e);
    } finally {
      exporting = false;
    }
  }

  let tailing = false; // a slow call mustn't overlap the next tick (same lastSeq → duplicates)
  async function tail() {
    if (!live || loading || tailing) return;
    tailing = true;
    try {
      const page = await LogService.Since(lastSeq, filter(500));
      lastSeq = page.lastSeq;
      const more = page.entries ?? [];
      if (more.length) {
        entries = [...entries, ...more].slice(-MAX_ROWS);
        scrollDown();
      }
    } catch {
      /* next tick tries again */
    } finally {
      tailing = false;
    }
  }

  function scrollDown() {
    if (!stick) return;
    queueMicrotask(() => requestAnimationFrame(() => scroller && (scroller.scrollTop = scroller.scrollHeight)));
  }

  function onScroll() {
    if (!scroller) return;
    stick = scroller.scrollHeight - scroller.scrollTop - scroller.clientHeight < 40;
  }

  // Re-query when a filter changes (text search waits for typing to pause).
  let first = true;
  $effect(() => {
    const deps = [sources.join(), model, minLevel, range, text];
    void deps;
    if (first) {
      first = false;
      reload();
      return;
    }
    const t = setTimeout(reload, 300);
    return () => clearTimeout(t);
  });

  onMount(() => {
    LogService.Models().then((m) => (models = m ?? [])).catch(() => {});
    LogService.Folder().then((f) => (folder = f)).catch(() => {});
    const t = setInterval(tail, 1000);
    return () => {
      clearInterval(t);
      window.clearTimeout(exportTimer);
    };
  });

  function toggleSource(id: string) {
    sources = sources.includes(id) ? sources.filter((s) => s !== id) : [...sources, id];
  }

  const two = (n: number) => String(n).padStart(2, '0');
  function when(iso: string) {
    const d = new Date(iso);
    const today = new Date().toDateString() === d.toDateString();
    const t = `${two(d.getHours())}:${two(d.getMinutes())}:${two(d.getSeconds())}.${String(d.getMilliseconds()).padStart(3, '0')}`;
    return today ? t : `${d.getFullYear()}-${two(d.getMonth() + 1)}-${two(d.getDate())} ${t}`;
  }
  const sourceLabel = (s: string) => SOURCES.find((x) => x.id === s)?.label ?? s;

  async function copyShown() {
    const lines = entries.map((e) => `${e.time}\t${e.source}\t${e.model ?? ''}\t${e.level}\t${e.text}`);
    await navigator.clipboard.writeText(lines.join('\n'));
  }
</script>

<header class="page-head">
  <div>
    <h1>Logs</h1>
    <p>Packstring, llama-swap and model output in one place. Choose sources with the chips; turn off Live to stop following.</p>
  </div>
  <div class="actions">
    {#if exported}<span class="bundle" title={exported}>Saved: {exported}</span>{/if}
    <button onclick={() => LogService.OpenFolder().catch((e) => (error = String(e)))}>Open folder</button>
    <button onclick={exportBundle} disabled={exporting}>{exporting ? 'Exporting…' : 'Export diagnostic bundle'}</button>
  </div>
</header>

<section class="card logs">
  <div class="bar">
    <div class="chips" role="group" aria-label="Sources">
      {#each SOURCES as s}
        <button class="chip {s.id}" class:on={sources.includes(s.id)} aria-pressed={sources.includes(s.id)} onclick={() => toggleSource(s.id)}>
          {s.label}
        </button>
      {/each}
    </div>
    <select bind:value={model} aria-label="Model">
      <option value="">All models</option>
      {#each models as m}<option value={m}>{m}</option>{/each}
    </select>
    <select bind:value={minLevel} aria-label="Level">
      <option value="">All levels</option>
      <option value="warn">Warnings and errors</option>
      <option value="error">Errors only</option>
    </select>
    <select bind:value={range} aria-label="Time range">
      {#each RANGES as r}<option value={r.id}>{r.label}</option>{/each}
    </select>
    <input class="search" type="search" placeholder="Search" bind:value={text} aria-label="Search the log" />
    <label class="live"><input type="checkbox" bind:checked={live} /> Live</label>
  </div>

  {#if error}<p class="err">{error}</p>{/if}

  <div class="rows" bind:this={scroller} onscroll={onScroll} role="log" aria-live="off">
    {#if !entries.length}
      <p class="muted empty">{loading ? 'Reading the log…' : 'Nothing matches these filters.'}</p>
    {/if}
    {#each entries as e (e)}
      <div class="row {e.level}">
        <span class="time">{when(e.time)}</span>
        <span class="src {e.source}">{sourceLabel(e.source)}</span>
        <span class="model" title={e.model}>{e.model ?? ''}</span>
        <span class="text">{e.text}</span>
      </div>
    {/each}
  </div>

  <div class="foot muted small">
    <span>{entries.length} line{entries.length === 1 ? '' : 's'}{entries.length >= 2000 ? ' (newest shown; narrow the filters to see older ones)' : ''}</span>
    <span class="spacer"></span>
    <span class="folder" title={folder}>Kept for 30 days in {folder}</span>
    <button class="sm" onclick={copyShown} disabled={!entries.length}>Copy shown</button>
  </div>
</section>

<style>
  /* The log fills the window below the page header. */
  .logs { display: grid; grid-template-rows: auto auto 1fr auto; gap: 10px; height: calc(100vh - 140px); min-height: 360px; }
  .bar { display: flex; flex-wrap: wrap; align-items: center; gap: var(--sp-2); }
  .chips { display: flex; gap: var(--sp-1); flex-wrap: wrap; }
  .chip { padding: 2px 10px; border-radius: var(--r-pill); border: 1px solid var(--border-strong); background: var(--surface); color: var(--muted); font-size: var(--fs-sm); }
  .chip.on { color: var(--accent); border-color: transparent; background: var(--accent-soft); }
  .search { flex: 1 1 160px; min-width: 120px; }
  .live { display: flex; align-items: center; gap: var(--sp-1); color: var(--muted); }
  .rows { overflow: auto; border: 1px solid var(--border); border-radius: var(--r-md); background: var(--code-bg); font-family: var(--mono); font-size: var(--fs-sm); }
  .row { display: grid; grid-template-columns: max-content 84px 130px 1fr; gap: 10px; padding: 2px 10px; border-bottom: 1px solid color-mix(in srgb, var(--border) 40%, transparent); align-items: baseline; }
  .row.warn { background: color-mix(in srgb, var(--warn) 10%, transparent); color: inherit; }
  .row.error { background: color-mix(in srgb, var(--err) 12%, transparent); }
  .row.error .text { color: var(--err); }
  .row.debug .text { color: var(--muted); }
  .time { color: var(--muted); white-space: nowrap; }
  .src { font-size: var(--fs-xs); color: var(--muted); white-space: nowrap; }
  .src.packstring { color: var(--accent); }
  .model { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .text { white-space: pre-wrap; word-break: break-word; }
  .empty { padding: var(--sp-4); font-family: var(--font); }
  .foot { display: flex; align-items: center; gap: var(--sp-2); flex-wrap: wrap; }
  .spacer { flex: 1; }
  .folder { max-width: 380px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .bundle { max-width: 320px; font-size: var(--fs-sm); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; color: var(--accent); }
  .err { margin: 0; }
  @media (max-width: 700px) {
    /* The header wraps to more lines here. */
    .logs { height: calc(100vh - 180px); }
    .row { grid-template-columns: 1fr; gap: 0; padding: 4px 10px; }
  }
</style>
