<script lang="ts">
  import { onMount } from 'svelte';
  import { Events } from '@wailsio/runtime';
  import { ConfigService } from '../bindings/github.com/packstring/packstring';
  import type { ConfigView } from '../bindings/github.com/packstring/packstring/models';
  import type { Problem, ModelSummary } from '../bindings/github.com/packstring/packstring/internal/configstore/models';
  import { ConfigChanged } from '../bindings/events';
  import { guardSave } from './saveGuardState.svelte';
  import { monaco, setupMonaco, CONFIG_URI, prefersDark } from './editor/monaco';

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
    if (!(await guardSave('Saving the config'))) return;
    busy = true;
    error = '';
    try {
      const r = await ConfigService.Save(model.getValue(), baseHash, force);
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
      validateSequence++;
      clearTimeout(validateTimer);
      editor = null;
      model = null;
    };
  });
</script>

<section class="panel page">
  <div class="row between">
    <div class="row">
      <h2>config.yaml</h2>
      {#if dirty}<span class="pill warn">unsaved</span>{/if}
      <span class="muted small"><code>{path}</code></span>
    </div>
    <div class="row">
      <button disabled={busy} onclick={check}>Check with llama-swap</button>
      <button disabled={busy || !dirty} onclick={() => setText(savedText)}>Revert</button>
      <button class="primary" disabled={busy || !dirty || blocking} onclick={() => save()}>Save</button>
    </div>
  </div>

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
      <h3>Problems {problems.length ? `(${problems.length})` : ''}</h3>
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
          <button disabled={busy} onclick={() => save(true)}>Save anyway</button>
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
      <p class="muted small">Schema from llama-swap {schemaVersion}. Ctrl+S saves. Backups: <code>backups\</code> next to the file.</p>
    </aside>
  </div>
</section>

<style>
  .panel { background: var(--panel); border: 1px solid var(--border); border-radius: 10px; padding: 16px; display: grid; gap: 10px; }
  .page { min-height: 0; }
  .row { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .between { justify-content: space-between; }
  h2 { font-size: 16px; margin: 0; }
  h3 { font-size: 13px; margin: 12px 0 6px; }
  .muted { color: var(--muted); }
  .small { font-size: 12px; }
  .err { color: var(--err); margin: 0; }
  p { margin: 0; }
  .pill { font-size: 11px; padding: 2px 10px; border-radius: 999px; border: 1px solid currentColor; text-transform: uppercase; }
  .pill.warn { color: var(--warn); }
  button { padding: 5px 12px; border: 1px solid var(--border); border-radius: 6px; background: var(--bg); cursor: pointer; }
  button:disabled { opacity: 0.45; cursor: default; }
  button.primary { background: var(--accent); border-color: var(--accent); color: #fff; }
  button.link { border: none; background: none; color: var(--accent); padding: 0; text-align: left; }
  .banner { border: 1px solid var(--warn); border-radius: 8px; padding: 8px 12px; display: flex; gap: 8px; align-items: center; flex-wrap: wrap; }
  .layout { display: grid; grid-template-columns: minmax(0, 1fr) 300px; gap: 12px; height: calc(100vh - 230px); min-height: 360px; }
  .editor { border: 1px solid var(--border); border-radius: 8px; overflow: hidden; min-height: 0; }
  aside { overflow: auto; min-height: 0; }
  ul { list-style: none; padding: 0; margin: 0; display: grid; gap: 8px; }
  .problems li { border-left: 3px solid var(--err); padding-left: 8px; font-size: 12px; }
  .src { font-size: 11px; color: var(--muted); margin-left: 6px; }
  .msg { word-break: break-word; }
  .models li { font-size: 13px; display: flex; gap: 6px; align-items: baseline; flex-wrap: wrap; }
  @media (max-width: 900px) {
    .layout { grid-template-columns: 1fr; height: auto; }
    .editor { height: 60vh; }
  }
</style>
