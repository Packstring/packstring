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
      window.clearTimeout(copyTimer);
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
  const hostTone = (state: string) => (state === 'online' ? 'ok' : state === 'connecting' ? '' : 'warn');
  const modelTone = (status: string) => status === 'ready' ? 'ok' : ['starting', 'loading'].includes(status) ? 'warn' : ['failed', 'unavailable'].includes(status) ? 'err' : '';
</script>

<header class="page-head">
  <div>
    <h1>Catalog</h1>
    <p>Models on this PC and every paired host, with their LAN URLs.</p>
  </div>
  <div class="actions">
    <input class="search" type="search" placeholder="Filter models" bind:value={filter} aria-label="Filter models" />
    <select bind:value={hostFilter} aria-label="Filter by host">
      <option value="">All hosts</option>
      {#each hosts as h (h.id)}<option value={h.id}>{h.label}</option>{/each}
    </select>
    <button onclick={refresh} disabled={loading}>{loading ? 'Reading…' : 'Refresh'}</button>
  </div>
</header>

<section class="card hosts-card">
  <div class="card-head">
    <div>
      <h2>Hosts</h2>
      <p>Each URL is that host's own OpenAI-compatible endpoint.</p>
    </div>
    <span class="badge">{hosts.length} host{hosts.length === 1 ? '' : 's'}</span>
  </div>
  {#if callError}<p class="err small" role="alert">{callError}</p>{/if}

  {#if hosts.length}
    <div class="hosts">
      {#each hosts as h (h.id)}
        <div class="host" class:online={h.state === 'online'}>
          <div class="row between">
            <strong>{h.label}</strong>
            <span class="badge {hostTone(h.state)}">{stateLabel[h.state] ?? h.state}</span>
          </div>
          <span class="muted small">{h.modelCount} model{h.modelCount === 1 ? '' : 's'}{cachedAt(h) ? ` · last read ${since(cachedAt(h))}` : ''}</span>
          {#if h.peerLastFetchedAt}<span class="muted small">peer catalog fetched {since(h.peerLastFetchedAt)}{h.peerTruncated ? ' · truncated' : ''}{h.peerDropped ? ` · ${h.peerDropped} dropped` : ''}</span>{/if}
          {#if h.inferenceBaseUrl}
            <div class="url">
              <code>{h.inferenceBaseUrl}</code>
              <button class="sm" onclick={() => copy(h.inferenceBaseUrl, 'host:' + h.id)} title="Copy this host's base URL">{copied === 'host:' + h.id ? 'Copied' : copied === 'failed:host:' + h.id ? 'Copy failed' : 'Copy'}</button>
            </div>
          {/if}
          {#if h.inferenceUrlNote}<p class="muted small note">{h.inferenceUrlNote}</p>{/if}
          {#if h.error}<p class="warn small">{h.error}</p>{/if}
        </div>
      {/each}
    </div>
  {/if}
</section>

<section class="card model-list">
  <div class="card-head">
    <div>
      <h2>Models</h2>
      <p>{models.length} matching model{models.length === 1 ? '' : 's'}.</p>
    </div>
    <span class="badge">Read-only</span>
  </div>
  {#if loading && !catalog}
    <p class="muted">Reading this PC and the paired hosts…</p>
  {:else if !models.length}
    <p class="muted">{catalog?.models?.length ? 'No model matches the filter.' : 'No models found.'}</p>
  {:else}
    <div class="table-wrap">
    <table class="table">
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
            <td class="small"><span class="badge" class:accent={m.source === 'llama-swap-peer'}>{m.source === 'llama-swap-peer' ? 'llama-swap peer' : m.source === 'packstring-local' ? 'This PC' : 'Packstring agent'}</span></td>
            <td><span class="badge {modelTone(m.status)}">{m.status}</span></td>
            <td class="small">{m.backend || '–'}{#if m.gpus?.length}<div class="muted">{m.gpus.join(' + ')}</div>{/if}</td>
            <td class="small">
              {#if m.inferenceBaseUrl}
                <div class="url">
                  <code>{m.inferenceBaseUrl}</code>
                  <button class="sm" onclick={() => copy(m.inferenceBaseUrl, keyOf(m))} title="Copy the base URL; use model “{m.id}”">{copied === keyOf(m) ? 'Copied' : copied === 'failed:' + keyOf(m) ? 'Copy failed' : 'Copy'}</button>
                </div>
              {:else}
                <span class="muted" title={m.inferenceUrlNote}>no URL</span>
              {/if}
            </td>
          </tr>
        {/each}
      </tbody>
    </table>
    </div>
  {/if}
</section>

<style>
  .hosts-card, .model-list { display: grid; gap: var(--sp-3); }
  .card-head { align-items: flex-start; }
  .card-head p { margin: var(--sp-1) 0 0; }
  .hosts { display: grid; grid-template-columns: repeat(auto-fill, minmax(260px, 1fr)); gap: var(--sp-2); }
  .host { border: 1px solid var(--border); border-radius: var(--r-md); padding: var(--sp-3); display: grid; gap: var(--sp-1); align-content: start; min-width: 0; }
  .host.online { border-color: var(--ok); }
  .url { display: flex; flex-wrap: wrap; align-items: center; gap: var(--sp-1); min-width: 0; }
  .url code { overflow-wrap: anywhere; background: var(--code-bg); padding: 1px var(--sp-1); border-radius: var(--r-sm); min-width: 0; }
  .search { flex: 1 1 160px; min-width: 160px; }
  .table-wrap { overflow-x: auto; border: 1px solid var(--border); border-radius: var(--r-md); }
  table { min-width: 900px; }
  td { overflow-wrap: anywhere; vertical-align: top; }
  tr.unavailable td { opacity: 0.65; }
  .badge { max-width: 100%; }
  .empty { padding: var(--sp-3) 0; }
  @media (max-width: 700px) { .page-head .actions { width: 100%; } .page-head .actions .search { min-width: 0; } }
</style>
