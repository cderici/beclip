import assert from "node:assert/strict";
import { test } from "node:test";
import { openStream } from "./events";
import type { ItemEvent } from "./list";

/** Stands in for the browser's EventSource. */
class FakeEventSource {
  static readonly CONNECTING = 0;
  static readonly OPEN = 1;
  static readonly CLOSED = 2;
  static last: FakeEventSource;
  readyState = 0;
  onopen: (() => void) | null = null;
  onerror: (() => void) | null = null;
  listeners = new Map<string, (e: { data: string }) => void>();
  constructor(readonly url: string) {
    FakeEventSource.last = this;
  }
  addEventListener(type: string, f: (e: { data: string }) => void) {
    this.listeners.set(type, f);
  }
  close() {}
}

test("openStream reports opens, events, retries and the final close", () => {
  (globalThis as unknown as { EventSource: unknown }).EventSource = FakeEventSource;
  const got: string[] = [];
  openStream({
    onOpen: () => got.push("open"),
    onEvent: (ev: ItemEvent) => got.push(ev.type === "item.deleted" ? "deleted " + ev.ids.join(",") : ev.type + " " + ev.item.id),
    onReconnecting: () => got.push("reconnecting"),
    onClosed: () => got.push("closed"),
  });
  const es = FakeEventSource.last;
  assert.equal(es.url, "/api/events");
  es.onopen!();
  es.listeners.get("item.created")!({ data: '{"id":"A"}' });
  es.listeners.get("item.deleted")!({ data: '{"ids":["A"]}' });
  es.listeners.get("item.updated")!({ data: "broken" });
  es.readyState = 0; // CONNECTING: the browser retries by itself
  es.onerror!();
  es.readyState = FakeEventSource.CLOSED;
  es.onerror!();
  assert.deepEqual(got, ["open", "item.created A", "deleted A", "reconnecting", "closed"]);
});
