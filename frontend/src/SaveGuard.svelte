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
  .backdrop { position: fixed; inset: 0; background: rgb(0 0 0 / 0.35); display: grid; place-items: center; z-index: 50; padding: var(--sp-4); }
  .dialog { background: var(--surface); color: var(--text); border: 1px solid var(--border); border-radius: var(--r-lg); padding: var(--sp-4) var(--sp-5); max-width: 520px; width: 100%; display: grid; gap: 10px; box-shadow: var(--shadow-lg); }
  h2 { margin: 0; }
  ul { margin: 0; padding-left: 18px; }
  p { margin: var(--sp-2) 0 0; color: var(--muted); line-height: 1.45; }
  .buttons { display: flex; gap: var(--sp-2); justify-content: flex-end; flex-wrap: wrap; margin-top: 6px; }
  .banner { position: fixed; left: 50%; bottom: var(--sp-4); transform: translateX(-50%); z-index: 40; display: flex; align-items: center; gap: 10px; background: var(--surface); color: var(--text); border: 1px solid var(--warn); border-radius: var(--r-lg); padding: var(--sp-2) var(--sp-3); box-shadow: var(--shadow-lg); max-width: calc(100vw - 32px); }
  .dot { width: 8px; height: 8px; border-radius: 50%; background: var(--warn); animation: pulse 1.2s infinite; flex: none; }
  @keyframes pulse { 50% { opacity: 0.3; } }
</style>
