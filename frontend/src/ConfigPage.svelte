<script lang="ts">
  import { onMount } from 'svelte';
  import { Events } from '@wailsio/runtime';
  import { ConfigService } from '../bindings/github.com/packstring/packstring';
  import type { ConfigView } from '../bindings/github.com/packstring/packstring/models';
  import type { Problem, ModelSummary, Version } from '../bindings/github.com/packstring/packstring/internal/configstore/models';
  import { ConfigChanged } from '../bindings/events';
  import { guardSave } from './saveGuardState.svelte';
  import { monaco, setupMonaco, CONFIG_URI, prefersDark } from './editor/monaco';
  import ConfigDiff from './ConfigDiff.svelte';

  let host: HTMLDivElement;
  let editor: monaco.editor.IStandaloneCodeEditor | null = null;
  let model: monaco.editor.ITextModel | null = null;

  let path = $state('');
  let baseHash = $state(''); // hash of the file version the edit started from
  let savedText = $state('');
  let dirty = $state(false);
  let problems = $state<Problem[]>([]);
  let models = $state<ModelSummary[]>([]);
  let status = $state('');
  let error = $state('');
  let busy = $state(false);
  let externalChange = $state(false); // file changed on disk while we have unsaved edits
  let schemaVersion = $state('');

  let validateTimer: ReturnType<typeof setTimeout> | undefined;
  let validateSequence = 0;

  let diffSpec = $state<{ original: string; modified: string; title: string; save: boolean } | null>(null);
  let diffResolve: ((save: boolean) => void) | null = null;

  let historyOpen = $state(false);
  let history = $state<Version[]>([]);
  let historyBusy = $state(false);
  let historyError = $state('');

  function setText(text: string) {
    if (!model) return;
    // Replace content but keep undo history available.
    model.pushEditOperations([], [{ range: model.getFullModelRange(), text }], () => null);
    savedText = text;
    dirty = false;
  }

  function apply(v: ConfigView) {
    path = v.doc.path;
    baseHash = v.doc.hash;
    setText(v.doc.text);
    problems = v.problems ?? [];
    models = v.models ?? [];
    externalChange = false;
  }

  async function load() {
    error = '';
    try {
      apply(await ConfigService.Load());
      status = 'Loaded';
    } catch (e) {
      error = String(e);
    }
  }

  function scheduleValidate() {
    clearTimeout(validateTimer);
    const sequence = ++validateSequence;
    validateTimer = setTimeout(async () => {
      const text = model?.getValue() ?? '';
      const [nextProblems, nextModels] = await Promise.all([
        ConfigService.Validate(text).catch(() => problems), // keep what's shown if the call fails
        ConfigService.Models(text).catch(() => models),
      ]);
      if (sequence !== validateSequence) return;
      problems = nextProblems ?? [];
      models = nextModels ?? [];
    }, 400);
  }

  async function check() {
    busy = true;
    try {
      problems = (await ConfigService.CheckWithLlamaSwap(model?.getValue() ?? '')) ?? [];
      status = problems.length ? `${problems.length} problem(s)` : 'Valid: llama-swap accepts this config';
    } catch (e) {
      error = String(e);
    } finally {
      busy = false;
    }
  }

  async function save(force = false) {
    if (!model) return;
    busy = true;
    error = '';
    try {
      const rawText = model.getValue();
      const text = rawText && !rawText.endsWith('\n') ? rawText + (rawText.includes('\r\n') ? '\r\n' : '\n') : rawText;
      const disk = await ConfigService.Load();
      if (disk.doc.text === text) {
        apply(disk);
        status = 'No changes to save';
        return;
      }
      if (!(await showDiff(disk.doc.text, text, 'Review config changes', 'save'))) return;
      if (!(await guardSave('Saving the config'))) return;
      const r = await ConfigService.Save(text, baseHash, force);
      problems = r.problems ?? [];
      if (r.saved) {
        apply(r.view);
        problems = r.problems ?? [];
        status = 'Saved: llama-swap reloads automatically';
      } else if (r.conflict) {
        externalChange = true;
        status = 'Not saved: the file changed on disk';
      } else {
        status = 'Not saved: fix the problems below, or use "Save anyway"';
      }
    } catch (e) {
      error = String(e);
    } finally {
      busy = false;
    }
  }

  function finishDiff(save: boolean) {
    const resolve = diffResolve;
    diffResolve = null;
    diffSpec = null;
    resolve?.(save);
  }

  async function showDiff(original: string, modified: string, title: string, kind: 'save' | 'history') {
    if (diffResolve) finishDiff(false);
    diffSpec = { original, modified, title, save: kind === 'save' };
    return new Promise<boolean>((resolve) => (diffResolve = resolve));
  }

  const versionName = (v: Version) => v.name || 'Automatic backup';
  const versionTime = (v: Version) => new Date(v.time).toLocaleString();
  const versionSize = (v: Version) => v.size < 1024 ? `${v.size} B` : `${(v.size / 1024).toFixed(1)} KB`;

  async function refreshHistory() {
    historyError = '';
    try {
      const all = (await ConfigService.History()) ?? [];
      history = [...all].sort((a, b) => Number(Boolean(b.name)) - Number(Boolean(a.name)));
    } catch (e) {
      historyError = String(e);
    }
  }

  async function openHistory() {
    historyOpen = true;
    historyBusy = true;
    try {
      await refreshHistory();
    } finally {
      historyBusy = false;
    }
  }

  async function selectVersion(v: Version) {
    historyBusy = true;
    historyError = '';
    try {
      const [text, current] = await Promise.all([ConfigService.ReadVersion(v.id), ConfigService.Load()]);
      await showDiff(current.doc.text, text, `Compare with ${versionName(v)}`, 'history');
    } catch (e) {
      historyError = String(e);
    } finally {
      historyBusy = false;
    }
  }

  async function restore(v: Version) {
    if (!window.confirm(`Restore ${versionName(v)}? Unsaved editor changes will be replaced.`)) return;
    if (!(await guardSave('Restoring the config'))) return;
    historyBusy = true;
    historyError = '';
    try {
      const r = await ConfigService.Restore(v.id, baseHash);
      if (r.saved) {
        apply(r.view);
        status = `Restored ${versionName(v)}`;
        await refreshHistory();
      } else if (r.conflict) {
        historyError = 'Not restored: the file changed on disk';
      } else {
        historyError = r.problems?.[0]?.message || 'llama-swap rejected the restore';
      }
    } catch (e) {
      historyError = String(e);
    } finally {
      historyBusy = false;
    }
  }

  async function saveSnapshot() {
    const name = window.prompt('Snapshot name');
    if (name === null) return;
    historyBusy = true;
    historyError = '';
    try {
      await ConfigService.Snapshot(name);
      await refreshHistory();
      status = 'Snapshot saved';
    } catch (e) {
      historyError = String(e);
    } finally {
      historyBusy = false;
    }
  }

  async function renameSnapshot(v: Version) {
    const name = window.prompt('Snapshot name', v.name);
    if (name === null || name.trim() === v.name) return;
    historyBusy = true;
    historyError = '';
    try {
      await ConfigService.RenameSnapshot(v.id, name);
      await refreshHistory();
    } catch (e) {
      historyError = String(e);
    } finally {
      historyBusy = false;
    }
  }

  async function deleteSnapshot(v: Version) {
    if (!window.confirm(`Delete ${versionName(v)}?`)) return;
    historyBusy = true;
    historyError = '';
    try {
      await ConfigService.DeleteSnapshot(v.id);
      await refreshHistory();
    } catch (e) {
      historyError = String(e);
    } finally {
      historyBusy = false;
    }
  }

  function reveal(line: number) {
    if (!editor || !line) return;
    editor.revealLineInCenter(line);
    editor.setPosition({ lineNumber: line, column: 1 });
    editor.focus();
  }

  const blocking = $derived(problems.some((p) => p.source === 'yaml'));

  // Show our (Go-side) problems as markers too; monaco-yaml adds its own live ones.
  $effect(() => {
    if (!model) return;
    monaco.editor.setModelMarkers(
      model,
      'packstring',
      problems
        .filter((p) => p.source !== 'schema') // schema issues are already marked by monaco-yaml
        .map((p) => ({
          severity: monaco.MarkerSeverity.Error,
          message: `${p.source}: ${p.message}`,
          startLineNumber: p.line || 1,
          startColumn: 1,
          endLineNumber: p.line || 1,
          endColumn: 1000,
        })),
    );
  });

  onMount(() => {
    let disposed = false;
    (async () => {
      const schema = await ConfigService.SchemaJSON();
      schemaVersion = await ConfigService.SchemaVersion();
      if (disposed) return;
      setupMonaco(schema);
      model = monaco.editor.createModel('', 'yaml', monaco.Uri.parse(CONFIG_URI));
      editor = monaco.editor.create(host, {
        model,
        automaticLayout: true,
        theme: prefersDark() ? 'vs-dark' : 'vs',
        minimap: { enabled: false },
        fontSize: 13,
        tabSize: 2,
        insertSpaces: true,
        renderWhitespace: 'boundary',
        scrollBeyondLastLine: false,
      });
      editor.addCommand(monaco.KeyMod.CtrlCmd | monaco.KeyCode.KeyS, () => save());
      model.onDidChangeContent(() => {
        dirty = model!.getValue() !== savedText;
        scheduleValidate();
      });
      await load();
    })();

    const off = Events.On(ConfigChanged, (e) => {
      const d = e.data;
      if (d.hash === baseHash) return; // our own save
      if (!dirty) {
        load().then(() => (status = 'Reloaded: the file changed on disk'));
      } else {
        externalChange = true;
      }
    });
    const mq = window.matchMedia('(prefers-color-scheme: dark)');
    const onTheme = () => monaco.editor.setTheme(mq.matches ? 'vs-dark' : 'vs');
    mq.addEventListener('change', onTheme);

    return () => {
      disposed = true;
      off();
      mq.removeEventListener('change', onTheme);
      editor?.dispose();
      model?.dispose();
      if (diffResolve) finishDiff(false);
      validateSequence++;
      clearTimeout(validateTimer);
      editor = null;
      model = null;
    };
  });
</script>

<header class="page-head">
  <div>
    <h1>Config {#if dirty}<span class="badge warn">Unsaved</span>{/if}</h1>
    <p>llama-swap's <code>config.yaml</code>, checked as you type. <span class="path" title={path}><code>{path}</code></span></p>
  </div>
  <div class="actions">
    <button disabled={busy} onclick={check}>Check with llama-swap</button>
    <button disabled={busy} onclick={openHistory}>History</button>
    <button disabled={busy || !dirty} onclick={() => setText(savedText)}>Revert</button>
    <button class="primary" disabled={busy || !dirty || blocking} onclick={() => save()}>Save</button>
  </div>
</header>

<section class="page">

  {#if externalChange}
    <div class="banner">
      config.yaml was changed outside Packstring while you have unsaved edits.
      <button onclick={load}>Reload from disk (discard mine)</button>
      <button onclick={() => save(true)}>Keep mine (overwrite)</button>
    </div>
  {/if}
  {#if error}<p class="err">{error}</p>{/if}
  {#if status}<p class="muted small">{status}</p>{/if}

  <div class="layout">
    <div class="editor" bind:this={host}></div>

    <aside>
      <h3 class="first">Problems {problems.length ? `(${problems.length})` : ''}</h3>
      {#if problems.length === 0}
        <p class="muted small">No problems found by the schema check.</p>
      {:else}
        <ul class="problems">
          {#each problems as p}
            <li>
              <button class="link" onclick={() => reveal(p.line)}>
                {p.line ? `Line ${p.line}` : p.source}
              </button>
              <span class="src">{p.source}</span>
              <div class="msg">{p.message}</div>
            </li>
          {/each}
        </ul>
        {#if !blocking && dirty}
          <button class="sm save-anyway" disabled={busy} onclick={() => save(true)}>Save anyway</button>
        {/if}
      {/if}

      <h3>Models ({models.length})</h3>
      <ul class="models">
        {#each models as m (m.id)}
          <li>
            <button class="link" onclick={() => reveal(m.line)}>{m.id}</button>
            {#if m.name}<span class="muted small">{m.name}</span>{/if}
            {#if m.unlisted}<span class="muted small">· unlisted</span>{/if}
          </li>
        {/each}
      </ul>
      <p class="muted small foot">Schema from llama-swap {schemaVersion}. Ctrl+S saves. Backups: <code>backups\</code> next to the file.</p>
    </aside>
  </div>
</section>

{#if historyOpen}
  <div class="backdrop" role="presentation">
    <div class="dialog history-dialog" role="dialog" aria-modal="true" aria-labelledby="history-title">
      <div class="row between">
        <h2 id="history-title">History</h2>
        <button class="ghost sm" aria-label="Close history" onclick={() => (historyOpen = false)}>&times;</button>
      </div>
      {#if historyError}<p class="err">{historyError}</p>{/if}
      {#if historyBusy && history.length === 0}
        <p class="muted">Loading history…</p>
      {:else if history.length === 0}
        <p class="muted">No saved versions yet.</p>
      {:else}
        <div class="history-list">
          {#each history as v (v.id)}
            <div class="history-row">
              <button class="history-item" disabled={historyBusy} onclick={() => selectVersion(v)}>
                <strong>{versionName(v)}</strong>
                <span class="muted small">{versionTime(v)} · {versionSize(v)}</span>
              </button>
              <button class="history-action sm" disabled={historyBusy} onclick={() => restore(v)}>Restore</button>
              {#if v.name}
                <button class="history-action ghost sm" disabled={historyBusy} onclick={() => renameSnapshot(v)}>Rename</button>
                <button class="history-action ghost sm del" disabled={historyBusy} onclick={() => deleteSnapshot(v)}>Delete</button>
              {/if}
            </div>
          {/each}
        </div>
      {/if}
      <div class="buttons">
        <button disabled={historyBusy} onclick={saveSnapshot}>Save current as snapshot…</button>
        <button onclick={() => (historyOpen = false)}>Close</button>
      </div>
    </div>
  </div>
{/if}

{#if diffSpec}
  <ConfigDiff
    original={diffSpec.original}
    modified={diffSpec.modified}
    title={diffSpec.title}
    saveEnabled={diffSpec.save}
    onDecision={finishDiff}
  />
{/if}

<style>
  /* The page fills the window below the header; the editor takes what the
     banner, errors and status line leave. */
  .page { display: flex; flex-direction: column; gap: var(--sp-2); height: calc(100vh - 124px); min-height: 0; }
  h1 { display: flex; align-items: center; gap: var(--sp-2); }
  h3 { font-size: var(--fs-md); margin: var(--sp-3) 0 6px; }
  h3.first { margin-top: 0; }
  p { margin: 0; }
  .err { margin: 0; }
  .path { display: inline-block; max-width: min(420px, 100%); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; vertical-align: text-bottom; }
  code { font-size: var(--fs-sm); }
  .banner { border: 1px solid var(--warn); background: var(--warn-soft); border-radius: var(--r-md); padding: var(--sp-2) var(--sp-3); display: flex; gap: var(--sp-2); align-items: center; flex-wrap: wrap; }
  .layout { display: grid; grid-template-columns: minmax(0, 1fr) 300px; gap: var(--sp-3); flex: 1; min-height: 360px; }
  .editor { border: 1px solid var(--border); border-radius: var(--r-lg); overflow: hidden; min-height: 0; background: var(--surface); box-shadow: var(--shadow-sm); }
  aside { overflow: auto; min-height: 0; background: var(--surface); border: 1px solid var(--border); border-radius: var(--r-lg); padding: var(--sp-3); box-shadow: var(--shadow-sm); }
  ul { list-style: none; padding: 0; margin: 0; display: grid; gap: var(--sp-2); }
  .problems li { border-left: 3px solid var(--err); padding-left: var(--sp-2); font-size: var(--fs-sm); }
  .src { font-size: var(--fs-xs); color: var(--muted); margin-left: 6px; }
  .msg { word-break: break-word; }
  .save-anyway { margin-top: var(--sp-2); }
  .models { gap: 6px; }
  .models li { display: flex; gap: 6px; align-items: baseline; flex-wrap: wrap; }
  .foot { margin-top: var(--sp-3); border-top: 1px solid var(--border); padding-top: var(--sp-2); }
  .backdrop { position: fixed; inset: 0; background: rgb(0 0 0 / 0.35); display: grid; place-items: center; z-index: 50; padding: var(--sp-4); }
  .dialog { background: var(--surface); color: var(--text); border: 1px solid var(--border); border-radius: var(--r-lg); padding: var(--sp-4) var(--sp-5); width: min(760px, 100%); display: grid; gap: var(--sp-3); box-shadow: var(--shadow-lg); }
  .dialog h2 { margin: 0; }
  .history-dialog { max-height: min(700px, 90vh); display: flex; flex-direction: column; }
  .history-list { overflow: auto; display: grid; gap: 6px; min-height: 0; flex: 1; }
  .history-row { display: flex; align-items: center; gap: 6px; border: 1px solid var(--border); border-radius: var(--r-md); padding: 6px; }
  .history-row:hover { border-color: var(--border-strong); }
  .history-item { border: none; background: none; text-align: left; padding: 3px 6px; display: grid; gap: 2px; flex: 1; min-width: 0; cursor: pointer; }
  .history-action { white-space: nowrap; }
  .history-action.del { color: var(--err); }
  .history-action.del:hover:not(:disabled) { background: var(--err-soft); }
  .buttons { display: flex; gap: var(--sp-2); justify-content: flex-end; flex-wrap: wrap; margin-top: var(--sp-1); }
  @media (max-width: 900px) {
    .page { height: auto; }
    .layout { grid-template-columns: 1fr; flex: none; }
    .editor { height: 60vh; }
  }
</style>
