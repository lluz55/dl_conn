/* home_switches_tests.js — credential handling and state of the switches card. */
import {
  HomeSwitches, SWITCHES_KEY_PATH, SWITCHES_PATH, SWITCHES_PAIRING_PATH, SWITCHES_DEVICES_PATH,
  SWITCHES_POLL_MS, PAIRING_POLL_MS, pairingPollMs, showPairingPanel, canName, countdownText,
  deviceStatusText, deviceSwitchText, SWITCHES_TITLE_PATH, SWITCHES_VIEW_KEY, parseSwitchesView,
  loadSwitchesView, saveSwitchesView, canEditTitle, hasCustomTitle, sortSwitches, holdOrder,
} from "../js/home_switches.js";

let passed = 0, failed = 0;
function assert(cond, msg) {
  if (cond) { passed++; console.log("  ok " + msg); }
  else { failed++; console.error("  FAIL " + msg); }
}

const res = (status, body) => ({ status, ok: status >= 200 && status < 300, json: async () => body });
const lamp = (on) => ({ id: "a/state", name: "Lamp", on, available: true, confirmOff: false });

/** Fake daemon: tokens mint keys, keys reach the switches. */
function setup({ token = "tok", respond } = {}) {
  const h = { token, keys: new Set(), on: false, calls: [], asked: 0, view: null, postStatus: 200, gate: null };
  h.client = new HomeSwitches({
    endpoint: (p) => p,
    getToken: () => h.token,
    requestAccess: () => { h.asked++; },
    onChange: (v) => { h.view = v; },
    fetchImpl: async (path, init = {}) => {
      h.calls.push({ path, init });
      if (respond) return respond(path, init);
      const cred = (init.headers.Authorization || "").replace("Bearer ", "");
      if (path === SWITCHES_KEY_PATH) {
        if (cred !== "tok") return res(401, {});
        const key = "key" + h.keys.size;
        h.keys.add(key);
        return res(200, { key });
      }
      if (!h.keys.has(cred)) return res(401, {});
      if (init.method === "POST") {
        if (h.postStatus !== 200) return res(h.postStatus, {});
        if (h.gate) await h.gate;
        h.on = JSON.parse(init.body).on;
        return res(200, lamp(h.on));
      }
      return res(200, { connected: true, switches: [lamp(h.on)] });
    },
  });
  return h;
}

{
  const h = setup();
  await h.client.start();
  assert(h.view.visible && h.view.switches.length === 1, "a token yields a key and the list loads");
  h.token = null; // a service was opened
  await h.client.set("a/state", true);
  assert(h.view.switches[0].on === true, "switching still works after the token is spent");
  const post = h.calls.find((c) => c.path === SWITCHES_PATH && c.init.method === "POST");
  assert(post.init.headers["Content-Type"] === "application/json" && post.init.headers.Authorization === "Bearer key0",
    "commands carry the key, not the token");
  h.client.stop();
  assert(!h.view.visible && h.client.key === null && h.client.timer === null, "stop() forgets the key and hides the card");
}
{
  const h = setup();
  await h.client.start();
  h.postStatus = 504;
  await h.client.set("a/state", true);
  assert(h.view.switches[0].on === false && /não respondeu/.test(h.view.error), "a device that never confirms keeps its old state and says why");
  assert(h.view.pending.size === 0, "a failed command does not stay pending");
  h.client.stop();
}
{
  const h = setup();
  await h.client.start();
  h.keys.clear(); h.token = "expired";
  await h.client.refresh();
  await h.client.refresh();
  assert(h.asked === 1, "an expired key asks the host for access once, not on every poll");
  h.token = "tok";
  await h.client.start();
  assert(h.view.connected && !h.view.error, "a new token restores access");
  h.client.stop();
}
{
  const h = setup();
  await h.client.start();
  let open; h.gate = new Promise((r) => { open = r; });
  const done = h.client.set("a/state", true);
  await Promise.resolve();
  assert(h.view.pending.get("a/state") === true, "the requested state is shown as pending");
  const before = h.calls.length;
  await h.client.refresh();
  await h.client.set("a/state", false);
  assert(h.calls.length <= before + 1, "polls and repeated clicks wait for the pending command");
  h.client.stop();
  open(); await done;
  assert(!h.view.visible && h.view.switches.length === 0, "a reply arriving after stop() is discarded");
}
{
  const h = setup({ respond: () => res(404, {}) });
  await h.client.start();
  assert(!h.view.visible && h.client.timer === null, "a host without switches hides the card and stops polling");
}
{
  const h = setup({ respond: () => { throw new TypeError("CORS"); } });
  await h.client.start(); await h.client.refresh(); await h.client.refresh();
  assert(!h.view.visible && h.client.timer === null && h.asked === 0, "an older daemon is given up on quietly");
}

const device = (over) => ({
  ieee: "0xa", name: "0xa", status: "ready", supported: true, model: "M", vendor: "V",
  description: "", switches: 1, renamable: true, ...over,
});
const pairingOf = (active, devices = [], secondsLeft = active ? 120 : 0) => ({ active, secondsLeft, devices });

/** Daemon with pairing routes; posts records the bodies, status overrides them. */
function setupPairing() {
  const h = { pairing: pairingOf(false), posts: [], status: 200, gate: null };
  const base = setup({
    respond: async (path, init) => {
      if (path === SWITCHES_KEY_PATH) return res(200, { key: "k" });
      if (init.method !== "POST") return res(200, { connected: true, switches: [], pairing: h.pairing });
      const body = JSON.parse(init.body);
      h.posts.push({ path, body });
      if (h.gate) await h.gate;
      if (h.status !== 200) return res(h.status, {});
      if (path === SWITCHES_PAIRING_PATH) h.pairing = pairingOf(body.active, h.pairing.devices);
      else h.pairing = pairingOf(h.pairing.active, [device({ name: body.name })], h.pairing.secondsLeft);
      return res(200, h.pairing);
    },
  });
  return Object.assign(base, { daemon: h });
}

{
  const h = setup();
  await h.client.start();
  assert(h.view.pairing === null && !showPairingPanel(h.view.pairing), "an older daemon offers no pairing");
  h.client.stop();
}
{
  const h = setupPairing();
  await h.client.start();
  assert(h.client.interval === SWITCHES_POLL_MS && h.client.ticker === null, "idle: slow poll, no countdown");
  await h.client.setPairing(true);
  assert(h.daemon.posts[0].path === SWITCHES_PAIRING_PATH && h.daemon.posts[0].body.active === true,
    "opening posts to the pairing route");
  assert(h.view.pairing.active && !h.view.pairingBusy && h.client.interval === PAIRING_POLL_MS && h.client.ticker !== null,
    "an open network polls faster and counts down");
  h.client._tick();
  assert(h.view.pairing.secondsLeft === 119, "the countdown ticks between polls");
  h.client.pause();
  assert(h.client.ticker === null && h.client.timer === null, "a hidden tab stops every timer");
  h.client.resume();
  await h.client.setPairing(false);
  assert(h.client.ticker === null && h.client.interval === SWITCHES_POLL_MS, "closing stops the countdown");

  h.daemon.status = 503;
  await h.client.setPairing(true);
  assert(/desconectado/.test(h.view.pairingError) && !h.view.pairingBusy, "a failed open says why");
  h.daemon.status = 409;
  await h.client.nameDevice("0xa", "Tomada");
  assert(/Nome já em uso/.test(h.view.nameErrors.get("0xa")) && h.view.naming.size === 0, "a taken name is explained per device");
  h.daemon.status = 200;
  assert(await h.client.nameDevice("0xa", "  Tomada  ") === true, "naming succeeds");
  const post = h.daemon.posts.at(-1);
  assert(post.path === SWITCHES_DEVICES_PATH && post.body.ieee === "0xa" && post.body.name === "Tomada",
    "the trimmed name goes to the devices route");
  assert(h.view.pairing.devices[0].name === "Tomada" && !h.view.nameErrors.size, "the new name shows at once");
  h.client.stop();
  assert(h.view.pairing === null && h.client.ticker === null && h.client.timer === null, "stop() leaves nothing ticking");
}
{
  const h = setupPairing();
  await h.client.start();
  let open; h.daemon.gate = new Promise((r) => { open = r; });
  const done = h.client.setPairing(true);
  const named = h.client.nameDevice("0xa", "x");
  assert(await h.client.setPairing(false) === false && h.view.pairingBusy && h.view.naming.has("0xa"),
    "commands show as busy and do not repeat");
  h.client.stop();
  open();
  assert(await done === false && await named === false, "replies after stop() are discarded");
  assert(h.view.pairing === null && !h.view.pairingBusy && h.client.ticker === null, "nothing comes back after lock");
}

assert(pairingPollMs(pairingOf(false, [device({ status: "interviewing" })])) === PAIRING_POLL_MS,
  "an unfinished device keeps the fast poll after the window closes");
assert(pairingPollMs(pairingOf(false, [device({ status: "failed" })])) === SWITCHES_POLL_MS, "finished devices do not");
assert(showPairingPanel(pairingOf(false, [device()])) && !showPairingPanel(pairingOf(false)),
  "the panel stays while there are found devices");
assert(canName(device()) && !canName(device({ status: "interviewing" })) && !canName(device({ renamable: false })),
  "only new, configured devices can be named");
assert(/já existia/i.test(deviceStatusText(device({ renamable: false }))), "a known device is said to keep its name");
assert(/não é um interruptor/i.test(deviceSwitchText(device({ switches: 0 }))), "a sensor is said not to show here");
assert(deviceSwitchText(device({ switches: 2 })).startsWith("2 interruptores") &&
  deviceSwitchText(device({ status: "joined" })) === "", "switch count only once ready");
assert(countdownText(65).endsWith("1:05"), "countdown reads as minutes and seconds");

/** Daemon with the title route. */
function setupTitles() {
  const h = { posts: [], status: 200, gate: null, list: null };
  const item = (id, name, on = false) => ({ id, name, defaultName: name, on, available: true, confirmOff: false });
  h.list = [item("a", "Abajur"), item("b", "Banheiro")];
  const base = setup({
    respond: async (path, init) => {
      if (path === SWITCHES_KEY_PATH) return res(200, { key: "k" });
      if (init.method !== "POST") return res(200, { connected: true, switches: h.list });
      const body = JSON.parse(init.body);
      h.posts.push({ path, body });
      if (h.gate) await h.gate;
      if (h.status !== 200) return res(h.status, {});
      const s = h.list.find((x) => x.id === body.id);
      return res(200, { ...s, name: body.title || s.defaultName, on: null });
    },
  });
  return Object.assign(base, { daemon: h });
}

{
  const h = setupTitles();
  await h.client.start();
  h.client.openEditor("a");
  h.client.openEditor("b");
  assert(h.view.editing === "b", "only one editor is open at a time");
  assert(await h.client.setTitle("a", "  Zona  ") === true, "a title is saved");
  const post = h.daemon.posts[0];
  assert(post.path === SWITCHES_TITLE_PATH && post.body.id === "a" && post.body.title === "Zona",
    "the trimmed title goes to the title route");
  assert(h.view.switches.map((s) => s.name).join() === "Banheiro,Zona" && h.view.switches[1].on === false &&
    h.view.switches[1].defaultName === "Abajur", "the list re-sorts and keeps the known state");
  h.daemon.status = 503;
  assert(await h.client.setTitle("b", "x") === false && /salvar títulos/.test(h.view.titleErrors.get("b")) &&
    h.view.titleBusy.size === 0 && h.view.editing === "b", "a failure is explained per id and keeps the editor");
  h.client.closeEditor();
  assert(h.view.editing === null && !h.view.titleErrors.size, "closing drops the error");
  h.client.openEditor("gone");
  await h.client.refresh();
  assert(h.view.editing === null, "an editor whose switch vanished closes");

  h.daemon.status = 200;
  let open; h.daemon.gate = new Promise((r) => { open = r; });
  h.client.openEditor("a");
  const done = h.client.setTitle("a", "y");
  assert(await h.client.setTitle("a", "z") === false && h.view.titleBusy.has("a"), "one save per id at a time");
  h.client.stop();
  open();
  assert(await done === false && h.view.switches.length === 0 && h.view.editing === null && !h.view.titleBusy.size,
    "stop() closes the editor and discards the reply");
}

assert(canEditTitle({ name: "a", defaultName: "a" }) && !canEditTitle({ name: "a" }),
  "an older daemon offers no title editing");
assert(hasCustomTitle({ name: "b", defaultName: "a" }) && !hasCustomTitle({ name: "a", defaultName: "a" }),
  "restore is offered only for a custom title");
assert(sortSwitches([{ name: "b" }, { name: "C" }, { name: "a" }]).map((s) => s.name).join("") === "abC",
  "sorting ignores case");
assert(holdOrder(["b", "gone", "a"], [{ id: "a" }, { id: "new" }, { id: "b" }]).map((s) => s.id).join() === "b,a,new",
  "held rows keep their place, new ones go last");

assert(parseSwitchesView("grid") === "grid" && parseSwitchesView("x") === "list" && parseSwitchesView(null) === "list",
  "the view mode is validated, list by default");
{
  const data = {};
  const storage = { getItem: (k) => data[k] ?? null, setItem: (k, v) => { data[k] = v; } };
  saveSwitchesView("grid", storage);
  assert(data[SWITCHES_VIEW_KEY] === "grid" && loadSwitchesView(storage) === "grid", "the view mode is saved");
  const broken = { getItem: () => { throw new Error("denied"); }, setItem: () => { throw new Error("denied"); } };
  saveSwitchesView("grid", broken);
  assert(loadSwitchesView(broken) === "list", "storage failure is tolerated");
}

console.log(`\n${passed} passed, ${failed} failed`);
if (failed > 0) process.exit(1);
