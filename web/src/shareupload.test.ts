import assert from "node:assert/strict";
import { test } from "node:test";
import type { Pending, PendingPart } from "./share";
import { type Decision, type ReviewDeps, type UploadDeps, askTitle, fileLabel, reviewShares, sharedWhen, summary, uploadShares } from "./shareupload";

class Failure extends Error {
  constructor(readonly status: number | undefined, message: string) {
    super(message);
  }
}

/** The note parts of a share for tests that don't look at its note. */
const noNote = { note: "", keepNote: async () => {} };

/** A share of text parts; done() records what was forgotten. */
function share(texts: string[], forgotten: string[]): Pending {
  return {
    at: 0,
    ...noNote,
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
    at: 0,
    ...noNote,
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

/** A share of text parts whose calls go into one ordered log. */
function loggedShare(texts: string[], log: string[]): Pending {
  return {
    at: 0,
    note: "",
    async keepNote(note) {
      log.push(`keep note ${note}`);
      this.note = note;
    },
    parts: texts.map((t): PendingPart => ({ kind: "text", key: t, text: t })),
    done: async (p) => void log.push(`done ${p.key}`),
  };
}

const add = (note = ""): Decision => ({ add: true, note });

/** Review deps that log every call; ask answers from decisions in order. */
function reviewDeps(log: string[], decisions: Decision[], fail: Record<string, Failure> = {}): ReviewDeps {
  return {
    ask: async (s) => {
      log.push(`ask ${s.parts.map((p) => p.key).join(",")}`);
      return decisions.shift() ?? assert.fail("asked too often");
    },
    createItem: async (text, note) => {
      log.push(`send ${text}${note === "" ? "" : ` (${note})`}`);
      if (fail[text]) throw fail[text];
    },
    createFile: async () => assert.fail("no files"),
    report: (m) => void log.push(`report ${m}`),
    statusOf: (e) => (e instanceof Failure ? e.status : undefined),
  };
}

test("each share is asked first: Add uploads it, Discard forgets it unsent", async () => {
  const log: string[] = [];
  await reviewShares([loggedShare(["a", "b"], log), loggedShare(["c", "d"], log)], reviewDeps(log, [add(), { add: false }]));
  assert.deepEqual(log, [
    "ask a,b", "keep note ", "send a", "done a", "send b", "done b", "report Added from share",
    "ask c,d", "done c", "done d", "report Share discarded",
  ]);
});

test("the note is kept before the first upload and goes with every part", async () => {
  const log: string[] = [];
  await reviewShares([loggedShare(["a", "b"], log), loggedShare(["c"], log)], reviewDeps(log, [add("for the trip"), add()]));
  assert.deepEqual(log, [
    "ask a,b", "keep note for the trip", "send a (for the trip)", "done a", "send b (for the trip)", "done b", "report Added from share",
    "ask c", "keep note ", "send c", "done c", "report Added from share",
  ]);
  const notes: string[] = [];
  const file: PendingPart = { kind: "file", key: "f", name: "a.png", type: "image/png", body: new Blob(["x"]) };
  await uploadShares([{ ...loggedShare([], log), parts: [file], note: "holiday" }], {
    ...reviewDeps(log, []),
    createFile: async (p, note) => void notes.push(`${p.name}: ${note}`),
  });
  assert.deepEqual(notes, ["a.png: holiday"]);
});

test("an upload that stops ends the review; later shares wait unasked", async () => {
  const log: string[] = [];
  await reviewShares(
    [loggedShare(["a"], log), loggedShare(["d"], log)],
    reviewDeps(log, [add(), add()], { a: new Failure(503, "request failed (503)") }),
  );
  assert.deepEqual(log, ["ask a", "keep note ", "send a", "report request failed (503)"]);
});

test("a refused part is named in the share's summary", async () => {
  const log: string[] = [];
  await reviewShares([loggedShare(["big", "b"], log)], reviewDeps(log, [add()], { big: new Failure(413, "too large") }));
  assert.deepEqual(log, ["ask big,b", "keep note ", "send big", "done big", "send b", "done b", "report Added from share, except the text: too large"]);
});

test("no waiting share asks nothing", async () => {
  const log: string[] = [];
  await reviewShares([], reviewDeps(log, []));
  assert.deepEqual(log, []);
});

test("the question's title and file lines", () => {
  assert.equal(askTitle(1), "Add this shared item?");
  assert.equal(askTitle(3), "Add these 3 shared items?");
  assert.equal(fileLabel({ kind: "file", key: "k", name: "Grüße.txt", type: "text/plain", body: new Blob(["grüße"]) }), "Grüße.txt (7 B)");
});

test("the question says when the share arrived", () => {
  const t = Date.UTC(2026, 11, 8, 12, 0);
  assert.equal(sharedWhen(t, t + 30_000), "Shared just now");
  assert.equal(sharedWhen(t, t + (2 * 60 + 5) * 60_000), "Shared 2 h ago");
  assert.equal(sharedWhen(NaN, t), "");
  assert.equal(sharedWhen(1e17, t), "", "out of Date's range");
});
