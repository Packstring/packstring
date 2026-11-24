<script lang="ts">
  // A Hugging Face model card, rendered from Markdown and sanitised.
  // Relative links and images are resolved against the repo; every link
  // opens in the user's browser (the app window never navigates away).
  import { onMount } from 'svelte';
  import { ExploreService } from '../bindings/github.com/packstring/packstring';
  import { UIService } from '../bindings/github.com/packstring/packstring';
  import { renderReadme } from './readme';

  let { id, markdown }: { id: string; markdown: string } = $props();

  // Start closed so a saved opt-out cannot fetch before the Wails getter returns.
  let loadImages = $state(false);
  let imageSettingError = $state('');
  let settingChange = 0;

  onMount(async () => {
    try {
      const value = await UIService.ReadmeImages();
      if (settingChange === 0) loadImages = value;
    } catch {
      // Keep the privacy-preserving initial value if the getter is unavailable.
    }
  });

  async function setLoadImages(event: Event) {
    const next = (event.currentTarget as HTMLInputElement).checked;
    const change = ++settingChange;
    loadImages = next;
    imageSettingError = '';
    try {
      const saved = await UIService.SetReadmeImages(next);
      if (change === settingChange) loadImages = saved;
    } catch (e) {
      if (change === settingChange) {
        loadImages = !next;
        imageSettingError = String(e);
      }
    }
  }

  const html = $derived(renderReadme(markdown, id, loadImages));

  function onClick(e: MouseEvent) {
    const a = (e.target as HTMLElement | null)?.closest('a');
    if (!a) return;
    e.preventDefault();
    const href = a.getAttribute('href');
    if (href) ExploreService.OpenLink(href);
  }
</script>

<label class="image-setting">
  <span>
    <span class="setting-label">Load images</span>
    <span id="readme-image-hint" class="setting-hint">Images load from the hosts the model card links to</span>
  </span>
  <span class="switch">
    <input type="checkbox" role="switch" checked={loadImages} aria-describedby="readme-image-hint" onchange={setLoadImages} />
    <span class="slider" aria-hidden="true"></span>
  </span>
</label>
{#if imageSettingError}<p class="setting-error">Could not save image setting: {imageSettingError}</p>{/if}

<!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
<div class="readme" onclick={onClick}>
  {@html html}
</div>

<style>
  .image-setting { display: flex; align-items: center; justify-content: space-between; gap: 12px; margin: 4px 0 8px; color: var(--muted); font-size: 12px; }
  .setting-label { display: block; color: var(--text); font-size: 13px; }
  .setting-hint { display: block; margin-top: 2px; }
  .setting-error { margin: -4px 0 8px; color: var(--err); font-size: 12px; }
  .switch { position: relative; flex: none; width: 38px; height: 22px; }
  .switch input { position: absolute; inset: 0; z-index: 1; width: 100%; height: 100%; margin: 0; opacity: 0; cursor: pointer; }
  .slider { position: absolute; inset: 0; border: 1px solid var(--border); border-radius: 999px; background: var(--muted); transition: background 0.15s, border-color 0.15s; }
  .slider::before { content: ''; position: absolute; width: 16px; height: 16px; left: 2px; top: 2px; border-radius: 50%; background: var(--bg); transition: transform 0.15s; }
  .switch input:checked + .slider { border-color: var(--accent); background: var(--accent); }
  .switch input:checked + .slider::before { transform: translateX(16px); }
  .switch input:focus-visible + .slider { outline: 2px solid var(--accent); outline-offset: 2px; }
  .readme { font-size: 13px; line-height: 1.55; overflow-wrap: anywhere; min-width: 0; }
  .readme :global(h1) { font-size: 20px; margin: 16px 0 8px; }
  .readme :global(h2) { font-size: 17px; margin: 16px 0 8px; padding-bottom: 4px; border-bottom: 1px solid var(--border); }
  .readme :global(h3) { font-size: 15px; margin: 14px 0 6px; }
  .readme :global(h4), .readme :global(h5), .readme :global(h6) { font-size: 13px; margin: 12px 0 4px; }
  .readme :global(p) { margin: 8px 0; }
  .readme :global(a) { color: var(--accent); }
  .readme :global(img) { max-width: 100%; height: auto; }
  .readme :global(.image-placeholder) { display: inline-flex; align-items: center; gap: 4px; color: var(--muted); font-size: 12px; }
  .readme :global(.image-placeholder a) { color: var(--accent); }
  .readme :global(pre) { background: var(--code-bg); border: 1px solid var(--border); border-radius: 6px; padding: 10px; overflow-x: auto; font-size: 12px; }
  .readme :global(code) { background: var(--code-bg); border-radius: 4px; padding: 1px 4px; font-size: 12px; }
  .readme :global(pre code) { background: none; padding: 0; }
  .readme :global(table) { border-collapse: collapse; display: block; overflow-x: auto; max-width: 100%; margin: 8px 0; }
  .readme :global(th), .readme :global(td) { border: 1px solid var(--border); padding: 4px 8px; text-align: left; }
  .readme :global(blockquote) { margin: 8px 0; padding: 0 12px; border-left: 3px solid var(--border); color: var(--muted); }
  .readme :global(hr) { border: none; border-top: 1px solid var(--border); margin: 16px 0; }
  .readme :global(ul), .readme :global(ol) { padding-left: 22px; }
  .readme :global(details) { margin: 8px 0; }
</style>
