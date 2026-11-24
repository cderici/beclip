import assert from "node:assert/strict";
import { test } from "node:test";
import { type Item, ListState } from "./list";

function item(id: string, extra: Partial<Item> = {}): Item {
  return {
    id, kind: "text", mime: "text/plain; charset=utf-8", size: 1,
    created_at: "2026-11-23T12:00:00.000Z", pinned: false, sensitive: false, expires_at: null,
    text: id, ...extra,
  };
}

const ids = (s: ListState) => s.items.map((it) => it.id).join(",");

test("a page sorts newest first and keeps its cursor", () => {
  const s = new ListState();
  s.finishReset([item("A"), item("C"), item("B")], "A");
  assert.equal(ids(s), "C,B,A");
  assert.equal(s.next, "A");
});

test("created, updated and deleted events", () => {
  const s = new ListState();
  s.finishReset([item("B"), item("A")], null);
  s.apply({ type: "item.created", item: item("C") });
  assert.equal(ids(s), "C,B,A");
  s.apply({ type: "item.updated", item: item("B", { pinned: true }) });
  assert.equal(s.items[1]?.pinned, true);
  s.apply({ type: "item.deleted", ids: ["A", "C"] });
  assert.equal(ids(s), "B");
  // Deleting or updating something not loaded changes nothing.
  s.apply({ type: "item.deleted", ids: ["Z"] });
  s.apply({ type: "item.updated", item: item("Z") });
  assert.equal(ids(s), "B");
});

test("a duplicate created event replaces instead of adding", () => {
  const s = new ListState();
  s.finishReset([item("A")], null);
  s.apply({ type: "item.created", item: item("A", { text: "new" }) });
  assert.equal(ids(s), "A");
  assert.equal(s.items[0]?.text, "new");
});

test("a dedup bump is a delete followed by a create", () => {
  const s = new ListState();
  s.finishReset([item("B"), item("A", { pinned: true })], null);
  s.apply({ type: "item.deleted", ids: ["A"] });
  s.apply({ type: "item.created", item: item("C", { text: "A", pinned: true }) });
  assert.equal(ids(s), "C,B");
  assert.equal(s.items[0]?.pinned, true);
});

test("an older created item is left for infinite scroll when more pages exist", () => {
  const s = new ListState();
  s.finishReset([item("D"), item("C")], "C");
  s.apply({ type: "item.created", item: item("A") });
  assert.equal(ids(s), "D,C");
  s.next = null;
  s.apply({ type: "item.created", item: item("A") });
  assert.equal(ids(s), "D,C,A");
});

test("appending an older page merges without duplicates", () => {
  const s = new ListState();
  s.finishReset([item("D"), item("C")], "C");
  s.beginPage();
  s.finishPage([item("C"), item("B"), item("A")], null);
  assert.equal(ids(s), "D,C,B,A");
  assert.equal(s.next, null);
});

test("a reset drops older pages", () => {
  const s = new ListState();
  s.finishReset([item("D"), item("C")], "C");
  s.beginPage();
  s.finishPage([item("B"), item("A")], null);
  s.beginReset();
  s.finishReset([item("E"), item("D")], "D");
  assert.equal(ids(s), "E,D");
  assert.equal(s.next, "D");
});

test("an event that arrives during the reset fetch survives the stale page", () => {
  const s = new ListState();
  s.finishReset([item("A")], null);
  s.beginReset();
  s.apply({ type: "item.created", item: item("X") });
  s.apply({ type: "item.deleted", ids: ["A"] });
  assert.equal(ids(s), "A", "events are held while resetting");
  // The page was taken before X existed and still has A.
  s.finishReset([item("A")], null);
  assert.equal(ids(s), "X");
});

test("a cancelled reset still applies the held events", () => {
  const s = new ListState();
  s.finishReset([item("A")], null);
  s.beginReset();
  s.apply({ type: "item.created", item: item("B") });
  s.cancelReset();
  assert.equal(ids(s), "B,A");
});

test("search mode ignores creations but applies updates and deletions", () => {
  const s = new ListState();
  s.searching = true;
  s.finishReset([item("B"), item("A")], null);
  s.apply({ type: "item.created", item: item("C") });
  s.apply({ type: "item.updated", item: item("B", { sensitive: true }) });
  s.apply({ type: "item.deleted", ids: ["A"] });
  assert.equal(ids(s), "B");
  assert.equal(s.items[0]?.sensitive, true);
});

test("an older page brought in after a deletion or update does not undo it", () => {
  const s = new ListState();
  s.finishReset([item("D"), item("C")], "C");
  s.beginPage();
  s.apply({ type: "item.created", item: item("E") });
  s.apply({ type: "item.deleted", ids: ["A"] });
  s.apply({ type: "item.updated", item: item("B", { pinned: true }) });
  // The page was read before the deletion and the update.
  s.finishPage([item("B"), item("A")], null);
  assert.equal(ids(s), "E,D,C,B");
  assert.equal(s.items[3]?.pinned, true);
});

test("a cancelled page fetch stops remembering events", () => {
  const s = new ListState();
  s.finishReset([item("B")], "B");
  s.beginPage();
  s.cancelPage();
  s.apply({ type: "item.deleted", ids: ["A"] });
  s.beginPage();
  s.finishPage([item("A")], null);
  assert.equal(ids(s), "B,A", "events from before this fetch are not replayed");
});

test("a second reset keeps the events the first one held", () => {
  const s = new ListState();
  s.finishReset([item("A")], null);
  s.beginReset();
  s.apply({ type: "item.created", item: item("X") });
  s.beginReset();
  s.apply({ type: "item.created", item: item("Y") });
  s.finishReset([item("A")], null);
  assert.equal(ids(s), "Y,X,A");
});

test("a reset abandons a page fetch in flight", () => {
  const s = new ListState();
  s.finishReset([item("C")], "C");
  s.beginPage();
  s.apply({ type: "item.deleted", ids: ["B"] });
  s.beginReset();
  s.finishReset([item("D"), item("C")], "C");
  // Starting another page fetch must not replay the old fetch's events.
  s.beginPage();
  s.finishPage([item("B")], null);
  assert.equal(ids(s), "D,C,B");
});

test("a created item lands at its place in the order", () => {
  const s = new ListState();
  s.finishReset([item("E"), item("C"), item("A")], null);
  s.apply({ type: "item.created", item: item("D") });
  s.apply({ type: "item.created", item: item("B") });
  s.apply({ type: "item.created", item: item("F") });
  assert.equal(ids(s), "F,E,D,C,B,A");
});

test("clear forgets the list and every held event", () => {
  const s = new ListState();
  s.finishReset([item("A")], "A");
  s.beginReset();
  s.apply({ type: "item.created", item: item("B") });
  s.clear();
  assert.equal(ids(s), "");
  assert.equal(s.next, null);
  assert.equal(s.reloading, false);
  s.finishReset([], null);
  assert.equal(ids(s), "", "nothing held survives clear");
});
