/* dev/mock_fetch.js — fetch interceptor for the local UI harness.
 *
 * Installed by dev.html *before* app.js runs, so the SPA's own
 * fetchTelemetry() / fetchHistory() code is the code that executes — only the
 * bytes on the wire are synthetic.
 *
 * It answers these routes:
 *   /api/host/telemetry             → one snapshot (the live poll)
 *   /api/host/telemetry?from=&to=   → an array (the history range), bucketed
 *                                       down to ?points= the way the daemon does
 *
 *   /api/home/switches              → the Zigbee switches, GET and POST
 *   /api/home/switches/pairing, /devices → a simulated device joining
 *
 * That mirrors the daemon's real contract exactly, including the shape the
 * frontend branches on: no query params means an object, query params mean an
 * array. Anything else is passed through untouched, so a route the harness
 * does not know about still hits the real daemon and fails honestly rather
 * than silently returning something plausible.
 */

import { mockHistory, mockSnapshot } from './mock_data.js';

const TELEMETRY_PATH = "/api/host/telemetry";

const SWITCHES_PATH = "/api/home/switches";
const switches = [
  { id: "0x1/state", name: "Luz da sala", defaultName: "Luz da sala", on: true, available: true, confirmOff: false },
  { id: "0x2/state", name: "Tomada do servidor", defaultName: "Tomada do servidor", on: true, available: true, confirmOff: true },
  { id: "0x3/state", name: "Varanda", defaultName: "Varanda", on: false, available: false, confirmOff: false },
];

// A simulated join: while the network is open one plug joins (3 s), interviews
// (6 s) and becomes ready (10 s).
let pairingStart = 0;
let pairingEnd = 0;
let found = null;

function mockPairing() {
  const now = Date.now();
  const age = now - pairingStart;
  if (pairingStart && !found && age >= 3000 && now < pairingEnd) {
    const ieee = "0x00124b0000000001";
    found = { ieee, name: ieee, status: "joined", supported: false, model: "", vendor: "",
      description: "", switches: 0, renamable: true };
  }
  if (found && found.status !== "ready" && age >= 6000) found.status = "interviewing";
  if (found && found.status === "interviewing" && age >= 10000) {
    Object.assign(found, { status: "ready", supported: true, model: "TS011F", vendor: "Tuya",
      description: "Smart plug", switches: 1 });
    switches.push({ id: found.ieee + "/state", name: found.name, defaultName: found.name, on: false, available: true, confirmOff: false });
  }
  const active = now < pairingEnd;
  return {
    active,
    secondsLeft: active ? Math.ceil((pairingEnd - now) / 1000) : 0,
    devices: found ? [{ ...found }] : [],
  };
}

function mockSwitches(url, init) {
  if (url.endsWith("/key")) return jsonResponse({ key: "harness" });
  if (!init || init.method !== "POST") {
    const pairing = mockPairing();
    const sorted = [...switches].sort((a, b) => a.name.toLowerCase().localeCompare(b.name.toLowerCase()));
    return jsonResponse({ connected: true, switches: sorted, pairing });
  }
  if (url.endsWith("/pairing")) {
    const { active } = JSON.parse(init.body);
    if (active && Date.now() >= pairingEnd) {
      pairingStart = Date.now();
      found = null;
    }
    pairingEnd = active ? Date.now() + 120000 : Date.now();
    return jsonResponse(mockPairing());
  }
  if (url.endsWith("/devices")) {
    const { ieee, name } = JSON.parse(init.body);
    if (!found || found.ieee !== ieee) return jsonResponse({ error: "unknown pairing device" }, 404);
    if (switches.some((x) => x.name === name)) return jsonResponse({ error: "name in use" }, 409);
    found.name = name;
    const added = switches.find((x) => x.id === ieee + "/state");
    if (added) {
      if (added.name === added.defaultName) added.name = name;
      added.defaultName = name;
    }
    return jsonResponse(mockPairing());
  }
  if (url.endsWith("/title")) {
    const { id, title } = JSON.parse(init.body);
    const target = switches.find((x) => x.id === id);
    if (!target) return jsonResponse({ error: "unknown switch" }, 404);
    const trimmed = String(title).trim();
    if ([...trimmed].length > 64) return jsonResponse({ error: "invalid title" }, 400);
    target.name = trimmed || target.defaultName;
    return jsonResponse({ ...target });
  }
  const { id, on, confirm } = JSON.parse(init.body);
  const s = switches.find((x) => x.id === id);
  if (!s) return jsonResponse({ error: "unknown switch" }, 404);
  if (s.confirmOff && !on && !confirm) return jsonResponse({ error: "needs confirmation" }, 409);
  s.on = on;
  return jsonResponse(s);
}

/** A Response-alike is enough: the SPA only calls .ok, .status and .json(). */
function jsonResponse(body, status = 200) {
  return {
    ok: status >= 200 && status < 300,
    status,
    json: () => Promise.resolve(body),
    text: () => Promise.resolve(JSON.stringify(body)),
  };
}

export function installMockFetch() {
  const real = window.fetch.bind(window);
  let calls = 0;

  window.fetch = function (input, init) {
    const url = typeof input === "string" ? input : (input && input.url) || "";
    const path = new URL(url, window.location.href).pathname;
    if (path.startsWith(SWITCHES_PATH)) return Promise.resolve(mockSwitches(path, init));
    if (!url.startsWith(TELEMETRY_PATH)) return real(input, init);

    calls++;
    const query = url.slice(TELEMETRY_PATH.length);
    const params = new URLSearchParams(query.replace(/^\?/, ""));
    const from = params.get("from");
    const to = params.get("to");

    // No bounds: the live poll contract — a single snapshot object.
    if (from == null && to == null) {
      return Promise.resolve(jsonResponse(mockSnapshot()));
    }

    // A malformed bound must 400, the way the daemon does, so the frontend's
    // error branch is reachable in the harness instead of being untested.
    const fromTs = from == null ? null : Number(from);
    const toTs = to == null ? null : Number(to);
    if ((from != null && !Number.isFinite(fromTs)) || (to != null && !Number.isFinite(toTs))) {
      return Promise.resolve(jsonResponse({ error: "invalid timestamp" }, 400));
    }
    const points = params.get("points");

    const span = (toTs ?? Date.now() / 1000) - (fromTs ?? Date.now() / 1000 - 3600);
    // The daemon buckets a window down to the requested number of points
    // (capped server-side); the harness honours ?points= so the frontend is
    // exercised against the same bounded shape it gets in production.
    const wanted = points == null ? Infinity : Number(points);
    if (points != null && !Number.isFinite(wanted)) {
      return Promise.resolve(jsonResponse({ error: "invalid points" }, 400));
    }
    const count = Math.max(2, Math.min(400, Math.round(span / 60), wanted));
    return Promise.resolve(jsonResponse(mockHistory(count, span)));
  };

  // Surfaced in the page title so a harness tab is unmistakable when a dev
  // has several open — and so a screenshot pasted into an issue says so.
  document.title = "dl_conn · HARNESS (dados simulados)";
  console.info(
    "%c[dev harness]%c telemetria simulada em " + TELEMETRY_PATH +
    " · sessão e host Nostr falsos · nenhuma credencial real envolvida",
    "background:#d2691e;color:#fff;border-radius:3px;padding:1px 4px",
    "color:inherit"
  );
  return () => {
    window.fetch = real;
    document.title = "DL-CONN";
  };
}
