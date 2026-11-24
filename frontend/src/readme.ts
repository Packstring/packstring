import DOMPurify from 'dompurify';
import { marked } from 'marked';

const HF = 'https://huggingface.co';

function resolve(href: string, id: string, kind: 'link' | 'img'): string | null {
  if (!href || href.startsWith('#')) return null;
  try {
    const url = new URL(href, `${HF}/${id}/${kind === 'img' ? 'resolve' : 'blob'}/main/`);
    if (url.protocol !== 'https:' && url.protocol !== 'http:') return null;
    if (kind === 'img' && url.protocol !== 'https:') return null;
    return url.toString();
  } catch {
    return null;
  }
}

function imagePlaceholder(src: string, alt: string, inLink: boolean): HTMLSpanElement {
  const placeholder = document.createElement('span');
  placeholder.className = 'image-placeholder';

  const text = document.createElement('span');
  text.className = 'image-alt';
  text.textContent = alt || 'image';
  placeholder.append(text);
  // An image inside a link (a badge, say) keeps the outer link: a link
  // inside a link isn't valid HTML, and the parser would split them apart.
  if (inLink) return placeholder;
  placeholder.append(' ');

  const link = document.createElement('a');
  link.href = src;
  link.rel = 'noreferrer';
  link.textContent = 'Open image';
  placeholder.append(link);
  return placeholder;
}

function processImage(img: HTMLImageElement, id: string, loadImages: boolean): Element | null {
  const src = resolve(img.getAttribute('src') ?? '', id, 'img');
  if (!src) return null;

  if (!loadImages) {
    // These could fetch independently of the placeholder image.
    img.removeAttribute('srcset');
    img.removeAttribute('sizes');
    return imagePlaceholder(src, img.getAttribute('alt') ?? '', img.closest('a') !== null);
  }

  img.setAttribute('src', src);
  img.setAttribute('loading', 'lazy');
  img.setAttribute('referrerpolicy', 'no-referrer');
  return img;
}

export function renderReadme(markdown: string, id: string, loadImages: boolean): string {
  const raw = marked.parse(markdown, { async: false, gfm: true }) as string;
  const forbidTags = ['style', 'form', 'input', 'button', 'iframe', 'object', 'embed', 'video', 'audio'];
  const forbidAttrs = ['style'];
  if (!loadImages) {
    forbidTags.push('link', 'source', 'track', 'svg', 'math', 'base', 'meta');
    forbidAttrs.push('srcset', 'background', 'ping');
  }
  const clean = DOMPurify.sanitize(raw, {
    FORBID_TAGS: forbidTags,
    FORBID_ATTR: forbidAttrs,
  });
  const template = document.createElement('template');
  template.innerHTML = clean;

  if (!loadImages) {
    // These can fetch independently of an img src. Markdown cards do not need them.
    for (const element of template.content.querySelectorAll<HTMLElement>('*')) {
      element.removeAttribute('srcset');
      element.removeAttribute('background');
    }
  }
  for (const img of Array.from(template.content.querySelectorAll<HTMLImageElement>('img'))) {
    const replacement = processImage(img, id, loadImages);
    if (replacement) img.replaceWith(replacement);
    else img.remove();
  }
  for (const anchor of template.content.querySelectorAll('a')) {
    const href = resolve(anchor.getAttribute('href') ?? '', id, 'link');
    if (href) anchor.setAttribute('href', href);
    else anchor.removeAttribute('href');
    anchor.setAttribute('rel', 'noreferrer');
  }
  return template.innerHTML;
}
