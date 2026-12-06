import assert from "node:assert/strict";
import { test } from "node:test";
import { linkify } from "./links";

const show = (text: string) =>
  linkify(text).map((s) => (s.href === undefined ? s.text : `[${s.text}]`)).join("");

test("linkify marks http and https links and nothing else", () => {
  const cases: [string, string][] = [
    ["no links here", "no links here"],
    ["", ""],
    ["https://example.com", "[https://example.com]"],
    ["see http://a.b/c?d=1#e and https://x.y", "see [http://a.b/c?d=1#e] and [https://x.y]"],
    ["HTTPS://EXAMPLE.COM/Path", "[HTTPS://EXAMPLE.COM/Path]"],
    ["end of sentence https://a.b/c.", "end of sentence [https://a.b/c]."],
    ["list: https://a.b, https://c.d; done!", "list: [https://a.b], [https://c.d]; done!"],
    ["(see https://a.b/x)", "(see [https://a.b/x])"],
    ["https://en.wikipedia.org/wiki/Go_(game)", "[https://en.wikipedia.org/wiki/Go_(game)]"],
    ["[https://a.b/c]", "[[https://a.b/c]]"],
    ["http://[::1]:8080/x", "[http://[::1]:8080/x]"],
    ['quoted "https://a.b/q" text', 'quoted "[https://a.b/q]" text'],
    ["javascript:alert(1) data:text/html,x file:///etc", "javascript:alert(1) data:text/html,x file:///etc"],
    ["xhttps://a.b", "xhttps://a.b"],
    ["https:// nothing", "https:// nothing"],
    ["line one\nhttps://a.b\nline three", "line one\n[https://a.b]\nline three"],
    ["https://例え.jp/パス。次", "[https://例え.jp/パス]。次"],
    ["see https://a.b/c…", "see [https://a.b/c…]"],
  ];
  for (const [input, want] of cases) assert.equal(show(input), want, input);
});

test("linkify keeps every character of the text, in order", () => {
  const text = "a https://x.y/z. b (https://q.r) c";
  assert.equal(linkify(text).map((s) => s.text).join(""), text);
  for (const s of linkify(text)) if (s.href !== undefined) assert.equal(s.href, s.text);
});

/** The simplest statement of the trimming rule, quadratic but obvious. */
function simpleTrim(url: string): string {
  const n = (ch: string) => url.split(ch).length - 1;
  for (;;) {
    const last = url[url.length - 1];
    if (last !== undefined && ".,;:!?".includes(last)) url = url.slice(0, -1);
    else if (last === ")" && n("(") < n(")")) url = url.slice(0, -1);
    else if (last === "]" && n("[") < n("]")) url = url.slice(0, -1);
    else return url;
  }
}

test("linkify trims links exactly as the simple rule does", () => {
  // A small deterministic generator over the characters that matter.
  let seed = 7;
  const next = () => (seed = (seed * 1103515245 + 12345) % 2147483648);
  const alphabet = ["a", "/", ".", ",", ")", "(", "]", "[", "!", ":"];
  for (let i = 0; i < 2000; i++) {
    let tail = "";
    for (let j = next() % 12; j > 0; j--) tail += alphabet[next() % alphabet.length];
    const url = "https://h" + tail;
    const links = linkify(url).filter((s) => s.href !== undefined);
    assert.equal(links.length, 1, url);
    assert.equal(links[0]!.href, simpleTrim(url), url);
  }
});

test("linkify stays linear on a link followed by many brackets", () => {
  const text = "https://a" + ")".repeat(64 * 1024);
  const start = Date.now();
  const segs = linkify(text);
  assert.ok(Date.now() - start < 500, "took " + (Date.now() - start) + " ms");
  assert.equal(segs[0]!.href, "https://a");
  assert.equal(segs[1]!.text.length, 64 * 1024);
});
