import { renderMarkdown } from '@grafana/data';

/**
 * The investigation report is written by a model that read logs, spans and metrics, any of which
 * can carry a planted instruction. Anything in the report that makes the browser fetch a URL on
 * its own (an image, an iframe, a video poster, a CSS url()) would let such an instruction send
 * what the model read to someone else's server just by rendering. So the report keeps only text
 * formatting and plain links: an image becomes a link to it, and every other element or
 * attribute that loads something is dropped.
 */

/** Elements the report keeps. Every other element is unwrapped (its content kept) or dropped. */
const KEEP = new Set([
  'p',
  'br',
  'hr',
  'h1',
  'h2',
  'h3',
  'h4',
  'h5',
  'h6',
  'ul',
  'ol',
  'li',
  'blockquote',
  'pre',
  'code',
  'em',
  'strong',
  'b',
  'i',
  'del',
  's',
  'sup',
  'sub',
  'kbd',
  'a',
  'table',
  'thead',
  'tbody',
  'tfoot',
  'tr',
  'th',
  'td',
  'span',
  'div',
  'details',
  'summary',
  'input',
]);

/** Elements removed with their content: they load or embed something, or their text is code. */
const DROP = new Set([
  'script',
  'style',
  'iframe',
  'frame',
  'frameset',
  'object',
  'embed',
  'video',
  'audio',
  'source',
  'track',
  'picture',
  'canvas',
  'link',
  'meta',
  'base',
  'template',
  'noscript',
  'form',
  'button',
  'select',
  'textarea',
]);

/** Attributes kept, per element. None of them makes the browser fetch anything. */
const ATTRS: Record<string, string[]> = {
  a: ['href', 'title'],
  code: ['class'],
  ol: ['start'],
  th: ['align', 'colspan', 'rowspan'],
  td: ['align', 'colspan', 'rowspan'],
  input: ['type', 'checked', 'disabled'],
};

/** A URL a link may point at: http(s), mailto, or a path in this Grafana. */
function safeHref(href: string | null): string | null {
  if (!href) {
    return null;
  }
  try {
    const url = new URL(href, window.location.origin);
    return ['http:', 'https:', 'mailto:'].includes(url.protocol) ? href : null;
  } catch {
    return null;
  }
}

/** An image as a link to it (alt text when it has no usable URL): shown, never fetched. */
function imageAsLink(img: Element, doc: Document): Node {
  const src = img.getAttribute('src');
  const text = img.getAttribute('alt')?.trim() || src || 'image';
  const href = src && /^https?:/i.test(src) ? safeHref(src) : null;
  if (!href) {
    return doc.createTextNode(text);
  }
  const a = doc.createElement('a');
  a.setAttribute('href', href);
  a.textContent = text;
  return a;
}

function clean(parent: Node, doc: Document): void {
  for (const node of Array.from(parent.childNodes)) {
    if (node.nodeType === Node.COMMENT_NODE) {
      node.parentNode?.removeChild(node);
      continue;
    }
    if (node.nodeType !== Node.ELEMENT_NODE) {
      continue;
    }
    const el = node as Element;
    const tag = el.tagName.toLowerCase();
    if (tag === 'img') {
      el.replaceWith(imageAsLink(el, doc));
      continue;
    }
    if (DROP.has(tag) || (tag === 'input' && el.getAttribute('type') !== 'checkbox')) {
      el.remove();
      continue;
    }
    clean(el, doc);
    if (!KEEP.has(tag)) {
      el.replaceWith(...Array.from(el.childNodes));
      continue;
    }
    const allowed = ATTRS[tag] ?? [];
    for (const attr of Array.from(el.attributes)) {
      if (!allowed.includes(attr.name.toLowerCase())) {
        el.removeAttribute(attr.name);
      }
    }
    if (tag === 'a') {
      const href = safeHref(el.getAttribute('href'));
      if (href) {
        el.setAttribute('href', href);
        el.setAttribute('rel', 'noopener noreferrer');
      } else {
        el.removeAttribute('href');
      }
    }
    if (tag === 'input') {
      el.setAttribute('disabled', '');
    }
  }
}

/**
 * The report's markdown as HTML that loads nothing when rendered. Parsed in a DOMParser document,
 * which has no browsing context, so nothing in it is fetched while it is cleaned.
 */
export function renderReportHtml(markdown: string): string {
  const html = renderMarkdown(markdown);
  const doc = new DOMParser().parseFromString(`<body>${html}</body>`, 'text/html');
  clean(doc.body, doc);
  return doc.body.innerHTML;
}
