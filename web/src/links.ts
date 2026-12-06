// Finding web links in item text, so the page can make them clickable.

/** A run of text; href is set for a link. */
export interface Segment {
  text: string;
  href?: string;
}

// http(s) URLs only: other schemes (javascript:, data:, file:) never
// become links. A URL ends at whitespace, quotes, angle brackets and the
// full-width punctuation of East Asian text.
const urlPattern = /\bhttps?:\/\/[^\s<>"'`。、，「」『』（）！？]+/gi;

// Punctuation that ends a sentence after a link.
const trailing = ".,;:!?";

/**
 * Removes what usually follows a link in prose rather than belonging to it:
 * trailing punctuation, and closing brackets that have no opening one in
 * the link. Linear: the bracket counts are taken once.
 */
function trimLink(url: string): string {
  let parens = count(url, "(") - count(url, ")");
  let squares = count(url, "[") - count(url, "]");
  let end = url.length;
  for (;;) {
    const last = url[end - 1];
    if (last === undefined) break;
    if (trailing.includes(last)) {
      end--;
    } else if (last === ")" && parens < 0) {
      parens++;
      end--;
    } else if (last === "]" && squares < 0) {
      squares++;
      end--;
    } else {
      break;
    }
  }
  return url.slice(0, end);
}

function count(s: string, ch: string): number {
  return s.split(ch).length - 1;
}

/** Splits text into plain runs and http(s) links, in order. */
export function linkify(text: string): Segment[] {
  const out: Segment[] = [];
  let last = 0;
  for (const m of text.matchAll(urlPattern)) {
    const url = trimLink(m[0]);
    if (!/^https?:\/\/[^/]/i.test(url)) continue; // no host
    const start = m.index;
    if (start > last) out.push({ text: text.slice(last, start) });
    out.push({ text: url, href: url });
    last = start + url.length;
  }
  if (last < text.length) out.push({ text: text.slice(last) });
  return out;
}
