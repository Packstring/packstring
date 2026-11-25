<script lang="ts">
  import { onMount } from 'svelte';
  import { errText } from './errText';
  import { ModelsService, PresetsService } from '../bindings/github.com/packstring/packstring';
  import ConfigDiff from './ConfigDiff.svelte';
  import { guardSave } from './saveGuardState.svelte';
  import type { ConfigPreview, TuneView } from '../bindings/github.com/packstring/packstring/models';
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

  onMount(() => {
    load();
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
</style>
