<script lang="ts">
  import { onMount } from 'svelte';
  import { errText } from './errText';
  import { ModelsService, PresetsService } from '../bindings/github.com/packstring/packstring';
  import ConfigDiff from './ConfigDiff.svelte';
  import { guardSave } from './saveGuardState.svelte';
  import type { ConfigPreview, DeepTuneStatus, QuickTuneStatus, TuneView } from '../bindings/github.com/packstring/packstring/models';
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
  let deep = $state<DeepTuneStatus>({ state: 'idle', error: '', progress: { modelID: '', state: 'idle', stage: '', completed: 0, total: 0, runs: 0, elapsedSeconds: 0, estimatedSeconds: 0, message: '', error: '' } });
  let deepBusy = $state(false);
  let deepError = $state('');
  let deepProfile = $state('Chat');
  let deepSoakMinutes = $state(10);
  let deepPreview = $state<ConfigPreview | null>(null);
  let deepTimer: ReturnType<typeof setInterval> | undefined;
  let exportMessage = $state('');
  let templateMode = $state<'default' | 'builtin' | 'file'>('default');
  let templateError = $state('');

  onMount(() => {
    load();
    loadQuickHistory();
    pollDeep();
    return () => { if (quickTimer) clearInterval(quickTimer); if (deepTimer) clearInterval(deepTimer); };
  });

  async function load() {
    loading = true;
    error = '';
    try {
      const v = await ModelsService.Tune(modelID);
      view = v;
      settings = { ...(v.settings ?? {}) };
      templateMode = settings.chatTemplateFile ? 'file' : settings.chatTemplate ? 'builtin' : 'default';
    } catch (e) {
      error = errText(e);
    } finally {
      loading = false;
    }
  }

  async function loadQuickHistory() {
    try { quickHistory = (await ModelsService.QuickTuneHistory(modelID)) ?? []; } catch { quickHistory = []; }
  }

  async function pollDeep() {
    try {
      deep = await ModelsService.DeepTuneStatus();
      if (deep.state !== 'running' && deepTimer) { clearInterval(deepTimer); deepTimer = undefined; }
    } catch (e) { deepError = errText(e); }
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

  async function startDeepTune() {
    deepBusy = true; deepError = '';
    try {
      try { await ModelsService.StartDeepTune(modelID, deepProfile, deepSoakMinutes, false); }
      catch (e) {
        const message = errText(e);
        if (!message.toLowerCase().includes('confirm unloading') || !window.confirm(`${message}\n\nUnload those models and continue?`)) throw e;
        await ModelsService.StartDeepTune(modelID, deepProfile, deepSoakMinutes, true);
      }
      await pollDeep();
      if (deepTimer) clearInterval(deepTimer);
      deepTimer = setInterval(pollDeep, 1000);
    } catch (e) { deepError = errText(e); }
    finally { deepBusy = false; }
  }

  async function cancelDeepTune() { await ModelsService.CancelDeepTune(); await pollDeep(); }

  async function previewDeepTune() {
    deepBusy = true; deepError = '';
    try { deepPreview = await ModelsService.DeepTunePreview(modelID); }
    catch (e) { deepError = errText(e); }
    finally { deepBusy = false; }
  }

  async function saveDeepPreview() {
    const p = deepPreview; if (!p) return;
    if (!(await guardSave(`Apply Deep tune to ${view?.name || modelID}`))) return;
    deepBusy = true; deepError = '';
    try {
      const r = await ModelsService.SaveDeepTune(modelID, p);
      if (!r.tuned) { deepError = r.error || 'The config was not saved.'; return; }
      deepPreview = null; await loadQuickHistory(); onSaved?.();
    } catch (e) { deepError = errText(e); }
    finally { deepBusy = false; }
  }

  async function exportRouterINI() {
    exportMessage = '';
    try { const path = await ModelsService.ExportRouterINI(); if (path) exportMessage = `Saved ${path}`; }
    catch (e) { exportMessage = errText(e); }
  }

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

  function setTemplateMode(mode: 'default' | 'builtin' | 'file') {
    templateMode = mode;
    if (mode === 'default') settings = { ...settings, chatTemplate: '', chatTemplateFile: '' };
    else if (mode === 'builtin') settings = { ...settings, chatTemplateFile: '' };
    else settings = { ...settings, chatTemplate: '' };
  }

  async function pickTemplateFile() {
    templateError = '';
    try {
      const path = await ModelsService.PickChatTemplateFile();
      if (path) settings = { ...settings, chatTemplateFile: path, chatTemplate: '' };
    } catch (e) { templateError = errText(e); }
  }

  type PresetTuningKey = Exclude<keyof Tuning, 'chatTemplate' | 'chatTemplateFile' | 'jinja'>;
  const presetFields: Record<string, PresetTuningKey> = {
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
    const flags: [PresetTuningKey, string][] = [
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
            {#if quick.result.stale}<p class="warn small">Stale: measured on {quick.result.fingerprint.buildTag}; now {quick.result.currentBuildTag || 'a newer build'}.</p><button disabled={quickBusy} onclick={startQuickTune}>Re-check</button>{/if}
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
      <section class="quick-box">
        <div class="row between wrap">
          <div><h3>Deep tune</h3><p class="muted small">An overnight screen and search using request history.</p></div>
          <div class="row">
            {#if deep.state === 'running'}<button class="danger" disabled={deepBusy} onclick={cancelDeepTune}>Cancel</button>{:else}<button class="primary" disabled={deepBusy} onclick={startDeepTune}>Run Deep tune</button>{/if}
          </div>
        </div>
        <div class="row wrap"><label class="field"><span class="lbl">Profile</span><select bind:value={deepProfile}><option>Agent</option><option>Chat</option><option>Serve</option></select></label><label class="field soak"><span class="lbl">Soak minutes</span><input type="number" min="0" max="60" bind:value={deepSoakMinutes} /></label><button disabled={deepBusy} onclick={exportRouterINI}>Export llama.cpp router INI</button></div>
        {#if exportMessage}<p class="muted small">{exportMessage}</p>{/if}
        {#if deep.state === 'running'}<p class="muted small">{deep.progress.stage || deep.progress.message || 'Measuring…'} · {deep.progress.runs || 0} runs · about {Math.max(1, Math.round((deep.progress.estimatedSeconds || 3600) / 60))} min</p>
        {:else if deep.state === 'failed'}<p class="err small">{deep.error || 'Deep tune failed.'}</p>
        {:else if deep.state === 'cancelled'}<p class="muted small">Deep tune cancelled.</p>{/if}
        {#if deep.result && deep.result.modelID === modelID}
          <div class="quick-result">
            <strong>Deep tune complete</strong>
            {#each deep.result.profiles ?? [] as profile}<p class="small">{profile.name}: {profile.bestTokS.toFixed(1)} vs {profile.currentTokS.toFixed(1)} tok/s ({profile.gainPercent >= 0 ? '+' : ''}{profile.gainPercent.toFixed(0)}%) · gen {profile.best.generationTokS.toFixed(1)} tok/s{#if profile.name.startsWith('Serve ')} total{/if}</p>{/each}
            <p class="small">Max context {deep.result.maxContext} · {deep.result.runs} runs · {deep.result.durationSeconds}s</p>
            {#if deep.result.droppedKnobs?.length}<p class="muted small">Dropped: {deep.result.droppedKnobs.join(', ')}</p>{/if}
            <div class="checks"><strong>Checks</strong>
              <p class="small">KLD: {deep.result.checks.kld.status}{#if deep.result.checks.kld.status === 'passed' || deep.result.checks.kld.status === 'failed'} · {deep.result.checks.kld.meanKld.toFixed(4)} · top-1 {deep.result.checks.kld.top1Percent.toFixed(1)}%{/if}{#if deep.result.checks.kld.reason} · {deep.result.checks.kld.reason}{/if}</p>
              <p class="small">Needle: {deep.result.checks.needle.passed ? 'passed' : 'failed'} · {(deep.result.checks.needle.proposed ?? []).map((n) => `${n.depth}% ${n.passed ? 'ok' : 'failed'}`).join(', ')}</p>
              <p class="small">Soak: {deep.result.checks.soak.minutes === 0 ? 'skipped' : `${deep.result.checks.soak.runs} runs`} {#if deep.result.checks.soak.minutes > 0}· {deep.result.checks.soak.slowdownPercent.toFixed(1)}% slower · {(deep.result.checks.soak.lowestFreeVramMiB ?? []).join(', ')} MiB free{/if}</p>
              <p class="small">Confirm: {deep.result.checks.confirm.passed ? `${deep.result.checks.confirm.predictionErrorPercent.toFixed(1)}% prediction error` : (deep.result.checks.confirm.error || 'not measured')}</p>
              {#if deep.result.checks.fitBaselineAvailable}<p class="small">llama.cpp's own fit: {deep.result.checks.fitBaselineTokS.toFixed(1)} tok/s</p>{/if}
            </div>
            {#if deep.result.warnings?.length}<p class="warn small">{deep.result.warnings.join(' ')}</p>{/if}
            {#if deep.result.stale}<p class="warn small">This result is stale; run Deep tune again.</p>{/if}
            <button disabled={deepBusy || deep.result.stale} onclick={previewDeepTune}>Review and apply flags</button>
          </div>
        {/if}
        {#if deepError}<p class="err small">{deepError}</p>{/if}
      </section>
      <section class="template-box">
        <div><h3>Chat template</h3><p class="muted small">Use the model default, a built-in name, or a Jinja file.</p></div>
        <label class="field"><span class="lbl">Template</span>
          <select value={templateMode} onchange={(e) => setTemplateMode((e.currentTarget as HTMLSelectElement).value as typeof templateMode)}>
            <option value="default">Model default</option><option value="builtin">Built-in name</option><option value="file">Template file</option>
          </select>
        </label>
        {#if templateMode === 'builtin'}
          <label class="field"><span class="lbl">Built-in name</span><input list="chat-template-names" value={settings.chatTemplate} placeholder="for example qwen3" oninput={(e) => setSetting('chatTemplate', (e.currentTarget as HTMLInputElement).value)} /></label>
          <datalist id="chat-template-names">
            {#each ['chatml', 'llama2', 'llama2-sys', 'mistral-v1', 'mistral-v3', 'phi3', 'qwen2', 'qwen2.5', 'qwen3', 'gemma', 'gemma2', 'command-r', 'deepseek', 'deepseek2', 'deepseek3', 'functionary-v3', 'gpt-oss'] as name}<option value={name}></option>{/each}
          </datalist>
        {:else if templateMode === 'file'}
          <label class="field"><span class="lbl">Jinja file</span><input value={settings.chatTemplateFile} placeholder="Choose a .jinja file" readonly /></label>
          <button onclick={pickTemplateFile}>Browse…</button>
        {/if}
        {#if templateMode === 'file'}<p class="muted small">Template files add --jinja automatically.</p>{/if}
        {#if templateError}<p class="err small">{templateError}</p>{/if}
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
{#if deepPreview}
  <ConfigDiff original={deepPreview.current} modified={deepPreview.text} title="Review Deep tune" notes={deepPreview.notes ?? []} warnings={deepPreview.warnings ?? []} busy={deepBusy} onDecision={(save) => (save ? saveDeepPreview() : (deepPreview = null))} />
{/if}

<style>
  .backdrop { position: fixed; inset: 0; background: rgb(0 0 0 / 0.35); display: grid; place-items: center; z-index: 55; padding: var(--sp-4); }
  .dialog { background: var(--surface); color: var(--text); border: 1px solid var(--border); border-radius: var(--r-lg); padding: var(--sp-4) var(--sp-5); width: min(760px, 100%); max-height: 90vh; overflow: auto; display: grid; gap: var(--sp-3); box-shadow: var(--shadow-lg); }
  h2 { margin: 0; }
  p { margin: 0; }
  .row { display: flex; align-items: center; gap: var(--sp-2); }
  .wrap { flex-wrap: wrap; }
  .preset-row, .save-box { border: 1px solid var(--border); border-radius: var(--r-md); padding: 10px; display: flex; gap: var(--sp-2); align-items: end; flex-wrap: wrap; background: var(--surface-2); }
  .field { display: grid; gap: var(--sp-1); min-width: 0; flex: 1 1 180px; }
  .lbl { font-size: var(--fs-sm); color: var(--muted); }
  .settings-grid { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 10px; }
  @media (max-width: 650px) { .settings-grid { grid-template-columns: repeat(2, minmax(0, 1fr)); } }
  @media (max-width: 430px) { .settings-grid { grid-template-columns: 1fr; } }
  .buttons { display: flex; justify-content: flex-end; gap: var(--sp-2); flex-wrap: wrap; }
  .quick-box { border: 1px solid var(--border); border-radius: var(--r-md); padding: 10px; display: grid; gap: var(--sp-2); background: var(--surface-2); }
  .quick-box h3 { margin: 0; font-size: var(--fs-md, 14px); }
  .template-box { border: 1px solid var(--border); border-radius: var(--r-md); padding: 10px; display: flex; gap: var(--sp-2); align-items: end; flex-wrap: wrap; background: var(--surface-2); }
  .template-box h3 { margin: 0; font-size: var(--fs-md, 14px); }
  .quick-result { display: grid; gap: var(--sp-1); background: var(--surface); border-radius: var(--r-md); padding: 9px; }
  .checks { display: grid; gap: var(--sp-1); border-top: 1px solid var(--border); padding-top: var(--sp-2); }
  .soak { max-width: 150px; }
  .chip { border: 1px solid var(--border); border-radius: 999px; padding: 2px 6px; color: var(--muted); font-size: var(--fs-xs); }
  .quick-history { display: grid; gap: 3px; }
</style>
