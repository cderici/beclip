import assert from "node:assert/strict";
import { test } from "node:test";
import { Controller, type ControllerDeps, type Page, reconnectDelay } from "./controller";
import type { StreamHandlers } from "./events";
import type { Item } from "./list";

function item(id: string): Item {
  return {
    id, kind: "text", mime: "text/plain; charset=utf-8", size: 1,
    created_at: "2026-11-23T12:00:00.000Z", pinned: false, sensitive: false, expires_at: null, text: id,
  };
}

class Unauthorized extends Error {}

/** Deferred list requests the test answers by hand, plus a recording stream. */
class Fake implements ControllerDeps {
  requests: { before: string | null; q: string; resolve(p: Page): void; reject(e: unknown): void }[] = [];
  streams: { handlers: StreamHandlers; closed: boolean }[] = [];
  timers: { f: () => void; ms: number }[] = [];
  errors: string[] = [];
  changes = 0;

  listItems(before: string | null, q: string): Promise<Page> {
    return new Promise((resolve, reject) => this.requests.push({ before, q, resolve, reject }));
  }
  openStream(handlers: StreamHandlers) {
    const s = { handlers, closed: false };
    this.streams.push(s);
    return { close: () => void (s.closed = true) };
  }
  setTimeout(f: () => void, ms: number): void {
    this.timers.push({ f, ms });
  }
  changed(): void {
    this.changes++;
  }
  error(message: string): void {
    this.errors.push(message);
  }
  isUnauthorized(e: unknown): boolean {
    return e instanceof Unauthorized;
  }
}

const tick = () => new Promise((r) => setImmediate(r));
const ids = (c: Controller) => c.state.items.map((it) => it.id).join(",");

test("overlapping reloads: only the latest result applies", async () => {
  const f = new Fake();
  const c = new Controller(f);
  const slow = c.setQuery("xyz");
  const fast = c.setQuery("");
  f.requests[1]!.resolve({ items: [item("A"), item("B")], next: null });
  await fast;
  f.requests[0]!.resolve({ items: [], next: null });
  await slow;
  assert.equal(ids(c), "B,A");
  assert.equal(c.state.searching, false);
});

test("a page loaded after a reset started is dropped", async () => {
  const f = new Fake();
  const c = new Controller(f);
  const first = c.reload();
  f.requests[0]!.resolve({ items: [item("C")], next: "C" });
  await first;
  const more = c.loadMore();
  const again = c.reload();
  f.requests[2]!.resolve({ items: [item("D"), item("C")], next: "C" });
  await again;
  f.requests[1]!.resolve({ items: [item("B"), item("A")], next: null });
  assert.equal(await more, false);
  assert.equal(ids(c), "D,C");
  assert.equal(c.state.next, "C");
});

test("loadMore asks for the page before the cursor, once at a time", async () => {
  const f = new Fake();
  const c = new Controller(f);
  const r = c.reload();
  f.requests[0]!.resolve({ items: [item("C")], next: "C" });
  await r;
  const a = c.loadMore();
  assert.equal(await c.loadMore(), false, "a second call while one runs does nothing");
  assert.equal(f.requests[1]!.before, "C");
  f.requests[1]!.resolve({ items: [item("B")], next: null });
  assert.equal(await a, true);
  assert.equal(ids(c), "C,B");
  assert.equal(await c.loadMore(), false, "nothing left to load");
  assert.equal(f.requests.length, 2);
});

test("a failed reload reports the error, except a 401", async () => {
  const f = new Fake();
  const c = new Controller(f);
  const a = c.reload();
  f.requests[0]!.reject(new Error("boom"));
  await a;
  const b = c.reload();
  f.requests[1]!.reject(new Unauthorized("no"));
  await b;
  assert.deepEqual(f.errors, ["boom"]);
});

test("each stream (re)connect reloads the list", async () => {
  const f = new Fake();
  const c = new Controller(f);
  c.start();
  assert.equal(f.streams.length, 1);
  f.streams[0]!.handlers.onOpen();
  assert.equal(f.requests.length, 1);
  f.requests[0]!.resolve({ items: [item("A")], next: null });
  await tick();
  f.streams[0]!.handlers.onEvent({ type: "item.created", item: item("B") });
  assert.equal(ids(c), "B,A");
});

test("a closed stream reconnects with growing delays, but not after a 401", async () => {
  const f = new Fake();
  const c = new Controller(f);
  c.start();
  // The server restarts: the stream closes and the check gets a 502.
  f.streams[0]!.handlers.onClosed();
  f.requests[0]!.reject(new Error("502"));
  await tick();
  assert.deepEqual(f.timers.map((t) => t.ms), [1000]);
  f.timers[0]!.f();
  assert.equal(f.streams.length, 2);
  f.streams[1]!.handlers.onClosed();
  f.requests[1]!.resolve({ items: [], next: null });
  await tick();
  assert.deepEqual(f.timers.map((t) => t.ms), [1000, 2000]);
  // A successful open resets the delay.
  f.timers[1]!.f();
  f.streams[2]!.handlers.onOpen();
  f.streams[2]!.handlers.onClosed();
  f.requests[3]!.reject(new Error("502"));
  await tick();
  assert.equal(f.timers[2]!.ms, 1000);
  // The session is gone: no reconnect.
  f.timers[2]!.f();
  f.streams[3]!.handlers.onClosed();
  f.requests[4]!.reject(new Unauthorized("401"));
  await tick();
  assert.equal(f.timers.length, 3);
});

test("stop closes the stream and prevents a pending reconnect", async () => {
  const f = new Fake();
  const c = new Controller(f);
  c.start();
  f.streams[0]!.handlers.onClosed();
  f.requests[0]!.reject(new Error("502"));
  await tick();
  c.stop();
  f.timers[0]!.f();
  assert.equal(f.streams.length, 1);
  assert.equal(ids(c), "");
});

test("reconnect delays double up to 30 s", () => {
  assert.deepEqual([0, 1, 2, 3, 4, 5, 6, 20].map(reconnectDelay), [1000, 2000, 4000, 8000, 16000, 30000, 30000, 30000]);
});

test("loadMore does nothing while a reload runs", async () => {
  const f = new Fake();
  const c = new Controller(f);
  const first = c.reload();
  f.requests[0]!.resolve({ items: [item("D"), item("C")], next: "C" });
  await first;
  const again = c.reload();
  assert.equal(await c.loadMore(), false);
  assert.equal(f.requests.length, 2, "no page was requested with the old cursor");
  f.requests[1]!.resolve({ items: [item("E"), item("D")], next: "D" });
  await again;
  const more = c.loadMore();
  assert.equal(f.requests[2]!.before, "D");
  f.requests[2]!.resolve({ items: [item("C"), item("B")], next: null });
  await more;
  assert.equal(ids(c), "E,D,C,B");
});

test("stop during a reload drops the held events", async () => {
  const f = new Fake();
  const c = new Controller(f);
  c.start();
  f.streams[0]!.handlers.onOpen();
  f.streams[0]!.handlers.onEvent({ type: "item.created", item: item("SECRET") });
  c.stop();
  assert.equal(ids(c), "");
  f.requests[0]!.resolve({ items: [item("A")], next: null });
  await tick();
  assert.equal(ids(c), "", "a reload that finishes after stop changes nothing");
});

test("the stream status follows opens, drops and refusals", async () => {
  const f = new Fake();
  const c = new Controller(f);
  const seen: string[] = [];
  const record = () => seen.push(c.status);
  record();
  c.start();
  f.streams[0]!.handlers.onOpen();
  record();
  const before = f.changes;
  f.streams[0]!.handlers.onReconnecting(); // EventSource retries by itself
  record();
  assert.equal(f.changes, before + 1, "a status change renders");
  f.streams[0]!.handlers.onOpen();
  record();
  f.streams[0]!.handlers.onClosed(); // the server refused the stream
  record();
  f.requests.at(-1)!.resolve({ items: [], next: null });
  await tick();
  f.timers.at(-1)!.f();
  f.streams[1]!.handlers.onOpen();
  record();
  c.stop();
  record();
  assert.deepEqual(seen, ["connecting", "live", "reconnecting", "live", "reconnecting", "live", "connecting"]);
});

test("the list counts as loaded only once the first page arrives", async () => {
  const f = new Fake();
  const c = new Controller(f);
  c.start();
  f.streams[0]!.handlers.onOpen();
  assert.equal(c.status, "live");
  assert.equal(c.state.loaded, false, "the stream is open but the page is still on its way");
  f.requests[0]!.resolve({ items: [item("A")], next: null });
  await tick();
  assert.equal(c.state.loaded, true);
  c.stop();
  assert.equal(c.state.loaded, false);
});
