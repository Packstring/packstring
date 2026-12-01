<script lang="ts">
  import { onMount } from 'svelte';
  import { Events } from '@wailsio/runtime';
  import LlamaSwapPanel from './LlamaSwapPanel.svelte';
  import ConfigPage from './ConfigPage.svelte';
  import LanesPage from './LanesPage.svelte';
  import ModelsPage from './ModelsPage.svelte';
  import ExplorePage from './ExplorePage.svelte';
  import SaveGuard from './SaveGuard.svelte';
  import LogsPage from './LogsPage.svelte';
  import PerformancePage from './PerformancePage.svelte';
  import HistoryPage from './HistoryPage.svelte';
  import RemoteHostPage from './RemoteHostPage.svelte';
  import CatalogPage from './CatalogPage.svelte';
  import SettingsPage from './SettingsPage.svelte';
  import { ConfigService, GPUService, InstallerService, RemoteHostsService, UIService } from '../bindings/github.com/packstring/packstring';
  import type { ConfigRejection, InstallInfo, InstallOptions, SavedHost } from '../bindings/github.com/packstring/packstring/models';
  import { ConfigRejected } from '../bindings/events';
  import { guardSave } from './saveGuardState.svelte';

  // "#config" / "#settings" / "#overview" / "#models" / "#catalog" / "#explore" / "#logs" / "#performance" / "#history" opens that tab directly; GPU lanes is home.
  // "#host:<id>" opens that paired host's page.
  type Tab = 'lanes' | 'models' | 'catalog' | 'explore' | 'overview' | 'config' | 'settings' | 'logs' | 'performance' | 'history';
  const hashTab = location.hash.slice(1);
  const startTab: Tab = (['config', 'settings', 'overview', 'models', 'catalog', 'explore', 'logs', 'performance', 'history'] as const).find((t) => t === hashTab) ?? 'lanes';
  let exploreMounted = $state(startTab === 'explore');
  let tab = $state<Tab>(startTab);
  let configMounted = $state(startTab === 'config');
  let settingsMounted = $state(startTab === 'settings');
  let rejection = $state<ConfigRejection | null>(null);
  let rollbackBusy = $state(false);
  let rollbackError = $state('');
  let installInfo = $state<InstallInfo | null>(null);
  let installOptions = $state<InstallOptions>({ desktopShortcut: false, startMenuShortcut: true, startWhenDone: true });
  let installBusy = $state(false);
  let installError = $state('');
  const openConfig = () => { tab = 'config'; configMounted = true; };
  // Paired hosts (read-only). '' is this PC; the sidebar's Hosts group shows
  // only when at least one host is paired.
  let hosts = $state<SavedHost[]>([]);
  let hostID = $state(hashTab.startsWith('host:') ? hashTab.slice(5) : '');
  const remoteHost = $derived(hosts.find((h) => h.id === hostID) ?? null);
  // Until the first host list arrives, a "#host:<id>" start shows nothing
  // rather than flashing (and polling) this PC's lanes first.
  let hostsLoaded = $state(false);
  const remote = $derived(remoteHost !== null || (hostID !== '' && !hostsLoaded));
  // One refresh at a time: a slow List() must not overlap the next tick.
  let refreshingHosts = false;
  async function refreshHosts() {
    if (refreshingHosts) return;
    refreshingHosts = true;
    try {
      const next = (await RemoteHostsService.List()) ?? [];
      // Replace the list only when it changed, so the sidebar doesn't redraw.
      const same = next.length === hosts.length && next.every((h, i) => h.id === hosts[i].id && h.label === hosts[i].label && h.sshHost === hosts[i].sshHost && h.problem === hosts[i].problem);
      if (!same) hosts = next;
    } catch {
      /* keep the last list */
    } finally {
      refreshingHosts = false;
      hostsLoaded = true;
    }
  }
  // "+ Add model" on a lane opens Library (the Models page) with that GPU chosen.
  let preselect = $state<number | null>(null);
  let modelsKey = $state(0);
  const openModels = (gpu: number | null) => { preselect = gpu; modelsKey++; tab = 'models'; };
  // A diagnosis's "Show in Logs" opens Logs filtered to that model.
  let logsModel = $state('');
  let logsKey = $state(0);
  const openLogs = (model: string) => { logsModel = model; logsKey++; tab = 'logs'; };

  // ---- Navigation ---------------------------------------------------------
  // Pages are grouped by task. Choosing a page always shows this PC.
  type NavItem = { tab: Tab; label: string; title?: string };
  const navGroups: { label: string; items: NavItem[] }[] = [
    { label: 'Run', items: [
      { tab: 'lanes', label: 'GPU lanes', title: 'Which models run on which GPU' },
      { tab: 'overview', label: 'llama-swap', title: 'llama-swap status, GPUs and companion' },
    ] },
    { label: 'Models', items: [
      { tab: 'models', label: 'Library', title: 'Models and llama.cpp builds on this PC' },
      { tab: 'explore', label: 'Explore', title: 'Find and download models from Hugging Face' },
      { tab: 'catalog', label: 'Catalog', title: 'Models on this PC and every paired host, with their LAN URLs' },
    ] },
    { label: 'Monitor', items: [
      { tab: 'performance', label: 'Performance', title: 'Live speed of each loaded model' },
      { tab: 'history', label: 'History', title: 'Completed requests' },
      { tab: 'logs', label: 'Logs', title: 'Packstring, llama-swap and model logs' },
    ] },
    { label: 'Configure', items: [
      { tab: 'config', label: 'Config', title: 'Edit config.yaml' },
      { tab: 'settings', label: 'Settings', title: 'llama-swap, sharing and Packstring settings' },
    ] },
  ];
  // 16px outline icons, drawn for Packstring.
  const icons: Record<string, string> = {
    lanes: 'M2.5 4h11M2.5 8h11M2.5 12h7',
    overview: 'M8 2.5v5M4.6 4.4a5 5 0 1 0 6.8 0',
    models: 'M3 2.5h3v11H3zM7 2.5h3v11H7zM11 3.2l2.6-.6 1 10.6-2.6.6z',
    explore: 'M7 12a5 5 0 1 0 0-10 5 5 0 0 0 0 10zM10.6 10.6l3.4 3.4',
    catalog: 'M2.5 3h11v3.5h-11zM2.5 9.5h11V13h-11zM5 4.75h.01M5 11.25h.01',
    performance: 'M1.5 8.5h3l2-5 3 9 2-4h3',
    history: 'M8 14A6 6 0 1 0 8 2a6 6 0 0 0 0 12zM8 5v3.2l2.2 1.4',
    logs: 'M3.5 1.5h6l3 3v10h-9zM5.5 7.5h5M5.5 10h5M5.5 12.5h3',
    config: 'M5.5 2.5c-1.5 0-2 .7-2 2v1.6c0 .9-.5 1.4-1.5 1.9 1 .5 1.5 1 1.5 1.9v1.6c0 1.3.5 2 2 2M10.5 2.5c1.5 0 2 .7 2 2v1.6c0 .9.5 1.4 1.5 1.9-1 .5-1.5 1-1.5 1.9v1.6c0 1.3-.5 2-2 2',
    settings: 'M2.5 4h6M11.5 4h2M2.5 8h2M7.5 8h6M2.5 12h7M12.5 12h1M10 2.5v3M6 6.5v3M11 10.5v3',
    pc: 'M2 3h12v8H2zM6 14h4M8 11v3',
    host: 'M2.5 2.5h11v4.5h-11zM2.5 9h11v4.5h-11zM5 4.75h.01M5 11.25h.01',
  };
  function go(t: Tab) {
    hostID = '';
    if (t === 'config') openConfig();
    else if (t === 'settings') { settingsMounted = true; tab = 'settings'; }
    else if (t === 'models') openModels(null);
    else if (t === 'logs') openLogs('');
    else if (t === 'explore') { tab = 'explore'; exploreMounted = true; }
    else tab = t;
  }

  // Throws, so the Settings page can show a failure where it happened.
  async function reloadInstallInfo() {
    installInfo = await InstallerService.Info();
    installError = '';
  }

  async function refreshInstallInfo() {
    try {
      await reloadInstallInfo();
    } catch (e) {
      installError = String(e);
    }
  }

  async function dismissInstallSetup() {
    installBusy = true;
    installError = '';
    try {
      await InstallerService.Dismiss();
      await refreshInstallInfo();
    } catch (e) {
      installError = String(e);
    } finally {
      installBusy = false;
    }
  }

  async function installPackstring() {
    installBusy = true;
    installError = '';
    try {
      const result = await InstallerService.Install(installOptions);
      if (!result.relaunched) await refreshInstallInfo();
    } catch (e) {
      installError = String(e);
    } finally {
      installBusy = false;
    }
  }

  // ---- Text size: WebView2 zoom, saved in settings ------------------------
  let zoom = $state(1);
  async function zoomBy(steps: number) {
    try {
      zoom = await UIService.ZoomBy(steps);
    } catch {
      /* keep the current size */
    }
  }
  onMount(() => {
    const off = Events.On(ConfigRejected, (e) => {
      rejection = e.data;
      rollbackError = '';
    });
    UIService.Zoom().then((z) => (zoom = z)).catch(() => {});
    refreshInstallInfo();
    refreshHosts();
    const hostTimer = setInterval(refreshHosts, 15000);
    const onKey = (e: KeyboardEvent) => {
      if (!(e.ctrlKey || e.metaKey) || e.altKey) return;
      if (e.key === '=' || e.key === '+') { e.preventDefault(); zoomBy(1); }
      else if (e.key === '-' || e.key === '_') { e.preventDefault(); zoomBy(-1); }
      else if (e.key === '0') { e.preventDefault(); zoomBy(0); }
    };
    const onWheel = (e: WheelEvent) => {
      if (!e.ctrlKey) return;
      e.preventDefault();
      zoomBy(e.deltaY < 0 ? 1 : -1);
    };
    window.addEventListener('keydown', onKey);
    window.addEventListener('wheel', onWheel, { passive: false });
    return () => {
      off();
      clearInterval(hostTimer);
      window.removeEventListener('keydown', onKey);
      window.removeEventListener('wheel', onWheel);
    };
  });
  import type { GPU as GPUModel, Sample as SampleModel } from '../bindings/github.com/packstring/packstring/internal/gpu/models';

  // ---- GPUs ---------------------------------------------------------------
  let gpus: GPUModel[] = $state([]);
  let samples: Record<number, SampleModel> = $state({});
  let showIntegrated = $state(false);
  let gpuError = $state('');

  const visible = $derived(gpus.filter((g) => showIntegrated || !g.integrated));

  async function rollback() {
    const pending = rejection;
    if (!pending) return;
    if (!(await guardSave('Rolling back the config'))) return;
    rollbackBusy = true;
    rollbackError = '';
    try {
      const r = await ConfigService.Restore(pending.backupId, pending.currentHash);
      if (r.saved) {
        rejection = null;
      } else if (r.conflict) {
        rollbackError = 'The file changed before rollback; it was not restored.';
      } else {
        rollbackError = r.problems?.[0]?.message || 'The previous config could not be restored.';
      }
    } catch (e) {
      rollbackError = String(e);
    } finally {
      rollbackBusy = false;
    }
  }

  async function refresh() {
    try {
      const s = (await GPUService.Sample()) ?? [];
      samples = Object.fromEntries(s.map((x) => [x.index, x]));
      gpuError = '';
    } catch (e) {
      gpuError = String(e);
    }
  }

  onMount(() => {
    GPUService.List()
      .then((l) => (gpus = l ?? []))
      .catch((e) => (gpuError = String(e)));
    refresh();
    const t = setInterval(refresh, 2000);
    return () => clearInterval(t);
  });

  const pct = (g: GPUModel) => {
    const s = samples[g.index];
    return s && g.totalMiB ? Math.min(100, (s.usedMiB / g.totalMiB) * 100) : 0;
  };
  const gib = (mib: number) => (mib / 1024).toFixed(1);
</script>

<div class="shell">
<aside class="sidebar" aria-label="Main navigation">
  <div class="brand">
    <img src="/packstring.png" alt="" width="22" height="22" />
    <span class="brand-name">Packstring</span>
    <span class="badge preview" title="Packstring is an early preview">preview</span>
  </div>
  <nav>
    {#each navGroups as group (group.label)}
      <div class="nav-group">
        <div class="nav-label">{group.label}</div>
        {#each group.items as item (item.tab)}
          <button class="nav-item" class:active={!remote && tab === item.tab} aria-current={!remote && tab === item.tab ? 'page' : undefined} title={item.title ?? item.label} onclick={() => go(item.tab)}>
            <svg viewBox="0 0 16 16" aria-hidden="true"><path d={icons[item.tab]} /></svg>
            <span class="nav-text">{item.label}</span>
          </button>
        {/each}
      </div>
    {/each}
    {#if hosts.length}
      <div class="nav-group hosts">
        <div class="nav-label" title="Which machine to show. Paired hosts are read-only.">Hosts</div>
        <button class="nav-item" class:active={!remote} title="This PC" onclick={() => (hostID = '')}>
          <svg viewBox="0 0 16 16" aria-hidden="true"><path d={icons.pc} /></svg>
          <span class="nav-text">This PC</span>
        </button>
        {#each hosts as h (h.id)}
          <button class="nav-item" class:active={hostID === h.id} disabled={!!h.problem} title={h.problem ? `${h.label}: needs pairing` : h.label !== h.sshHost ? `${h.label} (${h.sshHost})` : h.label} onclick={() => (hostID = h.id)}>
            <svg viewBox="0 0 16 16" aria-hidden="true"><path d={icons.host} /></svg>
            <span class="nav-text">{h.label}{h.problem ? ' – needs pairing' : ''}</span>
          </button>
        {/each}
      </div>
    {/if}
  </nav>
  <div class="sidebar-foot">
    <div class="zoom" role="group" aria-label="Text size">
      <button onclick={() => zoomBy(-1)} disabled={zoom <= 0.5} title="Smaller text (Ctrl+−)" aria-label="Smaller text">A−</button>
      <button class="pct" onclick={() => zoomBy(0)} title="Reset text size (Ctrl+0)">{Math.round(zoom * 100)}%</button>
      <button onclick={() => zoomBy(1)} disabled={zoom >= 2} title="Larger text (Ctrl++)" aria-label="Larger text">A+</button>
    </div>
  </div>
</aside>

<main class:wide={remote || tab === 'config' || tab === 'settings' || tab === 'models' || tab === 'catalog' || tab === 'explore' || tab === 'logs' || tab === 'history'}>

  {#if installInfo?.show}
    <section class="panel install-card" aria-labelledby="install-title">
      <div class="row between">
        <div>
          <h2 id="install-title">{installInfo.update ? 'Update Packstring' : 'Install Packstring'}</h2>
          <p class="muted small">{installInfo.update ? `The installed copy is ${installInfo.installedVersion}; this one is ${installInfo.runningVersion}.` : 'Packstring is running from a download folder. Install a copy for your account so shortcuts can start it.'}</p>
        </div>
        <button class="link" disabled={installBusy} onclick={dismissInstallSetup}>Dismiss</button>
      </div>
      <p class="small">Install to <code>{installInfo.installedPath}</code></p>
      {#if installInfo.serviceInstalled}
        <p class="warn small">The Windows service has its own Packstring copy. This updates only the desktop copy; to update the service too, use its Settings controls to uninstall it and then install it again.</p>
      {/if}
      <div class="install-options">
        <label class="check"><input type="checkbox" bind:checked={installOptions.desktopShortcut} /> Desktop shortcut</label>
        <label class="check"><input type="checkbox" bind:checked={installOptions.startMenuShortcut} /> Start Menu shortcut</label>
        <label class="check"><input type="checkbox" bind:checked={installOptions.startWhenDone} /> Start Packstring when done</label>
      </div>
      {#if installError}<p class="err small">{installError}</p>{/if}
      <div class="buttons">
        <button class="primary" disabled={installBusy} onclick={installPackstring}>{installInfo.update ? 'Update installed copy' : 'Install Packstring'}</button>
      </div>
    </section>
  {/if}

  {#if remoteHost}
    {#key remoteHost.id}<div class="tab"><RemoteHostPage host={remoteHost} /></div>{/key}
  {/if}

  {#if tab === 'lanes' && !remote}
    <div class="tab"><LanesPage onOpenConfig={openConfig} onAddModel={openModels} onOpenLogs={openLogs} /></div>
  {/if}
  {#if tab === 'performance' && !remote}
    <div class="tab"><PerformancePage /></div>
  {/if}
  {#if tab === 'history' && !remote}
    <div class="tab"><HistoryPage /></div>
  {/if}
  {#if tab === 'logs' && !remote}
    {#key logsKey}<div class="tab"><LogsPage initialModel={logsModel} /></div>{/key}
  {/if}
  {#if tab === 'catalog' && !remote}
    <div class="tab"><CatalogPage /></div>
  {/if}
  {#if tab === 'models' && !remote}
    {#key modelsKey}
      <div class="tab"><ModelsPage {preselect} /></div>
    {/key}
  {/if}
  <!-- Explore stays mounted once opened, so searches and downloads keep their place. -->
  {#if exploreMounted}
    <div class="tab" hidden={tab !== 'explore' || remote}><ExplorePage onOpenModels={() => openModels(null)} /></div>
  {/if}

  <!-- Config stays mounted once opened so unsaved edits survive tab switches. -->
  {#if configMounted}
    <div class="tab" hidden={tab !== 'config' || remote}><ConfigPage /></div>
  {/if}

  <!-- Settings stays mounted once opened so unsaved edits survive tab switches. -->
  {#if settingsMounted}
    <div class="tab" hidden={tab !== 'settings' || remote}><SettingsPage active={tab === 'settings'} {installInfo} onInstallChange={reloadInstallInfo} /></div>
  {/if}

  <div class="tab" hidden={tab !== 'overview' || remote}>
  <LlamaSwapPanel />

  <section class="panel">
    <div class="row between">
      <h2>GPUs</h2>
      <label class="muted small"><input type="checkbox" bind:checked={showIntegrated} /> show integrated</label>
    </div>
    {#if gpuError}<p class="err">{gpuError}</p>{/if}
    <div class="gpus">
      {#each visible as g (g.luid)}
        {@const s = samples[g.index]}
        <div class="gpu">
          <div class="row between">
            <strong>{g.name}</strong>
            <span class="tag {g.vendor}">{g.vendor}{g.integrated ? ' · iGPU' : ''}</span>
          </div>
          <div class="bar" role="meter" aria-valuenow={pct(g)} aria-valuemin="0" aria-valuemax="100" aria-label="VRAM used">
            <div class="fill" style="width:{pct(g)}%"></div>
          </div>
          <div class="muted small">
            {s ? gib(s.usedMiB) : '–'} / {gib(g.totalMiB)} GiB used · {s ? gib(s.freeMiB) : '–'} GiB free
          </div>
        </div>
      {/each}
    </div>
  </section>
  </div>
</main>
</div>

{#if rejection}
  <div class="backdrop">
    <div class="dialog" role="alertdialog" aria-modal="true" aria-labelledby="rollback-title">
      <h2 id="rollback-title">llama-swap rejected the new config</h2>
      <p class="small">{rejection.error}</p>
      {#if rollbackError}<p class="err small">{rollbackError}</p>{/if}
      <p class="muted small">Roll back to the previous version?</p>
      <div class="buttons">
        <button class="primary" disabled={rollbackBusy} onclick={rollback}>Roll back</button>
        <button disabled={rollbackBusy} onclick={() => (rejection = null)}>Keep current</button>
      </div>
    </div>
  </div>
{/if}

<SaveGuard />

<style>
  /* ---- Shell: sidebar + content ---------------------------------------- */
  .shell { display: grid; grid-template-columns: 208px minmax(0, 1fr); min-height: 100vh; }
  .sidebar {
    position: sticky; top: 0; height: 100vh; display: flex; flex-direction: column;
    background: var(--sidebar); border-right: 1px solid var(--border); padding: var(--sp-3) var(--sp-2);
  }
  .brand { display: flex; align-items: center; gap: var(--sp-2); padding: var(--sp-1) var(--sp-2) var(--sp-4); }
  .brand img { border-radius: var(--r-md); }
  .brand-name { font-size: var(--fs-lg); font-weight: 600; letter-spacing: -0.01em; }
  .badge.preview { margin-left: auto; }
  nav { flex: 1; overflow-y: auto; display: grid; align-content: start; gap: var(--sp-3); }
  .nav-group { display: grid; gap: 1px; }
  .nav-label { padding: 0 var(--sp-2) var(--sp-1); font-size: var(--fs-xs); font-weight: 600; color: var(--subtle); text-transform: uppercase; letter-spacing: 0.06em; }
  .nav-item {
    display: flex; align-items: center; gap: var(--sp-2); width: 100%; padding: 5px var(--sp-2);
    border: none; border-radius: var(--r-md); background: none; color: var(--muted); text-align: left;
  }
  .nav-item:hover:not(:disabled) { background: color-mix(in srgb, var(--text) 6%, transparent); color: var(--text); }
  .nav-item.active { background: var(--surface); color: var(--text); box-shadow: var(--shadow-sm), inset 0 0 0 1px var(--border); }
  .nav-item.active svg { stroke: var(--accent); }
  .nav-item svg { flex: none; width: 16px; height: 16px; fill: none; stroke: currentColor; stroke-width: 1.4; stroke-linecap: round; stroke-linejoin: round; }
  .nav-text { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
  .hosts { padding-top: var(--sp-3); border-top: 1px solid var(--border); }
  .sidebar-foot { padding-top: var(--sp-3); border-top: 1px solid var(--border); }
  .zoom { display: flex; align-items: center; border: 1px solid var(--border); border-radius: var(--r-md); overflow: hidden; background: var(--surface); }
  .zoom button { flex: 1; border: none; border-radius: 0; padding: 3px 6px; background: none; color: var(--muted); font-size: var(--fs-sm); }
  .zoom button:hover:not(:disabled) { color: var(--text); background: var(--surface-2); }
  .zoom .pct { font-variant-numeric: tabular-nums; border-left: 1px solid var(--border); border-right: 1px solid var(--border); }

  /* Narrow windows: the sidebar becomes an icon rail; titles stay as tooltips. */
  @media (max-width: 900px) {
    .shell { grid-template-columns: 52px minmax(0, 1fr); }
    .sidebar { padding: var(--sp-3) 6px; }
    .brand { justify-content: center; padding: var(--sp-1) 0 var(--sp-4); }
    .brand-name, .badge.preview, .nav-text { display: none; }
    .nav-label { height: 1px; padding: 0; margin: 2px 6px 4px; overflow: hidden; color: transparent; background: var(--border); }
    .nav-item { justify-content: center; padding: 7px 0; }
    .zoom { flex-direction: column; }
    .zoom .pct { border: none; border-top: 1px solid var(--border); border-bottom: 1px solid var(--border); }
  }

  main { width: 100%; max-width: 1100px; margin: 0 auto; padding: var(--sp-5) var(--sp-5) var(--sp-6); display: grid; gap: var(--sp-4); align-content: start; }
  main.wide { max-width: 1500px; }
  .tab { display: grid; gap: var(--sp-4); }
  .tab[hidden] { display: none; }

  /* ---- App-level cards and dialogs ------------------------------------- */
  h2 { margin-bottom: var(--sp-3); }
  .err { margin: 6px 0; }
  .warn { margin: 6px 0; }
  .backdrop { position: fixed; inset: 0; background: rgb(0 0 0 / 0.35); display: grid; place-items: center; z-index: 70; padding: var(--sp-4); }
  .dialog { background: var(--surface); color: var(--text); border: 1px solid var(--border); border-radius: var(--r-lg); padding: var(--sp-4) var(--sp-5); max-width: 520px; width: 100%; display: grid; gap: var(--sp-3); box-shadow: var(--shadow-lg); }
  .dialog h2 { margin: 0; }
  .dialog p { margin: 0; white-space: pre-wrap; overflow-wrap: anywhere; }
  .buttons { display: flex; gap: var(--sp-2); justify-content: flex-end; flex-wrap: wrap; margin-top: var(--sp-1); }
  .install-card { display: grid; gap: var(--sp-2); }
  .install-card h2, .install-card p { margin: 0; }
  .install-card code { overflow-wrap: anywhere; }
  .install-options { display: grid; gap: 6px; }
  .install-options .check { display: flex; gap: var(--sp-2); align-items: center; }

  .gpus { display: grid; grid-template-columns: repeat(auto-fill, minmax(280px, 1fr)); gap: var(--sp-3); }
  .gpu { border: 1px solid var(--border); border-radius: var(--r-md); padding: var(--sp-3); display: grid; gap: var(--sp-2); }
  .tag { font-size: var(--fs-xs); padding: 1px var(--sp-2); border-radius: var(--r-pill); border: 1px solid currentColor; text-transform: uppercase; }
  .tag.amd { color: var(--amd); }
  .tag.nvidia { color: var(--nvidia); }
  .tag.intel { color: var(--intel); }
  .bar { height: 8px; border-radius: var(--r-pill); background: var(--surface-2); overflow: hidden; }
  .fill { height: 100%; background: var(--accent); border-radius: var(--r-pill); transition: width 0.4s; }
</style>
