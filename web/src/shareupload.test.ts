import assert from "node:assert/strict";
import { test } from "node:test";
import type { Pending, PendingPart } from "./share";
import { type UploadDeps, summary, uploadShares } from "./shareupload";

class Failure extends Error {
  constructor(readonly status: number | undefined, message: string) {
    super(message);
  }
}

/** A share of text parts; done() records what was forgotten. */
function share(texts: string[], forgotten: string[]): Pending {
  return {
    parts: texts.map((t): PendingPart => ({ kind: "text", key: t, text: t })),
    done: async (p) => void forgotten.push(p.key),
  };
}

/** An api that fails the texts listed in fail with the given errors. */
function deps(fail: Record<string, Failure>, sent: string[], reports: string[]): UploadDeps {
  return {
    createItem: async (text) => {
      sent.push(text);
      if (fail[text]) throw fail[text];
    },
    createFile: async () => {},
    report: (m) => void reports.push(m),
    statusOf: (e) => (e instanceof Failure ? e.status : undefined),
  };
}

test("all parts of all shares upload in order, oldest share first", async () => {
  const sent: string[] = [], reports: string[] = [], forgotten: string[] = [];
  const r = await uploadShares([share(["a", "b"], forgotten), share(["c"], forgotten)], deps({}, sent, reports));
  assert.deepEqual(r, { added: 3, refused: [], stopped: false });
  assert.equal(summary(r), "Added from share");
  assert.deepEqual(sent, ["a", "b", "c"]);
  assert.deepEqual(forgotten, ["a", "b", "c"]);
  assert.deepEqual(reports, []);
});

test("a part the server refuses is dropped, named in the summary; the rest goes on", async () => {
  for (const status of [400, 413, 415]) {
    const sent: string[] = [], reports: string[] = [], forgotten: string[] = [];
    const r = await uploadShares([share(["a", "big", "c"], forgotten)], deps({ big: new Failure(status, "the item is too large") }, sent, reports));
    assert.deepEqual(r, { added: 2, refused: ["the text: the item is too large"], stopped: false }, String(status));
    assert.deepEqual(sent, ["a", "big", "c"]);
    assert.deepEqual(forgotten, ["a", "big", "c"]);
    assert.deepEqual(reports, [], "refusals wait for the summary");
    assert.equal(summary(r), "Added from share, except the text: the item is too large");
  }
});

test("a stop also names the parts refused before it", async () => {
  for (const [status, want] of [
    [429, "too many requests; not added: the text: too large"],
    [401, "Not added: the text: too large"],
  ] as const) {
    const sent: string[] = [], reports: string[] = [], forgotten: string[] = [];
    const r = await uploadShares(
      [share(["big", "b", "c"], forgotten)],
      deps({ big: new Failure(413, "too large"), b: new Failure(status, status === 429 ? "too many requests" : "not logged in") }, sent, reports),
    );
    assert.deepEqual(r, { added: 0, refused: ["the text: too large"], stopped: true }, String(status));
    assert.deepEqual(reports, [want]);
    assert.deepEqual(forgotten, ["big"]);
  }
});

test("summaries", () => {
  assert.equal(summary({ added: 0, refused: [], stopped: false }), null);
  assert.equal(summary({ added: 1, refused: [], stopped: true }), null);
  assert.equal(summary({ added: 0, refused: ["huge.bin: the item is too large"], stopped: false }), "Not added: huge.bin: the item is too large");
  assert.equal(
    summary({ added: 1, refused: ["a.bin: x", "b.bin: y"], stopped: false }),
    "Added from share, except a.bin: x; b.bin: y",
  );
});

test("any other failure stops and keeps the part and the rest", async () => {
  const cases: [string, Failure, string[]][] = [
    ["rate limit", new Failure(429, "too many requests"), ["too many requests"]],
    ["server error", new Failure(503, "request failed (503)"), ["request failed (503)"]],
    ["network", new Failure(undefined, "Failed to fetch"), ["Failed to fetch"]],
    ["signed out", new Failure(401, "not logged in"), []], // the sign-in view says enough
  ];
  for (const [name, failure, wantReports] of cases) {
    const sent: string[] = [], reports: string[] = [], forgotten: string[] = [];
    const r = await uploadShares([share(["a", "b", "c"], forgotten), share(["d"], forgotten)], deps({ b: failure }, sent, reports));
    assert.deepEqual(r, { added: 1, refused: [], stopped: true }, name);
    assert.deepEqual(sent, ["a", "b"], name);
    assert.deepEqual(forgotten, ["a"], name);
    assert.deepEqual(reports, wantReports, name);
  }
});

test("files go through createFile, and a refused one is named", async () => {
  const files: string[] = [], forgotten: string[] = [];
  const pending: Pending = {
    parts: [
      { kind: "file", key: "f", name: "a.png", type: "image/png", body: new Blob(["x"]) },
      { kind: "file", key: "g", name: "huge.bin", type: "", body: new Blob(["y"]) },
    ],
    done: async (p) => void forgotten.push(p.key),
  };
  const r = await uploadShares([pending], {
    createItem: async () => assert.fail("no text"),
    createFile: async (p) => {
      if (p.name === "huge.bin") throw new Failure(413, "the item is too large");
      files.push(`${p.name}|${p.type}`);
    },
    report: () => assert.fail("no report"),
    statusOf: (e) => (e instanceof Failure ? e.status : undefined),
  });
  assert.deepEqual(r, { added: 1, refused: ["huge.bin: the item is too large"], stopped: false });
  assert.deepEqual(files, ["a.png|image/png"]);
  assert.deepEqual(forgotten, ["f", "g"]);
});
