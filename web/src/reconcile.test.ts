import assert from "node:assert/strict";
import { test } from "node:test";
import { type Move, moves } from "./reconcile";

/** Applies moves to an array the way insertBefore does on a list. */
function apply(current: string[], wanted: string[], ms: Move[]): string[] {
  const keep = new Set(wanted);
  let out = current.filter((k) => keep.has(k));
  for (const m of ms) {
    out = out.filter((k) => k !== m.key);
    const at = m.before === null ? out.length : out.indexOf(m.before);
    assert.ok(at >= 0, `before ${m.before} not present`);
    out.splice(at, 0, m.key);
  }
  return out;
}

test("a new item at the top moves nothing else", () => {
  assert.deepEqual(moves(["C", "B", "A"], ["D", "C", "B", "A"]), [{ key: "D", before: "C" }]);
});

test("deletions and unchanged lists need no moves", () => {
  assert.deepEqual(moves(["C", "B", "A"], ["C", "A"]), []);
  assert.deepEqual(moves(["C", "B", "A"], ["C", "B", "A"]), []);
  assert.deepEqual(moves([], []), []);
});

test("an appended page goes to the end", () => {
  assert.deepEqual(moves(["D", "C"], ["D", "C", "B", "A"]), [
    { key: "B", before: null },
    { key: "A", before: null },
  ]);
});

test("any reordering ends in the wanted order", () => {
  const cases: [string[], string[]][] = [
    [["A", "B", "C", "D"], ["D", "C", "B", "A"]],
    [["A", "B", "C"], ["C", "X", "A"]],
    [["A"], []],
    [[], ["A", "B"]],
    [["E", "D", "C", "B", "A"], ["F", "D", "E", "B", "G"]],
  ];
  for (const [cur, want] of cases) {
    assert.deepEqual(apply(cur, want, moves(cur, want)), want, `${cur} -> ${want}`);
  }
});
