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
  import { ConfigService, GPUService, InstallerService, RemoteHostsService, UIService } from '../bindings/github.com/packstring/packstring';
  import type { ConfigRejection, InstallInfo, InstallOptions, SavedHost } from '../bindings/github.com/packstring/packstring/models';
  import { ConfigRejected } from '../bindings/events';
  import { guardSave } from './saveGuardState.svelte';

  // "#config" / "#overview" / "#models" / "#catalog" / "#explore" / "#logs" / "#performance" / "#history" opens that tab directly; GPU lanes is home.
  type Tab = 'lanes' | 'models' | 'catalog' | 'explore' | 'overview' | 'config' | 'logs' | 'performance' | 'history';
  const hashTab = location.hash.slice(1);
  const startTab: Tab = (['config', 'overview', 'models', 'catalog', 'explore', 'logs', 'performance', 'history'] as const).find((t) => t === hashTab) ?? 'lanes';
  let exploreMounted = $state(startTab === 'explore');
  let tab = $state<Tab>(startTab);
  let configMounted = $state(startTab === 'config');
  let rejection = $state<ConfigRejection | null>(null);
  let rollbackBusy = $state(false);
  let rollbackError = $state('');
  let installInfo = $state<InstallInfo | null>(null);
  let installOptions = $state<InstallOptions>({ desktopShortcut: false, startMenuShortcut: true, startWhenDone: true });
  let installBusy = $state(false);
  let installError = $state('');
  const openConfig = () => { tab = 'config'; configMounted = true; };
  // Paired hosts (read-only). '' is this PC; the selector shows only when
  // at least one host is paired.
  let hosts = $state<SavedHost[]>([]);
  let hostID = $state('');
  const remoteHost = $derived(hosts.find((h) => h.id === hostID) ?? null);
  const remote = $derived(remoteHost !== null);
  async function refreshHosts() {
    try {
      const next = (await RemoteHostsService.List()) ?? [];
      // Replace the list only when it changed: swapping the options of an
      // open <select> (this runs on focus) can close or reset it.
      const same = next.length === hosts.length && next.every((h, i) => h.id === hosts[i].id && h.label === hosts[i].label && h.sshHost === hosts[i].sshHost && h.problem === hosts[i].problem);
      if (!same) hosts = next;
    } catch {
      /* keep the last list */
    }
  }
  // "+ Add model" on a lane opens Models with that GPU chosen.
  let preselect = $state<number | null>(null);
  let modelsKey = $state(0);
  const openModels = (gpu: number | null) => { preselect = gpu; modelsKey++; tab = 'models'; };
  // A diagnosis's "Show in Logs" opens Logs filtered to that model.
  let logsModel = $state('');
  let logsKey = $state(0);
  const openLogs = (model: string) => { logsModel = model; logsKey++; tab = 'logs'; };

  async function refreshInstallInfo() {
    try {
      installInfo = await InstallerService.Info();
      installError = '';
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

<main class:wide={remote || tab === 'config' || tab === 'models' || tab === 'catalog' || tab === 'explore' || tab === 'logs' || tab === 'history'}>
  <header class:with-hosts={hosts.length > 0}>
    <h1>Packstring</h1>
    {#if hosts.length}
      <label class="host-pick" title="Which machine to show. Paired hosts are read-only.">
        <span class="sr-only">Host</span>
        <select bind:value={hostID} onfocus={refreshHosts}>
          <option value="">This PC</option>
          {#each hosts as h (h.id)}
            <option value={h.id} disabled={!!h.problem} title={h.problem || h.sshHost}>{h.label}{h.label !== h.sshHost ? ` (${h.sshHost})` : ''}{h.problem ? ' – needs pairing' : ''}</option>
          {/each}
        </select>
      </label>
    {/if}
    <nav hidden={remote}>
      <button class:active={tab === 'lanes'} onclick={() => (tab = 'lanes')}>GPU lanes</button>
      <button class:active={tab === 'performance'} onclick={() => (tab = 'performance')}>Performance</button>
      <button class:active={tab === 'history'} onclick={() => (tab = 'history')}>History</button>
      <button class:active={tab === 'models'} onclick={() => openModels(null)}>Models</button>
      <button class:active={tab === 'catalog'} onclick={() => (tab = 'catalog')} title="Models on this PC and every paired host, with their LAN URLs">Catalog</button>
      <button class:active={tab === 'explore'} onclick={() => { tab = 'explore'; exploreMounted = true; }}>Explore</button>
      <button class:active={tab === 'overview'} onclick={() => (tab = 'overview')}>llama-swap</button>
      <button class:active={tab === 'config'} onclick={openConfig}>Config</button>
      <button class:active={tab === 'logs'} onclick={() => openLogs('')}>Logs</button>
    </nav>
    <!-- One group, pushed right: when the row is full it wraps with the tabs
         as a unit instead of being clipped at the window edge. -->
    <div class="header-end">
    <span class="muted">early preview</span>
    <div class="zoom" role="group" aria-label="Text size">
      <button onclick={() => zoomBy(-1)} disabled={zoom <= 0.5} title="Smaller text (Ctrl+−)" aria-label="Smaller text">A−</button>
      <button class="pct" onclick={() => zoomBy(0)} title="Reset text size (Ctrl+0)">{Math.round(zoom * 100)}%</button>
      <button onclick={() => zoomBy(1)} disabled={zoom >= 2} title="Larger text (Ctrl++)" aria-label="Larger text">A+</button>
    </div>
    </div>
  </header>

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

  <div class="tab" hidden={tab !== 'overview' || remote}>
  <LlamaSwapPanel onInstallSetup={refreshInstallInfo} />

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
  main { max-width: 1100px; margin: 0 auto; padding: 20px 16px 40px; display: grid; gap: 16px; }
  main.wide { max-width: 1500px; }
  .tab { display: grid; gap: 16px; }
  .tab[hidden] { display: none; }
  /* Wraps as whole groups (title, host, tabs, text size) rather than
     squeezing them: tab labels never break mid-label and nothing is clipped. */
  header { display: flex; align-items: center; flex-wrap: wrap; gap: 8px 16px; }
  h1 { white-space: nowrap; }
  .sr-only { position: absolute; width: 1px; height: 1px; overflow: hidden; clip-path: inset(50%); white-space: nowrap; }
  nav { display: flex; flex-wrap: wrap; gap: 4px; }
  nav button { white-space: nowrap; }
  /* With the host picker there's no room for everything on one row at the
     app's content width, so the tabs get a row of their own under the title,
     picker and text size. */
  header.with-hosts nav { order: 1; flex-basis: 100%; }
  .header-end { margin-left: auto; display: flex; align-items: center; gap: 16px; white-space: nowrap; }
  nav[hidden] { display: none; }
  .host-pick { display: flex; align-items: center; gap: 6px; white-space: nowrap; }
  .host-pick select { max-width: 180px; text-overflow: ellipsis; padding: 4px 8px; border: 1px solid var(--border); border-radius: 6px; background: var(--panel); color: var(--text); }
  nav button { border: 1px solid transparent; background: none; padding: 5px 12px; border-radius: 6px; cursor: pointer; color: var(--muted); }
  nav button.active { border-color: var(--border); background: var(--panel); color: var(--text); }
  .zoom { display: flex; align-items: center; border: 1px solid var(--border); border-radius: 6px; overflow: hidden; }
  .zoom button { border: none; border-radius: 0; padding: 4px 9px; background: var(--panel); color: var(--muted); }
  .zoom button:hover:not(:disabled) { color: var(--text); }
  .zoom button:disabled { opacity: 0.4; cursor: default; }
  .zoom .pct { min-width: 52px; font-variant-numeric: tabular-nums; border-left: 1px solid var(--border); border-right: 1px solid var(--border); }
  h1 { font-size: 20px; }
  h2 { font-size: 16px; margin-bottom: 10px; }
  .panel { background: var(--panel); border: 1px solid var(--border); border-radius: 10px; padding: 16px; }
  .row { display: flex; align-items: center; gap: 8px; }
  .between { justify-content: space-between; }
  .muted { color: var(--muted); }
  .small { font-size: 12px; }
  .err { color: var(--err); margin: 6px 0; }
  .warn { color: var(--warn); margin: 6px 0; }
  .backdrop { position: fixed; inset: 0; background: rgb(0 0 0 / 0.35); display: grid; place-items: center; z-index: 70; padding: 16px; }
  .dialog { background: var(--panel); color: var(--text); border: 1px solid var(--border); border-radius: 10px; padding: 18px 20px; max-width: 520px; width: 100%; display: grid; gap: 10px; box-shadow: 0 10px 30px rgb(0 0 0 / 0.25); }
  .dialog h2 { font-size: 16px; margin: 0; }
  .dialog p { margin: 0; white-space: pre-wrap; overflow-wrap: anywhere; }
  .buttons { display: flex; gap: 8px; justify-content: flex-end; flex-wrap: wrap; margin-top: 4px; }
  .dialog button { padding: 5px 12px; border: 1px solid var(--border); border-radius: 6px; background: var(--bg); color: var(--text); cursor: pointer; }
  .dialog button.primary { background: var(--accent); border-color: var(--accent); color: #fff; }
  .dialog button:disabled { opacity: 0.45; cursor: default; }
  .install-card { display: grid; gap: 9px; }
  .install-card h2, .install-card p { margin: 0; }
  .install-card code { overflow-wrap: anywhere; }
  .install-options { display: grid; gap: 6px; }
  .install-options .check { display: flex; gap: 8px; align-items: center; }
  .install-card button { padding: 5px 12px; border: 1px solid var(--border); border-radius: 6px; background: var(--bg); color: var(--text); cursor: pointer; }
  .install-card button.primary { background: var(--accent); border-color: var(--accent); color: #fff; }
  .install-card button.link { border: none; background: none; color: var(--accent); padding: 0; }
  .install-card button:disabled { opacity: 0.45; cursor: default; }

  .gpus { display: grid; grid-template-columns: repeat(auto-fill, minmax(280px, 1fr)); gap: 12px; }
  .gpu { border: 1px solid var(--border); border-radius: 8px; padding: 12px; display: grid; gap: 8px; }
  .tag { font-size: 11px; padding: 2px 8px; border-radius: 999px; border: 1px solid currentColor; text-transform: uppercase; }
  .tag.amd { color: var(--amd); }
  .tag.nvidia { color: var(--nvidia); }
  .bar { height: 10px; border-radius: 5px; background: var(--code-bg); overflow: hidden; }
  .fill { height: 100%; background: var(--accent); transition: width 0.4s; }
  button { padding: 5px 12px; border: 1px solid var(--border); border-radius: 6px; background: var(--bg); cursor: pointer; }
</style>
