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

test("a page sorts pinned first, then newest first, and keeps its cursor", () => {
  const s = new ListState();
  s.finishReset([item("A"), item("C"), item("D", { pinned: true }), item("B", { pinned: true })], "u.A");
  assert.equal(ids(s), "D,B,C,A");
  assert.equal(s.next, "u.A");
});

test("a new item lands below the pinned items", () => {
  const s = new ListState();
  s.finishReset([item("A", { pinned: true })], null);
  s.apply({ type: "item.created", item: item("B") });
  assert.equal(ids(s), "A,B");
});

test("unpinning moves an item down to its place among the unpinned", () => {
  const s = new ListState();
  s.finishReset([item("B", { pinned: true }), item("D"), item("C"), item("A")], null);
  s.apply({ type: "item.updated", item: item("B") });
  assert.equal(ids(s), "D,C,B,A");
});

test("an update of the last loaded item keeps it", () => {
  // The next page starts after C, so C must stay loaded.
  const s = new ListState();
  s.finishReset([item("D"), item("C")], "u.C");
  s.apply({ type: "item.updated", item: item("C", { sensitive: true }) });
  assert.equal(ids(s), "D,C");
  assert.equal(s.items[1]?.sensitive, true);
});

test("an item that sorts before the next page's start is kept after the last row goes", () => {
  // P (pinned) has an id between C and D. The next page starts after C.
  const s = new ListState();
  s.finishReset([item("CP", { pinned: true }), item("D"), item("C")], "u.C");
  s.apply({ type: "item.deleted", ids: ["C"] });
  s.apply({ type: "item.updated", item: item("CP") });
  assert.equal(ids(s), "D,CP");
});

test("an item that sorts after the next page's start is left to that page", () => {
  const s = new ListState();
  s.finishReset([item("D"), item("C")], "u.C");
  s.apply({ type: "item.updated", item: item("B") });
  s.apply({ type: "item.created", item: item("A") });
  assert.equal(ids(s), "D,C");
  // Unpinning a loaded item that now sorts after C removes it until scrolled to.
  s.finishReset([item("BP", { pinned: true }), item("D"), item("C")], "u.C");
  s.apply({ type: "item.updated", item: item("BP") });
  assert.equal(ids(s), "D,C");
});

test("events replayed after a page leave the list as a fresh load would", () => {
  // Pinned E and unpinned D, B are loaded; the next page starts after B.
  // During the fetch: F is created, the unloaded AB is pinned, F is pinned.
  const s = new ListState();
  s.finishReset([item("E", { pinned: true }), item("D"), item("B")], "u.B");
  s.beginPage();
  s.apply({ type: "item.created", item: item("F") });
  s.apply({ type: "item.updated", item: item("AB", { pinned: true }) });
  s.apply({ type: "item.updated", item: item("F", { pinned: true }) });
  // The page was read before AB was pinned.
  s.finishPage([item("AB"), item("A")], null);
  assert.equal(ids(s), "F,E,AB,D,B,A");
  assert.deepEqual(s.items.map((it) => it.pinned), [true, true, true, false, false, false]);
});

test("in search mode, updates move loaded results and ignore the rest", () => {
  const s = new ListState();
  s.searching = true;
  s.finishReset([item("C"), item("B")], null);
  s.apply({ type: "item.updated", item: item("B", { pinned: true }) });
  s.apply({ type: "item.updated", item: item("Z") });
  s.apply({ type: "item.created", item: item("D") });
  assert.equal(ids(s), "B,C");
});

test("created, updated and deleted events", () => {
  const s = new ListState();
  s.finishReset([item("B"), item("A")], null);
  s.apply({ type: "item.created", item: item("C") });
  assert.equal(ids(s), "C,B,A");
  // Pinning moves an item to the top.
  s.apply({ type: "item.updated", item: item("B", { pinned: true }) });
  assert.equal(ids(s), "B,C,A");
  assert.equal(s.items[0]?.pinned, true);
  s.apply({ type: "item.deleted", ids: ["A", "C"] });
  assert.equal(ids(s), "B");
  // Deleting something not loaded changes nothing.
  s.apply({ type: "item.deleted", ids: ["Z"] });
  assert.equal(ids(s), "B");
  // Everything is loaded, so an update of an item not shown adds it.
  s.apply({ type: "item.updated", item: item("Z") });
  assert.equal(ids(s), "B,Z");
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

test("a created item that sorts after the next page's start is left for infinite scroll", () => {
  const s = new ListState();
  s.finishReset([item("D"), item("C")], "u.C");
  s.apply({ type: "item.created", item: item("A") });
  assert.equal(ids(s), "D,C");
  s.next = null;
  s.apply({ type: "item.created", item: item("A") });
  assert.equal(ids(s), "D,C,A");
});

test("appending the next page merges without duplicates", () => {
  const s = new ListState();
  s.finishReset([item("D"), item("C")], "u.C");
  s.beginPage();
  s.finishPage([item("C"), item("B"), item("A")], null);
  assert.equal(ids(s), "D,C,B,A");
  assert.equal(s.next, null);
});

test("a reset drops later pages", () => {
  const s = new ListState();
  s.finishReset([item("D"), item("C")], "u.C");
  s.beginPage();
  s.finishPage([item("B"), item("A")], null);
  s.beginReset();
  s.finishReset([item("E"), item("D")], "u.D");
  assert.equal(ids(s), "E,D");
  assert.equal(s.next, "u.D");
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

test("a page brought in after a deletion or update does not undo it", () => {
  const s = new ListState();
  s.finishReset([item("D"), item("C")], "u.C");
  s.beginPage();
  s.apply({ type: "item.created", item: item("E") });
  s.apply({ type: "item.deleted", ids: ["A"] });
  s.apply({ type: "item.updated", item: item("B", { pinned: true }) });
  // The page was read before the deletion and the update.
  s.finishPage([item("B"), item("A")], null);
  assert.equal(ids(s), "B,E,D,C");
  assert.equal(s.items[0]?.pinned, true);
});

test("a cancelled page fetch stops remembering events", () => {
  const s = new ListState();
  s.finishReset([item("B")], "u.B");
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
  s.finishReset([item("C")], "u.C");
  s.beginPage();
  s.apply({ type: "item.deleted", ids: ["B"] });
  s.beginReset();
  s.finishReset([item("D"), item("C")], "u.C");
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
  s.finishReset([item("A")], "u.A");
  s.beginReset();
  s.apply({ type: "item.created", item: item("B") });
  s.clear();
  assert.equal(ids(s), "");
  assert.equal(s.next, null);
  assert.equal(s.reloading, false);
  s.finishReset([], null);
  assert.equal(ids(s), "", "nothing held survives clear");
});

test("loaded tells a list still loading from an empty one", () => {
  const s = new ListState();
  assert.equal(s.loaded, false);
  s.beginReset();
  s.cancelReset();
  assert.equal(s.loaded, false, "a failed first load is not a loaded list");
  s.beginReset();
  s.finishReset([], null);
  assert.equal(s.loaded, true);
  s.beginReset();
  assert.equal(s.loaded, true, "a reload keeps showing the loaded list");
  s.clear();
  assert.equal(s.loaded, false);
});
