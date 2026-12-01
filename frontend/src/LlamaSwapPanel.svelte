<script lang="ts">
  import { onMount } from 'svelte';
  import { Events } from '@wailsio/runtime';
  import { CompanionService, ConfigService, SupervisorService } from '../bindings/github.com/packstring/packstring';
  import type { ConfigPreview, SupervisorInfo } from '../bindings/github.com/packstring/packstring/models';
  import { SupervisorStatus } from '../bindings/events';
  import { guardSave } from './saveGuardState.svelte';
  import ConfigDiff from './ConfigDiff.svelte';

  let info = $state<SupervisorInfo | null>(null);
  let busy = $state(false);
  let actionError = $state('');
  let logs: string[] = $state([]);
  let showLogs = $state(false);
  let companionPreview = $state<ConfigPreview | null>(null);
  let companionBusy = $state(false);
  let companionError = $state('');

  const swState = $derived(info?.state ?? 'stopped');
  const canStart = $derived(!!info?.binary && (swState === 'stopped' || swState === 'crashed'));
  const running = $derived(swState === 'running');
  const swapVersion = (value: string | undefined) => {
    const match = String(value ?? '').match(/\d+/);
    return match ? Number(match[0]) : 0;
  };
  const supports = (minimum: number) => swapVersion(info?.version) >= minimum;

  async function refreshLogs() {
    logs = (await SupervisorService.Logs(300)) ?? [];
  }

  onMount(() => {
    SupervisorService.Info().then((i) => (info = i));
    const off = Events.On(SupervisorStatus, (e) => (info = e.data));
    const t = setInterval(() => {
      if (showLogs) refreshLogs();
    }, 1500);
    return () => {
      off();
      clearInterval(t);
    };
  });

  async function run(fn: () => Promise<unknown>) {
    busy = true;
    actionError = '';
    try {
      await fn();
    } catch (e) {
      actionError = String(e);
    } finally {
      busy = false;
      if (showLogs) refreshLogs();
    }
  }

  async function previewCompanion() {
    companionBusy = true;
    companionError = '';
    try {
      companionPreview = await CompanionService.Preview();
    } catch (e) {
      companionError = String(e);
    } finally {
      companionBusy = false;
    }
  }

  async function decideCompanion(save: boolean) {
    const pending = companionPreview;
    if (!pending) return;
    if (!save) {
      companionPreview = null;
      return;
    }
    if (!(await guardSave('Writing companion settings to llama-swap'))) return;
    companionBusy = true;
    companionError = '';
    try {
      const result = await ConfigService.Save(pending.text, pending.baseHash, false);
      if (!result.saved) {
        companionError = result.conflict ? 'config.yaml changed before this preview was saved.' : result.problems?.[0]?.message || 'llama-swap rejected the companion config.';
      } else {
        companionPreview = null;
      }
    } catch (e) {
      companionError = String(e);
    } finally {
      companionBusy = false;
    }
  }
</script>

<header class="page-head">
  <div>
    <h1>llama-swap <span class="badge" class:ok={running} class:warn={swState === 'starting' || swState === 'stopping'} class:err={swState === 'crashed'}>{swState}</span></h1>
    <p>Run the local llama-swap service and review its current status and recent output.</p>
  </div>
  <div class="actions">
    <button class="primary" disabled={busy || !canStart} onclick={() => run(SupervisorService.Start)}>Start</button>
    <button class="danger" disabled={busy || !(running || swState === 'starting')} onclick={() => run(SupervisorService.Stop)}>Stop</button>
    <button disabled={busy || !running} onclick={() => run(SupervisorService.Restart)}>Restart</button>
    <button class="ghost" disabled={!running} onclick={() => SupervisorService.OpenLlamaSwapUI()}>Open llama-swap UI</button>
  </div>
</header>

{#if actionError}<p class="err" role="alert">{actionError}</p>{/if}

<section class="card status-card">
  <div class="card-head">
    <div>
      <h2>Status details</h2>
      <p>Paths and runtime details reported by llama-swap.</p>
    </div>
  </div>
  <div class="details">
    <div><span class="muted small">Binary</span><code>{info?.binary || 'not found'}</code></div>
    <div><span class="muted small">Config</span><code>{info?.config || '–'}</code></div>
    {#if info?.version}<div><span class="muted small">Version</span><span>{info.version}</span></div>{/if}
    {#if info?.versionWarning}<div class="warn"><span class="muted small">Version note</span><span>{info.versionWarning}</span></div>{/if}
    {#if running}<div><span class="muted small">Address</span><span>{info?.url}</span></div><div><span class="muted small">Process ID</span><span>{info?.pid}</span></div>{/if}
  </div>
  {#if info?.error && !running}<p class="err">{info.error}</p>{/if}
  {#if info?.restoreMessage}<p class="restore-status" class:warn={info.restoreState === 'failed' || info.restoreState === 'blocked'}>{info.restoreMessage}</p>{/if}
</section>

<section class="card log-card">
  <div class="card-head">
    <div>
      <h2>Recent llama-swap log</h2>
      <p>Follow the latest output while the service starts or runs.</p>
    </div>
    <button class="link sm" onclick={() => { showLogs = !showLogs; if (showLogs) refreshLogs(); }}>
      {showLogs ? 'Hide logs' : 'Show logs'}
    </button>
  </div>
  {#if showLogs}
    <pre class="logs">{logs.length ? logs.join('\n') : '(no output yet)'}</pre>
  {:else}
    <p class="muted small">Logs are hidden. Show logs to follow recent output.</p>
  {/if}
</section>

<section class="card companion-card">
  <div class="card-head">
    <div>
      <h2>Packstring companion</h2>
      <p>Packstring supplies placement; llama-swap keeps routing and runtime state.</p>
    </div>
    <button disabled={companionBusy || !running || !supports(273)} onclick={previewCompanion}>Write to llama-swap config</button>
  </div>
  <div class="companion-features" aria-label="llama-swap companion feature support">
    <span class="badge" class:ok={supports(276)}>Peers · {supports(276) ? 'available' : 'needs llama-swap v276 or newer'}</span>
    <span class="badge" class:ok={supports(273)}>Fit selectors · {supports(273) ? 'available' : 'needs llama-swap v273 or newer'}</span>
    <span class="badge" class:ok={supports(278)}>Metrics · {supports(278) ? 'available' : 'needs llama-swap v278 or newer'}</span>
  </div>
  {#if companionError}<p class="err">{companionError}</p>{/if}
</section>

{#if companionPreview}
  <ConfigDiff
    original={companionPreview.current}
    modified={companionPreview.text}
    title="Review llama-swap companion settings"
    notes={companionPreview.notes ?? []}
    warnings={companionPreview.warnings ?? []}
    error={companionError}
    busy={companionBusy}
    onDecision={decideCompanion}
  />
{/if}

<style>
  .status-card, .log-card, .companion-card { display: grid; gap: var(--sp-3); }
  .details { display: grid; grid-template-columns: repeat(auto-fit, minmax(220px, 1fr)); gap: var(--sp-3); }
  .details > div { display: grid; gap: var(--sp-1); min-width: 0; }
  .details code { overflow-wrap: anywhere; }
  .details .warn { color: var(--warn); }
  .err, .restore-status { margin: 0; }
  .restore-status { color: var(--ok); }
  .logs { max-height: 360px; overflow: auto; margin: 0; padding: var(--sp-3); background: var(--code-bg); border: 1px solid var(--border); border-radius: var(--r-md); font: var(--fs-sm)/1.5 var(--mono); white-space: pre-wrap; word-break: break-word; }
  .companion-features { display: flex; gap: var(--sp-2); flex-wrap: wrap; }
  @media (max-width: 620px) {
    .details { grid-template-columns: 1fr; }
  }
</style>
