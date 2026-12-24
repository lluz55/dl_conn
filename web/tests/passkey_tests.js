/* passkey_tests.js — encoding, error mapping and flow of web/js/passkey.js */
import assert from "node:assert/strict";
import {
  api, decodeCreation, decodeRequest, encodeCredential, enrollCode, errorText,
  fromBase64Url, PASSKEY_STRINGS, register, toBase64Url, verify,
} from "../js/passkey.js";

const bytes = (...b) => Uint8Array.from(b);
const answer = (status, body) => ({ ok: status < 400, status, json: async () => body });

// base64url survives the characters that differ from base64, and no padding.
assert.equal(toBase64Url(bytes(251, 255, 254)), "-__-");
assert.deepEqual(fromBase64Url("-__-"), bytes(251, 255, 254));
assert.deepEqual(fromBase64Url(toBase64Url(bytes(1))), bytes(1));

assert.equal(enrollCode("#enroll=ab_C-1"), "ab_C-1");
assert.equal(enrollCode("#enroll="), null);
assert.equal(enrollCode("#/frigate"), null);

const req = decodeRequest({ challenge: "AQI", allowCredentials: [{ type: "public-key", id: "Aw" }] });
assert.deepEqual(req.challenge, bytes(1, 2));
assert.deepEqual(req.allowCredentials[0].id, bytes(3));
const creation = decodeCreation({ challenge: "AQI", user: { id: "BA", name: "x" } });
assert.deepEqual(creation.user, { id: bytes(4), name: "x" });
assert.deepEqual(creation.excludeCredentials, []);

const fakeCred = {
  id: "Aw", rawId: bytes(3).buffer, type: "public-key",
  response: { clientDataJSON: bytes(5).buffer, signature: bytes(6).buffer, authenticatorData: bytes(7).buffer, userHandle: null },
};
const encoded = encodeCredential(fakeCred);
assert.equal(encoded.rawId, "Aw");
assert.deepEqual(encoded.response, { clientDataJSON: "BQ", authenticatorData: "Bw", signature: "Bg" });

assert.equal(errorText(new Error("no_passkey")), PASSKEY_STRINGS.errors.no_passkey);
assert.equal(errorText(new Error("toString")), PASSKEY_STRINGS.errors.generic);
assert.equal(errorText(Object.assign(new Error("x"), { name: "NotAllowedError" })), PASSKEY_STRINGS.errors.cancelled);

await assert.rejects(api("x", {}, async () => answer(403, { error: "rejected" })), /^Error: rejected$/);
await assert.rejects(api("x", {}, async () => { throw new TypeError("offline"); }), /^Error: generic$/);

// verify: begin → authenticator → finish, in that order.
const calls = [];
const fetchFn = async (url, init) => {
  calls.push([url, JSON.parse(init.body)]);
  if (url.endsWith("begin")) return answer(200, { publicKey: { challenge: "AQI", user: { id: "BA" } } });
  return answer(200, { ok: true, recoveryCodes: ["aaaa"] });
};
await verify(fetchFn, { get: async () => fakeCred });
assert.deepEqual(calls.map((c) => c[0]), ["/auth/passkey/login/begin", "/auth/passkey/login/finish"]);
assert.equal(calls[1][1].id, "Aw");

calls.length = 0;
assert.deepEqual(await register("c0de", fetchFn, { create: async () => fakeCred }), ["aaaa"]);
assert.equal(calls[1][1].code, "c0de");
assert.equal(calls[1][1].credential.id, "Aw");

console.log("passkey tests passed");
