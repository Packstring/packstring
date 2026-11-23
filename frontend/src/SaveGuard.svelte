<script lang="ts">
  import { saveGuard as g } from './saveGuardState.svelte';

  const plural = (n: number, one: string, many: string) => `${n} ${n === 1 ? one : many}`;
  const list = $derived(
    g.busy.map((b) => `${b.id}${b.name && b.name !== b.id ? ` (${b.name})` : ''}: ${plural(b.requests, 'request', 'requests')}`),
  );
</script>

{#if g.stage === 'ask'}
  <div class="backdrop">
    <div class="dialog" role="alertdialog" aria-modal="true" aria-labelledby="sg-title" aria-describedby="sg-body">
      <h2 id="sg-title">{plural(g.requests, 'request is', 'requests are')} running</h2>
      <div id="sg-body">
        <ul>
          {#each list as l}<li>{l}</li>{/each}
        </ul>
        <p>
          <strong>{g.what}</strong> saves config.yaml. llama-swap then reloads, which stops every model and cuts
          these requests off. Their clients get a partial answer with no error. Packstring loads the models again
          afterwards.
        </p>
      </div>
      <div class="buttons">
        <button class="primary" onclick={() => g.whenIdle()}>Save when idle</button>
        <button class="danger" onclick={() => g.now()}>Save now</button>
        <button onclick={() => g.cancel()}>Cancel</button>
      </div>
    </div>
  </div>
{:else if g.stage === 'waiting'}
  <div class="banner" role="status">
    <span class="dot" aria-hidden="true"></span>
    <span>
      <strong>{g.what}</strong> will save when idle. Waiting for {plural(g.requests, 'request', 'requests')} on
      {g.busy.map((b) => b.id).join(', ')}.
    </span>
    <button class="danger" onclick={() => g.now()}>Save now</button>
    <button onclick={() => g.cancel()}>Cancel</button>
  </div>
{/if}

<style>
  .backdrop { position: fixed; inset: 0; background: rgb(0 0 0 / 0.35); display: grid; place-items: center; z-index: 50; padding: 16px; }
  .dialog { background: var(--panel); color: var(--text); border: 1px solid var(--border); border-radius: 10px; padding: 18px 20px; max-width: 520px; width: 100%; display: grid; gap: 10px; box-shadow: 0 10px 30px rgb(0 0 0 / 0.25); }
  h2 { font-size: 16px; margin: 0; }
  ul { margin: 0; padding-left: 18px; font-size: 13px; }
  p { margin: 8px 0 0; font-size: 13px; color: var(--muted); line-height: 1.45; }
  .buttons { display: flex; gap: 8px; justify-content: flex-end; flex-wrap: wrap; margin-top: 6px; }
  button { padding: 5px 12px; border: 1px solid var(--border); border-radius: 6px; background: var(--bg); color: var(--text); cursor: pointer; }
  button.primary { background: var(--accent); border-color: var(--accent); color: #fff; }
  button.danger { color: var(--err); border-color: currentColor; }
  .banner { position: fixed; left: 50%; bottom: 16px; transform: translateX(-50%); z-index: 40; display: flex; align-items: center; gap: 10px; background: var(--panel); color: var(--text); border: 1px solid var(--warn); border-radius: 10px; padding: 8px 12px; font-size: 13px; box-shadow: 0 6px 20px rgb(0 0 0 / 0.2); max-width: calc(100vw - 32px); }
  .dot { width: 8px; height: 8px; border-radius: 50%; background: var(--warn); animation: pulse 1.2s infinite; flex: none; }
  @keyframes pulse { 50% { opacity: 0.3; } }
</style>
