<script lang="ts">
  import { onMount } from 'svelte';
  import { Clipboard, Events } from '@wailsio/runtime';
  import { ExploreService, InstallerService, LANService, SupervisorService, UIService } from '../bindings/github.com/packstring/packstring';
  import type { FirewallInfo, InstallInfo, LANInterface, LANKeyInfo, LANStatus, Settings, SupervisorInfo } from '../bindings/github.com/packstring/packstring/models';
  import { SupervisorStatus } from '../bindings/events';

  // installInfo is App's copy; onInstallChange asks App to reload it after a change here.
  let { installInfo = null, onInstallChange, active = false }: { installInfo?: InstallInfo | null; onInstallChange?: () => Promise<void> | void; active?: boolean } = $props();

  let info = $state<SupervisorInfo | null>(null);
  let busy = $state(false);
  let actionError = $state('');
  let settings = $state<Settings | null>(null);
  let lanInterfaces = $state<LANInterface[]>([]);
  let lanKeys = $state<LANKeyInfo[]>([]);
  let lanStatus = $state<LANStatus | null>(null);
  let firewallRule = $state<boolean | null>(null);
  let firewallInfo = $state<FirewallInfo | null>(null); // third-party firewall, if any (#127)
  let lanError = $state('');
  let generatedKey = $state('');
  let generatedKeyLabel = $state('');
  let generatedKeyStatus = $state('');
  let lanNotice = $state(''); // e.g. sharing turned off by revoking the last key
  let version = $state('dev');
  let installError = $state('');

  const serviceInstalled = $derived(info?.serviceInstalled ?? false);
  const versionLabel = (value: string) => value && /^v/i.test(value) ? value : `v${value}`;

  onMount(() => {
    SupervisorService.Info().then((i) => (info = i));
    SupervisorService.GetSettings().then((s) => {
      settings = s;
      refreshLAN();
    });
    UIService.Version().then((v) => (version = v));
    const off = Events.On(SupervisorStatus, (e) => (info = e.data));
    const t = setInterval(() => {
      if (active) refreshQueue();
    }, 1500);
    return () => {
      off();
      clearInterval(t);
      window.clearTimeout(copyTimeout);
    };
  });

  async function refreshLAN() {
    try {
      const [interfaces, keys, status, fwRule, fwInfo] = await Promise.all([
        LANService.Interfaces(),
        LANService.ListKeys(),
        LANService.Status(),
        LANService.FirewallStatus().catch(() => null),
        LANService.FirewallInfo().catch(() => null),
      ]);
      lanInterfaces = interfaces ?? [];
      lanKeys = keys ?? [];
      lanStatus = status;
      if (settings) settings.lanKeys = lanKeys;
      firewallRule = fwRule;
      firewallInfo = fwInfo;
      lanError = '';
    } catch (e) {
      lanError = String(e);
    }
  }

  // The timer only needs the status (it carries the waiting requests);
  // refreshing keys or the firewall rule would overwrite fields being edited
  // and start netsh every few seconds.
  async function refreshQueue() {
    try {
      lanStatus = await LANService.Status();
    } catch {
      // keep the last status; refreshLAN reports errors
    }
  }

  async function run(fn: () => Promise<unknown>) {
    busy = true;
    actionError = '';
    try {
      await fn();
    } catch (e) {
      actionError = String(e);
    } finally {
      busy = false;
    }
  }

  async function save() {
    if (!settings) return;
    await run(() => SupervisorService.SaveSettings(settings!));
    if (!actionError) {
      await refreshLAN();
      generatedKey = '';
    }
  }

  async function installService() {
    await run(SupervisorService.InstallService);
    if (!actionError) info = await SupervisorService.Info();
  }

  async function updateService() {
    await run(SupervisorService.UpdateService);
    if (!actionError) info = await SupervisorService.Info();
  }

  async function uninstallService() {
    await run(SupervisorService.UninstallService);
    if (!actionError) info = await SupervisorService.Info();
  }

  async function reopenInstallSetup() {
    try {
      await InstallerService.Reopen();
      await onInstallChange?.();
    } catch (e) {
      installError = String(e);
    }
  }

  async function removeShortcuts() {
    if (!window.confirm('Remove the Packstring shortcuts created by this app?')) return;
    try {
      await InstallerService.RemoveShortcuts();
      await onInstallChange?.();
    } catch (e) {
      installError = String(e);
    }
  }

  let uninstallNote = $state('');
  async function uninstallPackstring() {
    const running = installInfo?.runningInstalled;
    const what = [
      installInfo?.installed ? `the installed copy in ${installInfo.installedPath}` : '',
      installInfo?.createdShortcuts?.length ? 'the shortcuts Packstring created' : '',
    ].filter(Boolean).join(' and ');
    const msg = `Uninstall Packstring? This removes ${what}.` +
      (running ? ' Packstring will quit, and the copy is deleted once it has closed.' : '') +
      ' Your settings, downloaded llama.cpp builds, models and config.yaml are kept.';
    if (!window.confirm(msg)) return;
    installError = '';
    uninstallNote = '';
    try {
      const result = await InstallerService.Uninstall();
      if (result.quitting) {
        uninstallNote = 'Uninstalled. Packstring is closing.';
        return;
      }
      await onInstallChange?.();
      uninstallNote = 'Uninstalled.' + (result.kept?.length ? ` Kept: ${result.kept.join(', ')}. Delete these folders yourself if you no longer need them.` : '');
    } catch (e) {
      installError = String(e);
    }
  }

  let newKeyLabel = $state('');
  let confirmRevoke = $state('');
  let lanBusy = $state(false);
  let expandedKeys = $state<Record<string, boolean>>({});

  const keyUsage = (id: string) => lanStatus?.usage?.find((item) => item.keyId === id);
  // "at least" when some replies reported no token usage.
  const tokenText = (u: { promptTokens?: number | null; generatedTokens?: number | null; tokensPartial?: boolean } | undefined) =>
    `${u?.tokensPartial ? 'at least ' : ''}${((u?.promptTokens ?? 0) + (u?.generatedTokens ?? 0)).toLocaleString()}`;

  async function saveSharing() {
    if (!settings) return;
    lanBusy = true;
    lanError = '';
    lanNotice = '';
    let saveErr = '';
    try {
      await LANService.SaveSharing(settings.lanShare, settings.lanAddress, Number(settings.lanPort) || 8081);
    } catch (e) {
      saveErr = String(e);
    } finally {
      lanBusy = false;
      await refreshLAN();
      if (saveErr) lanError = saveErr; // refreshLAN clears lanError when it succeeds
    }
  }

  async function generateKey() {
    lanError = '';
    lanNotice = '';
    generatedKeyStatus = '';
    try {
      const created = await LANService.GenerateKey(newKeyLabel);
      newKeyLabel = '';
      generatedKey = created.key;
      generatedKeyLabel = created.info?.label ?? '';
      lanKeys = [...lanKeys, created.info];
      if (settings) settings.lanKeys = lanKeys;
      await refreshLAN();
    } catch (e) {
      lanError = String(e);
    }
  }

  let copyTimeout: number | undefined;
  async function copyGeneratedKey() {
    if (!generatedKey) return;
    try {
      try {
        await Clipboard.SetText(generatedKey);
      } catch {
        if (!navigator.clipboard) throw new Error('clipboard unavailable');
        await navigator.clipboard.writeText(generatedKey);
      }
      generatedKeyStatus = 'Copied';
      // A new click restarts the timer rather than an old one clearing it early.
      window.clearTimeout(copyTimeout);
      copyTimeout = window.setTimeout(() => {
        if (generatedKeyStatus === 'Copied') generatedKeyStatus = '';
      }, 2500);
    } catch {
      generatedKeyStatus = 'Could not copy the key. Select it and copy manually.';
    }
  }

  async function saveGeneratedKey() {
    if (!generatedKey) return;
    try {
      const path = await LANService.SaveKey(generatedKeyLabel, generatedKey);
      if (path) generatedKeyStatus = 'Saved';
    } catch (e) {
      generatedKeyStatus = `Could not save the key: ${String(e)}`;
    }
  }

  async function revokeKey(key: LANKeyInfo) {
    confirmRevoke = '';
    lanError = '';
    lanNotice = '';
    let revokeErr = '';
    try {
      await LANService.RevokeKey(key.id);
    } catch (e) {
      revokeErr = String(e);
    }
    // The key may be gone even when the call reports an error (restarting the
    // gateway afterwards can fail), so always show the list as it is now, and
    // decide from that list whether sharing went off with the last key.
    await refreshLAN();
    if (lanKeys.length === 0 && settings?.lanShare) {
      settings.lanShare = false;
      lanNotice = 'That was the last key, so LAN sharing is now off. Generate a key and enable sharing to turn it back on.';
    }
    if (revokeErr) lanError = revokeErr; // refreshLAN clears lanError when it succeeds
  }

  async function saveKeySettings(key: LANKeyInfo) {
    lanError = '';
    try {
      await LANService.SaveKeySettings(key.id, key.priority || 'normal', Number(key.maxInFlight) || 4, Number(key.tokensPerDay) || 0, Number(key.requestsPerMinute) || 0, Number(key.concurrentRequests) || 0);
      await refreshLAN();
    } catch (e) {
      lanError = String(e);
    }
  }

  async function saveScheduling() {
    if (!settings) return;
    lanBusy = true;
    lanError = '';
    try {
      await LANService.SaveScheduling(settings.lanBatchSwaps, Number(settings.lanSwapDwellSeconds) || 0, Number(settings.lanQueueTimeoutSeconds) || 180);
      await refreshLAN();
    } catch (e) {
      lanError = String(e);
    } finally {
      lanBusy = false;
    }
  }

  // Both wait for the administrator prompt and netsh to finish.
  async function firewallAction(fn: () => Promise<void>) {
    lanBusy = true;
    lanError = '';
    try {
      await fn();
    } catch (e) {
      lanError = String(e);
    } finally {
      firewallRule = await LANService.FirewallStatus().catch(() => null);
      lanBusy = false;
    }
  }
  const addFirewallRule = () => firewallAction(() => LANService.AddFirewallRule());
  const removeFirewallRule = () => firewallAction(() => LANService.RemoveFirewallRule());

  async function openReleases() {
    await ExploreService.OpenLink('https://github.com/Packstring/packstring/releases');
  }
</script>

<header class="page-head">
  <div>
    <h1>Settings</h1>
    <p>Configure llama-swap, sharing, installation shortcuts and Packstring details.</p>
  </div>
</header>

{#if actionError}<p class="err" role="alert">{actionError}</p>{/if}

<section class="card settings-card">
  <div class="card-head">
    <div>
      <h2>llama-swap</h2>
      <p>Choose the local executable and config file, then set how llama-swap starts.</p>
    </div>
  </div>
  {#if settings}
    <div class="settings-grid">
      <label class="wide">
        llama-swap.exe path (empty = auto-detect: PATH, winget, app folder)
        <input bind:value={settings.llamaSwapPath} placeholder="auto-detect" />
      </label>
      <label class="wide">
        config.yaml path (empty = %APPDATA%\Packstring\config.yaml)
        <input bind:value={settings.configPath} placeholder="default" />
      </label>
      <label>
        Local listen address (loopback only)
        <input bind:value={settings.listen} placeholder="127.0.0.1:8080" />
      </label>
      {#if serviceInstalled}
        <div class="service-box">
          <strong>Windows service mode is on.</strong>
          <span class="muted small">llama-swap keeps serving after Packstring closes and starts at boot. It runs as its own low-rights Windows account, which can read only the llama-swap, build and model folders your config uses.</span>
          <label class="check"><input type="checkbox" bind:checked={settings.restoreLastModels} /> Reload the last models when the service starts</label>
          {#if info?.serviceUpdateAvailable}
            <p class="small warn">Service is on {versionLabel(info.servicePackstringVersion)}, app is {versionLabel(version)}.</p>
            <button class="primary" disabled={busy} onclick={updateService}>Update service</button>
          {/if}
          <button disabled={busy} onclick={uninstallService}>Uninstall Windows service</button>
        </div>
      {:else}
        <label class="check"><input type="checkbox" bind:checked={settings.autoStart} /> Start llama-swap when Packstring opens</label>
        <div class="service-box">
          <strong>Run llama-swap unattended</strong>
          <span class="muted small">Install a Windows service to keep llama-swap running after Packstring closes or you log out. Windows asks for administrator permission once.</span>
          <button disabled={busy || !info?.binary} onclick={installService}>Install Windows service</button>
        </div>
      {/if}
      <label class="check wide"><input type="checkbox" bind:checked={settings.useBenchmarkSelection} /> Use comparable benchmark results to choose builds</label>
      <p class="muted small field-note">When off, Packstring uses CUDA for NVIDIA, ROCm for AMD, and Vulkan for Intel or as the fallback.</p>
      <div><button class="primary" disabled={busy} onclick={save}>Save</button></div>
    </div>
  {:else}
    <p class="muted">Loading settings…</p>
  {/if}
</section>

<section class="card share-card">
  <div class="card-head">
    <div>
      <h2>Share on my network</h2>
      <p>Lets OpenCode, Open WebUI, and other home or office devices use the chat API with a key.</p>
    </div>
    {#if settings}<label class="check"><input type="checkbox" bind:checked={settings.lanShare} /> Enable LAN sharing</label>{/if}
  </div>
  <div class="notice warn-box"><strong>Home or office network only.</strong> Never expose this port to the internet or use port forwarding.</div>
  {#if settings}
    <div class="lan-grid">
      <label>
        Network interface
        <select bind:value={settings.lanAddress}>
          <option value="">Choose an interface</option>
          {#each lanInterfaces as iface}
            <option value={iface.address}>{iface.name} · {iface.address}</option>
          {/each}
        </select>
      </label>
      <label>
        Port
        <input type="number" min="1" max="65535" bind:value={settings.lanPort} />
      </label>
    </div>
    <div class="inline-action"><button disabled={lanBusy} onclick={saveSharing}>Save sharing</button> <span class="muted small">Restarts only the network gateway; loaded models stay loaded.</span></div>
    <div class="scheduler-box">
      <div class="row between"><strong>Batch model swaps</strong><label class="check"><input type="checkbox" bind:checked={settings.lanBatchSwaps} /> Keep a model resident while it is busy</label></div>
      <div class="lan-grid">
        <label>Minimum dwell (seconds)<input type="number" min="0" bind:value={settings.lanSwapDwellSeconds} /></label>
        <label>Queue timeout (seconds)<input type="number" min="1" bind:value={settings.lanQueueTimeoutSeconds} /></label>
      </div>
      <div class="inline-action"><button disabled={lanBusy} onclick={saveScheduling}>Save scheduling</button> <span class="muted small">Queued requests receive HTTP 503 after the timeout.</span></div>
    </div>
    {#if lanStatus?.running}<p class="small ok">{serviceInstalled ? 'Sharing is on through the Windows service.' : 'Sharing is on.'}</p>{/if}

    {#if lanStatus?.queue?.length}
      <div class="queue-box">
        <h4>Waiting requests ({lanStatus.queue.length})</h4>
        {#each lanStatus.queue as item}
          <div class="queue-row"><strong>{item.model}</strong><span>{item.keyLabel || 'Unnamed key'}</span><span class="muted">{item.priority} · {item.age}</span></div>
        {/each}
      </div>
    {/if}

    <div class="key-heading row between">
      <h4>Client keys</h4>
      <span class="row">
        <input bind:value={newKeyLabel} placeholder="Label, e.g. laptop" aria-label="Key label" />
        <button disabled={lanBusy} onclick={generateKey}>Generate key</button>
      </span>
    </div>
    {#if generatedKey}
      <div class="notice accent-box generated-key">
        <strong>Copy this key now. It will not be shown again.</strong>
        <code>{generatedKey}</code>
        <div class="row">
          <button onclick={copyGeneratedKey}>Copy</button>
          <button onclick={saveGeneratedKey}>Save…</button>
          {#if generatedKeyStatus}<span class="small" class:ok={generatedKeyStatus === 'Copied' || generatedKeyStatus === 'Saved'} class:err={generatedKeyStatus !== 'Copied' && generatedKeyStatus !== 'Saved'}>{generatedKeyStatus}</span>{/if}
        </div>
      </div>
    {/if}
    {#if lanKeys.length === 0}
      <p class="muted small">No keys yet. LAN sharing will not start until you generate one.</p>
    {:else}
      <div class="key-list">
        {#each lanKeys as key (key.id)}
          {@const usage = keyUsage(key.id)}
          <div class="key-row">
            <span><strong>{key.label}</strong> <span class="muted">· ends …{key.last4}</span></span>
            <span class="key-usage">Today: {usage?.requests ?? 0} requests · {tokenText(usage)} tokens
              {#if usage?.models?.length}<button class="link small" aria-expanded={expandedKeys[key.id] ?? false} onclick={() => (expandedKeys[key.id] = !expandedKeys[key.id])}>{expandedKeys[key.id] ? 'Hide models' : 'By model'}</button>{/if}
            </span>
            <span class="key-options">
              <label>Priority <select bind:value={key.priority} onchange={() => saveKeySettings(key)}><option value="high">high</option><option value="normal">normal</option><option value="low">low</option></select></label>
              <label>Scheduler slots <input type="number" min="1" max="100" bind:value={key.maxInFlight} onchange={() => saveKeySettings(key)} /></label>
              <label>Tokens/day <input type="number" min="0" bind:value={key.tokensPerDay} onchange={() => saveKeySettings(key)} /></label>
              <label>Requests/min <input type="number" min="0" bind:value={key.requestsPerMinute} onchange={() => saveKeySettings(key)} /></label>
              <label>Concurrent limit <input type="number" min="0" bind:value={key.concurrentRequests} onchange={() => saveKeySettings(key)} /></label>
              <span class="muted small">0 = no limit</span>
            </span>
            {#if expandedKeys[key.id] && usage?.models?.length}
              <div class="model-usage">
                {#each usage.models as model}
                  <span><strong>{model.model}</strong> · {model.requests} requests · {tokenText(model)} tokens</span>
                {/each}
              </div>
            {/if}
            {#if confirmRevoke === key.id}<span class="row">Revoke? Apps using it lose access. <button class="danger" onclick={() => revokeKey(key)}>Revoke</button> <button onclick={() => (confirmRevoke = '')}>Cancel</button></span>{:else}<button class="danger" onclick={() => (confirmRevoke = key.id)}>Revoke</button>{/if}
          </div>
        {/each}
      </div>
    {/if}

    {#if settings.lanAddress}
      <p class="small">Client URL: <code>{lanStatus?.url || `http://${settings.lanAddress}:${settings.lanPort || 8081}/v1`}</code></p>
    {/if}
    {#if firewallInfo?.thirdParty?.length}
      {@const fw = firewallInfo.thirdParty.join(' and ')}
      <div class="notice warn-box fw-note"><strong>{fw}</strong> is your firewall, so Windows Firewall rules don't apply. In {fw}, allow inbound TCP port <code>{settings.lanPort || 8081}</code> for <code>{firewallInfo.program || 'Packstring.exe'}</code>, or for your home network.</div>
      {#if firewallRule}
        <div class="firewall row">
          <span class="small muted">An unused Windows Firewall rule is still present.</span>
          <button disabled={lanBusy} onclick={removeFirewallRule}>Remove rule</button>
        </div>
      {/if}
    {:else}
      <div class="firewall row">
        <span class="small">Firewall rule: {firewallRule === true ? 'present' : firewallRule === false ? 'not found' : 'unavailable'}</span>
        <button disabled={lanBusy} onclick={addFirewallRule}>{firewallRule ? `Set rule to port ${settings.lanPort || 8081}` : 'Add a firewall rule'}</button>
        <button disabled={lanBusy || firewallRule !== true} onclick={removeFirewallRule}>Remove rule</button>
        <span class="muted small">Windows asks for administrator permission.</span>
      </div>
    {/if}
    {#if lanStatus?.error}<p class="err">{lanStatus.error}</p>{/if}
    {#if lanNotice}<p class="muted small">{lanNotice}</p>{/if}
    {#if lanError}<p class="err">{lanError}</p>{/if}
  {/if}
</section>

<section class="card installation-card">
  <div class="card-head">
    <div>
      <h2>Installation</h2>
      {#if installInfo?.packageManager}
        <p>Installed with {installInfo.packageManager}. Update it with <code>{installInfo.packageManager === 'Scoop' ? 'scoop update packstring' : 'winget upgrade Packstring.Packstring'}</code>.</p>
      {:else}
        <p>The first-run setup installs a per-user copy and creates only the shortcuts you select. Uninstall removes both and keeps your settings, builds and models.</p>
      {/if}
    </div>
  </div>
  <div class="row">
    {#if !installInfo?.packageManager}<button disabled={busy} onclick={reopenInstallSetup}>Show installation setup</button>{/if}
    <button class="danger" disabled={busy || !installInfo?.createdShortcuts?.length} onclick={removeShortcuts}>Remove shortcuts</button>
    {#if !installInfo?.packageManager}
      <button class="danger" disabled={busy || installInfo?.serviceInstalled || (!installInfo?.installed && !installInfo?.createdShortcuts?.length)} onclick={uninstallPackstring}>Uninstall Packstring</button>
    {/if}
  </div>
  {#if installInfo?.serviceInstalled && !installInfo?.packageManager}<span class="muted small">Uninstall the Windows service above before uninstalling Packstring.</span>{/if}
  {#if uninstallNote}<span class="muted small">{uninstallNote}</span>{/if}
  {#if installInfo?.createdShortcuts?.length}<span class="muted small">Created: {installInfo.createdShortcuts.join(', ')}</span>{/if}
  {#if installError}<span class="err small">{installError}</span>{/if}
</section>

<section class="card about-card">
  <div class="card-head">
    <div>
      <h2>About</h2>
      <p>Packstring {version}</p>
    </div>
    <button class="link" onclick={openReleases}>GitHub releases</button>
  </div>
</section>

<style>
  .settings-card, .share-card, .installation-card, .about-card { display: grid; gap: var(--sp-3); }
  .settings-grid, .lan-grid { display: grid; grid-auto-rows: max-content; grid-template-columns: repeat(auto-fit, minmax(240px, 1fr)); gap: var(--sp-3); }
  .settings-grid label, .lan-grid label { display: grid; gap: var(--sp-1); color: var(--muted); font-size: var(--fs-sm); }
  .settings-grid .wide { grid-column: 1 / -1; }
  .field-note { grid-column: 1 / -1; margin: calc(var(--sp-2) * -1) 0 0; }
  .check { display: flex !important; align-items: center; gap: var(--sp-2); color: var(--text) !important; }
  .service-box, .scheduler-box, .queue-box { display: grid; gap: var(--sp-2); border: 1px solid var(--border); border-radius: var(--r-md); padding: var(--sp-3); }
  .service-box { grid-column: 1 / -1; }
  .service-box button { justify-self: start; }
  .check.wide { grid-column: 1 / -1; }
  .notice { border: 1px solid transparent; border-radius: var(--r-md); padding: var(--sp-3); font-size: var(--fs-sm); }
  .warn-box { background: var(--warn-soft); color: var(--warn); }
  .accent-box { background: var(--accent-soft); color: var(--accent); }
  .generated-key { display: grid; gap: var(--sp-2); }
  .generated-key code { user-select: all; overflow-wrap: anywhere; color: var(--text); }
  .inline-action { display: flex; align-items: center; gap: var(--sp-2); flex-wrap: wrap; }
  .queue-box h4, .share-card h4 { margin: 0; }
  .queue-row { display: grid; grid-template-columns: minmax(140px, 1fr) minmax(100px, 1fr) auto; gap: var(--sp-3); border-top: 1px solid var(--border); padding-top: var(--sp-2); font-size: var(--fs-sm); }
  .key-heading { padding-top: var(--sp-1); }
  .key-list { display: grid; gap: var(--sp-2); }
  .key-row { display: flex; justify-content: space-between; gap: var(--sp-3); align-items: center; border-bottom: 1px solid var(--border); padding: var(--sp-2) 0; flex-wrap: wrap; }
  .key-options { display: flex; gap: var(--sp-2); align-items: center; }
  .key-options label { display: flex; align-items: center; gap: var(--sp-1); color: var(--muted); font-size: var(--fs-sm); }
  .key-options input, .key-options select { width: 88px; }
  .key-usage { color: var(--muted); font-size: var(--fs-sm); }
  .model-usage { display: grid; grid-column: 1 / -1; gap: var(--sp-1); padding: var(--sp-2); background: var(--surface-2); color: var(--muted); font-size: var(--fs-sm); }
  .firewall { gap: var(--sp-3); }
  .fw-note code { word-break: break-all; color: inherit; }
  .err { margin: 0; }
  @media (max-width: 620px) {
    .queue-row { grid-template-columns: 1fr; gap: var(--sp-1); }
    .key-options { width: 100%; }
  }
</style>
