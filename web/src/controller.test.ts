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
  c.setQuery("xyz");
  c.setQuery("");
  f.requests[1]!.resolve({ items: [item("A"), item("B")], next: null });
  await tick();
  f.requests[0]!.resolve({ items: [], next: null });
  await tick();
  assert.equal(ids(c), "B,A");
  assert.equal(c.state.searching, false);
});

test("after a failed search the list goes on as the whole list", async () => {
  const f = new Fake();
  const c = new Controller(f);
  c.start();
  const live = f.streams[0]!.handlers;
  live.onOpen();
  f.requests[0]!.resolve({ items: [item("B")], next: "u.B" });
  await tick();
  c.setQuery("x");
  live.onEvent({ type: "item.created", item: item("C") });
  f.requests[1]!.reject(new Error("boom"));
  await tick();
  live.onEvent({ type: "item.created", item: item("D") });
  assert.equal(ids(c), "D,C,B");
  const more = c.loadMore();
  assert.deepEqual([f.requests[2]!.before, f.requests[2]!.q], ["u.B", ""]);
  f.requests[2]!.resolve({ items: [item("A")], next: null });
  await more;
  assert.equal(ids(c), "D,C,B,A");
});

test("after a failed return to the whole list the results stay results", async () => {
  const f = new Fake();
  const c = new Controller(f);
  c.start();
  const live = f.streams[0]!.handlers;
  live.onOpen();
  f.requests[0]!.resolve({ items: [item("B")], next: null });
  await tick();
  c.setQuery("x");
  live.onEvent({ type: "item.created", item: item("Z") });
  f.requests[1]!.resolve({ items: [item("B")], next: "u.B" });
  await tick();
  assert.equal(ids(c), "B");
  c.setQuery("");
  live.onEvent({ type: "item.created", item: item("C") });
  f.requests[2]!.reject(new Error("boom"));
  await tick();
  live.onEvent({ type: "item.created", item: item("D") });
  assert.equal(ids(c), "B");
  void c.loadMore();
  assert.deepEqual([f.requests[3]!.before, f.requests[3]!.q], ["u.B", "x"]);
  // The next reload, for example after a reconnect, asks for the whole list.
  void c.reload();
  assert.equal(f.requests[4]!.q, "");
});

test("setQuery asks once for each search, and again after it failed", async () => {
  const f = new Fake();
  const c = new Controller(f);
  assert.equal(c.setQuery(""), false);
  assert.equal(c.setQuery("x"), true);
  assert.equal(c.setQuery("x"), false);
  f.requests[0]!.resolve({ items: [item("A")], next: null });
  await tick();
  assert.equal(c.setQuery("x"), false);
  assert.equal(c.setQuery(""), true);
  f.requests[1]!.reject(new Error("boom"));
  await tick();
  assert.equal(c.setQuery(""), true);
  f.requests[2]!.resolve({ items: [item("B"), item("A")], next: null });
  await tick();
  assert.equal(c.setQuery(""), false);
  assert.equal(ids(c), "B,A");
  assert.deepEqual(f.requests.map((r) => r.q), ["x", "", ""]);
});

test("a page loaded after a reset started is dropped", async () => {
  const f = new Fake();
  const c = new Controller(f);
  const first = c.reload();
  f.requests[0]!.resolve({ items: [item("C")], next: "u.C" });
  await first;
  const more = c.loadMore();
  const again = c.reload();
  f.requests[2]!.resolve({ items: [item("D"), item("C")], next: "u.C" });
  await again;
  f.requests[1]!.resolve({ items: [item("B"), item("A")], next: null });
  assert.equal(await more, "busy");
  assert.equal(ids(c), "D,C");
  assert.equal(c.state.next, "u.C");
});

test("loadMore asks for the page after the cursor, once at a time", async () => {
  const f = new Fake();
  const c = new Controller(f);
  const r = c.reload();
  f.requests[0]!.resolve({ items: [item("C")], next: "u.C" });
  await r;
  const a = c.loadMore();
  assert.equal(await c.loadMore(), "busy", "a second call while one runs does nothing");
  assert.equal(f.requests[1]!.before, "u.C");
  f.requests[1]!.resolve({ items: [item("B")], next: null });
  assert.equal(await a, "added");
  assert.equal(ids(c), "C,B");
  assert.equal(await c.loadMore(), "end", "nothing left to load");
  assert.equal(f.requests.length, 2);
});

test("a failed page fetch reports the error and says so", async () => {
  const f = new Fake();
  const c = new Controller(f);
  const r = c.reload();
  f.requests[0]!.resolve({ items: [item("C")], next: "u.C" });
  await r;
  const a = c.loadMore();
  f.requests[1]!.reject(new Error("boom"));
  assert.equal(await a, "failed");
  assert.deepEqual(f.errors, ["boom"]);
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
  assert.equal(await c.loadMore(), "busy");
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

/** Starts the controller with a first page of [C] and a next page. */
async function loadedWithMore(f: Fake): Promise<Controller> {
  const c = new Controller(f);
  const r = c.reload();
  f.requests[0]!.resolve({ items: [item("C")], next: "u.C" });
  await r;
  return c;
}

test("fill loads pages while they are wanted and stops at the last one", async () => {
  const f = new Fake();
  const c = await loadedWithMore(f);
  const done = c.fill(() => true);
  f.requests[1]!.resolve({ items: [item("B")], next: "u.B" });
  await tick();
  f.requests[2]!.resolve({ items: [item("A")], next: null });
  await done;
  assert.equal(ids(c), "C,B,A");
  assert.equal(f.requests.length, 3);
});

test("fill stops when the screen no longer wants more", async () => {
  const f = new Fake();
  const c = await loadedWithMore(f);
  let wanted = 1;
  const done = c.fill(() => wanted-- > 0);
  f.requests[1]!.resolve({ items: [item("B")], next: "u.B" });
  await done;
  assert.equal(f.requests.length, 2);
});

test("a fill interrupted by a reload goes on after the reload", async () => {
  const f = new Fake();
  const c = await loadedWithMore(f);
  const done = c.fill(() => c.state.next !== null);
  const reload = c.reload(); // e.g. after a stream reconnect
  f.requests[1]!.resolve({ items: [item("B")], next: null }); // dropped: old cursor
  await done;
  assert.equal(f.requests.length, 3, "nothing new while the reload runs");
  f.requests[2]!.resolve({ items: [item("D"), item("C")], next: "u.C" });
  await reload;
  await tick();
  assert.equal(f.requests[3]?.before, "u.C", "the fill went on with the new cursor");
  f.requests[3]!.resolve({ items: [item("B")], next: null });
  await tick();
  assert.equal(ids(c), "D,C,B");
});

test("a page fetch dropped by a reload that already finished goes again", async () => {
  const f = new Fake();
  const c = await loadedWithMore(f);
  const done = c.fill(() => c.state.next !== null);
  const reload = c.reload();
  f.requests[2]!.resolve({ items: [item("D"), item("C")], next: "u.C" });
  await reload;
  f.requests[1]!.resolve({ items: [item("B")], next: null }); // ends after the reload
  await tick();
  assert.equal(f.requests[3]?.before, "u.C");
  f.requests[3]!.resolve({ items: [item("B")], next: null });
  await done;
  assert.equal(ids(c), "D,C,B");
});

test("a failed reload still runs the interrupted fill", async () => {
  const f = new Fake();
  const c = await loadedWithMore(f);
  const done = c.fill(() => c.state.next !== null);
  const reload = c.reload();
  f.requests[1]!.resolve({ items: [item("B")], next: null }); // dropped
  await done;
  f.requests[2]!.reject(new Error("down"));
  await reload;
  await tick();
  assert.equal(f.requests[3]?.before, "u.C", "the old list's cursor still holds");
});

test("a failed page fetch stops the fill without retrying", async () => {
  const f = new Fake();
  const c = await loadedWithMore(f);
  const done = c.fill(() => true);
  f.requests[1]!.reject(new Error("boom"));
  await done;
  await tick();
  assert.equal(f.requests.length, 2);
  assert.deepEqual(f.errors, ["boom"]);
});

test("a second fill during a page fetch takes over when it ends", async () => {
  const f = new Fake();
  const c = await loadedWithMore(f);
  const first = c.loadMore();
  await c.fill(() => c.state.next !== null); // busy: waits for the running fetch
  assert.equal(f.requests.length, 2);
  f.requests[1]!.resolve({ items: [item("B")], next: "u.B" });
  await first;
  await tick();
  assert.equal(f.requests[2]?.before, "u.B");
  f.requests[2]!.resolve({ items: [item("A")], next: null });
  await tick();
  assert.equal(ids(c), "C,B,A");
});

test("stop drops an interrupted fill", async () => {
  const f = new Fake();
  const c = await loadedWithMore(f);
  const done = c.fill(() => true);
  const reload = c.reload();
  f.requests[1]!.resolve({ items: [item("B")], next: null }); // dropped
  await done;
  c.stop();
  f.requests[2]!.resolve({ items: [item("D")], next: "u.D" }); // dropped by stop
  await reload;
  // A new session's reload must not revive the old fill.
  const again = c.reload();
  f.requests[3]!.resolve({ items: [item("E")], next: "u.E" });
  await again;
  await tick();
  assert.equal(f.requests.length, 4);
});

test("a reload after a failed page fetch fills the screen again", async () => {
  const f = new Fake();
  const c = await loadedWithMore(f);
  const done = c.fill(() => c.state.next !== null);
  f.requests[1]!.reject(new Error("502")); // the server restarts
  await done;
  const reload = c.reload(); // the stream reconnects
  f.requests[2]!.resolve({ items: [item("C")], next: "u.C" });
  await reload;
  await tick();
  assert.equal(f.requests[3]?.before, "u.C");
});
