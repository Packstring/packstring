<script lang="ts">
  // A Hugging Face model card, rendered from Markdown and sanitised.
  // Relative links and images are resolved against the repo; every link
  // opens in the user's browser (the app window never navigates away).
  import { marked } from 'marked';
  import DOMPurify from 'dompurify';
  import { ExploreService } from '../bindings/github.com/packstring/packstring';

  let { id, markdown }: { id: string; markdown: string } = $props();

  const HF = 'https://huggingface.co';

  function resolve(href: string, kind: 'link' | 'img'): string | null {
    if (!href || href.startsWith('#')) return null;
    try {
      const u = new URL(href, `${HF}/${id}/${kind === 'img' ? 'resolve' : 'blob'}/main/`);
      if (u.protocol !== 'https:' && u.protocol !== 'http:') return null;
      if (kind === 'img' && u.protocol !== 'https:') return null; // no mixed content
      return u.toString();
    } catch {
      return null;
    }
  }

  const html = $derived.by(() => {
    const raw = marked.parse(markdown, { async: false, gfm: true }) as string;
    const clean = DOMPurify.sanitize(raw, {
      FORBID_TAGS: ['style', 'form', 'input', 'button', 'iframe', 'object', 'embed', 'video', 'audio'],
      FORBID_ATTR: ['style'],
    });
    const tpl = document.createElement('template');
    tpl.innerHTML = clean;
    for (const img of tpl.content.querySelectorAll('img')) {
      const src = resolve(img.getAttribute('src') ?? '', 'img');
      if (!src) {
        img.remove();
        continue;
      }
      img.setAttribute('src', src);
      img.setAttribute('loading', 'lazy');
      img.setAttribute('referrerpolicy', 'no-referrer');
    }
    for (const a of tpl.content.querySelectorAll('a')) {
      const href = resolve(a.getAttribute('href') ?? '', 'link');
      if (href) a.setAttribute('href', href);
      else a.removeAttribute('href');
      a.setAttribute('rel', 'noreferrer');
    }
    return tpl.innerHTML;
  });

  function onClick(e: MouseEvent) {
    const a = (e.target as HTMLElement | null)?.closest('a');
    if (!a) return;
    e.preventDefault();
    const href = a.getAttribute('href');
    if (href) ExploreService.OpenLink(href);
  }
</script>

<!-- svelte-ignore a11y_click_events_have_key_events, a11y_no_static_element_interactions -->
<div class="readme" onclick={onClick}>
  {@html html}
</div>

<style>
  .readme { font-size: 13px; line-height: 1.55; overflow-wrap: anywhere; min-width: 0; }
  .readme :global(h1) { font-size: 20px; margin: 16px 0 8px; }
  .readme :global(h2) { font-size: 17px; margin: 16px 0 8px; padding-bottom: 4px; border-bottom: 1px solid var(--border); }
  .readme :global(h3) { font-size: 15px; margin: 14px 0 6px; }
  .readme :global(h4), .readme :global(h5), .readme :global(h6) { font-size: 13px; margin: 12px 0 4px; }
  .readme :global(p) { margin: 8px 0; }
  .readme :global(a) { color: var(--accent); }
  .readme :global(img) { max-width: 100%; height: auto; }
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
