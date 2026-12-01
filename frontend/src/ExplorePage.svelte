<script lang="ts">
  import { onMount } from 'svelte';
  import { ExploreService } from '../bindings/github.com/packstring/packstring';
  import type { ExploreDetail, HFAccount, ModelDownload } from '../bindings/github.com/packstring/packstring/models';
  import type { Repo } from '../bindings/github.com/packstring/packstring/internal/hf/models';
  import type { GPU } from '../bindings/github.com/packstring/packstring/internal/gpu/models';
  import Readme from './Readme.svelte';

  let readme = $state<string | null>(null); // null = loading
  let readmeError = $state('');

  let { onOpenModels }: { onOpenModels?: () => void } = $props();

  let query = $state('');
  let sortBy = $state('trendingScore');
  const taskOptions = [
    { value: '', label: 'All' },
    { value: 'text-generation', label: 'Chat' },
    { value: 'image-text-to-text', label: 'Vision' },
    { value: 'feature-extraction', label: 'Embeddings' },
    { value: 'text-ranking', label: 'Rerankers' },
    { value: 'automatic-speech-recognition', label: 'Speech to text' },
    { value: 'text-to-speech', label: 'Text to speech' },
  ];
  let task = $state('');
  let moeOnly = $state(false);
  let filtersReady = $state(false);
  let results = $state<Repo[]>([]);
  let searching = $state(false);
  let searchError = $state('');

  let selected = $state('');
  let detail = $state<ExploreDetail | null>(null);
  let detailError = $state('');
  let loadingDetail = $state(false);

  let chosenQuant = $state('');
  let withVision = $state(true);
  let folder = $state('');
  let downloads = $state<ModelDownload[]>([]);
  let actionError = $state('');

  // ---- Hugging Face token (for gated models) ------------------------------
  // The token is typed here once and sent to the Go side, which checks it,
  // stores it encrypted and never sends it back.
  let account = $state<HFAccount | null>(null);
  let showToken = $state(false);
  let tokenInput = $state('');
  let tokenBusy = $state(false);
  let tokenError = $state('');
  ExploreService.Account().then((a) => (account = a)).catch(() => {});
  ExploreService.SearchFilters().then((f) => {
    task = f?.task ?? '';
    moeOnly = f?.moeOnly ?? false;
    filtersReady = true;
  }).catch(() => (filtersReady = true));

  async function saveToken() {
    tokenBusy = true;
    tokenError = '';
    try {
      account = await ExploreService.SetToken(tokenInput);
      tokenInput = '';
      showToken = false;
      if (selected) await open(selected); // re-check access and sizes
    } catch (e) {
      tokenError = String(e).replace(/^(?:RuntimeError|Error):\s*/, '');
    } finally {
      tokenBusy = false;
    }
  }
  async function removeToken() {
    tokenError = '';
    try {
      account = await ExploreService.ClearToken();
    } catch (e) {
      tokenError = String(e);
    }
  }

  async function search() {
    searching = true;
    searchError = '';
    try {
      results = (await ExploreService.Search(query, sortBy, task, moeOnly)) ?? [];
    } catch (e) {
      searchError = String(e);
    } finally {
      searching = false;
    }
  }

  // Search as you type, after a pause.
  $effect(() => {
    query;
    sortBy;
    task;
    moeOnly;
    if (!filtersReady) return;
    const t = setTimeout(search, 350);
    return () => clearTimeout(t);
  });

  async function open(id: string) {
    selected = id;
    detail = null;
    detailError = '';
    chosenQuant = '';
    loadingDetail = true;
    actionError = '';
    readme = null;
    readmeError = '';
    ExploreService.Readme(id)
      .then((r) => { if (selected === id) readme = r; })
      .catch((e) => { if (selected === id) { readme = ''; readmeError = String(e); } });
    try {
      detail = await ExploreService.Detail(id);
      if (!folder && detail.folders?.length) folder = detail.folders[0].path;
    } catch (e) {
      detailError = String(e);
    } finally {
      loadingDetail = false;
    }
  }

  // Fit estimates fill in in the background: poll until they're all done.
  const sizing = $derived(!!detail && Object.values(detail.fits ?? {}).some((f) => !f?.done));
  async function refreshDetail() {
    if (!selected || !detail) return;
    const id = selected;
    const d = await ExploreService.Detail(id);
    if (selected === id) detail = d;
  }
  async function refreshDownloads() {
    const before = downloads.filter((d) => d.state === 'running').length;
    downloads = (await ExploreService.Downloads()) ?? [];
    if (downloads.filter((d) => d.state === 'running').length < before) await refreshDetail(); // update "in library"
  }
  onMount(() => {
    refreshDownloads();
    const t = setInterval(() => {
      if (sizing) refreshDetail();
      if (downloads.some((d) => d.state === 'running')) refreshDownloads();
    }, 1000);
    return () => clearInterval(t);
  });

  const quant = $derived(detail?.quants?.find((q) => q.id === (chosenQuant || detail?.recommended)) ?? null);
  const jobFor = (qid: string) => downloads.find((d) => d.repo === selected && d.quant === qid);

  async function download() {
    if (!detail || !quant) return;
    actionError = '';
    try {
      await ExploreService.Download(detail.id, quant.id, withVision && (detail.mmproj?.length ?? 0) > 0, folder);
      await refreshDownloads();
    } catch (e) {
      actionError = String(e);
    }
  }

  async function resumeDownload(key: string) {
    actionError = '';
    try {
      await ExploreService.ResumeDownload(key);
      await refreshDownloads();
    } catch (e) {
      actionError = String(e);
    }
  }

  async function pauseDownload(key: string) {
    try {
      await ExploreService.PauseDownload(key);
      await refreshDownloads();
    } catch (e) {
      actionError = String(e);
    }
  }

  const gpuBy = $derived(Object.fromEntries((detail?.gpus ?? []).map((g) => [g.index, g])) as Record<number, GPU>);
  const short = (g: GPU | undefined) => {
    if (!g) return '?';
    const m = g.name.match(/\b(?:RTX|GTX|RX|Arc)\s+(.*)$/i);
    return m ? m[1] : g.name;
  };
  const gb = (bytes: number) => (bytes / 1e9).toFixed(2);
  const gib = (mib: number) => (mib / 1024).toFixed(1);
  const fitText: Record<string, string> = {
    fits: 'Fits',
    tight: 'Tight',
    'fits-when-free': 'Fits when free',
    split: 'Split only',
    'wont-fit': "Won't fit",
  };
  const compact = (n: number) => Intl.NumberFormat(undefined, { notation: 'compact' }).format(n);
  function ago(iso: string) {
    const days = Math.floor((Date.now() - new Date(iso).getTime()) / 86400000);
    if (!isFinite(days)) return '';
    return days <= 0 ? 'today' : days === 1 ? '1 day ago' : days < 60 ? `${days} days ago` : `${Math.round(days / 30)} months ago`;
  }
  const params = (n: number) => (n >= 1e9 ? `${(n / 1e9).toFixed(1)}B` : n >= 1e6 ? `${Math.round(n / 1e6)}M` : '');
  const mmprojMiB = $derived(detail?.mmproj?.length ? Math.round(detail.mmproj[0].size / 1048576) : 0);
  const moeExpertCount = $derived(Object.values(detail?.fits ?? {}).find((f) => f?.done && f.expertCount > 0)?.expertCount ?? 0);
</script>

<header class="page-head">
  <div>
    <h1>Explore</h1>
    <p>Find GGUF models on Hugging Face, see which of your GPUs each quantisation fits on, and download them.</p>
  </div>
</header>

<section class="explore">
  {#if downloads.length}
    <div class="downloads">
      {#each downloads as d (d.key)}
        <div class="dl">
          <div class="row between small">
            <span class="ellipsis"><strong>{d.repo}</strong> · {d.label}</span>
            <span class={d.state === 'failed' ? 'err' : d.state === 'done' ? 'ok' : 'muted'}>
              {#if d.state === 'running'}{gb(d.done)} / {gb(d.total)} GB{:else if d.state === 'done'}Downloaded{:else if d.state === 'paused'}Paused{:else}{d.state}{/if}
            </span>
          </div>
          <div class="bar"><div class="fill {d.state}" style="width:{d.total ? (d.done / d.total) * 100 : 0}%"></div></div>
          {#if d.state === 'running'}
            <div class="row between small muted"><span class="ellipsis">{d.file}</span><button class="link" onclick={() => pauseDownload(d.key)}>Pause</button></div>
          {:else if d.state === 'paused'}
            <div class="row between small muted"><span class="ellipsis">{d.file || 'Partial files kept'}</span><button class="link" onclick={() => resumeDownload(d.key)}>Resume</button></div>
          {:else if d.state === 'done'}
            <div class="small"><button class="link" onclick={() => onOpenModels?.()}>Open in Library to load it onto a GPU</button></div>
          {:else if d.error}
            <div class="small err">{d.error}</div>
          {/if}
        </div>
      {/each}
    </div>
  {/if}

  <div class="account small">
    {#if account?.signedIn}
      <span>Hugging Face: signed in as <strong>{account.user || 'your account'}</strong> (token saved encrypted)</span>
      <button class="link" onclick={removeToken}>Remove token</button>
    {:else}
      <span class="muted">Hugging Face: not signed in. Public models work without it; gated ones need a token.</span>
      {#if !showToken}<button class="link" onclick={() => (showToken = true)}>Add token</button>{/if}
    {/if}
    {#if account?.error}<span class="warn">{account.error}</span>{/if}
  </div>
  {#if showToken && !account?.signedIn}
    <form class="token" onsubmit={(e) => { e.preventDefault(); saveToken(); }}>
      <label class="small">
        Access token (a <em>read</em> token is enough;
        <button type="button" class="link" onclick={() => ExploreService.OpenLink('https://huggingface.co/settings/tokens')}>create one on Hugging Face</button>)
        <input type="password" autocomplete="off" spellcheck="false" placeholder="hf_…" bind:value={tokenInput} />
      </label>
      <div class="row">
        <button class="primary sm" type="submit" disabled={tokenBusy || !tokenInput.trim()}>{tokenBusy ? 'Checking…' : 'Save token'}</button>
        <button type="button" class="sm" onclick={() => { showToken = false; tokenInput = ''; tokenError = ''; }}>Cancel</button>
      </div>
      <p class="muted small">Packstring checks it with Hugging Face, stores it encrypted for your Windows account, and sends it only to huggingface.co.</p>
      {#if tokenError}<p class="err small">{tokenError}</p>{/if}
    </form>
  {/if}
  {#if tokenError && !showToken}<p class="err small">{tokenError}</p>{/if}

  <div class="split-view">
    <div class="left card">
      <input class="search" placeholder="Search Hugging Face for GGUF models" bind:value={query} />
      <div class="row wrap filters" role="group" aria-label="Filter by task">
        {#each taskOptions as option}
          <button class="chip-btn" class:active={task === option.value} aria-pressed={task === option.value} onclick={() => (task = option.value)}>{option.label}</button>
        {/each}
        <label class="toggle"><input type="checkbox" bind:checked={moeOnly} /> MoE only</label>
      </div>
      <div class="row between small">
        <span class="muted">{query.trim() ? 'Results' : 'Popular GGUF models'}{searching ? ' …' : ''}</span>
        <select bind:value={sortBy} aria-label="Sort by">
          <option value="trendingScore">Trending</option>
          <option value="downloads">Most downloaded</option>
          <option value="likes">Most liked</option>
          <option value="lastModified">Recently updated</option>
        </select>
      </div>
      {#if searchError}<p class="err small">{searchError}</p>{/if}
      <div class="list" role="listbox" aria-label="Hugging Face models">
        {#each results as r (r.id)}
          <button class="item" class:sel={r.id === selected} role="option" aria-selected={r.id === selected} onclick={() => open(r.id)}>
            <div class="row between">
              <strong class="ellipsis">{r.name}</strong>
              <span class="muted small nowrap">{ago(r.updated)}</span>
            </div>
            <div class="row between small muted">
              <span class="ellipsis">{r.author}</span>
              <span class="nowrap">↓ {compact(r.downloads)} · ♥ {compact(r.likes)}{r.vision ? ' · vision' : ''}{r.gated ? ' · gated' : ''}</span>
            </div>
          </button>
        {:else}
          {#if !searching}<p class="muted pad small">No GGUF models found.</p>{/if}
        {/each}
      </div>
    </div>

    <div class="detail card">
      {#if loadingDetail}
        <p class="muted pad">Loading {selected}…</p>
      {:else if detailError}
        <p class="err pad">{detailError}</p>
      {:else if !detail}
        <p class="muted pad">Pick a model to see its quantisations, which GPU each fits on, and download it.</p>
      {:else}
        <div>
          <h3 class="ellipsis">{detail.name}</h3>
          <p class="muted small">{detail.id}</p>
        </div>
        <div class="row wrap chips">
          <span class="chip">↓ {compact(detail.downloads)}</span>
          <span class="chip">♥ {compact(detail.likes)}</span>
          <span class="chip">Updated {ago(detail.updated)}</span>
          {#if detail.gated}<span class="chip warn">Gated</span>{/if}
          <button class="sm" onclick={() => ExploreService.OpenWeb(detail!.id)}>Open on Hugging Face ↗</button>
        </div>

        <div class="row wrap chips small">
          {#if detail.params}<span class="chip">Parameters {params(detail.params)}</span>{/if}
          {#if detail.arch}<span class="chip">Architecture {detail.arch}</span>{/if}
          {#if detail.maxCtx}<span class="chip">Context {detail.maxCtx.toLocaleString()}</span>{/if}
          {#if detail.vision}<span class="chip cap">Vision</span>{/if}
          {#if detail.tools}<span class="chip cap">Tools</span>{/if}
          {#if detail.reasoning}<span class="chip cap">Reasoning</span>{/if}
          {#if moeExpertCount}<span class="chip cap">MoE · {moeExpertCount} experts</span>{/if}
        </div>
        {#if detail.license}
          <p class="muted small">Licence: <code>{detail.license}</code> (from the Hugging Face model metadata)</p>
        {/if}

        <h4>Download options <span class="muted small">(fit at {detail.defaultCtx.toLocaleString()} tokens{sizing ? '; sizing from Hugging Face…' : ''})</span></h4>
        {#if detail.gated}
          {#if account?.signedIn}
            <p class="warn small">
              This model is gated. Before downloading, accept its terms on
              <button class="link" onclick={() => ExploreService.OpenWeb(detail!.id)}>its Hugging Face page</button>
              (signed in as {account.user || 'you'}).
            </p>
          {:else}
            <p class="warn small">
              This model is gated: it needs a Hugging Face account. <button class="link" onclick={() => (showToken = true)}>Add your token</button>
              and accept the model's terms on its page to download it here.
            </p>
          {/if}
        {/if}
        <div class="quants" role="radiogroup" aria-label="Quantisation">
          {#each detail.quants ?? [] as q (q.id)}
            {@const f = detail.fits?.[q.id]}
            {@const job = jobFor(q.id)}
            <button class="quant" class:sel={quant?.id === q.id} role="radio" aria-checked={quant?.id === q.id} onclick={() => (chosenQuant = q.id)}>
              <span class="ql"><code>{q.label}</code>{#if (q.files?.length ?? 0) > 1}<span class="muted small"> · {q.files?.length} parts</span>{/if}</span>
              <span class="small">{gb(q.bytes)} GB</span>
              <span class="small fitcell">
                {#if !f?.done}<span class="muted">sizing…</span>
                {:else}
                  {#each f.fits ?? [] as gf}<span class="dot {gf.status}" title="{gpuBy[gf.gpu]?.name}: {fitText[gf.status]}">{short(gpuBy[gf.gpu])}</span>{/each}
                {/if}
              </span>
              <span class="small tags">
                {#if detail.recommended === q.id}<span class="tag rec">Recommended</span>{/if}
                {#if detail.inLibrary?.[q.id]}<span class="tag on">In library</span>{:else if job?.state === 'running'}<span class="tag">{Math.round((job.done / job.total) * 100)}%</span>{/if}
                {#if f?.done}<span class="fit {f.overall}" title="needs ~{gib(f.needMiB)} GiB{f.error ? ' (estimated from file size; exact sizing failed: ' + f.error + ')' : ''}">{f.error ? '≈ ' : ''}{fitText[f.overall]}</span>{/if}
              </span>
            </button>
          {:else}
            <p class="muted small">No GGUF files in this repo.</p>
          {/each}
        </div>

        {#if quant && (!detail.gated || account?.signedIn)}
          <div class="download">
            {#if detail.mmproj?.length}
              <label class="small"><input type="checkbox" bind:checked={withVision} /> Include the vision adapter ({mmprojMiB} MiB)</label>
            {/if}
            <label class="small row">
              Save to
              <select bind:value={folder}>
                {#each detail.folders ?? [] as d (d.path)}<option value={d.path}>{d.source === 'LM Studio' ? 'LM Studio: ' : ''}{d.path}{d.source === 'new' ? ' (will be created)' : ''}</option>{/each}
              </select>
            </label>
            {#if detail.inLibrary?.[quant.id]}
              <p class="ok small">Already downloaded: {detail.inLibrary?.[quant.id]}. <button class="link" onclick={() => onOpenModels?.()}>Load it from the Library</button></p>
            {:else}
              <button class="primary" disabled={jobFor(quant.id)?.state === 'running' || !folder} onclick={() => jobFor(quant.id)?.state === 'paused' ? resumeDownload(jobFor(quant.id)!.key) : download()}>
                {jobFor(quant.id)?.state === 'running' ? 'Downloading…' : jobFor(quant.id)?.state === 'paused' ? 'Resume download' : `Download ${quant.label} · ${gb(quant.bytes + (withVision && detail.mmproj?.length ? detail.mmproj[0].size : 0))} GB`}
              </button>
            {/if}
            {#if actionError}<p class="err small">{actionError}</p>{/if}
          </div>
        {/if}

        <h4>README</h4>
        <div class="readme-box">
          {#if readme === null}
            <p class="muted small">Loading the model card…</p>
          {:else if readmeError}
            <p class="err small">{readmeError}</p>
          {:else if !readme.trim()}
            <p class="muted small">This model has no README.</p>
          {:else}
            <Readme id={detail.id} markdown={readme} />
          {/if}
        </div>
      {/if}
    </div>
  </div>
</section>

<style>
  .explore { display: grid; gap: var(--sp-3); }
  h3 { font-size: var(--fs-xl); }
  h4 { font-size: var(--fs-md); margin: var(--sp-1) 0 0; font-weight: 600; }
  p { margin: 0; }
  .row { display: flex; align-items: center; gap: var(--sp-2); }
  .wrap { flex-wrap: wrap; }
  .pad { padding: var(--sp-3); }
  .nowrap { white-space: nowrap; }
  .ellipsis { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; min-width: 0; }
  input:not([type='checkbox']), select { min-width: 0; }
  button.primary { justify-self: end; }

  .downloads { display: grid; grid-template-columns: repeat(auto-fill, minmax(280px, 1fr)); gap: var(--sp-2); }
  .dl { border: 1px solid var(--border); border-radius: var(--r-md); padding: var(--sp-2) 10px; display: grid; gap: var(--sp-1); background: var(--surface); box-shadow: var(--shadow-sm); }
  .bar { height: 6px; border-radius: var(--r-pill); background: var(--surface-2); overflow: hidden; }
  .bar .fill { height: 100%; background: var(--accent); border-radius: var(--r-pill); transition: width 0.4s; }
  .bar .fill.done { background: var(--ok); }
  .bar .fill.failed { background: var(--err); }

  .account { display: flex; flex-wrap: wrap; align-items: center; gap: 6px var(--sp-3); }
  .token { display: grid; gap: var(--sp-2); border: 1px solid var(--border); border-radius: var(--r-lg); padding: var(--sp-3); background: var(--surface); max-width: 640px; }
  .token label { display: grid; gap: 6px; }
  .token input { font-family: var(--mono); }
  .token .primary { justify-self: start; }

  .split-view { display: grid; grid-template-columns: minmax(280px, 2fr) 3fr; gap: var(--sp-3); align-items: start; }
  @media (max-width: 860px) { .split-view { grid-template-columns: 1fr; } }
  .left { display: grid; gap: var(--sp-2); align-content: start; min-width: 0; }
  .search { width: 100%; }
  .filters { gap: var(--sp-1); }
  .chip-btn { padding: 2px 10px; border-radius: var(--r-pill); border: 1px solid var(--border-strong); background: var(--surface); color: var(--muted); font-size: var(--fs-sm); }
  .chip-btn.active { color: var(--accent); border-color: transparent; background: var(--accent-soft); }
  .toggle { display: inline-flex; align-items: center; gap: 5px; margin-left: var(--sp-1); font-size: var(--fs-sm); color: var(--muted); }
  .list { border: 1px solid var(--border); border-radius: var(--r-md); overflow: hidden auto; max-height: max(260px, 64vh); }
  .item { display: grid; grid-template-columns: minmax(0, 1fr); gap: 3px; width: 100%; text-align: left; border: none; border-bottom: 1px solid var(--border); border-radius: 0; padding: var(--sp-2) var(--sp-3); background: none; }
  .item:last-child { border-bottom: 0; }
  .item:hover { background: var(--surface-2); }
  .item .row { min-width: 0; }
  .item.sel { background: var(--accent-soft); box-shadow: inset 3px 0 0 var(--accent); }

  /* The card grows with its content and the window scrolls; only the
     quant list has its own scroll, so nothing gets squashed on small screens. */
  .detail { display: flex; flex-direction: column; gap: var(--sp-3); min-width: 0; }
  .detail > * { flex: none; }
  .chips { gap: 6px; }
  .chip { border-radius: var(--r-pill); padding: 2px 10px; font-size: var(--fs-sm); background: var(--surface-2); color: var(--muted); }
  .chip.cap { color: var(--accent); background: var(--accent-soft); }
  .chip.warn { color: var(--warn); background: var(--warn-soft); }

  .quants { display: flex; flex-direction: column; border: 1px solid var(--border); border-radius: var(--r-md); overflow: hidden auto; max-height: max(220px, 45vh); }
  .quant { flex: none; display: grid; grid-template-columns: minmax(0, 1.3fr) auto minmax(0, 1.4fr) auto; align-items: center; gap: 6px 10px; text-align: left; border: none; border-bottom: 1px solid var(--border); border-radius: 0; padding: var(--sp-2) 10px; background: none; }
  .quant:last-child { border-bottom: 0; }
  .quant:hover { background: var(--surface-2); }
  .quant .fitcell { font-size: var(--fs-xs); gap: 2px var(--sp-2); }
  .quant .tags { flex-wrap: nowrap; }
  .quant.sel { background: var(--accent-soft); box-shadow: inset 3px 0 0 var(--accent); }
  .ql { min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .fitcell { display: flex; gap: var(--sp-2); flex-wrap: wrap; }
  .tags { display: flex; gap: 6px; justify-content: flex-end; flex-wrap: wrap; }
  .tag, .fit { border-radius: var(--r-pill); padding: 0 var(--sp-2); font-size: var(--fs-xs); white-space: nowrap; background: var(--surface-2); color: var(--muted); }
  .tag.rec { color: var(--accent); background: var(--accent-soft); }
  .tag.on { color: var(--ok); background: var(--ok-soft); }
  .fit.fits { color: var(--ok); background: var(--ok-soft); }
  .fit.tight { color: var(--warn); background: var(--warn-soft); }
  .fit.fits-when-free { color: var(--warn); background: var(--warn-soft); }
  .fit.split { color: var(--accent); background: var(--accent-soft); }
  .fit.wont-fit { color: var(--err); background: var(--err-soft); }
  .fit.too-big { color: var(--err); background: var(--err-soft); }
  .dot { display: inline-flex; align-items: center; gap: var(--sp-1); white-space: nowrap; }
  .dot::before { content: ''; width: 8px; height: 8px; border-radius: 50%; background: var(--subtle); }
  .dot.fits::before { background: var(--ok); }
  .dot.tight::before { background: var(--warn); }
  .dot.fits-when-free::before { background: var(--warn); }
  .dot.wont-fit::before { background: var(--err); }
  .dot.too-big::before { background: var(--err); }
  .readme-box { border: 1px solid var(--border); border-radius: var(--r-md); padding: var(--sp-1) var(--sp-4); }
  .download { display: grid; gap: var(--sp-2); border: 1px solid var(--border); border-radius: var(--r-md); padding: var(--sp-3); background: var(--surface-2); }
</style>
