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
    const editor = monaco.editor.createDiffEditor(host, {
      automaticLayout: true,
      theme: prefersDark() ? 'vs-dark' : 'vs',
      readOnly: true,
      originalEditable: false,
      minimap: { enabled: false },
      fontSize: 13,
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
  .backdrop { position: fixed; inset: 0; background: rgb(0 0 0 / 0.35); display: grid; place-items: center; z-index: 60; padding: 16px; }
  .dialog { background: var(--panel); color: var(--text); border: 1px solid var(--border); border-radius: 10px; padding: 18px 20px; width: min(1100px, 100%); height: min(780px, 90vh); display: flex; flex-direction: column; gap: 10px; box-shadow: 0 10px 30px rgb(0 0 0 / 0.25); }
  h2 { font-size: 16px; margin: 0; }
  p { margin: 0; }
  .muted { color: var(--muted); }
  .small { font-size: 12px; }
  .warnings { margin: 0; padding-left: 18px; color: var(--warn); font-size: 12px; }
  .err { margin: 0; color: var(--err); font-size: 12px; }
  .editor { border: 1px solid var(--border); border-radius: 7px; min-height: 0; height: 100%; flex: 1 1 auto; overflow: hidden; }
  .buttons { display: flex; gap: 8px; justify-content: flex-end; flex-wrap: wrap; margin-top: 4px; }
  button { padding: 5px 12px; border: 1px solid var(--border); border-radius: 6px; background: var(--bg); color: var(--text); cursor: pointer; }
  button:disabled { opacity: 0.45; cursor: default; }
  button.primary { background: var(--accent); border-color: var(--accent); color: #fff; }
</style>
