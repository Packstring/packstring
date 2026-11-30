<script lang="ts">
  // View of one paired host. The backend opens an SSH tunnel to the host's
  // agent on the first Snapshot and keeps it while this page polls; the page
  // closes it when it unmounts or the window is hidden. If the host granted
  // this PC control, cards also offer Load, Unload and Swap in.
  import { onMount } from 'svelte';
  import { RemoteHostsService } from '../bindings/github.com/packstring/packstring';
  import type { RemoteSnapshot, SavedHost } from '../bindings/github.com/packstring/packstring/models';
  import type { GPU, LaneModel } from '../bindings/github.com/packstring/packstring/internal/hostapi/models';
  import VendorTag from './VendorTag.svelte';

  let { host }: { host: SavedHost } = $props();

  const pollMs = 3000;
  // A failing host (SSH refused, agent down) is retried less often, so it
  // doesn't start an ssh every few seconds.
  const retryMs = 15000;
  let snap = $state<RemoteSnapshot | null>(null);
  let loading = $state(true);
  let callError = $state('');
  let paused = $state(false);

  let timer: ReturnType<typeof setTimeout> | null = null;
  let alive = true;
  let inFlight = false;

  async function poll() {
    if (!alive || paused || inFlight) return;
    inFlight = true;
    try {
      snap = await RemoteHostsService.Snapshot(host.id);
      callError = '';
    } catch (e) {
      callError = String(e);
    } finally {
      inFlight = false;
      loading = false;
    }
    schedule();
  }

  function schedule() {
    if (timer) clearTimeout(timer);
    timer = alive && !paused ? setTimeout(poll, snap?.error || callError ? retryMs : pollMs) : null;
  }

  function retry() {
    loading = true;
    if (timer) clearTimeout(timer);
    poll();
  }

  onMount(() => {
    // Hidden (minimized or in the tray): stop polling and drop the tunnel;
    // it reopens on the next poll.
    const onVisibility = () => {
      if (document.hidden) {
        paused = true;
        if (timer) clearTimeout(timer);
        RemoteHostsService.Close(host.id).catch(() => {});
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
      RemoteHostsService.Close(host.id).catch(() => {});
    };
  });

  const gib = (mib: number) => (mib / 1024).toFixed(1);
  const gpus = $derived(snap?.gpus?.gpus ?? []);
  const gpuById = $derived(Object.fromEntries(gpus.map((g) => [g.id, g])) as Record<string, GPU>);
  const modelStatus = $derived(Object.fromEntries((snap?.models?.models ?? []).map((m) => [m.id, m])));
  // Lanes for every GPU: the agent's lanes first, then any GPU it lists
  // without one, so an idle card still shows its live samples.
  const lanes = $derived.by(() => {
    const out = (snap?.lanes?.lanes ?? []).map((l) => ({ id: l.gpu.id, name: l.gpu.name, gpu: gpuById[l.gpu.id], models: l.models ?? [] }));
    for (const g of gpus) if (!out.some((l) => l.id === g.id)) out.push({ id: g.id, name: g.name, gpu: g, models: [] });
    return out;
  });
  const usedPct = (g?: GPU) => (g && g.available && g.sample.memoryAvailable && g.totalMiB ? Math.min(100, (g.sample.usedMiB / g.totalMiB) * 100) : 0);
  const modelState = (m: LaneModel) => m.state || modelStatus[m.id]?.status || 'unknown';
  const logs = $derived((snap?.logs?.entries ?? []).slice(-80).reverse());
  const updated = $derived(snap ? new Date(snap.fetchedAt).toLocaleTimeString() : '');
  const sectionErrors = $derived(Object.entries(snap?.errors ?? {}));

  // Model actions. The agent checks scope and model IDs on every request;
  // these flags only decide which buttons to show.
  const session = $derived(snap?.session ?? null);
  const canAct = $derived(!!session?.actions?.includes('load') && !snap?.error);
  const llamaUp = $derived(snap?.health?.llamaSwap === 'healthy');
  let busy = $state<Record<string, boolean>>({});
  let actionError = $state('');
  let actionNote = $state('');
  // Unload and swap cut off requests in progress, so they take a second
  // click within a few seconds. confirming is "action:model".
  let confirming = $state('');
  let confirmTimer: ReturnType<typeof setTimeout> | null = null;

  function needConfirm(key: string): boolean {
    if (confirming === key) {
      confirming = '';
      if (confirmTimer) clearTimeout(confirmTimer);
      return false;
    }
    confirming = key;
    if (confirmTimer) clearTimeout(confirmTimer);
    confirmTimer = setTimeout(() => (confirming = ''), 4000);
    return true;
  }

  async function act(action: 'load' | 'unload' | 'swap', model: string, from = '') {
    if (action !== 'load' && needConfirm(`${action}:${model}`)) return;
    busy = { ...busy, [model]: true, ...(from ? { [from]: true } : {}) };
    actionError = '';
    actionNote = '';
    try {
      const r = await RemoteHostsService.Act(host.id, action, model, from);
      actionNote =
        action === 'unload'
          ? `Unloaded ${model}.`
          : r.message || (action === 'swap' ? `Unloaded ${from}; loading ${model}…` : `Loading ${model}…`);
    } catch (e) {
      actionError = String(e);
    } finally {
      const next = { ...busy };
      delete next[model];
      if (from) delete next[from];
      busy = next;
      retry();
    }
  }
  const isUp = (m: LaneModel) => ['ready', 'loading', 'starting'].includes(modelState(m));
  // The model a "Swap in" on m would replace: a running one in the same lane.
  const swapFrom = (m: LaneModel, peers: LaneModel[]) => (isUp(m) ? undefined : peers.find((p) => p.id !== m.id && isUp(p)));
  const grantCmd = $derived(session ? `ssh ${host.sshHost} packstring-agent grant ${session.deviceId} control` : '');

  const hint: Record<string, string> = $derived({
    'ssh-missing': 'Packstring reaches paired hosts through ssh.exe.',
    tunnel: 'Check that `ssh ' + host.sshHost + '` works from a terminal without asking for a password (key-based login).',
    unreachable: 'On the host, check `systemctl status packstring-agent`.',
    fingerprint: 'The saved pin protects against talking to the wrong machine.',
    pairing: 'Pair again with `packstring.exe --admin-enroll-ssh ' + host.sshHost + ' "' + host.label + '"`.',
  });
</script>

{#snippet health(label: string, value: string | undefined)}
  <span class="health {value || 'unknown'}" title="{label}: {value || 'unknown'}"><small>{label}</small>{value || 'unknown'}</span>
{/snippet}

{#snippet card(m: LaneModel, peers: LaneModel[] = [])}
  <div class="card" class:on={modelState(m) === 'ready'} role="listitem">
    <div class="row between">
      <strong title={m.id}>{m.name || m.id}</strong>
      <span class="state {modelState(m)}">{modelState(m)}</span>
    </div>
    <div class="muted small meta">
      {#if m.name}<span>{m.id}</span>{/if}
      {#if m.backend}<span>{m.backend}</span>{/if}
      {#if m.measuredMiB}<span>{gib(m.measuredMiB)} GiB measured</span>{:else if m.estimatedMiB}<span>~{gib(m.estimatedMiB)} GiB estimated</span>{/if}
      {#if m.loadStage && modelState(m) !== 'ready'}<span>{m.loadStage}</span>{/if}
    </div>
    {#each m.notes ?? [] as n}<p class="note">{n}</p>{/each}
    {#if canAct}
      {@const from = swapFrom(m, peers)}
      <div class="row actions">
        {#if isUp(m)}
          <button class:confirm={confirming === `unload:${m.id}`} disabled={busy[m.id] || !llamaUp} onclick={() => act('unload', m.id)}>
            {confirming === `unload:${m.id}` ? 'Click again to unload' : 'Unload'}
          </button>
        {:else}
          <button disabled={busy[m.id] || !llamaUp} onclick={() => act('load', m.id)}>Load</button>
          {#if from}
            <button
              class:confirm={confirming === `swap:${m.id}`}
              disabled={busy[m.id] || busy[from.id] || !llamaUp}
              title="Unload {from.name || from.id}, then load {m.name || m.id}. If the load fails, {from.name || from.id} is loaded again."
              onclick={() => act('swap', m.id, from.id)}
            >
              {confirming === `swap:${m.id}` ? `Click again to replace ${from.name || from.id}` : 'Swap in'}
            </button>
          {/if}
        {/if}
      </div>
    {/if}
  </div>
{/snippet}

<section class="panel">
  <div class="row between">
    <div class="title">
      <h2>{snap?.info?.displayName || host.label}</h2>
      {#if canAct}
        <span class="ro control" title="This PC may load, unload and swap models on this host. The host logs each action in its audit file.">control</span>
      {:else}
        <span class="ro" title={session ? `This PC can only read this host. To allow load, unload and swap, run on this PC: ${grantCmd}` : 'Packstring can only read this host: no load, unload or config changes'}>read-only</span>
      {/if}
    </div>
    <span class="muted small">
      {#if paused}paused while hidden{:else if updated}updated {updated}{/if}
    </span>
  </div>
  <div class="muted small meta">
    <span>SSH <code>{host.sshHost}</code></span>
    {#if snap?.info}<span>{snap.info.os} · agent {snap.info.agentVersion}</span>{/if}
  </div>

  {#if callError}
    <p class="err">{callError}</p>
  {/if}
  {#if actionError}<p class="err" role="alert">{actionError}</p>{/if}
  {#if actionNote}<p class="muted small" role="status">{actionNote}</p>{/if}
  {#if canAct && snap?.health && !llamaUp}<p class="warn small">llama-swap isn't healthy on this host, so Load and Unload are off.</p>{/if}
  {#if snap?.error}
    <div class="problem" role="alert">
      <p>{snap.error}</p>
      {#if snap.errorKind && hint[snap.errorKind]}<p class="muted small">{hint[snap.errorKind]}</p>{/if}
      <button onclick={retry} disabled={loading}>Retry</button>
    </div>
  {/if}

  {#if snap?.health}
    <div class="row healths">
      {@render health('Agent', snap.health.agent)}
      {@render health('llama-swap', snap.health.llamaSwap)}
      {@render health('Gateway', snap.health.gateway)}
    </div>
    {#if snap.health.lastError}<p class="warn small">{snap.health.lastError}</p>{/if}
  {/if}
  {#if loading && !snap}<p class="muted">Opening an SSH tunnel to {host.sshHost}…</p>{/if}
</section>

{#if snap && !snap.error}
  <section class="panel">
    <div class="row between">
      <h2>GPU lanes</h2>
      {#if snap.gpus?.sampleError}<span class="warn small">{snap.gpus.sampleError}</span>{/if}
    </div>
    {#if sectionErrors.length}
      <ul class="errs">
        {#each sectionErrors as [name, e]}<li class="err small"><strong>{name}</strong>: {e}</li>{/each}
      </ul>
    {/if}
    <div class="lanes" style="--n:{Math.max(1, lanes.length)}">
      {#each lanes as l (l.id)}
        {@const g = l.gpu}
        <div class="lane" role="list" aria-label="Models on {l.name}">
          <div class="lane-head">
            <div class="row between">
              <strong>{l.name}</strong>
              {#if g}<VendorTag vendor={g.vendor} integrated={g.integrated} />{/if}
            </div>
            <div class="bar" role="meter" aria-valuenow={usedPct(g)} aria-valuemin="0" aria-valuemax="100" aria-label="VRAM used">
              <div class="fill" style="width:{usedPct(g)}%"></div>
            </div>
            <div class="muted small">
              {#if g && g.available && g.sample.memoryAvailable}{gib(g.sample.freeMiB)} GiB free of {gib(g.totalMiB)}{:else if g}– GiB free of {gib(g.totalMiB)}{:else}GPU not reported{/if}
            </div>
            {#if g?.available}
              <div class="telemetry" aria-label="{l.name} live telemetry">
                <div><small>Load</small><span>{g.sample.utilAvailable ? `${g.sample.utilPct}%` : '–'}</span></div>
                <div><small>Temp</small><span>{g.sample.tempAvailable ? `${g.sample.tempC}°C` : '–'}</span></div>
                <div><small>Power</small><span>{g.sample.powerAvailable ? `${g.sample.powerW.toFixed(0)} W` : '–'}</span></div>
                <div><small>Used</small><span>{g.sample.memoryAvailable ? `${gib(g.sample.usedMiB)} GiB` : '–'}</span></div>
              </div>
            {/if}
          </div>
          {#each l.models as m (m.id)}
            {@render card(m, l.models)}
          {:else}
            <p class="muted small empty">No models pinned here.</p>
          {/each}
        </div>
      {/each}
    </div>
    {#if !lanes.length}<p class="muted">The host reported no GPUs.</p>{/if}

    {#if snap.lanes?.split?.length}
      <div class="lane split-lane">
        <div class="lane-head"><strong>Split across GPUs</strong></div>
        <div class="list" role="list">
          {#each snap.lanes.split as m (m.id)}
            <div class="muted small">{(m.gpuIds ?? []).map((id) => gpuById[id]?.name ?? id).join(' + ')}</div>
            {@render card(m)}
          {/each}
        </div>
      </div>
    {/if}
    {#if snap.lanes?.unpinned?.length}
      <h3>Not pinned to a GPU</h3>
      <div class="list" role="list">{#each snap.lanes.unpinned as m (m.id)}{@render card(m)}{/each}</div>
    {/if}
  </section>

  {#if snap.models?.models?.length}
    <section class="panel">
      <h2>Models</h2>
      <table>
        <thead><tr><th>Model</th><th>Status</th><th>Endpoint</th></tr></thead>
        <tbody>
          {#each snap.models.models as m (m.id)}
            <tr>
              <td title={m.id}>{m.name || m.id}{#if m.aliases?.length}<span class="muted small"> · {m.aliases.join(', ')}</span>{/if}</td>
              <td><span class="state {m.status}">{m.status}</span></td>
              <td class="muted small">{#if m.inferenceBaseUrl}<code>{m.inferenceBaseUrl}</code>{:else}<span title={m.inferenceUrlNote || 'This agent does not advertise an inference URL.'}>–</span>{/if}</td>
            </tr>
          {/each}
        </tbody>
      </table>
    </section>
  {/if}

  {#if snap.logs}
    <section class="panel">
      <details>
        <summary><h2>Recent logs</h2><span class="muted small">{snap.logs.entries?.length ?? 0} lines{snap.logs.truncated ? ' (truncated)' : ''}</span></summary>
        <pre class="logs">{#each logs as e}<span class="lvl-{e.level}">{new Date(e.time).toLocaleTimeString()} [{e.source}{e.model ? ' ' + e.model : ''}] {e.text}</span>
{/each}</pre>
      </details>
    </section>
  {/if}
{/if}

<style>
  .panel { background: var(--panel); border: 1px solid var(--border); border-radius: 10px; padding: 16px; display: grid; gap: 12px; }
  h2 { font-size: 16px; margin: 0; }
  h3 { font-size: 14px; margin-top: 8px; }
  .title { display: flex; align-items: center; gap: 10px; }
  .ro.control { border-style: solid; border-color: var(--accent); color: var(--accent); }
  .actions { gap: 6px; }
  .actions button { padding: 3px 10px; font-size: 12px; }
  button.confirm { border-color: var(--warn); color: var(--warn); }
  .ro { font-size: 11px; padding: 2px 8px; border-radius: 999px; border: 1px dashed var(--muted); color: var(--muted); text-transform: uppercase; letter-spacing: 0.04em; }
  .row { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .between { justify-content: space-between; }
  .muted { color: var(--muted); }
  .small { font-size: 12px; }
  .err { color: var(--err); margin: 0; }
  .warn { color: var(--warn); margin: 0; }
  .meta { display: flex; flex-wrap: wrap; gap: 4px 12px; }
  .problem { border: 1px solid color-mix(in srgb, var(--err) 45%, transparent); background: color-mix(in srgb, var(--err) 7%, transparent); border-radius: 8px; padding: 10px 12px; display: grid; gap: 6px; }
  .problem p { margin: 0; overflow-wrap: anywhere; }
  .problem p:first-child { color: var(--err); }
  .problem button { justify-self: start; }
  button { padding: 5px 12px; border: 1px solid var(--border); border-radius: 6px; background: var(--bg); color: var(--text); cursor: pointer; }
  button:disabled { opacity: 0.45; cursor: default; }
  .healths { gap: 8px; }
  .health { display: inline-flex; align-items: baseline; gap: 6px; font-size: 12px; padding: 3px 10px; border-radius: 999px; border: 1px solid var(--border); color: var(--muted); }
  .health small { font-size: 10px; text-transform: uppercase; letter-spacing: 0.04em; color: var(--muted); }
  .health.healthy { color: var(--ok); border-color: var(--ok); }
  .health.starting { color: var(--warn); border-color: var(--warn); }
  .health.failed, .health.disconnected { color: var(--err); border-color: var(--err); }
  .errs { margin: 0; padding-left: 18px; }

  .lanes { display: grid; grid-template-columns: repeat(var(--n), minmax(240px, 1fr)); gap: 12px; overflow-x: auto; }
  .lane { min-width: 0; grid-template-columns: minmax(0, 1fr); border: 1px solid var(--border); border-radius: 8px; padding: 10px; display: grid; gap: 8px; align-content: start; background: var(--bg); }
  .lane-head { display: grid; gap: 6px; padding-bottom: 4px; min-width: 0; }
  .split-lane { margin-top: 4px; }
  .empty { padding: 12px 0; text-align: center; }
  .bar { height: 8px; border-radius: 4px; background: var(--code-bg); overflow: hidden; }
  .fill { height: 100%; background: var(--accent); transition: width 0.4s; }
  .telemetry { display: flex; flex-wrap: wrap; gap: 6px 20px; padding: 6px 10px; border-radius: 6px; background: var(--code-bg); font-size: 13px; font-variant-numeric: tabular-nums; }
  .telemetry > div { display: flex; flex-direction: column; gap: 1px; min-width: 0; }
  .telemetry small { color: var(--muted); font-size: 10px; text-transform: uppercase; letter-spacing: 0.04em; }
  .telemetry span { white-space: nowrap; }
  .list { display: grid; gap: 8px; }

  .card { border: 1px solid var(--border); border-radius: 8px; padding: 10px; background: var(--panel); display: grid; grid-template-columns: minmax(0, 1fr); gap: 6px; min-width: 0; }
  .card.on { border-color: var(--ok); }
  .card strong { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; min-width: 0; }
  .note { font-size: 12px; color: var(--warn); margin: 0; }
  .state { font-size: 11px; padding: 1px 8px; border-radius: 999px; border: 1px solid var(--border); color: var(--muted); white-space: nowrap; }
  .state.ready { color: var(--ok); border-color: var(--ok); }
  .state.starting, .state.loading, .state.stopping { color: var(--warn); border-color: var(--warn); }
  .state.failed { color: var(--err); border-color: var(--err); }

  table { width: 100%; border-collapse: collapse; font-size: 13px; }
  th { text-align: left; font-weight: 500; color: var(--muted); font-size: 11px; text-transform: uppercase; letter-spacing: 0.04em; padding: 4px 8px; border-bottom: 1px solid var(--border); }
  td { padding: 6px 8px; border-bottom: 1px solid var(--border); overflow-wrap: anywhere; }
  summary { cursor: pointer; display: flex; align-items: baseline; gap: 10px; }
  summary h2 { display: inline; }
  .logs { margin: 10px 0 0; max-height: 360px; overflow: auto; padding: 8px 10px; background: var(--code-bg); border-radius: 6px; font-size: 11px; white-space: pre-wrap; word-break: break-word; }
  .logs .lvl-error { color: var(--err); }
  .logs .lvl-warn { color: var(--warn); }
</style>
