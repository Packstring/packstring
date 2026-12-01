<script lang="ts">
  import { onMount } from 'svelte';
  import { Clipboard, Events } from '@wailsio/runtime';
  import { ConfigService, CompanionService, ExploreService, InstallerService, LANService, SupervisorService, UIService } from '../bindings/github.com/packstring/packstring';
  import type { ConfigPreview, FirewallInfo, InstallInfo, LANInterface, LANKeyInfo, LANStatus, Settings, SupervisorInfo } from '../bindings/github.com/packstring/packstring/models';
  import { SupervisorStatus } from '../bindings/events';
  import { guardSave } from './saveGuardState.svelte';
  import ConfigDiff from './ConfigDiff.svelte';

  let { onInstallSetup }: { onInstallSetup?: () => void } = $props();

  let info = $state<SupervisorInfo | null>(null);
  let busy = $state(false);
  let actionError = $state('');
  let logs: string[] = $state([]);
  let showLogs = $state(false);
  let showSettings = $state(false);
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
  let installInfo = $state<InstallInfo | null>(null);
  let installError = $state('');
  let companionPreview = $state<ConfigPreview | null>(null);
  let companionBusy = $state(false);
  let companionError = $state('');

  const swState = $derived(info?.state ?? 'stopped');
  const canStart = $derived(!!info?.binary && (swState === 'stopped' || swState === 'crashed'));
  const running = $derived(swState === 'running');
  const serviceInstalled = $derived(info?.serviceInstalled ?? false);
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
    SupervisorService.GetSettings().then((s) => {
      settings = s;
      refreshLAN();
    });
    UIService.Version().then((v) => (version = v));
    InstallerService.Info().then((v) => (installInfo = v)).catch((e) => (installError = String(e)));
    const off = Events.On(SupervisorStatus, (e) => (info = e.data));
    const t = setInterval(() => {
      if (showLogs) refreshLogs();
      if (showSettings) refreshQueue();
    }, 1500);
    return () => {
      off();
      clearInterval(t);
    };
  });

  async function refreshLAN() {
    try {
      const [interfaces, keys, status] = await Promise.all([LANService.Interfaces(), LANService.ListKeys(), LANService.Status()]);
      lanInterfaces = interfaces ?? [];
      lanKeys = keys ?? [];
      lanStatus = status;
      if (settings) settings.lanKeys = lanKeys;
      [firewallRule, firewallInfo] = await Promise.all([LANService.FirewallStatus().catch(() => null), LANService.FirewallInfo().catch(() => null)]);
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
      if (showLogs) refreshLogs();
    }
  }

  async function save() {
    if (!settings) return;
    await run(() => SupervisorService.SaveSettings(settings!));
    if (!actionError) {
      await refreshLAN();
      generatedKey = '';
      showSettings = false;
    }
  }

  async function installService() {
    await run(SupervisorService.InstallService);
    if (!actionError) info = await SupervisorService.Info();
  }

  async function uninstallService() {
    await run(SupervisorService.UninstallService);
    if (!actionError) info = await SupervisorService.Info();
  }

  async function reopenInstallSetup() {
    try {
      await InstallerService.Reopen();
      onInstallSetup?.();
    } catch (e) {
      installError = String(e);
    }
  }

  async function removeShortcuts() {
    if (!window.confirm('Remove the Packstring shortcuts created by this app?')) return;
    try {
      await InstallerService.RemoveShortcuts();
      installInfo = await InstallerService.Info();
    } catch (e) {
      installError = String(e);
    }
  }

  let newKeyLabel = $state('');
  let confirmRevoke = $state('');
  let lanBusy = $state(false);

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
      await LANService.SaveKeySettings(key.id, key.priority || 'normal', Number(key.maxInFlight) || 4);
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

  function toggleSettings() {
    showSettings = !showSettings;
    if (!showSettings) {
      generatedKey = '';
      generatedKeyLabel = '';
      generatedKeyStatus = '';
    }
  }

  async function openReleases() {
    await ExploreService.OpenLink('https://github.com/Packstring/packstring/releases');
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

<section class="panel">
  <div class="row between">
    <div class="row">
      <h2>llama-swap</h2>
      <span class="pill {swState}">{swState}</span>
      {#if info?.version}<span class="muted small">{info.version}</span>{/if}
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
  {#if companionError}<p class="err">{companionError}</p>{/if}
  {#if info?.restoreMessage}<p class="restore-status {info.restoreState === 'failed' || info.restoreState === 'blocked' ? 'warn' : ''}">{info.restoreMessage}</p>{/if}

  <div class="muted small paths">
    <div>Binary: <code>{info?.binary || 'not found'}</code></div>
    <div>Config: <code>{info?.config || '–'}</code></div>
  </div>

  <div class="row">
    <button class="link" onclick={() => { showLogs = !showLogs; if (showLogs) refreshLogs(); }}>
      {showLogs ? 'Hide' : 'Show'} logs
    </button>
    <button class="link" onclick={toggleSettings}>
      {showSettings ? 'Hide' : 'Show'} settings
    </button>
  </div>

  <div class="companion-box">
    <div class="row between">
      <div>
        <strong>Packstring companion</strong>
        <p class="muted small">Packstring supplies placement; llama-swap keeps routing and runtime state.</p>
      </div>
      <button disabled={companionBusy || !running || !supports(273)} onclick={previewCompanion}>Write to llama-swap config</button>
    </div>
    <div class="companion-features" aria-label="llama-swap companion feature support">
      <span class:available={supports(276)}>Peers · {supports(276) ? 'available' : 'needs llama-swap v276 or newer'}</span>
      <span class:available={supports(273)}>Fit selectors · {supports(273) ? 'available' : 'needs llama-swap v273 or newer'}</span>
      <span class:available={supports(278)}>Metrics · {supports(278) ? 'available' : 'needs llama-swap v278 or newer'}</span>
    </div>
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
        Local listen address (loopback only)
        <input bind:value={settings.listen} placeholder="127.0.0.1:8080" />
      </label>
      {#if serviceInstalled}
        <div class="service-box">
          <strong>Windows service mode is on.</strong>
          <span class="muted small">llama-swap keeps serving after Packstring closes and starts at boot. It runs as its own low-rights Windows account, which can read only the llama-swap, build and model folders your config uses.</span>
          <label class="check"><input type="checkbox" bind:checked={settings.restoreLastModels} /> Reload the last models when the service starts</label>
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
      <label class="check"><input type="checkbox" bind:checked={settings.useBenchmarkSelection} /> Use comparable benchmark results to choose builds</label>
      <p class="muted small">When off, Packstring uses CUDA for NVIDIA, ROCm for AMD, and Vulkan as the fallback.</p>
      <div><button disabled={busy} onclick={save}>Save</button></div>
      <div class="about"><strong>About</strong> Packstring {version} · <button class="link" onclick={openReleases}>GitHub releases</button></div>
    </div>

    <div class="service-box install-settings">
      <strong>Packstring installation</strong>
      <span class="muted small">The first-run card installs a per-user copy and creates only the shortcuts you select.</span>
      <div class="row">
        <button disabled={busy} onclick={reopenInstallSetup}>Show installation setup</button>
        <button class="danger" disabled={busy || !installInfo?.createdShortcuts?.length} onclick={removeShortcuts}>Remove shortcuts</button>
      </div>
      {#if installInfo?.createdShortcuts?.length}<span class="muted small">Created: {installInfo.createdShortcuts.join(', ')}</span>{/if}
      {#if installError}<span class="err small">{installError}</span>{/if}
    </div>

    <div class="lan-section">
      <div class="row between">
        <div>
          <h3>Share on my network</h3>
          <p class="muted small">Lets OpenCode, Open WebUI, and other home or office devices use the chat API with a key.</p>
        </div>
        <label class="check"><input type="checkbox" bind:checked={settings.lanShare} /> Enable LAN sharing</label>
      </div>
      <div class="grid">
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
      <div><button disabled={lanBusy} onclick={saveSharing}>Save sharing</button> <span class="muted small">Restarts only the network gateway; loaded models stay loaded.</span></div>
      <div class="scheduler-box">
        <div class="row between"><strong>Batch model swaps</strong><label class="check"><input type="checkbox" bind:checked={settings.lanBatchSwaps} /> Keep a model resident while it is busy</label></div>
        <div class="grid">
          <label>Minimum dwell (seconds)<input type="number" min="0" bind:value={settings.lanSwapDwellSeconds} /></label>
          <label>Queue timeout (seconds)<input type="number" min="1" bind:value={settings.lanQueueTimeoutSeconds} /></label>
        </div>
        <div><button disabled={lanBusy} onclick={saveScheduling}>Save scheduling</button> <span class="muted small">Queued requests receive HTTP 503 after the timeout.</span></div>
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

      <div class="lan-warning"><strong>Home or office network only.</strong> Never expose this port to the internet or use port forwarding.</div>

      <div class="key-heading row between">
        <h4>Client keys</h4>
        <span class="row">
          <input bind:value={newKeyLabel} placeholder="Label, e.g. laptop" aria-label="Key label" />
          <button disabled={lanBusy} onclick={generateKey}>Generate key</button>
        </span>
      </div>
      {#if generatedKey}
        <div class="generated-key">
          <strong>Copy this key now. It will not be shown again.</strong>
          <code>{generatedKey}</code>
          <div class="row">
            <button onclick={copyGeneratedKey}>Copy</button>
            <button onclick={saveGeneratedKey}>Save…</button>
            {#if generatedKeyStatus}<span class="small {generatedKeyStatus === 'Copied' || generatedKeyStatus === 'Saved' ? 'ok' : 'err'}">{generatedKeyStatus}</span>{/if}
          </div>
        </div>
      {/if}
      {#if lanKeys.length === 0}
        <p class="muted small">No keys yet. LAN sharing will not start until you generate one.</p>
      {:else}
        <div class="key-list">
          {#each lanKeys as key (key.id)}
            <div class="key-row">
              <span><strong>{key.label}</strong> <span class="muted">· ends …{key.last4}</span></span>
              <span class="key-options">
                <label>Priority <select bind:value={key.priority} onchange={() => saveKeySettings(key)}><option value="high">high</option><option value="normal">normal</option><option value="low">low</option></select></label>
                <label>Concurrent <input type="number" min="1" max="100" bind:value={key.maxInFlight} onchange={() => saveKeySettings(key)} /></label>
              </span>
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
        <p class="small fw-note"><strong>{fw}</strong> is your firewall, so Windows Firewall rules don't apply. In {fw}, allow inbound TCP port <code>{settings.lanPort || 8081}</code> for <code>{firewallInfo.program || 'Packstring.exe'}</code>, or for your home network.</p>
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
    </div>
  {/if}

  {#if showLogs}
    <pre class="logs">{logs.length ? logs.join('\n') : '(no output yet)'}</pre>
  {/if}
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
  .panel { background: var(--panel); border: 1px solid var(--border); border-radius: 10px; padding: 16px; display: grid; gap: 10px; }
  .row { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .between { justify-content: space-between; }
  h2 { font-size: 16px; margin: 0; }
  .muted { color: var(--muted); }
  .small { font-size: 12px; }
  .version-warning { color: var(--warn); }
  .err { color: var(--err); margin: 0; }
  .restore-status { color: var(--ok); margin: 0; font-size: 12px; }
  .restore-status.warn { color: var(--warn); }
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
  .lan-section { display: grid; gap: 12px; border-top: 1px solid var(--border); padding-top: 14px; }
  .scheduler-box, .queue-box { display: grid; gap: 8px; border: 1px solid var(--border); border-radius: 6px; padding: 9px 10px; }
  .queue-box h4 { margin: 0; }
  .queue-row { display: grid; grid-template-columns: minmax(140px, 1fr) minmax(100px, 1fr) auto; gap: 10px; border-top: 1px solid var(--border); padding-top: 5px; font-size: 12px; }
  .lan-section h3, .lan-section h4 { margin: 0; }
  .lan-section p { margin: 2px 0 0; }
  select { padding: 6px 8px; border: 1px solid var(--border); border-radius: 6px; background: var(--bg); }
  .lan-warning { border: 1px solid var(--warn); color: var(--warn); border-radius: 6px; padding: 8px 10px; font-size: 12px; }
  .generated-key { display: grid; gap: 5px; border: 1px solid var(--ok); border-radius: 6px; padding: 9px; }
  .generated-key code { user-select: all; overflow-wrap: anywhere; }
  .key-list { display: grid; gap: 6px; }
  .key-row { display: flex; justify-content: space-between; gap: 12px; align-items: center; border-bottom: 1px solid var(--border); padding: 5px 0; flex-wrap: wrap; }
  .key-options { display: flex; gap: 8px; align-items: center; }
  .key-options label { display: flex; align-items: center; gap: 4px; font-size: 12px; color: var(--muted); }
  .key-options input, .key-options select { width: 88px; padding: 4px 6px; }
  .danger { color: var(--err); }
  .ok { color: var(--ok); }
  .firewall { gap: 10px; }
  .fw-note code { word-break: break-all; }
  .service-box { display: grid; gap: 5px; grid-column: 1 / -1; border: 1px solid var(--border); border-radius: 6px; padding: 9px 10px; }
  .companion-box { display: grid; gap: 8px; border-top: 1px solid var(--border); padding-top: 12px; }
  .companion-features { display: flex; gap: 8px; flex-wrap: wrap; color: var(--muted); font-size: 12px; }
  .companion-features span { border: 1px solid var(--border); border-radius: 999px; padding: 2px 8px; }
  .companion-features span.available { color: var(--ok); border-color: var(--ok); }
</style>
