import assert from "node:assert/strict";
import { File as NodeFile } from "node:buffer";
import { test } from "node:test";
import { type CacheLike, type PendingPart, hasPendingShare, pendingShares, readShare, shareID, shareText, storeShare } from "./share";

// Node 18 has no global File, so the tests build files from node:buffer.
const file = (body: string, name: string, type: string) => new NodeFile([body], name, { type }) as unknown as File;

/** A Cache stand-in over a Map; bodies are kept as bytes. */
class MapCache implements CacheLike {
  entries = new Map<string, { body: ArrayBuffer; headers: [string, string][] }>();
  async match(key: string) {
    const e = this.entries.get(key);
    return e && new Response(e.body, { headers: e.headers });
  }
  async put(key: string, res: Response) {
    this.entries.set(key, { body: await res.arrayBuffer(), headers: [...res.headers.entries()] });
  }
  async delete(key: string) {
    return this.entries.delete(key);
  }
  async keys() {
    return [...this.entries.keys()].map((url) => ({ url: "https://clip.example.com" + url }));
  }
}

const describe = async (p: PendingPart) =>
  p.kind === "text" ? `text:${p.text}` : `file:${p.name}|${p.type}|${await p.body.text()}`;

test("shareText combines title, text and url without repeating them", () => {
  const cases: [string, string, string, string][] = [
    ["", "", "", ""],
    ["Title", "", "", "Title"],
    ["", "just text", "", "just text"],
    ["", "", "https://a.com", "https://a.com"],
    ["Page", "https://a.com/x", "", "Page\nhttps://a.com/x"],
    ["Page", "read https://a.com/x", "https://a.com/x", "Page\nread https://a.com/x"],
    ["", "see https://a.com/page", "https://a.com", "see https://a.com/page"],
    ["Same", "Same", "", "Same"],
    ["T", "x", "https://u", "T\nx\nhttps://u"],
    ["  ", "\n", " https://u ", " https://u "],
    ["", "  two  spaces\n kept ", "", "  two  spaces\n kept "],
  ];
  for (const [title, text, url, want] of cases) assert.equal(shareText(title, text, url), want, JSON.stringify([title, text, url]));
});

test("readShare takes the strings and the named files in order", () => {
  const form = new FormData();
  form.append("title", "T");
  form.append("text", "hello");
  form.append("file", file("one", "a.png", "image/png") as unknown as Blob, "a.png");
  form.append("file", new Blob([]), ""); // an empty form part: no file
  form.append("file", file("", "empty.txt", "text/plain") as unknown as Blob, "empty.txt");
  const share = readShare(form);
  assert.equal(share.title, "T");
  assert.equal(share.text, "hello");
  assert.equal(share.url, "");
  assert.deepEqual(share.files.map((f) => [f.name, f.type, f.body.size]), [["a.png", "image/png", 3], ["empty.txt", "text/plain", 0]]);
});

test("a stored share comes back part by part and is gone after the last", async () => {
  const cache = new MapCache();
  await storeShare(cache, {
    title: "Pic", text: "", url: "",
    files: [{ name: "Grüße 1.png", type: "image/png", body: new Blob(["P1"]) }, { name: "b.bin", type: "", body: new Blob(["B"]) }],
  }, 1000);
  assert.equal(await hasPendingShare(cache), true);
  let [share, ...rest] = await pendingShares(cache);
  assert.equal(rest.length, 0);
  assert.equal(share!.at, 1000, "the arrival time comes from the share id");
  assert.deepEqual(await Promise.all(share!.parts.map(describe)), ["text:Pic", "file:Grüße 1.png|image/png|P1", "file:b.bin||B"]);
  // Two parts done, then the app is closed: the rest comes back.
  await share!.done(share!.parts[0]!);
  await share!.done(share!.parts[1]!);
  [share] = await pendingShares(cache);
  assert.deepEqual(await Promise.all(share!.parts.map(describe)), ["file:b.bin||B"]);
  await share!.done(share!.parts[0]!);
  assert.deepEqual(await pendingShares(cache), []);
  assert.equal(await hasPendingShare(cache), false);
  assert.equal(cache.entries.size, 0);
});

test("a kept note comes back with the parts still to upload and goes with the last one", async () => {
  const cache = new MapCache();
  await storeShare(cache, { title: "", text: "t", url: "", files: [{ name: "a", type: "", body: new Blob(["1"]) }] }, 1000);
  let share = (await pendingShares(cache))[0]!;
  assert.equal(share.note, "");
  await share.keepNote("für März");
  assert.equal(share.note, "für März");
  await share.done(share.parts[0]!);
  // The app is closed here; the file is still to upload.
  share = (await pendingShares(cache))[0]!;
  assert.deepEqual(await Promise.all(share.parts.map(describe)), ["file:a||1"]);
  assert.equal(share.note, "für März");
  await share.done(share.parts[0]!);
  assert.equal(cache.entries.size, 0);
});

test("an emptied note is forgotten", async () => {
  const cache = new MapCache();
  await storeShare(cache, { title: "", text: "t", url: "", files: [] }, 1000);
  await (await pendingShares(cache))[0]!.keepNote("old");
  await (await pendingShares(cache))[0]!.keepNote("");
  assert.equal((await pendingShares(cache))[0]!.note, "");
});

test("a note that can't be kept still goes with this upload; an older one is forgotten", async () => {
  const cache = new MapCache();
  await storeShare(cache, { title: "", text: "t", url: "", files: [] }, 1000);
  await (await pendingShares(cache))[0]!.keepNote("older");
  cache.put = async () => {
    throw new Error("QuotaExceededError");
  };
  const share = (await pendingShares(cache))[0]!;
  await share.keepNote("n");
  assert.equal(share.note, "n");
  assert.equal((await pendingShares(cache))[0]!.note, "");
});

test("a share whose parts are all gone is removed with its note", async () => {
  const cache = new MapCache();
  await storeShare(cache, { title: "", text: "t", url: "", files: [] }, 1000);
  await (await pendingShares(cache))[0]!.keepNote("n");
  // The app was closed right after the last part was deleted.
  await cache.delete([...cache.entries.keys()].find((k) => k.endsWith("/text"))!);
  assert.deepEqual(await pendingShares(cache), []);
  assert.equal(cache.entries.size, 0);
});

test("several waiting shares are all kept and come back oldest first", async () => {
  const cache = new MapCache();
  await storeShare(cache, { title: "", text: "second", url: "", files: [] }, 2000);
  await storeShare(cache, { title: "", text: "first", url: "", files: [] }, 1000);
  const shares = await pendingShares(cache);
  assert.deepEqual(await Promise.all(shares.map((s) => describe(s.parts[0]!))), ["text:first", "text:second"]);
});

test("a share still being written is left alone; a cut-off one is cleaned later", async () => {
  const cache = new MapCache();
  const now = 10 * 60 * 1000;
  // Parts without meta: one store in progress, one killed long ago.
  await cache.put(`/share/${shareID(now - 1000)}/text`, new Response("in progress"));
  await cache.put(`/share/${shareID(now - 6 * 60 * 1000)}/text`, new Response("killed"));
  await cache.put(`/share/${shareID(now + 6 * 60 * 1000)}/text`, new Response("from a clock that was ahead"));
  assert.deepEqual(await pendingShares(cache), []);
  assert.equal(await hasPendingShare(cache), false);
  assert.equal(cache.entries.size, 3, "the page deletes nothing without meta");
  await storeShare(cache, { title: "", text: "new", url: "", files: [] }, now);
  const left = [...cache.entries.keys()].filter((k) => k.endsWith("/text"));
  assert.equal(left.length, 2, "the killed stores are gone, the one in progress stays");
  assert.ok(left.some((k) => k.startsWith(`/share/${shareID(now - 1000).split("-")[0]}`)));
});

test("a damaged meta drops its share; an empty share is nothing", async () => {
  const cache = new MapCache();
  await cache.put("/share/0000000001-x/meta", new Response("{not json"));
  await cache.put("/share/0000000001-x/text", new Response("t"));
  assert.deepEqual(await pendingShares(cache), []);
  assert.equal(cache.entries.size, 0);
  await storeShare(cache, { title: " ", text: "", url: "", files: [] }, 5);
  assert.deepEqual(await pendingShares(cache), []);
  assert.equal(cache.entries.size, 0);
});

test("share ids sort by time", () => {
  const ids = [shareID(9), shareID(10), shareID(36 ** 4), shareID(Date.now())];
  assert.deepEqual([...ids].sort(), ids);
});

test("a store that fails removes what it wrote and rethrows", async () => {
  const cache = new MapCache();
  let puts = 0;
  const full: CacheLike = {
    match: (k) => cache.match(k),
    delete: (k) => cache.delete(k),
    keys: () => cache.keys(),
    put: async (k, res) => {
      if (++puts === 3) throw new Error("QuotaExceededError");
      await cache.put(k, res);
    },
  };
  const files = [{ name: "a", type: "", body: new Blob(["1"]) }, { name: "b", type: "", body: new Blob(["2"]) }];
  await assert.rejects(storeShare(full, { title: "", text: "t", url: "", files }, 1000), /QuotaExceededError/);
  assert.equal(cache.entries.size, 0);
});
