<script lang="ts">
  import { onMount } from 'svelte';
  import { GPUService, LanesService, ModelsService } from '../bindings/github.com/packstring/packstring';
  import type { LanesView } from '../bindings/github.com/packstring/packstring/models';
  import type { Model } from '../bindings/github.com/packstring/packstring/internal/lanes/models';
  import type { GPU, Sample } from '../bindings/github.com/packstring/packstring/internal/gpu/models';
  import type { ConfigPreview } from '../bindings/github.com/packstring/packstring/models';
  import { guardSave } from './saveGuardState.svelte';
  import ConfigDiff from './ConfigDiff.svelte';

  let {
    onOpenConfig,
    onAddModel,
    onOpenLogs,
  }: { onOpenConfig?: () => void; onAddModel?: (gpu: number) => void; onOpenLogs?: (model: string) => void } = $props();

  let view = $state<LanesView | null>(null);
  const diagOf = (id: string) => view?.diagnoses?.[id];
  let samples: Record<number, Sample> = $state({});
  let busy: Record<string, boolean> = $state({});
  let actionError = $state('');
  let firstLoad = $state(true);
  let now = $state(Date.now());

  async function refresh() {
    try {
      const [v, s] = await Promise.all([LanesService.Get(), GPUService.Sample()]);
      view = v;
      samples = Object.fromEntries((s ?? []).map((x) => [x.index, x]));
    } catch (e) {
      actionError = String(e);
    } finally {
      firstLoad = false;
    }
  }

  onMount(() => {
    refresh();
    const refreshTimer = setInterval(refresh, 2000);
    const clockTimer = setInterval(() => (now = Date.now()), 1000);
    return () => {
      clearInterval(refreshTimer);
      clearInterval(clockTimer);
    };
  });

  async function act(m: Model, fn: (id: string) => Promise<void>) {
    busy[m.id] = true;
    actionError = '';
    try {
      await fn(m.id);
      await refresh();
    } catch (e) {
      actionError = `${m.id}: ${e}`;
    } finally {
      busy[m.id] = false;
    }
  }

  // ---- moving models between lanes (drag and drop, or the Move menu) ------
  const DRAG_TYPE = 'application/x-packstring-model';
  let dragging = $state<{ id: string; from: number | null } | null>(null);
  let dropTarget = $state<number | null>(null);
  let moving = $state<string | null>(null);
  let moveNote = $state('');
  let savingPreview = $state(false);
  let pendingPreview = $state<{ kind: 'move' | 'remove'; id: string; gpu: number | null; preview: ConfigPreview } | null>(null);

  // A model "sits" on a lane when it's pinned to exactly that GPU.
  const laneOf = (m: Model) => ((m.gpus?.length ?? 0) === 1 ? m.gpus![0] : null);
  const movable = (m: Model) => m.cmd.llamaServer;

  async function move(m: Model, gpu: number) {
    if (laneOf(m) === gpu) return;
    moving = m.id;
    moveNote = '';
    actionError = '';
    try {
      const preview = await ModelsService.PreviewMove(m.id, gpu);
      if (preview.current === preview.text) {
        moveNote = `${m.name || m.id}: ${(preview.notes ?? []).join('; ')}`;
        moving = null;
        await refresh();
      } else {
        pendingPreview = { kind: 'move', id: m.id, gpu, preview };
      }
    } catch (e) {
      actionError = `${m.id}: ${e}`;
      moving = null;
    }
  }

  // ---- removing a model from config.yaml ----------------------------------
  let confirmRemove = $state<string | null>(null);
  let removing = $state<string | null>(null);

  async function remove(m: Model) {
    confirmRemove = null;
    removing = m.id;
    moveNote = '';
    actionError = '';
    try {
      const preview = await ModelsService.PreviewRemove(m.id);
      pendingPreview = { kind: 'remove', id: m.id, gpu: null, preview };
    } catch (e) {
      actionError = `${m.id}: ${e}`;
      removing = null;
    }
  }

  async function savePreview() {
    const pending = pendingPreview;
    if (!pending) return;
    savingPreview = true;
    try {
      const what = pending.kind === 'move' ? `Moving ${pending.id}` : `Removing ${pending.id}`;
      if (!(await guardSave(what))) return;
      if (pending.kind === 'move') {
        const r = await ModelsService.SaveMove(pending.id, pending.gpu!, pending.preview);
        if (r.moved) moveNote = `${pending.id} → ${gpuByIndex[pending.gpu!]?.name}: ${(r.notes ?? []).join('; ')}`;
        else actionError = `${pending.id}: ${r.error}`;
      } else {
        const r = await ModelsService.SaveRemove(pending.id, pending.preview);
        if (r.removed) moveNote = `Removed ${pending.id}. Its file is still on disk; Config → History can undo this.`;
        else actionError = `${pending.id}: ${r.error}`;
      }
      pendingPreview = null;
      moving = null;
      removing = null;
      await refresh();
    } catch (e) {
      actionError = `${pending.id}: ${e}`;
    } finally {
      savingPreview = false;
    }
  }

  function cancelPreview() {
    pendingPreview = null;
    moving = null;
    removing = null;
  }

  function onDragStart(e: DragEvent, m: Model) {
    if (!e.dataTransfer || !movable(m)) return;
    e.dataTransfer.setData(DRAG_TYPE, m.id);
    e.dataTransfer.effectAllowed = 'move';
    dragging = { id: m.id, from: laneOf(m) };
  }
  function onDragOver(e: DragEvent, gpu: number) {
    if (!dragging || dragging.from === gpu) return;
    e.preventDefault(); // allow the drop
    if (e.dataTransfer) e.dataTransfer.dropEffect = 'move';
    dropTarget = gpu;
  }
  function onDrop(e: DragEvent, gpu: number) {
    e.preventDefault();
    const id = e.dataTransfer?.getData(DRAG_TYPE) || dragging?.id;
    const m = allModels.find((x) => x.id === id);
    dragging = null;
    dropTarget = null;
    if (m) move(m, gpu);
  }
  const allModels = $derived([
    ...(view?.lanes ?? []).flatMap((l) => l.models ?? []),
    ...(view?.split ?? []),
    ...(view?.unpinned ?? []),
  ]);

  const gib = (mib: number) => (mib / 1024).toFixed(1);
  const calibrationDelta = (m: Model) => m.estimatedMiB ? Math.abs(m.measuredMiB - m.estimatedMiB) / m.estimatedMiB : 0;
  const gpuByIndex = $derived(Object.fromEntries((view?.lanes ?? []).map((l) => [l.gpu.index, l.gpu])) as Record<number, GPU>);
  const pct = (g: GPU) => {
    const s = samples[g.index];
    return s && g.totalMiB ? Math.min(100, (s.usedMiB / g.totalMiB) * 100) : 0;
  };
  const loaded = (m: Model) => m.state === 'ready' || m.state === 'starting';
  const stateLabel = (m: Model) => m.state || 'stopped';
  const loadStages = ['starting', 'loading-weights', 'allocating-kv-cache', 'warming-up', 'ready'];
  const loadStageIndex = (m: Model) => Math.max(0, loadStages.indexOf(m.loadStage || 'starting'));
  const loadStageLabel = (m: Model) => {
    switch (m.loadStage) {
      case 'loading-weights':
        return 'Loading weights…';
      case 'allocating-kv-cache':
        return 'Allocating KV cache…';
      case 'warming-up':
        return 'Warming up…';
      case 'ready':
        return 'Ready';
      default:
        return 'Starting…';
    }
  };
  const elapsed = (m: Model) => {
    const started = Date.parse(m.loadStartedAt || '');
    // Go's zero time ("0001-01-01T00:00:00Z") parses to a large negative number.
    if (!Number.isFinite(started) || started <= 0) return '0s';
    return `${Math.max(0, Math.floor((now - started) / 1000))}s`;
  };
  const total = $derived(
    (view?.lanes ?? []).reduce((n, l) => n + (l.models?.length ?? 0), 0) +
      (view?.split?.length ?? 0) +
      (view?.unpinned?.length ?? 0),
  );
</script>

{#snippet card(m: Model, laneGPU: GPU | null)}
  <div
    class="card"
    class:on={loaded(m)}
    class:draggable={movable(m)}
    class:dragging={dragging?.id === m.id}
    class:moving={moving === m.id}
    draggable={movable(m) && moving === null}
    ondragstart={(e) => onDragStart(e, m)}
    ondragend={() => { dragging = null; dropTarget = null; }}
    role="listitem"
    title={movable(m) ? 'Drag onto another GPU to move it' : ''}
  >
    <div class="row between">
      <strong title={m.id}>{#if movable(m)}<span class="grip" aria-hidden="true">⠿</span>{/if}{m.name || m.id}</strong>
      <span class="state {m.state || 'stopped'}">{moving === m.id ? 'moving…' : stateLabel(m)}</span>
    </div>
    <div class="muted small meta">
      {#if m.name}<span>{m.id}</span>{/if}
      {#if m.backend}<span>{m.backend}</span>{/if}
      {#if m.cmd.devices?.length}<span><code>{m.cmd.devices.join(',')}</code></span>{/if}
      {#if m.fileMiB}
        <span class:warn={laneGPU && m.fileMiB > laneGPU.totalMiB}>
          {gib(m.fileMiB)} GiB file{laneGPU && m.fileMiB > laneGPU.totalMiB ? ' (bigger than this GPU)' : ''}
        </span>
      {/if}
    </div>
    {#if m.state === 'ready' && m.measuredMiB > 0}
      <p class="small calibration" class:warn={calibrationDelta(m) > 0.1}>
        Uses {gib(m.measuredMiB)} GiB (estimate was {gib(m.estimatedMiB)})
      </p>
    {/if}
    {#if m.state === 'starting'}
      {@const current = loadStageIndex(m)}
      <div class="load-progress" role="status" aria-label={`${loadStageLabel(m)} ${elapsed(m)} elapsed`}>
        <div class="row between load-progress-text">
          <span>{loadStageLabel(m)}</span>
          <span class="muted">{elapsed(m)}</span>
        </div>
        <div class="load-steps" aria-hidden="true">
          {#each loadStages as _, i}<span class:done={i < current} class:current={i === current}></span>{/each}
        </div>
      </div>
    {/if}
    {#each m.notes ?? [] as n}<p class="note">{n}</p>{/each}
    {#if diagOf(m.id)}
      {@const d = diagOf(m.id)!}
      <div class="diag" role="alert">
        <p class="diag-title">{d.title}</p>
        <ul>
          {#each d.advice ?? [] as a}<li>{a}</li>{/each}
        </ul>
        {#if d.evidence?.length}
          <details>
            <summary>Evidence</summary>
            {#each d.evidence as line}<pre>{line}</pre>{/each}
          </details>
        {/if}
        <button class="link" onclick={() => onOpenLogs?.(m.id)}>Show in Logs</button>
      </div>
    {:else if view?.loadErrors?.[m.id]}
      <p class="err small">Load failed: {view.loadErrors[m.id]} <span class="muted">(working out why…)</span></p>
    {/if}
    <div class="row">
      {#if view?.running}
        {#if loaded(m) || m.state === 'stopping'}
          <button disabled={busy[m.id] || m.state === 'stopping'} onclick={() => act(m, LanesService.Unload)}>Unload</button>
        {:else}
          <button disabled={busy[m.id]} onclick={() => act(m, LanesService.Load)}>Load</button>
        {/if}
      {/if}
      {#if movable(m)}
        <select
          class="move"
          aria-label="Move {m.id} to another GPU"
          disabled={moving !== null}
          value=""
          onchange={(e) => { const v = e.currentTarget.value; e.currentTarget.value = ''; if (v !== '') move(m, +v); }}
        >
          <option value="" disabled>Move to…</option>
          {#each view?.lanes ?? [] as l (l.gpu.luid)}
            {#if laneOf(m) !== l.gpu.index}<option value={l.gpu.index}>{l.gpu.name}</option>{/if}
          {/each}
        </select>
      {/if}
      <button
        class="remove"
        class:pushed={!movable(m)}
        disabled={moving !== null || removing !== null}
        aria-label="Remove {m.id} from the config"
        title="Remove from llama-swap's config"
        onclick={() => (confirmRemove = confirmRemove === m.id ? null : m.id)}
      >{removing === m.id ? 'Removing…' : 'Remove'}</button>
    </div>
    {#if confirmRemove === m.id}
      <div class="confirm" role="alertdialog" aria-label="Confirm removing {m.id}">
        <p class="small">
          Remove <strong>{m.name || m.id}</strong> from llama-swap's config?{loaded(m) ? ' It will be unloaded.' : ''}
          The model file stays on disk, and Config → History can undo this.
        </p>
        <div class="row">
          <button class="danger" onclick={() => remove(m)}>Remove</button>
          <button onclick={() => (confirmRemove = null)}>Cancel</button>
        </div>
      </div>
    {/if}
  </div>
{/snippet}

<section class="panel">
  <div class="row between">
    <h2>GPU lanes</h2>
    {#if view && !view.running}
      <span class="muted small">llama-swap isn't running: states are unknown and Load is off</span>
    {/if}
  </div>
  {#if view?.error}<p class="err">{view.error}</p>{/if}
  {#if actionError}<p class="err">{actionError}</p>{/if}
  {#if moveNote}<p class="ok small">{moveNote}</p>{/if}

  {#if pendingPreview}
    <ConfigDiff
      original={pendingPreview.preview.current}
      modified={pendingPreview.preview.text}
      title={pendingPreview.kind === 'move' ? 'Review moved model' : 'Review removed model'}
      notes={pendingPreview.preview.notes ?? []}
      warnings={pendingPreview.preview.warnings ?? []}
      busy={savingPreview}
      onDecision={(save) => (save ? savePreview() : cancelPreview())}
    />
  {/if}

  {#if firstLoad}
    <p class="muted">Reading config and asking each llama-server build for its devices…</p>
  {:else if view}
    <div class="lanes" style="--n:{Math.max(1, view.lanes?.length ?? 1)}">
      {#each view.lanes ?? [] as l (l.gpu.luid)}
        {@const s = samples[l.gpu.index]}
        {@const otherMiB = (l.others ?? []).reduce((n, o) => n + o.usedMiB, 0)}
        <div
          class="lane"
          class:drop={dropTarget === l.gpu.index}
          class:can-drop={dragging !== null && dragging.from !== l.gpu.index}
          role="list"
          aria-label="Models on {l.gpu.name}"
          ondragover={(e) => onDragOver(e, l.gpu.index)}
          ondragleave={() => { if (dropTarget === l.gpu.index) dropTarget = null; }}
          ondrop={(e) => onDrop(e, l.gpu.index)}
        >
          <div class="lane-head">
            <div class="row between">
              <strong>{l.gpu.name}</strong>
              <span class="tag {l.gpu.vendor}">{l.gpu.vendor}{l.gpu.integrated ? ' · iGPU' : ''}</span>
            </div>
            <div class="bar" role="meter" aria-valuenow={pct(l.gpu)} aria-valuemin="0" aria-valuemax="100" aria-label="VRAM used">
              <div class="fill" style="width:{pct(l.gpu)}%"></div>
            </div>
            <div class="muted small">
              {s ? gib(s.freeMiB) : '–'} GiB free of {gib(l.gpu.totalMiB)}
              {#if l.devices?.length}
                · {#each l.devices as d, i}{i ? ', ' : ''}<code title={d.description}>{d.name}</code>{#if !d.sure}<span class="warn" title="Matched by order: identical cards">?</span>{/if}{/each}
              {/if}
            </div>
            {#if l.otherWarn}
              <p class="warn small capacity-warning">
                Other apps are using {gib(otherMiB)} GiB on this card: only {gib(l.realFreeMiB)} GiB is really free for models, but the pool lets llama-swap plan {gib(l.poolMiB)} GiB. Loads may fail or spill into system RAM.
              </p>
            {/if}
            {#if l.others?.length}
              <ul class="others" aria-label="VRAM used outside llama-swap">
                {#each l.others as o}
                  <li class:app={o.model || o.app !== 'Other apps'} title={`${o.detail ? o.detail + ' · ' : ''}PID ${(o.pids ?? []).join(', ')}`}>
                    <span class="who">
                      {o.app}{#if o.model}{' '}<span class="muted">· {o.model}</span>{/if}
                    </span>
                    <span class="mib">{gib(o.usedMiB)} GiB</span>
                  </li>
                {/each}
              </ul>
            {/if}
          </div>
          {#each l.models ?? [] as m (m.id)}
            {@render card(m, l.gpu)}
          {:else}
            <p class="muted small empty">No models pinned here.</p>
          {/each}
          <button class="add" onclick={() => onAddModel?.(l.gpu.index)}>+ Add model</button>
        </div>
      {/each}
    </div>

    {#if view.split?.length}
      <h3>Split across GPUs</h3>
      <p class="muted small">Each uses every GPU it lists, so loading one can unload the models in those lanes (depending on your groups).</p>
      <div class="list">
        {#each view.split as m (m.id)}
          <div class="split">
            <div class="muted small">
              {(m.gpus ?? []).map((g) => gpuByIndex[g]?.name ?? `GPU ${g}`).join(' + ')}
              {#if m.cmd.splitMode}· -sm {m.cmd.splitMode}{/if}
              {#if m.cmd.tensorSplit}· -ts {m.cmd.tensorSplit}{/if}
            </div>
            {@render card(m, null)}
          </div>
        {/each}
      </div>
    {/if}

    {#if view.unpinned?.length}
      <h3>Not pinned to a GPU</h3>
      <div class="list">
        {#each view.unpinned as m (m.id)}{@render card(m, null)}{/each}
      </div>
    {/if}

    {#if total === 0 && !view.error}
      <p class="muted">
        No models in llama-swap yet. Use <strong>+ Add model</strong> on a GPU, the Models tab, or edit
        <button class="link" onclick={() => onOpenConfig?.()}>config.yaml</button> by hand.
      </p>
    {/if}
  {/if}
</section>

<style>
  .panel { background: var(--panel); border: 1px solid var(--border); border-radius: 10px; padding: 16px; display: grid; gap: 12px; }
  h2 { font-size: 16px; }
  h3 { font-size: 14px; margin-top: 8px; }
  .row { display: flex; align-items: center; gap: 8px; }
  .between { justify-content: space-between; }
  .muted { color: var(--muted); }
  .small { font-size: 12px; }
  .err { color: var(--err); margin: 0; }
  .diag { border: 1px solid color-mix(in srgb, var(--err) 45%, transparent); background: color-mix(in srgb, var(--err) 7%, transparent); border-radius: 8px; padding: 8px 10px; display: grid; gap: 4px; font-size: 12px; }
  .diag-title { margin: 0; font-weight: 600; color: var(--err); font-size: 13px; }
  .diag ul { margin: 0; padding-left: 18px; }
  .diag details summary { cursor: pointer; color: var(--muted); }
  .diag pre { margin: 4px 0 0; padding: 4px 6px; background: var(--code-bg); border-radius: 4px; white-space: pre-wrap; word-break: break-all; font-size: 11px; }
  .diag .link { justify-self: start; }
  .warn { color: var(--warn); }
  code { font-size: 12px; }
  p { margin: 0; }

  .lanes { display: grid; grid-template-columns: repeat(var(--n), minmax(240px, 1fr)); gap: 12px; overflow-x: auto; }
  /* minmax(0, 1fr): the column fits the lane instead of growing to the widest
     unbreakable content (a long model name), which pushed everything past the edge. */
  .lane { min-width: 0; grid-template-columns: minmax(0, 1fr); border: 1px solid var(--border); border-radius: 8px; padding: 10px; display: grid; gap: 8px; align-content: start; background: var(--bg); }
  .lane-head { display: grid; gap: 6px; padding-bottom: 4px; min-width: 0; }
  .capacity-warning { overflow-wrap: anywhere; }
  .empty { padding: 12px 0; text-align: center; }
  .others { list-style: none; margin: 0; padding: 0; display: grid; gap: 2px; font-size: 12px; color: var(--muted); }
  .others li { display: flex; justify-content: space-between; gap: 8px; }
  .others li.app { color: var(--warn); }
  .others .who { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; min-width: 0; flex: 1 1 auto; }
  .others .mib { white-space: nowrap; font-variant-numeric: tabular-nums; }

  .tag { font-size: 11px; padding: 2px 8px; border-radius: 999px; border: 1px solid currentColor; text-transform: uppercase; white-space: nowrap; }
  .tag.amd { color: var(--amd); }
  .tag.nvidia { color: var(--nvidia); }
  .bar { height: 8px; border-radius: 4px; background: var(--code-bg); overflow: hidden; }
  .fill { height: 100%; background: var(--accent); transition: width 0.4s; }

  .card { border: 1px solid var(--border); border-radius: 8px; padding: 10px; background: var(--panel); display: grid; grid-template-columns: minmax(0, 1fr); gap: 6px; min-width: 0; }
  .card.draggable { cursor: grab; }
  .card.dragging { opacity: 0.4; }
  .card.moving { opacity: 0.6; pointer-events: none; }
  .grip { color: var(--muted); margin-right: 6px; font-weight: 400; }
  .lane.can-drop { outline: 2px dashed var(--border); outline-offset: -2px; }
  .lane.drop { outline: 2px dashed var(--accent); outline-offset: -2px; background: var(--panel); }
  button.remove { color: var(--muted); }
  button.remove.pushed { margin-left: auto; }
  button.danger { color: var(--err); border-color: var(--err); }
  .confirm { border: 1px solid var(--err); border-radius: 6px; padding: 8px; display: grid; gap: 6px; }
  .confirm strong { white-space: normal; }
  select.move { min-width: 0; max-width: 60%; padding: 3px 6px; border: 1px solid var(--border); border-radius: 6px; background: var(--bg); color: var(--muted); font-size: 12px; margin-left: auto; }
  .ok { color: var(--ok); margin: 0; }
  .card.on { border-color: var(--ok); }
  .card strong { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; min-width: 0; }
  .meta { display: flex; flex-wrap: wrap; gap: 4px 10px; }
  .note { font-size: 12px; color: var(--warn); }
  .state { font-size: 11px; padding: 1px 8px; border-radius: 999px; border: 1px solid var(--border); color: var(--muted); white-space: nowrap; }
  .state.ready { color: var(--ok); border-color: var(--ok); }
  .state.starting, .state.stopping { color: var(--warn); border-color: var(--warn); }
  .load-progress { display: grid; gap: 5px; color: var(--accent); font-size: 12px; }
  .load-progress-text { font-variant-numeric: tabular-nums; }
  .load-steps { display: grid; grid-template-columns: repeat(5, 1fr); gap: 4px; }
  .load-steps span { height: 4px; border-radius: 3px; background: var(--border); }
  .load-steps span.done { background: var(--muted); }
  .load-steps span.current { background: var(--accent); }

  .list { display: grid; grid-template-columns: repeat(auto-fill, minmax(300px, 1fr)); gap: 12px; }
  .split { display: grid; gap: 4px; }
  button { padding: 4px 12px; border: 1px solid var(--border); border-radius: 6px; background: var(--bg); cursor: pointer; }
  button:disabled { opacity: 0.5; cursor: default; }
  button.add { border-style: dashed; color: var(--muted); background: none; padding: 8px; }
  button.add:hover { color: var(--accent); border-color: var(--accent); }
  button.link { border: none; background: none; padding: 0; color: var(--accent); text-decoration: underline; }
</style>
