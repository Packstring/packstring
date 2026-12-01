<script lang="ts">
  import { onMount } from 'svelte';
  import { Clipboard } from '@wailsio/runtime';
  import { CatalogService } from '../bindings/github.com/packstring/packstring';
  import type { Catalog, CatalogHost, CatalogModel } from '../bindings/github.com/packstring/packstring/models';

  // The combined catalog: every model on this PC and on each paired host,
  // with the OpenAI-compatible base URL a LAN client uses for it. Read-only;
  // load/unload on remote hosts comes later.
  const pollMs = 10_000;

  let catalog = $state<Catalog | null>(null);
  let callError = $state('');
  let loading = $state(true);
  let filter = $state('');
  let hostFilter = $state('');
  let copied = $state('');
  let alive = true;
  let paused = false;
  let inFlight = false;
  let timer: ReturnType<typeof setTimeout> | null = null;

  async function poll() {
    if (!alive || paused || inFlight) return;
    inFlight = true;
    try {
      catalog = await CatalogService.Get();
      callError = '';
    } catch (e) {
      callError = String(e);
    } finally {
      inFlight = false;
      loading = false;
    }
    if (timer) clearTimeout(timer);
    timer = alive && !paused ? setTimeout(poll, pollMs) : null;
  }

  function refresh() {
    if (timer) clearTimeout(timer);
    loading = true;
    poll();
  }

  onMount(() => {
    // Hidden: stop polling and let the SSH tunnels close; they reopen on the next poll.
    const onVisibility = () => {
      if (document.hidden) {
        paused = true;
        if (timer) clearTimeout(timer);
        CatalogService.Close().catch(() => {});
      } else if (paused) {
        paused = false;
        poll();
      }
    };
    document.addEventListener('visibilitychange', onVisibility);
    poll();
    return () => {
      alive = false;
      if (timer) clearTimeout(timer);
      document.removeEventListener('visibilitychange', onVisibility);
      CatalogService.Close().catch(() => {});
    };
  });

  let copyTimer: number | undefined;
  async function copy(text: string, key: string) {
    try {
      try {
        await Clipboard.SetText(text);
      } catch {
        if (!navigator.clipboard) throw new Error('clipboard unavailable');
        await navigator.clipboard.writeText(text);
      }
      copied = key;
    } catch {
      copied = 'failed:' + key;
    }
    window.clearTimeout(copyTimer);
    copyTimer = window.setTimeout(() => (copied = ''), 2000);
  }

  const hosts = $derived(catalog?.hosts ?? []);
  const models = $derived(
    (catalog?.models ?? []).filter((m) => {
      if (hostFilter && m.hostId !== hostFilter) return false;
      const q = filter.trim().toLowerCase();
      if (!q) return true;
      return [m.id, m.name, m.hostLabel, m.backend, ...(m.aliases ?? []), ...(m.gpus ?? [])].some((s) => s?.toLowerCase().includes(q));
    }),
  );
  const stateLabel: Record<string, string> = {
    online: 'online',
    'swap-down': 'llama-swap stopped',
    offline: 'unreachable',
    connecting: 'connecting…',
    'needs-pairing': 'needs pairing',
  };
  const since = (t: string | undefined) => (t ? new Date(t).toLocaleString() : '');
  const cachedAt = (h: CatalogHost) => (h.cachedAt && !h.cachedAt.startsWith('0001') ? h.cachedAt : '');
  const keyOf = (m: CatalogModel) => m.hostId + '/' + m.id;
</script>

<section class="panel">
  <div class="row between">
    <div class="title">
      <h2>Model catalog</h2>
      <span class="ro">read-only</span>
    </div>
    <button onclick={refresh} disabled={loading}>{loading ? 'Reading…' : 'Refresh'}</button>
  </div>
  <p class="muted small">Every model on this PC and on each paired host. Each URL is that host's own OpenAI-compatible endpoint: point a client on your LAN at it and send the model ID. There is no single combined URL yet.</p>
  {#if callError}<p class="err small">{callError}</p>{/if}

  {#if hosts.length}
    <div class="hosts">
      {#each hosts as h (h.id)}
        <div class="host {h.state}">
          <div class="row between">
            <strong>{h.label}</strong>
            <span class="pill {h.state}">{stateLabel[h.state] ?? h.state}</span>
          </div>
          <span class="muted small">{h.modelCount} model{h.modelCount === 1 ? '' : 's'}{cachedAt(h) ? ` · last read ${since(cachedAt(h))}` : ''}</span>
          {#if h.peerLastFetchedAt}<span class="muted small">peer catalog fetched {since(h.peerLastFetchedAt)}{h.peerTruncated ? ' · truncated' : ''}{h.peerDropped ? ` · ${h.peerDropped} dropped` : ''}</span>{/if}
          {#if h.inferenceBaseUrl}
            <div class="url">
              <code>{h.inferenceBaseUrl}</code>
              <button class="small-btn" onclick={() => copy(h.inferenceBaseUrl, 'host:' + h.id)} title="Copy this host's base URL">{copied === 'host:' + h.id ? 'Copied' : copied === 'failed:host:' + h.id ? 'Copy failed' : 'Copy'}</button>
            </div>
          {/if}
          {#if h.inferenceUrlNote}<p class="muted small note">{h.inferenceUrlNote}</p>{/if}
          {#if h.error}<p class="warn small">{h.error}</p>{/if}
        </div>
      {/each}
    </div>
  {/if}
</section>

<section class="panel">
  <div class="row">
    <input class="search" type="search" placeholder="Filter models" bind:value={filter} aria-label="Filter models" />
    <select bind:value={hostFilter} aria-label="Host">
      <option value="">All hosts</option>
      {#each hosts as h (h.id)}<option value={h.id}>{h.label}</option>{/each}
    </select>
  </div>
  {#if loading && !catalog}
    <p class="muted">Reading this PC and the paired hosts…</p>
  {:else if !models.length}
    <p class="muted">{catalog?.models?.length ? 'No model matches the filter.' : 'No models found.'}</p>
  {:else}
    <table>
      <thead><tr><th>Model</th><th>Host</th><th>Source</th><th>Status</th><th>Backend · GPU</th><th>Inference URL</th></tr></thead>
      <tbody>
        {#each models as m (keyOf(m))}
          <tr class:unavailable={!m.available}>
            <td title={m.id}>
              <code>{m.id}</code>
              {#if m.name && m.name !== m.id}<div class="muted small">{m.name}</div>{/if}
              {#if m.aliases?.length}<div class="muted small">aka {m.aliases.join(', ')}</div>{/if}
            </td>
            <td>{m.hostLabel}</td>
            <td class="small">{m.source === 'llama-swap-peer' ? 'llama-swap peer' : m.source === 'packstring-local' ? 'This PC' : 'Packstring agent'}</td>
            <td><span class="state {m.status}">{m.status}</span></td>
            <td class="small">{m.backend || '–'}{#if m.gpus?.length}<div class="muted">{m.gpus.join(' + ')}</div>{/if}</td>
            <td class="small">
              {#if m.inferenceBaseUrl}
                <div class="url">
                  <code>{m.inferenceBaseUrl}</code>
                  <button class="small-btn" onclick={() => copy(m.inferenceBaseUrl, keyOf(m))} title="Copy the base URL; use model “{m.id}”">{copied === keyOf(m) ? 'Copied' : copied === 'failed:' + keyOf(m) ? 'Copy failed' : 'Copy'}</button>
                </div>
              {:else}
                <span class="muted" title={m.inferenceUrlNote}>no URL</span>
              {/if}
            </td>
          </tr>
        {/each}
      </tbody>
    </table>
  {/if}
</section>

<style>
  .panel { background: var(--panel); border: 1px solid var(--border); border-radius: 10px; padding: 16px; display: grid; gap: 12px; }
  h2 { font-size: 16px; margin: 0; }
  .title { display: flex; align-items: center; gap: 10px; }
  .ro { font-size: 11px; padding: 2px 8px; border-radius: 999px; border: 1px dashed var(--muted); color: var(--muted); text-transform: uppercase; letter-spacing: 0.04em; }
  .row { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .between { justify-content: space-between; }
  .muted { color: var(--muted); }
  .small { font-size: 12px; }
  p { margin: 0; }
  .err { color: var(--err); }
  .warn { color: var(--warn); }
  .hosts { display: grid; grid-template-columns: repeat(auto-fill, minmax(260px, 1fr)); gap: 10px; }
  .host { border: 1px solid var(--border); border-radius: 8px; padding: 10px; display: grid; gap: 6px; align-content: start; min-width: 0; }
  .host.online { border-color: var(--ok); }
  .pill { font-size: 11px; padding: 1px 8px; border-radius: 999px; border: 1px solid var(--border); color: var(--muted); white-space: nowrap; }
  .pill.online { color: var(--ok); border-color: var(--ok); }
  .pill.swap-down, .pill.connecting { color: var(--warn); border-color: var(--warn); }
  .pill.offline, .pill.needs-pairing { color: var(--err); border-color: var(--err); }
  .url { display: flex; align-items: center; gap: 6px; min-width: 0; }
  .url code { overflow-wrap: anywhere; background: var(--code-bg); padding: 1px 6px; border-radius: 4px; }
  .small-btn { font-size: 11px; padding: 1px 8px; flex: none; }
  .search { flex: 1; min-width: 160px; }
  .state { font-size: 11px; padding: 1px 8px; border-radius: 999px; border: 1px solid var(--border); color: var(--muted); white-space: nowrap; }
  .state.ready { color: var(--ok); border-color: var(--ok); }
  .state.loading { color: var(--warn); border-color: var(--warn); }
  .state.failed, .state.unavailable { color: var(--err); border-color: var(--err); }
  tr.unavailable td { opacity: 0.65; }
  table { width: 100%; border-collapse: collapse; font-size: 13px; }
  th { text-align: left; font-weight: 500; color: var(--muted); font-size: 11px; text-transform: uppercase; letter-spacing: 0.04em; padding: 4px 8px; border-bottom: 1px solid var(--border); }
  td { padding: 6px 8px; border-bottom: 1px solid var(--border); overflow-wrap: anywhere; vertical-align: top; }
</style>
