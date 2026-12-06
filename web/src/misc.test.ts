import assert from "node:assert/strict";
import { test } from "node:test";
import { parseEvent } from "./events";
import { expiresIn, formatSize, relativeTime } from "./time";
import { assertionJSON, attestationJSON, b64urlToBuffer, bufferToB64url, creationOptions, requestOptions } from "./webauthn";

test("base64url round trip, including padding lengths and URL characters", () => {
  for (let n = 0; n < 40; n++) {
    const bytes = new Uint8Array(n).map((_, i) => (i * 37 + n) & 0xff);
    const s = bufferToB64url(bytes.buffer);
    assert.doesNotMatch(s, /[+/=]/);
    assert.deepEqual(new Uint8Array(b64urlToBuffer(s)), bytes);
  }
  assert.equal(bufferToB64url(new Uint8Array([0xfb, 0xff]).buffer), "-_8");
  assert.equal(bufferToB64url(new Uint8Array([1, 2, 3]).subarray(1)), "AgM");
});

test("creation options decode the binary fields", () => {
  const opts = creationOptions({
    publicKey: {
      challenge: "AQID",
      rp: { id: "clip.example.com", name: "BeClip" },
      user: { id: "BAUG", name: "owner", displayName: "owner" },
      excludeCredentials: [{ id: "BwgJ", type: "public-key", transports: ["internal"] }],
      authenticatorSelection: { residentKey: "required", userVerification: "required" },
    },
  });
  const pk = opts.publicKey!;
  assert.deepEqual(new Uint8Array(pk.challenge as ArrayBuffer), new Uint8Array([1, 2, 3]));
  assert.deepEqual(new Uint8Array(pk.user.id as ArrayBuffer), new Uint8Array([4, 5, 6]));
  assert.deepEqual(new Uint8Array(pk.excludeCredentials![0]!.id as ArrayBuffer), new Uint8Array([7, 8, 9]));
  assert.equal(pk.rp.id, "clip.example.com");
  assert.equal(pk.authenticatorSelection?.userVerification, "required");
});

test("request options decode the challenge and leave an absent allow list absent", () => {
  const opts = requestOptions({ publicKey: { challenge: "AQID", userVerification: "required" } });
  assert.deepEqual(new Uint8Array(opts.publicKey!.challenge as ArrayBuffer), new Uint8Array([1, 2, 3]));
  assert.equal(opts.publicKey!.allowCredentials, undefined);
});

test("event parsing", () => {
  assert.deepEqual(parseEvent("item.deleted", '{"ids":["A","B"]}'), { type: "item.deleted", ids: ["A", "B"] });
  assert.deepEqual(parseEvent("item.created", '{"id":"A"}'), { type: "item.created", item: { id: "A" } });
  assert.equal(parseEvent("item.deleted", '{"ids":"A"}'), null);
  assert.equal(parseEvent("item.created", "not json"), null);
  assert.equal(parseEvent("other", "{}"), null);
});

test("remaining time", () => {
  const now = Date.parse("2026-11-23T12:00:00.000Z");
  assert.equal(expiresIn("2026-11-23T12:15:00.000Z", now), "15 min left");
  assert.equal(expiresIn("2026-11-23T12:14:00.001Z", now), "15 min left");
  assert.equal(expiresIn("2026-11-23T12:01:00.000Z", now), "1 min left");
  assert.equal(expiresIn("2026-11-23T12:00:40.000Z", now), "40 s left");
  assert.equal(expiresIn("2026-11-23T12:00:00.000Z", now), "expired");
  assert.equal(expiresIn("garbage", now), "");
});

test("relative times round down, then follow the calendar", () => {
  // Monday, Nov 23 2026, 09:00 local time.
  const now = new Date(2026, 10, 23, 9, 0).getTime();
  const at = (d: Date) => relativeTime(d.toISOString(), now);
  const ago = (ms: number) => at(new Date(now - ms));
  const s = 1000, min = 60 * s, h = 60 * min;
  assert.equal(ago(0), "just now");
  assert.equal(ago(59 * s), "just now");
  assert.equal(ago(60 * s), "1 min ago");
  assert.equal(ago(59 * min + 59 * s), "59 min ago");
  assert.equal(ago(60 * min), "1 h ago");
  assert.equal(ago(23 * h + 59 * min), "23 h ago");
  assert.equal(ago(-5 * min), "just now", "a time in the future");
  assert.equal(relativeTime("garbage", now), "");
  // Sunday is yesterday, whatever the hour.
  assert.equal(at(new Date(2026, 10, 22, 8, 0)), "yesterday", "Sunday 08:00, 25 h ago");
  assert.equal(at(new Date(2026, 10, 22, 0, 0)), "yesterday", "Sunday 00:00, 33 h ago");
  // Saturday is two days ago, even when less than 48 h ago.
  const dateOf = (d: Date) => d.toLocaleDateString(undefined, { month: "short", day: "numeric" });
  const saturday = new Date(2026, 10, 21, 10, 0);
  assert.equal(at(saturday), dateOf(saturday), "Saturday 10:00, 47 h ago");
  assert.equal(at(new Date(2026, 10, 21, 9, 0)), dateOf(new Date(2026, 10, 21, 9, 0)), "exactly 48 h ago");
  assert.ok(!at(saturday).includes("2026"), at(saturday));
  const lastYear = new Date(2025, 10, 21, 10, 0);
  assert.equal(at(lastYear), lastYear.toLocaleDateString(undefined, { month: "short", day: "numeric", year: "numeric" }));
  assert.ok(at(lastYear).includes("2025"), at(lastYear));
});

const bytes = (...b: number[]) => new Uint8Array(b).buffer;

test("attestationJSON is the shape the server parses", () => {
  const cred = {
    id: "AQI", rawId: bytes(1, 2), type: "public-key", authenticatorAttachment: null,
    getClientExtensionResults: () => ({ credProps: { rk: true } }),
    response: {
      clientDataJSON: bytes(3), attestationObject: bytes(4, 5),
      getTransports: () => ["internal", "hybrid"],
    },
  } as unknown as PublicKeyCredential;
  assert.deepEqual(JSON.parse(JSON.stringify(attestationJSON(cred))), {
    id: "AQI", rawId: "AQI", type: "public-key",
    clientExtensionResults: { credProps: { rk: true } },
    response: { clientDataJSON: "Aw", attestationObject: "BAU", transports: ["internal", "hybrid"] },
  });
});

test("assertionJSON is the shape the server parses", () => {
  const cred = {
    id: "AQI", rawId: bytes(1, 2), type: "public-key", authenticatorAttachment: "platform",
    getClientExtensionResults: () => ({}),
    response: { clientDataJSON: bytes(3), authenticatorData: bytes(6), signature: bytes(7, 8), userHandle: bytes(9) },
  } as unknown as PublicKeyCredential;
  assert.deepEqual(JSON.parse(JSON.stringify(assertionJSON(cred))), {
    id: "AQI", rawId: "AQI", type: "public-key", authenticatorAttachment: "platform",
    clientExtensionResults: {},
    response: { clientDataJSON: "Aw", authenticatorData: "Bg", signature: "Bwg", userHandle: "CQ" },
  });
  const noHandle = { ...cred, response: { ...cred.response, userHandle: null } } as unknown as PublicKeyCredential;
  assert.equal((assertionJSON(noHandle).response as Record<string, unknown>).userHandle, undefined);
});

test("on a 25-hour day, 24 h ago can still be today", () => {
  // America/Denver leaves summer time on Nov 1 2026, so that day has 25 hours.
  const tz = process.env.TZ;
  process.env.TZ = "America/Denver";
  try {
    const now = new Date(2026, 10, 1, 23, 30).getTime();
    assert.equal(relativeTime(new Date(2026, 10, 1, 0, 10).toISOString(), now), "24 h ago");
  } finally {
    if (tz === undefined) delete process.env.TZ;
    else process.env.TZ = tz;
  }
});

test("sizes for cards", () => {
  assert.equal(formatSize(0), "0 B");
  assert.equal(formatSize(1023), "1023 B");
  assert.equal(formatSize(1024), "1 KiB");
  assert.equal(formatSize(1025), "2 KiB");
  assert.equal(formatSize(1024 * 1024 - 1), "1024 KiB");
  assert.equal(formatSize(1024 * 1024), "1.0 MiB");
  assert.equal(formatSize(20 * 1024 * 1024), "20.0 MiB");
});
