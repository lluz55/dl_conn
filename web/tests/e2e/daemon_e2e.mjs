// The page's device client against a real daemon; run by cmd/dl_conn/e2e_test.go.
// Usage: node daemon_e2e.mjs <daemon URL> <relay URL>
import assert from "node:assert/strict";
import { createInterface } from "node:readline";

import { DeviceLink, parseInviteText } from "../../js/device_link.js";
import { MemoryIdentityStore } from "../../vendor/dl-link-0.2.0.mjs";

const [base, relay] = process.argv.slice(2);
const stdin = createInterface({ input: process.stdin })[Symbol.asyncIterator]();

/** Runs a dl_conn subcommand through the Go test. */
async function cli(command) {
  console.log("cli " + command);
  return (await stdin.next()).value.replaceAll("\\n", "\n");
}

const page = (isStatic) => new DeviceLink({
  location: { origin: isStatic ? "https://launcher.example" : base, hash: "", pathname: "/", search: "" },
  history: { replaceState() {}, state: null },
  isStatic,
  store: new MemoryIdentityStore(),
  relays: [relay],
});
const codeIn = (out) => out.match(/\b[0-9A-HJKMNP-TV-Z]{4}-[0-9A-HJKMNP-TV-Z]{4}-[0-9A-HJKMNP-TV-Z]{4}\b/)[0];
const linkIn = (out) => out.match(/dlconn:\/\/pair\?\S+/)[0];

// Served by the daemon: a link from the command line.
const first = page(false);
await first.loadInfo();
assert.equal(first.info.legacy, false);
const made = await cli("pair --name computador");
await first.pair(linkIn(made), "computador");
console.log("paired by link");

// Session, then the proxied page with its cookie only.
const { ticket, authUrl } = await first.ticket();
assert.equal(authUrl, base + "/auth");
const auth = await fetch(authUrl, {
  method: "POST", redirect: "manual",
  headers: { "Content-Type": "application/x-www-form-urlencoded" },
  body: new URLSearchParams({ ticket, next: "/app/page" }),
});
assert.equal(auth.status, 303);
assert.equal(auth.headers.get("location"), "/app/page");
const cookie = auth.headers.get("set-cookie").split(";")[0];
assert.match(cookie, /^__Host-dl_session=/);
const proxied = await (await fetch(base + "/app/page", { headers: { Cookie: cookie } })).text();
assert.match(proxied, /proxied:\/page cookie= signed=$/);
console.log("opened a proxied page");

const overview = await first.overview();
assert.equal(overview.services[0].prefix, "/app");

// Another device, by a typed code in daemon mode (HTTP only).
const second = page(false);
await second.pairCode(codeIn(await cli("pair")).toLowerCase(), "telefone");
assert.equal((await first.devices()).length, 2);
console.log("paired by typed code");

// A static copy: the invite of a typed code is found on the relay.
const third = page(true);
await third.pairCode(codeIn(await cli("pair")), "site");
assert.ok((await third.overview()).services.length);
console.log("paired from a static copy");

// Pairing over the relay alone: an invite without an address.
const fourth = page(true);
const relayOnly = linkIn(await cli("pair")).replace(/&u=[^&]*/, "");
assert.equal(parseInviteText(relayOnly).url, undefined);
await fourth.pair(relayOnly, "relay");
console.log("paired over the relay");

// Invite from a device, cancelled before use.
const invite = await first.invite(600, base + "/");
assert.ok(invite.rows.length > 20);
assert.match(invite.link, /#\/pair\?/);
await first.cancelInvite(invite.code);
await assert.rejects(page(false).pair(invite.link, "tarde"), { kind: "pair_failed" });
console.log("cancelled an invite");

// Removed by the command line: the daemon notices without a restart.
const list = await cli("devices list");
assert.match(list, /telefone/);
const identity = await second.identity();
let removed = false;
second.onRevoked = () => { removed = true; };
await cli("devices revoke " + identity.publicKey);
await assert.rejects(second.overview(), { kind: "revoked" });
assert.ok(removed);
assert.equal(await second.identity(), null);
console.log("removed a device");

// Removing the first ends its browser session too.
await third.remove((await first.identity()).publicKey);
assert.equal((await fetch(base + "/app/page", { headers: { Cookie: cookie } })).status, 403);
console.log("done");
process.exit(0);
