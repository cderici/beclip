import assert from "node:assert/strict";
import { test } from "node:test";
import { type ClipboardEnv, copyItem, rawURL } from "./copy";
import type { Item } from "./list";

const base: Item = {
  id: "01J00000000000000000000000", kind: "text", mime: "text/plain; charset=utf-8", size: 5,
  created_at: "2026-11-23T12:00:00.000Z", pinned: false, sensitive: false, expires_at: null,
};

/** Records what reaches the clipboard and when the write started. */
class Recorder {
  calls: string[] = [];
  written: unknown[] = [];
  fetched: string[] = [];
  env(opts: { withClipboardItem: boolean; body?: string; status?: number }): ClipboardEnv {
    const self = this;
    class FakeClipboardItem {
      constructor(readonly data: Record<string, Promise<Blob>>) {}
    }
    return {
      clipboard: {
        writeText(text: string) {
          self.calls.push("writeText");
          self.written.push(text);
          return Promise.resolve();
        },
        write(items: ClipboardItems) {
          self.calls.push("write");
          self.written.push(items);
          return Promise.resolve();
        },
      },
      ClipboardItem: opts.withClipboardItem ? (FakeClipboardItem as unknown as typeof ClipboardItem) : undefined,
      fetch: (input) => {
        self.fetched.push(String(input));
        return Promise.resolve(new Response(opts.body ?? "", { status: opts.status ?? 200 }));
      },
    };
  }
}

test("inline text is written synchronously, without a fetch", () => {
  const r = new Recorder();
  void copyItem({ ...base, text: "hello" }, r.env({ withClipboardItem: true }));
  // The write must have started before copyItem returned.
  assert.deepEqual(r.calls, ["writeText"]);
  assert.deepEqual(r.written, ["hello"]);
  assert.deepEqual(r.fetched, []);
});

test("large text goes through ClipboardItem with a promise of a text/plain blob", async () => {
  const r = new Recorder();
  void copyItem({ ...base, preview: "abc" }, r.env({ withClipboardItem: true, body: "abc…full" }));
  assert.deepEqual(r.calls, ["write"], "write starts synchronously");
  const items = r.written[0] as Array<{ data: Record<string, Promise<Blob>> }>;
  const blob = await items[0]!.data["text/plain"]!;
  assert.equal(blob.type, "text/plain");
  assert.equal(await blob.text(), "abc…full");
  assert.deepEqual(r.fetched, [rawURL(base.id)]);
});

test("without ClipboardItem, large text is fetched and then written", async () => {
  const r = new Recorder();
  await copyItem({ ...base, preview: "abc" }, r.env({ withClipboardItem: false, body: "full text" }));
  assert.deepEqual(r.calls, ["writeText"]);
  assert.deepEqual(r.written, ["full text"]);
});

test("a failed fetch rejects the copy", async () => {
  const r = new Recorder();
  await assert.rejects(
    copyItem({ ...base, preview: "abc" }, r.env({ withClipboardItem: false, status: 404 })),
    /could not load the item \(404\)/,
  );
  assert.deepEqual(r.calls, []);
});

test("the raw URL escapes the id", () => {
  assert.equal(rawURL("a/b"), "/api/items/a%2Fb/raw");
});
