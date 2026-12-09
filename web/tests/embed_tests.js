/* embed_tests.js — in-page service view (static launcher + iframe)
 *
 * Drives EmbedView against a minimal fake DOM: which messages it trusts, what
 * it does with the launcher's hash, how it renews an expired frame session,
 * and that it gives up instead of looping when the daemon will not embed.
 */

import {
  EmbedView,
  OPEN_MODE_KEY,
  hashForPath,
  isStaticLauncher,
  parseFrameMessage,
  pathFromHash,
  readOpenMode,
} from "../js/embed_view.js";

let passed = 0;
let failed = 0;
function assert(cond, msg) {
  if (cond) { passed++; console.log("  ✓ " + msg); }
  else { failed++; console.error("  ✗ FAIL: " + msg); }
}

// ── Fake DOM ─────────────────────────────────────────────────────────
const submitted = [];
function node(tag) {
  const n = {
    tagName: tag.toUpperCase(),
    children: [],
    attributes: {},
    style: {},
    textContent: "",
    contentWindow: tag === "iframe" ? { id: Math.random() } : undefined,
    classList: {
      set: new Set(),
      add(c) { this.set.add(c); },
      remove(c) { this.set.delete(c); },
      contains(c) { return this.set.has(c); },
    },
    setAttribute(k, v) { this.attributes[k] = v; },
    appendChild(c) { c.parent = n; n.children.push(c); return c; },
    remove() {
      if (n.parent) n.parent.children = n.parent.children.filter((c) => c !== n);
      n.parent = null;
    },
    submit() {
      const fields = {};
      for (const c of n.children) fields[c.name] = c.value;
      submitted.push({ action: n.action, target: n.target, fields });
    },
  };
  return n;
}
const body = node("body");
globalThis.document = { body, createElement: node };

function fakeWindow() {
  const listeners = {};
  return {
    listeners,
    addEventListener(t, f) { listeners[t] = f; },
    removeEventListener(t, f) { if (listeners[t] === f) delete listeners[t]; },
  };
}

function setup() {
  submitted.length = 0;
  const root = node("div");
  root.classList.add("hidden");
  const win = fakeWindow();
  const location = { pathname: "/dl_conn/", search: "", hash: "" };
  const history = {
    replaceState(_s, _t, url) { const i = url.indexOf("#"); location.hash = i >= 0 ? url.slice(i) : ""; },
  };
  let tokens = [];
  const calls = { requestToken: 0, openInTab: [] };
  const view = new EmbedView({
    root,
    title: node("h2"),
    status: node("span"),
    frameWrap: node("div"),
    doc: globalThis.document,
    win,
    history,
    location,
    silenceMs: 60000,
    hooks: {
      takeToken: () => tokens.shift() || null,
      requestToken: () => { calls.requestToken++; },
      openInTab: (p) => { calls.openInTab.push(p); },
      describe: () => "Frigate",
    },
  });
  return { view, root, win, location, calls, giveToken: (t) => tokens.push(t) };
}

const TUNNEL = "https://a-b-c.trycloudflare.com";
const msg = (view, data, overrides) => ({
  origin: TUNNEL,
  source: view.frame && view.frame.contentWindow,
  data,
  ...overrides,
});

console.log("\n=== Embed view Tests ===");

console.log("  [helpers]");
assert(isStaticLauncher({ hostname: "lluz55.github.io", protocol: "https:" }), "github.io is a static launcher");
assert(!isStaticLauncher({ hostname: "x.trycloudflare.com", protocol: "https:" }), "the tunnel is not");
assert(pathFromHash("#/frigate/review?x=1") === "/frigate/review?x=1", "hash route read back");
assert(pathFromHash("#/frigate/a%20b") === "/frigate/a%20b", "percent-encoding kept as the frame reported it");
assert(pathFromHash("#//evil.com") === null, "protocol-relative hash rejected");
assert(pathFromHash("#/") === null, "root is the daemon SPA, not a service");
assert(pathFromHash("") === null && pathFromHash("#section") === null, "non-route hashes ignored");
assert(hashForPath("/frigate/") === "#/frigate/", "hash written from a route");
assert(readOpenMode({ getItem: (k) => (k === OPEN_MODE_KEY ? "embed" : null) }) === "embed", "embed mode read");
assert(readOpenMode({ getItem: () => "garbage" }) === "tab", "unknown mode reads as tab");
assert(readOpenMode({ getItem: () => { throw new Error("blocked"); } }) === "tab", "blocked storage reads as tab");

console.log("  [parseFrameMessage — trust]");
{
  const frameWin = {};
  const ok = { origin: TUNNEL, source: frameWin, data: { type: "dl_conn:nav", path: "/frigate/x" } };
  assert(parseFrameMessage(ok, TUNNEL, frameWin).path === "/frigate/x", "nav from our frame accepted");
  assert(parseFrameMessage({ ...ok, origin: "https://evil.example" }, TUNNEL, frameWin) === null, "other origin rejected");
  assert(parseFrameMessage({ ...ok, source: {} }, TUNNEL, frameWin) === null, "same origin, other window rejected");
  assert(parseFrameMessage({ ...ok, data: { type: "dl_conn:nav", path: "//evil.com" } }, TUNNEL, frameWin) === null,
    "off-origin path rejected");
  assert(parseFrameMessage({ ...ok, data: { type: "navigate", path: "/x" } }, TUNNEL, frameWin) === null, "unknown type rejected");
  assert(parseFrameMessage({ ...ok, data: "dl_conn:nav" }, TUNNEL, frameWin) === null, "non-object data rejected");
}

console.log("  [open with a token]");
{
  const { view, root, location } = setup();
  view.open(TUNNEL, "/frigate/", "tok-1");
  assert(!root.classList.contains("hidden"), "overlay shown");
  assert(view.frame && view.frame.attributes.sandbox.includes("allow-scripts"), "sandboxed frame created");
  assert(!view.frame.attributes.sandbox.includes("allow-top-navigation"), "frame cannot navigate the page");
  assert(submitted.length === 1 && submitted[0].target === view.frame.name, "token form targets the frame");
  assert(submitted[0].action === TUNNEL + "/auth" && submitted[0].fields.token === "tok-1", "token posted to /auth");
  assert(submitted[0].fields.redirect === "/frigate/", "redirect carries the route");
  assert(location.hash === "#/frigate/", "launcher hash set");
}

console.log("  [route mirrored from the bridge]");
{
  const { view, location, win } = setup();
  view.open(TUNNEL, "/frigate/", "tok");
  win.listeners.message(msg(view, { type: "dl_conn:nav", path: "/frigate/review?camera=front" }));
  assert(location.hash === "#/frigate/review?camera=front", "hash follows the frame");
  win.listeners.message(msg(view, { type: "dl_conn:nav", path: "/hass/" }, { source: {} }));
  assert(location.hash === "#/frigate/review?camera=front", "a different window cannot move it");
}

console.log("  [open without a token uses the frame's session]");
{
  const { view } = setup();
  view.open(TUNNEL, "/frigate/", null);
  assert(submitted.length === 0 && view.frame.src === TUNNEL + "/frigate/", "frame navigates directly");
}

console.log("  [expired session: renew once]");
{
  const { view, win, calls, giveToken } = setup();
  view.open(TUNNEL, "/frigate/", null);
  win.listeners.message(msg(view, { type: "dl_conn:auth-required", path: "/frigate/review" }));
  assert(calls.requestToken === 1, "fresh token requested");
  giveToken("tok-2");
  view.onDiscovery(TUNNEL);
  assert(submitted.length === 1 && submitted[0].fields.token === "tok-2", "fresh token redeemed into the frame");
  assert(submitted[0].fields.redirect === "/frigate/review", "back to where the frame was headed");
  win.listeners.message(msg(view, { type: "dl_conn:auth-required", path: "/frigate/review" }));
  assert(calls.requestToken === 1, "no second request: the daemon refused to embed");
  assert(view.status.textContent.includes("auth.embedOrigin"), "user told why");
}

console.log("  [launcher hash waits for discovery]");
{
  const { view, root, giveToken } = setup();
  view.openLater("/frigate/review");
  assert(root.classList.contains("hidden"), "nothing shown before unlock/discovery");
  giveToken("tok-3");
  view.onDiscovery(TUNNEL);
  assert(!root.classList.contains("hidden") && submitted[0].fields.redirect === "/frigate/review", "opened once a token arrived");
}

console.log("  [tunnel rotation]");
{
  const { view, giveToken } = setup();
  view.open(TUNNEL, "/frigate/", "tok");
  const first = view.frame;
  view.onDiscovery(TUNNEL);
  assert(view.frame === first, "same tunnel leaves the frame alone");
  giveToken("tok-4");
  view.onDiscovery("https://new-one.trycloudflare.com");
  assert(view.frame !== first && submitted[submitted.length - 1].action === "https://new-one.trycloudflare.com/auth",
    "rotated tunnel reloads the frame there");
}

console.log("  [close and new tab]");
{
  const { view, root, location, calls, win } = setup();
  view.open(TUNNEL, "/frigate/", "tok");
  win.listeners.message(msg(view, { type: "dl_conn:nav", path: "/frigate/events" }));
  view.openInTab();
  assert(calls.openInTab[0] === "/frigate/events", "new tab opens the current route");
  assert(root.classList.contains("hidden") && !view.frame && location.hash === "", "view closed and hash cleared");
  assert(!win.listeners.message, "message listener removed");
}

console.log("\n  " + passed + " passed, " + failed + " failed");
if (failed > 0) process.exit(1);
