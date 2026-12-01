<script lang="ts">
  import { onMount } from 'svelte';
  import { monaco, CONFIG_URI, prefersDark } from './editor/monaco';

  let {
    original,
    modified,
    title = 'Review changes',
    notes = [],
    warnings = [],
    error = '',
    saveEnabled = true,
    busy = false,
    onDecision,
  }: {
    original: string;
    modified: string;
    title?: string;
    notes?: string[];
    warnings?: string[];
    error?: string;
    saveEnabled?: boolean;
    busy?: boolean;
    onDecision: (save: boolean) => void;
  } = $props();

  let host: HTMLDivElement;

  onMount(() => {
    const id = `${Date.now()}-${Math.random().toString(36).slice(2)}`;
    const originalModel = monaco.editor.createModel(original, 'yaml', monaco.Uri.parse(`${CONFIG_URI}?original-${id}`));
    const modifiedModel = monaco.editor.createModel(modified, 'yaml', monaco.Uri.parse(`${CONFIG_URI}?modified-${id}`));
    const styles = getComputedStyle(host);
    const token = (name: string) => styles.getPropertyValue(name).trim();
    monaco.editor.defineTheme('packstring-config-diff', {
      base: prefersDark() ? 'vs-dark' : 'vs',
      inherit: true,
      rules: [],
      colors: {
        'editor.background': token('--code-bg'),
        'editor.foreground': token('--text'),
        'diffEditor.insertedTextBackground': token('--ok-soft'),
        'diffEditor.insertedLineBackground': token('--ok-soft'),
        'diffEditor.insertedTextBorder': token('--ok'),
        'diffEditor.removedTextBackground': token('--err-soft'),
        'diffEditor.removedLineBackground': token('--err-soft'),
        'diffEditor.removedTextBorder': token('--err'),
        'diffEditorGutter.insertedLineBackground': token('--ok'),
        'diffEditorGutter.removedLineBackground': token('--err'),
      },
    });
    const editor = monaco.editor.createDiffEditor(host, {
      automaticLayout: true,
      theme: 'packstring-config-diff',
      readOnly: true,
      originalEditable: false,
      minimap: { enabled: false },
      renderSideBySide: true,
      scrollBeyondLastLine: false,
    });
    editor.setModel({ original: originalModel, modified: modifiedModel });
    return () => {
      editor.dispose();
      originalModel.dispose();
      modifiedModel.dispose();
    };
  });
</script>

<div class="backdrop" role="presentation">
  <div class="dialog" role="dialog" aria-modal="true" aria-labelledby="config-diff-title">
    <h2 id="config-diff-title">{title}</h2>
    {#if notes.length}<p class="muted small">{notes.join(' ')}</p>{/if}
    {#if warnings.length}
      <ul class="warnings">
        {#each warnings as warning}<li>{warning}</li>{/each}
      </ul>
    {/if}
    {#if error}<p class="err">{error}</p>{/if}
    <div class="editor" bind:this={host}></div>
    <div class="buttons">
      {#if saveEnabled}
        <button class="primary" disabled={busy} onclick={() => onDecision(true)}>Save</button>
        <button disabled={busy} onclick={() => onDecision(false)}>Cancel</button>
      {:else}
        <button onclick={() => onDecision(false)}>Close</button>
      {/if}
    </div>
  </div>
</div>

<style>
  .backdrop { position: fixed; inset: 0; background: rgb(0 0 0 / 0.35); display: grid; place-items: center; z-index: 60; padding: var(--sp-4); }
  .dialog { background: var(--surface); color: var(--text); border: 1px solid var(--border); border-radius: var(--r-lg); padding: var(--sp-4) var(--sp-5); width: min(1100px, 100%); height: min(780px, 90vh); display: flex; flex-direction: column; gap: var(--sp-3); box-shadow: var(--shadow-lg); }
  .dialog h2 { margin: 0; }
  .dialog p { margin: 0; }
  .warnings { margin: 0; padding-left: var(--sp-5); color: var(--warn); font-size: var(--fs-sm); }
  .err { margin: 0; }
  .editor { background: var(--code-bg); border: 1px solid var(--border); border-radius: var(--r-md); min-height: 0; height: 100%; flex: 1 1 auto; overflow: hidden; }
  .editor :global(.monaco-editor), .editor :global(.monaco-editor-background), .editor :global(.monaco-editor .margin) { background: var(--code-bg) !important; }
  .editor :global(.monaco-editor), .editor :global(.monaco-editor .view-lines), .editor :global(.monaco-editor .margin-view-overlays) { font-family: var(--mono) !important; font-size: var(--fs-xs) !important; }
  .editor :global(.monaco-editor .line-insert .view-line span), .editor :global(.monaco-editor .line-insert span) { color: var(--ok) !important; }
  .editor :global(.monaco-editor .line-delete .view-line span), .editor :global(.monaco-editor .line-delete span) { color: var(--err) !important; }
  .buttons { display: flex; gap: var(--sp-2); justify-content: flex-end; flex-wrap: wrap; margin-top: var(--sp-1); }
</style>
