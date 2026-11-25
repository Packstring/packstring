<script lang="ts">
  import { onMount } from 'svelte';
  import { Events } from '@wailsio/runtime';
  import { ExploreService, SupervisorService, UIService } from '../bindings/github.com/packstring/packstring';
  import type { Settings, SupervisorInfo } from '../bindings/github.com/packstring/packstring/models';
  import { SupervisorStatus } from '../bindings/events';

  let info = $state<SupervisorInfo | null>(null);
  let busy = $state(false);
  let actionError = $state('');
  let logs: string[] = $state([]);
  let showLogs = $state(false);
  let showSettings = $state(false);
  let settings = $state<Settings | null>(null);
  let version = $state('dev');

  const swState = $derived(info?.state ?? 'stopped');
  const canStart = $derived(!!info?.binary && (swState === 'stopped' || swState === 'crashed'));
  const running = $derived(swState === 'running');

  async function refreshLogs() {
    logs = (await SupervisorService.Logs(300)) ?? [];
  }

  onMount(() => {
    SupervisorService.Info().then((i) => (info = i));
    SupervisorService.GetSettings().then((s) => (settings = s));
    UIService.Version().then((v) => (version = v));
    const off = Events.On(SupervisorStatus, (e) => (info = e.data));
    const t = setInterval(() => showLogs && refreshLogs(), 1500);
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

  async function save() {
    if (!settings) return;
    await run(() => SupervisorService.SaveSettings(settings!));
    if (!actionError) showSettings = false;
  }

  async function openReleases() {
    await ExploreService.OpenLink('https://github.com/fredheathcote007/packstring/releases');
  }
</script>

<section class="panel">
  <div class="row between">
    <div class="row">
      <h2>llama-swap</h2>
      <span class="pill {swState}">{swState}</span>
      {#if info?.version}<span class="muted small">v{info.version}</span>{/if}
      {#if info?.versionWarning}<span class="version-warning small">{info.versionWarning}</span>{/if}
      {#if running}<span class="muted small">· {info?.url} · pid {info?.pid}</span>{/if}
    </div>
    <div class="row">
      <button disabled={busy || !canStart} onclick={() => run(SupervisorService.Start)}>Start</button>
      <button disabled={busy || !(running || swState === 'starting')} onclick={() => run(SupervisorService.Stop)}>Stop</button>
      <button disabled={busy || !running} onclick={() => run(SupervisorService.Restart)}>Restart</button>
      <button disabled={!running} onclick={() => SupervisorService.OpenLlamaSwapUI()}>Open llama-swap UI</button>
    </div>
  </div>

  {#if info?.error && !running}<p class="err">{info.error}</p>{/if}
  {#if actionError}<p class="err">{actionError}</p>{/if}

  <div class="muted small paths">
    <div>Binary: <code>{info?.binary || 'not found'}</code></div>
    <div>Config: <code>{info?.config || '–'}</code></div>
  </div>

  <div class="row">
    <button class="link" onclick={() => { showLogs = !showLogs; if (showLogs) refreshLogs(); }}>
      {showLogs ? 'Hide' : 'Show'} logs
    </button>
    <button class="link" onclick={() => (showSettings = !showSettings)}>
      {showSettings ? 'Hide' : 'Show'} settings
    </button>
  </div>

  {#if showSettings && settings}
    <div class="grid">
      <label class="wide">
        llama-swap.exe path (empty = auto-detect: PATH, winget, app folder)
        <input bind:value={settings.llamaSwapPath} placeholder="auto-detect" />
      </label>
      <label class="wide">
        config.yaml path (empty = %APPDATA%\Packstring\config.yaml)
        <input bind:value={settings.configPath} placeholder="default" />
      </label>
      <label>
        Listen address
        <input bind:value={settings.listen} placeholder="127.0.0.1:8080" />
      </label>
      <label class="check"><input type="checkbox" bind:checked={settings.autoStart} /> Start llama-swap when Packstring opens</label>
      <div><button disabled={busy} onclick={save}>Save</button></div>
      <div class="about"><strong>About</strong> Packstring {version} · <button class="link" onclick={openReleases}>GitHub releases</button></div>
    </div>
  {/if}

  {#if showLogs}
    <pre class="logs">{logs.length ? logs.join('\n') : '(no output yet)'}</pre>
  {/if}
</section>

<style>
  .panel { background: var(--panel); border: 1px solid var(--border); border-radius: 10px; padding: 16px; display: grid; gap: 10px; }
  .row { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .between { justify-content: space-between; }
  h2 { font-size: 16px; margin: 0; }
  .muted { color: var(--muted); }
  .small { font-size: 12px; }
  .version-warning { color: var(--warn); }
  .err { color: var(--err); margin: 0; }
  .paths { display: grid; gap: 2px; }
  .pill { font-size: 11px; padding: 2px 10px; border-radius: 999px; border: 1px solid currentColor; text-transform: uppercase; color: var(--muted); }
  .pill.running { color: var(--ok); }
  .pill.starting, .pill.stopping { color: var(--warn); }
  .pill.crashed { color: var(--err); }
  button { padding: 5px 12px; border: 1px solid var(--border); border-radius: 6px; background: var(--bg); cursor: pointer; }
  button:disabled { opacity: 0.45; cursor: default; }
  button.link { border: none; background: none; color: var(--accent); padding: 0; }
  .grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(240px, 1fr)); gap: 12px; }
  .grid label { display: grid; gap: 4px; font-size: 12px; color: var(--muted); }
  .grid .wide { grid-column: 1 / -1; }
  .about { grid-column: 1 / -1; color: var(--muted); font-size: 12px; }
  .about strong { color: var(--text); }
  label.check { display: flex; gap: 8px; align-items: center; color: var(--text); }
  input:not([type='checkbox']) { padding: 6px 8px; border: 1px solid var(--border); border-radius: 6px; background: var(--bg); }
  .logs { max-height: 280px; overflow: auto; background: var(--code-bg); border: 1px solid var(--border); border-radius: 8px; padding: 10px; margin: 0; font-size: 12px; white-space: pre-wrap; word-break: break-all; }
</style>
