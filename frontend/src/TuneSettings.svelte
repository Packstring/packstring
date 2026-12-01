<script lang="ts">
  import { onMount } from 'svelte';
  import { errText } from './errText';
  import { ModelsService, PresetsService } from '../bindings/github.com/packstring/packstring';
  import ConfigDiff from './ConfigDiff.svelte';
  import { guardSave } from './saveGuardState.svelte';
  import type { ConfigPreview, QuickTuneStatus, TuneView } from '../bindings/github.com/packstring/packstring/models';
  import type { Version } from '../bindings/github.com/packstring/packstring/internal/tune/models';
  import type { Tuning } from '../bindings/github.com/packstring/packstring/internal/lanes/models';
  import type { Preset, Option } from '../bindings/github.com/packstring/packstring/internal/presets/models';

  let { modelID, onClose, onSaved }: { modelID: string; onClose: () => void; onSaved?: () => void } = $props();
  let view = $state<TuneView | null>(null);
  let settings = $state<Tuning>({} as Tuning);
  let selectedPreset = $state('');
  let preview = $state<ConfigPreview | null>(null);
  let busy = $state(false);
  let loading = $state(true);
  let error = $state('');
  let showSave = $state(false);
  let saveName = $state('');
  let saveDescription = $state('');
  let quick = $state<QuickTuneStatus>({ state: 'idle', error: '', progress: { modelID: '', state: 'idle', config: 0, configs: 0, run: 0, repeats: 3, message: '', error: '' } });
  let quickBusy = $state(false);
  let quickError = $state('');
  let quickPreview = $state<ConfigPreview | null>(null);
  let quickRollback = $state(false);
  let quickHistory = $state<Version[]>([]);
  let quickTimer: ReturnType<typeof setInterval> | undefined;

  onMount(() => {
    load();
    loadQuickHistory();
    return () => { if (quickTimer) clearInterval(quickTimer); };
  });

  async function load() {
    loading = true;
    error = '';
    try {
      const v = await ModelsService.Tune(modelID);
      view = v;
      settings = { ...(v.settings ?? {}) };
    } catch (e) {
      error = errText(e);
    } finally {
      loading = false;
    }
  }

  async function loadQuickHistory() {
    try { quickHistory = (await ModelsService.QuickTuneHistory(modelID)) ?? []; } catch { quickHistory = []; }
  }

  async function pollQuick() {
    try {
      quick = await ModelsService.QuickTuneStatus();
      if (quick.state !== 'running' && quickTimer) { clearInterval(quickTimer); quickTimer = undefined; }
      if (quick.state === 'finished' && quick.result) await loadQuickHistory();
    } catch (e) { quickError = errText(e); }
  }

  async function startQuickTune() {
    quickBusy = true; quickError = '';
    try {
      try {
        await ModelsService.StartQuickTune(modelID, false);
      } catch (e) {
        const message = errText(e);
        if (!message.toLowerCase().includes('confirm unloading') || !window.confirm(`${message}\n\nUnload those models and continue?`)) throw e;
        await ModelsService.StartQuickTune(modelID, true);
      }
      await pollQuick();
      if (quickTimer) clearInterval(quickTimer);
      quickTimer = setInterval(pollQuick, 1000);
    } catch (e) { quickError = errText(e); }
    finally { quickBusy = false; }
  }

  async function cancelQuickTune() { await ModelsService.CancelQuickTune(); await pollQuick(); }

  async function previewQuickTune() {
    quickBusy = true; quickError = '';
    try { quickRollback = false; quickPreview = await ModelsService.QuickTunePreview(modelID); }
    catch (e) { quickError = errText(e); }
    finally { quickBusy = false; }
  }

  async function previewRollback(index: number) {
    quickBusy = true; quickError = '';
    try { quickRollback = true; quickPreview = await ModelsService.QuickTuneRollbackPreview(modelID, index); }
    catch (e) { quickError = errText(e); }
    finally { quickBusy = false; }
  }

  async function saveQuickPreview() {
    const p = quickPreview; if (!p) return;
    if (!(await guardSave(quickRollback ? 'Roll back the Quick tune' : `Apply Quick tune to ${view?.name || modelID}`))) return;
    quickBusy = true; quickError = '';
    try {
      const r = quickRollback ? await ModelsService.SaveTune(modelID, p) : await ModelsService.SaveQuickTune(modelID, p);
      if (!r.tuned) { quickError = r.error || 'The config was not saved.'; return; }
      quickPreview = null; quickRollback = false; await loadQuickHistory(); onSaved?.();
    } catch (e) { quickError = errText(e); }
    finally { quickBusy = false; }
  }

  function setSetting(key: keyof Tuning, value: string) {
    settings = { ...settings, [key]: value };
  }

  const presetFields: Record<string, keyof Tuning> = {
    '--ctx-size': 'ctx',
    '--batch-size': 'batch',
    '--ubatch-size': 'ubatch',
    '--cache-type-k': 'kv',
    '--cache-type-v': 'kvV',
    '--flash-attn': 'flashAttn',
    '--gpu-layers': 'gpuLayers',
    '--n-cpu-moe': 'cpuMoe',
    '--threads': 'threads',
    '--parallel': 'parallel',
    '--temp': 'temp',
    '--top-p': 'topP',
    '--repeat-penalty': 'repeatPenalty',
  };

  function choosePreset() {
    const p = view?.presets?.find((x) => x.name === selectedPreset);
    if (!p) return;
    // Start from the model's current command, not earlier edits or the last
    // preset, so switching presets is clean; settings the preset doesn't
    // mention keep the model's own values instead of being removed.
    const next = { ...(view?.settings ?? settings) };
    for (const option of p.options ?? []) {
      const key = presetFields[option.flag];
      if (key && option.hasValue) next[key] = option.value ?? '';
    }
    settings = next;
  }

  function optionsFromSettings(): Option[] {
    const flags: [keyof Tuning, string][] = [
      ['ctx', '--ctx-size'], ['batch', '--batch-size'], ['ubatch', '--ubatch-size'],
      ['kv', '--cache-type-k'], ['kvV', '--cache-type-v'], ['flashAttn', '--flash-attn'],
      ['gpuLayers', '--gpu-layers'], ['cpuMoe', '--n-cpu-moe'], ['threads', '--threads'],
      ['parallel', '--parallel'], ['temp', '--temp'], ['topP', '--top-p'], ['repeatPenalty', '--repeat-penalty'],
    ];
    return flags.filter(([key]) => settings[key]).map(([key, flag]) => ({ flag, value: settings[key], hasValue: true }));
  }

  async function savePreset() {
    const name = saveName.trim();
    if (!name) {
      error = 'Enter a settings name.';
      return;
    }
    busy = true;
    error = '';
    try {
      await PresetsService.Save({ name, description: saveDescription.trim(), modelPath: view?.modelPath ?? '', options: optionsFromSettings(), builtIn: false });
      const v = await ModelsService.Tune(modelID);
      view = v;
      showSave = false;
      selectedPreset = name;
    } catch (e) {
      error = errText(e);
    } finally {
      busy = false;
    }
  }

  async function previewTune() {
    busy = true;
    error = '';
    try {
      preview = await ModelsService.PreviewTune(modelID, settings);
    } catch (e) {
      error = errText(e);
    } finally {
      busy = false;
    }
  }

  async function saveTune() {
    const p = preview;
    if (!p) return;
    if (!(await guardSave(`Tune ${view?.name || modelID}`))) return;
    busy = true;
    try {
      const result = await ModelsService.SaveTune(modelID, p);
      if (!result.tuned) {
        error = result.error || 'The settings were not saved.';
        return;
      }
      preview = null;
      onSaved?.();
      onClose();
    } catch (e) {
      error = errText(e);
    } finally {
      busy = false;
    }
  }
</script>

<div class="backdrop" role="presentation">
  <div class="dialog" role="dialog" aria-modal="true" aria-labelledby="tune-title">
    {#if loading}
      <h2 id="tune-title">Tune settings</h2>
      <p class="muted">Reading the model's llama-server command…</p>
    {:else if view}
      <div class="row between wrap">
        <div><h2 id="tune-title">Tune {view.name || view.id}</h2><p class="muted small">Changes are saved in config.yaml and llama-swap reloads this model.</p></div>
        <button onclick={onClose}>Close</button>
      </div>
      <div class="preset-row">
        <label class="field"><span class="lbl">Saved settings for this model</span>
          <select bind:value={selectedPreset} onchange={choosePreset}>
            <option value="">Choose a preset…</option>
            {#each view.presets ?? [] as p (p.name + p.modelPath)}<option value={p.name}>{p.name}{p.builtIn ? ' · built-in' : p.modelPath ? ' · this model' : ''}</option>{/each}
          </select>
        </label>
        <button onclick={() => { showSave = !showSave; saveName = `${view?.name || view?.id} settings`; saveDescription = ''; }}>Save current as preset…</button>
      </div>
      <section class="quick-box">
        <div class="row between wrap">
          <div><h3>Quick tune</h3><p class="muted small">A short measured sweep for this model and its current GPU placement.</p></div>
          <div class="row">
            {#if quick.state === 'running'}<button class="danger" disabled={quickBusy} onclick={cancelQuickTune}>Cancel</button>{:else}<button class="primary" disabled={quickBusy} onclick={startQuickTune}>Run Quick tune</button>{/if}
          </div>
        </div>
        {#if quick.state === 'running'}
          <p class="muted small">{quick.progress.message || 'Measuring…'} · config {quick.progress.config || 1} of {quick.progress.configs || '?'} · run {quick.progress.run || 1} of {quick.progress.repeats || 3}</p>
        {:else if quick.state === 'failed'}<p class="err small">{quick.error || 'Quick tune failed.'}</p>
        {:else if quick.state === 'cancelled'}<p class="muted small">Quick tune cancelled.</p>{/if}
        {#if quick.result && quick.result.modelID === modelID}
          <div class="quick-result">
            <div><strong>{quick.result.improved ? 'Improvement found' : 'No improvement found'}</strong> <span class="chip">{quick.result.regime}</span></div>
            <p class="small">Generation {quick.result.best.generationTokS.toFixed(1)} tok/s vs {quick.result.default.generationTokS.toFixed(1)} default · noise {quick.result.best.generationNoise.toFixed(1)} / {quick.result.default.generationNoise.toFixed(1)}</p>
            <p class="small">Prompt {quick.result.best.promptTokS.toFixed(1)} tok/s · quality: {quick.result.quality} · {quick.result.reason}</p>
            {#if quick.result.headroom?.length}<p class="muted small">{quick.result.headroom.map((g) => `${g.name}: ${Math.max(0, g.marginMiB)} MiB headroom left`).join(' · ')}</p>{/if}
            {#if quick.result.warnings?.length}<p class="warn small">{quick.result.warnings.join(' ')}</p>{/if}
            {#if quick.result.improved}<button disabled={quickBusy} onclick={previewQuickTune}>Review and apply flags</button>{/if}
          </div>
        {/if}
        {#if quickHistory.length}
          <div class="quick-history"><span class="lbl">Applied versions</span>{#each quickHistory.slice().reverse() as version, i}<button class="link small" disabled={quickBusy} onclick={() => previewRollback(quickHistory.length - 1 - i)}>Roll back {new Date(version.appliedAt).toLocaleString()} · {version.score.generationTokS.toFixed(1)} tok/s</button>{/each}</div>
        {/if}
        {#if quickError}<p class="err small">{quickError}</p>{/if}
      </section>
      {#if showSave}
        <div class="save-box">
          <label class="field"><span class="lbl">Name</span><input bind:value={saveName} /></label>
          <label class="field"><span class="lbl">Description</span><input bind:value={saveDescription} /></label>
          <button class="primary" disabled={busy} onclick={savePreset}>Save for this model</button>
        </div>
      {/if}
      <div class="settings-grid">
        <label class="field"><span class="lbl">Context size (-c)</span><input type="number" value={settings.ctx} placeholder="llama.cpp default" oninput={(e) => setSetting('ctx', (e.currentTarget as HTMLInputElement).value)} /></label>
        <label class="field"><span class="lbl">Batch (-b)</span><input type="number" value={settings.batch} placeholder="llama.cpp default" oninput={(e) => setSetting('batch', (e.currentTarget as HTMLInputElement).value)} /></label>
        <label class="field"><span class="lbl">Ubatch (-ub)</span><input type="number" value={settings.ubatch} placeholder="llama.cpp default" oninput={(e) => setSetting('ubatch', (e.currentTarget as HTMLInputElement).value)} /></label>
        <label class="field"><span class="lbl">KV cache key (-ctk)</span><input value={settings.kv} placeholder="f16" oninput={(e) => setSetting('kv', (e.currentTarget as HTMLInputElement).value)} /></label>
        <label class="field"><span class="lbl">KV cache value (-ctv)</span><input value={settings.kvV} placeholder="f16" oninput={(e) => setSetting('kvV', (e.currentTarget as HTMLInputElement).value)} /></label>
        <label class="field"><span class="lbl">Flash attention (-fa)</span><select value={settings.flashAttn} onchange={(e) => setSetting('flashAttn', (e.currentTarget as HTMLSelectElement).value)}><option value="">llama.cpp default</option><option>on</option><option>auto</option><option>off</option></select></label>
        <label class="field"><span class="lbl">GPU layers (-ngl)</span><input type="number" value={settings.gpuLayers} placeholder="all" oninput={(e) => setSetting('gpuLayers', (e.currentTarget as HTMLInputElement).value)} /></label>
        <label class="field"><span class="lbl">CPU expert layers (--n-cpu-moe)</span><input type="number" min="0" value={settings.cpuMoe} placeholder="0" oninput={(e) => setSetting('cpuMoe', (e.currentTarget as HTMLInputElement).value)} /></label>
        <label class="field"><span class="lbl">Threads (-t)</span><input type="number" value={settings.threads} placeholder="auto" oninput={(e) => setSetting('threads', (e.currentTarget as HTMLInputElement).value)} /></label>
        <label class="field"><span class="lbl">Parallel slots (--parallel)</span><input type="number" min="1" value={settings.parallel} placeholder="auto" oninput={(e) => setSetting('parallel', (e.currentTarget as HTMLInputElement).value)} /></label>
        <label class="field"><span class="lbl">Temperature (--temp)</span><input type="number" step="any" value={settings.temp} placeholder="0.8" oninput={(e) => setSetting('temp', (e.currentTarget as HTMLInputElement).value)} /></label>
        <label class="field"><span class="lbl">Top P (--top-p)</span><input type="number" step="any" value={settings.topP} placeholder="0.95" oninput={(e) => setSetting('topP', (e.currentTarget as HTMLInputElement).value)} /></label>
        <label class="field"><span class="lbl">Repeat penalty</span><input type="number" step="any" value={settings.repeatPenalty} placeholder="1.0" oninput={(e) => setSetting('repeatPenalty', (e.currentTarget as HTMLInputElement).value)} /></label>
      </div>
      {#if view.gpus?.length}<p class="muted small">VRAM will be checked on GPU {view.gpus.join(', ')} before the config preview. A warning does not block saving.</p>{:else}<p class="warn small">Packstring could not map this model to a physical GPU, so the fit warning may be unavailable.</p>{/if}
      {#if error}<p class="err">{error}</p>{/if}
      <div class="buttons"><button class="primary" disabled={busy} onclick={previewTune}>Review config changes</button><button disabled={busy} onclick={onClose}>Cancel</button></div>
    {:else}
      <h2 id="tune-title">Tune settings</h2><p class="err">{error}</p><div class="buttons"><button onclick={onClose}>Close</button></div>
    {/if}
  </div>
</div>

{#if preview}
  <ConfigDiff original={preview.current} modified={preview.text} title="Review tuned model" notes={preview.notes ?? []} warnings={preview.warnings ?? []} busy={busy} onDecision={(save) => (save ? saveTune() : (preview = null))} />
{/if}
{#if quickPreview}
  <ConfigDiff original={quickPreview.current} modified={quickPreview.text} title={quickRollback ? 'Review Quick tune rollback' : 'Review Quick tune'} notes={quickPreview.notes ?? []} warnings={quickPreview.warnings ?? []} busy={quickBusy} onDecision={(save) => (save ? saveQuickPreview() : (quickPreview = null))} />
{/if}

<style>
  .backdrop { position: fixed; inset: 0; background: rgb(0 0 0 / 0.35); display: grid; place-items: center; z-index: 55; padding: 16px; }
  .dialog { background: var(--panel); color: var(--text); border: 1px solid var(--border); border-radius: 10px; padding: 18px 20px; width: min(760px, 100%); max-height: 90vh; overflow: auto; display: grid; gap: 12px; box-shadow: 0 10px 30px rgb(0 0 0 / 0.25); }
  h2 { font-size: 16px; margin: 0; } p { margin: 0; } .muted { color: var(--muted); } .small { font-size: 12px; } .warn { color: var(--warn); } .err { color: var(--err); }
  .row { display: flex; align-items: center; gap: 8px; } .between { justify-content: space-between; } .wrap { flex-wrap: wrap; }
  .preset-row, .save-box { border: 1px solid var(--border); border-radius: 7px; padding: 10px; display: flex; gap: 8px; align-items: end; flex-wrap: wrap; }
  .save-box { align-items: end; } .field { display: grid; gap: 4px; min-width: 0; flex: 1 1 180px; } .lbl { font-size: 12px; color: var(--muted); }
  input, select, button { padding: 6px 8px; border: 1px solid var(--border); border-radius: 6px; background: var(--bg); color: var(--text); } button { cursor: pointer; } button:disabled { opacity: .5; cursor: default; } button.primary { background: var(--accent); border-color: var(--accent); color: #fff; }
  .settings-grid { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 10px; } @media (max-width: 650px) { .settings-grid { grid-template-columns: repeat(2, minmax(0, 1fr)); } } @media (max-width: 430px) { .settings-grid { grid-template-columns: 1fr; } }
  .buttons { display: flex; justify-content: flex-end; gap: 8px; flex-wrap: wrap; }
  .quick-box { border: 1px solid var(--border); border-radius: 7px; padding: 10px; display: grid; gap: 8px; }
  .quick-box h3 { margin: 0; font-size: 14px; } .quick-result { display: grid; gap: 4px; background: var(--bg); border-radius: 6px; padding: 9px; }
  .chip { border: 1px solid var(--border); border-radius: 999px; padding: 2px 6px; color: var(--muted); font-size: 11px; }
  .quick-history { display: grid; gap: 3px; }
</style>
