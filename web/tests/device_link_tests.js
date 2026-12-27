/* device_link_tests.js — the page as a paired device: pairing, lost network,
 * 401 versus 403, and an invite leaving the history. */
import assert from "node:assert/strict";

import { DeviceLink, bootView, describeError, webLink } from "../js/device_link.js";
import { DeviceUI } from "../js/device_ui.js";
import { MemoryIdentityStore } from "../vendor/dl-link-0.2.0.mjs";

const ORIGIN = "https://host.example";
const SERVER = "a".repeat(64);
const CODE = "0123456789AB";

const response = (status, body) => new Response(JSON.stringify(body), { status });

/** A daemon made of answers, keyed by path. */
function daemon() {
  const state = { down: false, status: 200, calls: [] };
  state.fetch = async (url, init = {}) => {
    const { pathname } = new URL(url);
    state.calls.push({ url, method: init.method || "GET", headers: init.headers || {} });
    if (state.down) throw new TypeError("offline");
    if (pathname === "/api/link/info") return response(200, { legacy: false, pubkey: SERVER });
    if (pathname === "/v1/session") return response(200, { ticket: "t".repeat(43), expires_at: 0 });
    // What a browser shows of a redirect it does not follow has status 0.
    if (pathname === "/auth") return { type: "opaqueredirect", ok: false, status: state.auth ?? 0 };
    if (pathname === "/v1/pair") {
      return response(200, {
        status: "accepted", server: { pubkey: SERVER, name: "dl_conn" },
        urls: ["https://tunnel.example"], relays: [], x: {},
      });
    }
    if (state.status === 401) return response(401, { error: "unauthorized" });
    if (state.status === 403) return response(403, { error: "revoked" });
    return response(200, { services: [] });
  };
  return state;
}

function device(server, { hash = "", store = new MemoryIdentityStore() } = {}) {
  const history = { state: null, urls: [], replaceState(_s, _t, url) { this.urls.push(url); } };
  const location = { origin: ORIGIN, host: "host.example", hash, pathname: "/", search: "?next=%2Fapp%2F" };
  return {
    history, store,
    link: new DeviceLink({ location, history, isStatic: false, store, fetch: server.fetch }),
  };
}

/** Just enough of a document for DeviceUI. */
function page() {
  const elements = new Map();
  const timers = new Map();
  let lastTimer = 0;
  const element = (id) => {
    if (!elements.has(id)) {
      const classes = new Set();
      elements.set(id, {
        value: "", textContent: "",
        addEventListener() {},
        getContext: () => ({ fillRect() {} }),
        classList: {
          add: (c) => classes.add(c), remove: (c) => classes.delete(c), contains: (c) => classes.has(c),
        },
      });
    }
    return elements.get(id);
  };
  const defaultView = {
    navigator: { userAgent: "" },
    location: { origin: ORIGIN, pathname: "/" },
    setTimeout: (fn, delay) => { timers.set(++lastTimer, { fn, delay }); return lastTimer; },
    clearTimeout: (id) => timers.delete(id),
  };
  return { doc: { getElementById: element, defaultView }, element, timers };
}

const tests = {
  async "an invite leaves the history before it is used"() {
    const { link, history } = device(daemon(), { hash: `#/pair?v=1&k=${SERVER}&c=${CODE}` });
    const taken = link.takeInvite();
    assert.equal(taken.invite.code, CODE);
    assert.deepEqual(history.urls, ["/?next=%2Fapp%2F"]);
  },

  async "a bad invite leaves the history too"() {
    const { link, history } = device(daemon(), { hash: "#/pair?v=1&c=secret" });
    assert.ok(link.takeInvite().error);
    assert.equal(history.urls.length, 1);
    assert.ok(!history.urls[0].includes("secret"));
  },

  async "a typed code pairs with the page's own origin, over HTTP"() {
    const server = daemon();
    const { link } = device(server);
    await link.pairCode("0123-4567 89ab", "test");
    const pair = server.calls.find((c) => c.url.endsWith("/v1/pair"));
    assert.equal(pair.url, ORIGIN + "/v1/pair");
    assert.ok(pair.headers["X-Nostr-Auth"].startsWith("Nostr "));
    // Later requests go to the page's origin, not to the announced tunnel.
    await link.overview();
    assert.equal(server.calls.at(-1).url, ORIGIN + "/api/link/overview");
  },

  async "an invite of another daemon is refused"() {
    const { link } = device(daemon());
    await assert.rejects(link.pair(`dlconn://pair?v=1&k=${"b".repeat(64)}&c=${CODE}`, "test"), { kind: "invalid" });
  },

  async "a lost network keeps the key and works again"() {
    const server = daemon();
    const { link } = device(server);
    await link.pairCode(CODE, "test");
    server.down = true;
    await assert.rejects(link.overview(), { kind: "network" });
    assert.ok(await link.identity());
    server.down = false;
    assert.deepEqual(await link.overview(), { services: [] });
  },

  async "a refused session ticket is reported"() {
    const server = daemon();
    const { link } = device(server);
    await link.pairCode(CODE, "test");
    assert.equal(await link.openOwnSession(), true);
    for (const [status, kind] of [[401, "unauthorized"], [429, "rate_limited"], [502, "network"]]) {
      server.auth = status;
      await assert.rejects(link.openOwnSession(), { kind });
    }
    assert.ok(await link.identity());
  },

  async "an expired invite leaves the screen"() {
    const { doc, element, timers } = page();
    const expiresAt = Math.floor(Date.now() / 1000) + 600;
    const ui = new DeviceUI({
      doc, hooks: {},
      link: { invite: async () => ({ code: CODE, link: "https://t.example/#/pair?c=" + CODE, expiresAt, rows: ["1"] }) },
    });
    await ui.addDevice();
    assert.equal(element("device-invite").classList.contains("hidden"), false);
    assert.equal(timers.size, 1);
    await ui.addDevice(); // a new code replaces the timer of the old one
    assert.equal(timers.size, 1);
    const [{ fn, delay }] = timers.values();
    assert.ok(delay > 590_000 && delay <= 600_000);
    fn();
    assert.equal(element("device-invite").classList.contains("hidden"), true);
    assert.equal(element("device-code").textContent, "");
    assert.equal(element("device-link").value, "");
    assert.match(element("link-status").textContent, /venceu/);
  },

  async "401 erases nothing"() {
    const server = daemon();
    const { link } = device(server);
    await link.pairCode(CODE, "test");
    let removed = false;
    link.onRevoked = () => { removed = true; };
    server.status = 401;
    await assert.rejects(link.overview(), { kind: "unauthorized" });
    assert.equal((await link.signedFetch("/api/host/telemetry")).status, 401);
    assert.ok(await link.identity());
    assert.equal(removed, false);
  },

  async "403 revoked returns to pairing"() {
    const server = daemon();
    const { link, store } = device(server);
    await link.pairCode(CODE, "test");
    let removed = 0;
    link.onRevoked = () => { removed++; };
    server.status = 403;
    assert.equal((await link.signedFetch("/api/home/switches")).status, 403);
    assert.equal(removed, 1);
    assert.equal(await link.identity(), null);
    assert.equal(await store.load(), null);
  },

  async "what shows on load"() {
    const invite = { invite: {} };
    assert.equal(bootView({ invite, identity: {}, legacy: true, hasVault: true }), "confirm");
    assert.equal(bootView({ identity: {}, legacy: true, hasVault: true }), "connected");
    assert.equal(bootView({ legacy: true, hasVault: true }), "legacy");
    assert.equal(bootView({ legacy: false, hasVault: true }), "connect");
    assert.equal(bootView({ invite: { error: 1 }, legacy: false }), "connect");
  },

  async "the shared link opens the daemon in a browser"() {
    assert.equal(
      webLink(`dlconn://pair?v=1&k=${SERVER}&c=${CODE}&u=https%3A%2F%2Ft.example`, "https://page.example/dl/"),
      `https://t.example/#/pair?v=1&k=${SERVER}&c=${CODE}&u=https%3A%2F%2Ft.example`);
    assert.equal(webLink(`dlconn://pair?v=1&c=${CODE}`, "https://page.example/dl"),
      `https://page.example/dl/#/pair?v=1&c=${CODE}`);
  },

  async "errors are explained in Portuguese"() {
    for (const kind of ["unauthorized", "revoked", "pair_failed", "network", "rate_limited", "other"]) {
      assert.ok(describeError({ kind }).length > 10);
    }
    assert.match(describeError({ kind: "unauthorized", clockSkew: 90 }), /relógio/);
  },
};

let failed = 0;
for (const [name, test] of Object.entries(tests)) {
  try {
    await test();
    console.log("  ✓ " + name);
  } catch (error) {
    failed++;
    console.error("  ✗ FAIL: " + name + "\n" + (error.stack || error));
  }
}
console.log(`\n${Object.keys(tests).length - failed} passed, ${failed} failed`);
process.exit(failed ? 1 : 0);
