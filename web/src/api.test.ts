import assert from "node:assert/strict";
import { File as NodeFile } from "node:buffer";
import { afterEach, test } from "node:test";
import * as api from "./api";

const realFetch = globalThis.fetch;
afterEach(() => {
  globalThis.fetch = realFetch;
  api.setUnauthorizedHandler(() => {});
});

/** Replaces fetch with one that records requests and answers status and body. */
function serve(status: number, body: string) {
  const seen: { url: string; init: RequestInit }[] = [];
  globalThis.fetch = (async (url: string, init: RequestInit) => {
    seen.push({ url, init });
    return new Response(body, { status, headers: { "Content-Type": "application/json" } });
  }) as typeof fetch;
  return seen;
}

test("listItems builds the query string", async () => {
  const seen = serve(200, '{"items":[],"next":null}');
  await api.listItems(null, "");
  await api.listItems("01J0", "a b&c");
  assert.deepEqual(seen.map((s) => s.url), ["/api/items", "/api/items?before=01J0&q=a+b%26c"]);
  assert.equal(seen[0]!.init.credentials, "same-origin");
});

test("createItem sends text/plain", async () => {
  const seen = serve(201, '{"id":"A"}');
  await api.createItem("héllo");
  assert.equal(seen[0]!.init.method, "POST");
  assert.equal(seen[0]!.init.body, "héllo");
  assert.deepEqual(seen[0]!.init.headers, { "Content-Type": "text/plain; charset=utf-8" });
});

test("createFile sends the file as a multipart part named file", async () => {
  const seen = serve(201, '{"id":"A"}');
  await api.createFile(new NodeFile(["bytes"], "shot.png", { type: "image/png" }) as unknown as File);
  const body = seen[0]!.init.body as FormData;
  assert.equal(seen[0]!.init.method, "POST");
  assert.deepEqual(seen[0]!.init.headers, {}, "the browser sets the multipart boundary");
  const file = body.get("file") as unknown as NodeFile;
  assert.equal(file.name, "shot.png");
  assert.equal(file.type, "image/png");
  assert.equal(await file.text(), "bytes");
});

test("a note goes along in the X-Note header, as base64 of its UTF-8 text", async () => {
  const seen = serve(201, '{"id":"A"}');
  const file = new NodeFile(["bytes"], "a.txt", { type: "text/plain" }) as unknown as File;
  await api.createItem("x", "für März");
  await api.createFile(file, "für März");
  await api.createItem("x", "");
  await api.createItem("x", " \n");
  await api.createFile(file, "");
  const text = { "Content-Type": "text/plain; charset=utf-8" };
  assert.deepEqual(seen.map((s) => s.init.headers), [
    { ...text, "X-Note": "ZsO8ciBNw6Ryeg==" },
    { "X-Note": "ZsO8ciBNw6Ryeg==" },
    text,
    text,
    {},
  ]);
});

test("errors carry the server's message and status", async () => {
  serve(413, '{"error":"the item is too large"}');
  await assert.rejects(api.createItem("x"), (e: unknown) => e instanceof api.HTTPError && e.status === 413 && e.message === "the item is too large");
  serve(500, "not json");
  await assert.rejects(api.listItems(), (e: unknown) => e instanceof api.HTTPError && e.message === "request failed (500)");
});

test("a 401 calls the unauthorized handler, except on /auth/ calls", async () => {
  let calls = 0;
  api.setUnauthorizedHandler(() => calls++);
  serve(401, '{"error":"not logged in"}');
  await assert.rejects(api.listItems());
  assert.equal(calls, 1);
  await assert.rejects(api.logout());
  assert.equal(calls, 1, "logout's own 401 is handled by the caller");
});
