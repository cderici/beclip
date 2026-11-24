import assert from "node:assert/strict";
import { test } from "node:test";
import { parseEvent } from "./events";
import { relativeExpiry } from "./time";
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
  assert.equal(relativeExpiry("2026-11-23T12:15:00.000Z", now), "expires in 15 min");
  assert.equal(relativeExpiry("2026-11-23T12:00:40.000Z", now), "expires in 40 s");
  assert.equal(relativeExpiry("2026-11-23T12:00:00.000Z", now), "expired");
  assert.equal(relativeExpiry("garbage", now), "");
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
