import assert from "node:assert/strict";
import { File as NodeFile } from "node:buffer";
import { test } from "node:test";
import type { Item } from "./list";
import { type ShareEnv, ShareSlot, filesShareable, maxTextLength, shareFile, shareItem } from "./shareout";

const base: Item = {
  id: "01JABCDEFGHJKMNPQRSTVWXYZ0", kind: "text", mime: "text/plain; charset=utf-8", size: 5,
  created_at: "2026-11-23T12:00:00.000Z", pinned: false, sensitive: false, expires_at: null,
};
const file = (over: Partial<Item>): Item => ({ ...base, kind: "file", mime: "application/pdf", name: "a.pdf", ...over });

class DOMErr extends Error {
  constructor(readonly name: string) {
    super(name);
  }
}

/** Behaves like Chrome: canShare says yes to any files; share enforces activation. */
class FakeBrowser {
  active = true;
  shared: string[] = [];
  fetched: string[] = [];
  fail: string | null = null;
  env(body = "BYTES", status = 200): ShareEnv {
    return {
      share: async (data) => {
        if (!this.active) throw new DOMErr("NotAllowedError");
        if (this.fail) throw new DOMErr(this.fail);
        if (data.text !== undefined) this.shared.push("text:" + data.text);
        for (const f of data.files ?? []) this.shared.push(`file:${f.name}|${f.type}|${await f.text()}`);
      },
      canShare: (data) => (data.files?.length ?? 0) > 0,
      isActive: () => this.active,
      fetch: async (input) => {
        this.fetched.push(String(input));
        return new Response(body, { status });
      },
      makeFile: (blob, name, type) => new NodeFile([blob as never], name, { type }) as unknown as File,
    };
  }
}

test("shareFile follows Chrome's rules for names and types", () => {
  const ok: [Partial<Item>, string][] = [
    [{ name: "report.pdf" }, "report.pdf"],
    [{ name: "notes.txt", mime: "text/plain" }, "notes.txt"],
    [{ name: "clip.mp4", mime: "video/mp4" }, "clip.mp4"],
    [{ name: "x.JPG", mime: "image/jpeg", kind: "image" }, "x.JPG"],
    [{ name: "photo", mime: "image/png", kind: "image" }, "photo.png"],
    [{ name: "shot.bin", mime: "image/jpeg", kind: "image" }, "shot.bin.jpg"],
  ];
  for (const [over, name] of ok) assert.deepEqual(shareFile(file(over)), { name, type: (over.mime ?? "application/pdf") }, JSON.stringify(over));
  const refused: [Partial<Item>, string][] = [
    [{ name: "a.zip", mime: "application/zip" }, "This browser can't share .zip files; use Download"],
    [{ name: "doc.docx" }, "This browser can't share .docx files; use Download"],
    [{ name: "first-big.bin", mime: "application/octet-stream" }, "This browser can't share .bin files; use Download"],
    [{ name: "file" }, "This browser can't share files without an extension; use Download"],
    [{ name: ".bashrc" }, "This browser can't share files without an extension; use Download"],
    [{ name: "a..pdf" }, "This browser can't share a file with this name; use Download"],
    [{ name: "a.pdf " }, "This browser can't share a file with this name; use Download"],
    [{ name: "photo.", mime: "image/png", kind: "image" }, "This browser can't share a file with this name; use Download"],
    [{ name: "notes.txt", mime: "application/octet-stream" }, "This browser can't share application/octet-stream files; use Download"],
    [{ name: "big.pdf", size: 50 * 1024 * 1024 + 1 }, "This browser can't share files over 50 MiB; use Download"],
  ];
  for (const [over, why] of refused) assert.equal(shareFile(file(over)), why, JSON.stringify(over));
});

test("inline text is shared at once, inside the click, without a fetch", async () => {
  const b = new FakeBrowser();
  const env = b.env();
  let calledBeforeAwait = false;
  const realShare = env.share;
  env.share = (data) => {
    calledBeforeAwait = true;
    return realShare(data);
  };
  const p = shareItem({ ...base, text: "hello" }, env, new ShareSlot());
  assert.equal(calledBeforeAwait, true, "share starts synchronously");
  assert.equal(await p, "shared");
  assert.deepEqual(b.shared, ["text:hello"]);
  assert.deepEqual(b.fetched, []);
});

test("fetched text goes as text up to 120 KiB, as a .txt file beyond", async () => {
  for (const [len, want] of [[maxTextLength, "text"], [maxTextLength + 1, "file"]] as const) {
    const b = new FakeBrowser();
    const body = "x".repeat(len);
    assert.equal(await shareItem({ ...base, preview: "x" }, b.env(body), new ShareSlot()), "shared");
    assert.equal(b.shared.length, 1);
    if (want === "text") assert.equal(b.shared[0], "text:" + body);
    else assert.equal(b.shared[0], `file:beclip-01jabcde.txt|text/plain|${body}`);
  }
});

test("a file is shared under its name and type with its bytes", async () => {
  const b = new FakeBrowser();
  assert.equal(await shareItem(file({ name: "report.pdf" }), b.env("%PDF"), new ShareSlot()), "shared");
  assert.deepEqual(b.shared, ["file:report.pdf|application/pdf|%PDF"]);
  assert.deepEqual(b.fetched, [`/api/items/${base.id}/raw`]);
});

test("a type Chrome refuses is turned down before any download", async () => {
  const b = new FakeBrowser();
  await assert.rejects(shareItem(file({ name: "a.zip", mime: "application/zip" }), b.env(), new ShareSlot()), /This browser can't share \.zip files/);
  assert.deepEqual(b.fetched, []);
  assert.deepEqual(b.shared, []);
});

test("when the click expired during the download, the second tap shares without downloading", async () => {
  const b = new FakeBrowser();
  const slot = new ShareSlot();
  b.active = false;
  assert.equal(await shareItem(file({}), b.env("PDF1"), slot), "again");
  assert.deepEqual(b.shared, [], "share is not even tried");
  b.active = true; // the second tap
  assert.equal(await shareItem(file({}), b.env("PDF2"), slot), "shared");
  assert.deepEqual(b.shared, ["file:a.pdf|application/pdf|PDF1"]);
  assert.equal(b.fetched.length, 1);
  assert.equal(slot.take(base.id), null, "the slot is empty afterwards");
});

test("a refusal while the click counts is reported and nothing is kept", async () => {
  const b = new FakeBrowser();
  const slot = new ShareSlot();
  b.fail = "NotAllowedError";
  await assert.rejects(shareItem(file({}), b.env(), slot), /this browser refused to share this item/);
  assert.equal(slot.take(base.id), null);
});

test("a closed share sheet is a quiet cancel; other failures report", async () => {
  const b = new FakeBrowser();
  b.fail = "AbortError";
  assert.equal(await shareItem({ ...base, text: "x" }, b.env(), new ShareSlot()), "cancelled");
  const failed = new ShareSlot();
  await assert.rejects(shareItem(file({}), new FakeBrowser().env("", 404), failed), /could not load the item \(404\)/);
  assert.equal(failed.loading, null, "a failed download doesn't leave the item marked as loading");
  const noFiles = new FakeBrowser().env();
  noFiles.canShare = () => false;
  await assert.rejects(shareItem(file({}), noFiles, new ShareSlot()), /this browser can't share files/);
  assert.equal(filesShareable(noFiles), false);
  assert.equal(filesShareable(new FakeBrowser().env()), true);
});

test("the slot keeps one item and forgets it when the item leaves the list", () => {
  const slot = new ShareSlot();
  slot.keep("A", { text: "a" });
  slot.keep("B", { text: "b" });
  assert.equal(slot.take("A"), null);
  assert.deepEqual(slot.take("B"), { text: "b" });
  slot.clearUnless(new Set(["B", "C"]));
  assert.deepEqual(slot.take("B"), { text: "b" });
  slot.clearUnless(new Set(["C"]));
  assert.equal(slot.take("B"), null);
  slot.keep("C", { text: "c" });
  slot.clear();
  assert.equal(slot.take("C"), null);
});

test("a second tap while the download runs doesn't start another one", async () => {
  const b = new FakeBrowser();
  const slot = new ShareSlot();
  let release!: () => void;
  const env = b.env("PDF");
  const realFetch = env.fetch;
  env.fetch = async (input, init) => {
    await new Promise<void>((r) => (release = r));
    return realFetch(input, init);
  };
  const first = shareItem(file({}), env, slot);
  await new Promise((r) => setImmediate(r));
  assert.equal(await shareItem(file({}), env, slot), "loading");
  release();
  assert.equal(await first, "shared");
  assert.equal(b.fetched.length, 1);
  assert.equal(slot.loading, null);
});
