/* embed_view.js — services shown inside the page instead of a new tab.
 *
 * When the SPA runs from a static launcher (GitHub Pages) its URL is fixed
 * while the tunnel's changes on every restart. With the "Nesta página" open
 * mode, a service opens in an <iframe> over the SPA: the data still travels
 * over the tunnel, but the address bar stays on the launcher, and its hash
 * carries the service route (`#/frigate/review`) so the URL can be reloaded,
 * bookmarked or shared and land back on the same screen.
 *
 * The daemon side is opt-in (auth.embedOrigin; see internal/auth/embed.go and
 * docs/okf/concepts/security.md). The frame cannot be read across origins, so
 * everything the page knows about it arrives by postMessage from the frame
 * bridge (frame_bridge.js), and is accepted only from the tunnel's origin and
 * from the frame this page created.
 */

import { sanitizeNext } from "./return_to.js";
import { redeemToken, serviceHref } from "./api_client.js";

/** localStorage key for the open mode: "embed" or "tab" (the default). */
export const OPEN_MODE_KEY = "dl_conn_open_mode";

/** How long a frame may stay silent before the page says something. Long
 *  enough for a cold Frigate load over a slow link; short enough that a
 *  daemon without auth.embedOrigin does not leave a blank screen unexplained. */
export const FRAME_SILENCE_MS = 15000;

export const EMBED_STRINGS = {
  loading: "Carregando…",
  renewing: "Sessão expirada. Renovando…",
  renewFailed: "O host recusou a sessão dentro da página. Confira auth.embedOrigin no daemon ou abra em nova aba.",
  silent: "O serviço não respondeu dentro da página. Confira auth.embedOrigin no daemon ou abra em nova aba.",
  noTunnel: "Aguardando o túnel…",
  fallbackTitle: "Serviço",
};

/**
 * Whether this copy of the SPA is a static launcher — served from somewhere
 * other than the daemon, so services live on a different origin. Same rule
 * as canPollTelemetry in app.js.
 */
export function isStaticLauncher(loc) {
  const l = loc || globalThis.location;
  if (!l) return false;
  return Boolean(l.hostname && l.hostname.endsWith(".github.io")) || l.protocol === "file:";
}

/** The stored open mode; anything unexpected reads as the default "tab". */
export function readOpenMode(storage) {
  try {
    return storage && storage.getItem(OPEN_MODE_KEY) === "embed" ? "embed" : "tab";
  } catch {
    return "tab";
  }
}

/** Service route encoded in the launcher's hash (`#/frigate/review`), or null. */
export function pathFromHash(hash) {
  if (typeof hash !== "string" || !hash.startsWith("#/")) return null;
  return sanitizeNext(hash.slice(1));
}

/** The hash that encodes a service route. */
export function hashForPath(path) {
  return "#" + path;
}

/** The origin of a tunnel URL, or null. */
export function originOf(url) {
  try {
    return new URL(url).origin;
  } catch {
    return null;
  }
}

/**
 * Validate a postMessage from the frame. Returns `{ type, path }` or null.
 *
 * Origin alone is not enough: every service behind the tunnel shares its
 * origin, including frames nested inside a service, so the sender must also
 * be the frame this page created. The path is reduced by sanitizeNext and
 * only ever lands in this page's own hash or a same-origin form field.
 */
export function parseFrameMessage(event, tunnelOrigin, frameWindow) {
  if (!event || !tunnelOrigin || event.origin !== tunnelOrigin) return null;
  if (!frameWindow || event.source !== frameWindow) return null;
  const data = event.data;
  if (!data || typeof data !== "object") return null;
  if (data.type !== "dl_conn:nav" && data.type !== "dl_conn:auth-required") return null;
  const path = sanitizeNext(typeof data.path === "string" ? data.path : "");
  if (!path) return null;
  return { type: data.type, path };
}

/**
 * The overlay controller. DOM nodes and the app's hooks are injected so the
 * flow can be driven from node tests with stand-ins.
 *
 * hooks:
 *   takeToken()       consume the pending one-time token (or null)
 *   requestToken()    ask the host for a fresh one (Nostr discovery)
 *   openInTab(path)   the app's new-tab path
 *   describe(path)    human name for the title
 */
export class EmbedView {
  constructor({ root, title, status, frameWrap, doc, win, history, location, hooks, strings, silenceMs }) {
    this.root = root;
    this.title = title;
    this.status = status;
    this.frameWrap = frameWrap;
    this.doc = doc || globalThis.document;
    this.win = win || globalThis.window;
    this.history = history || (this.win && this.win.history);
    this.location = location || (this.win && this.win.location);
    this.hooks = hooks;
    this.strings = strings || EMBED_STRINGS;
    this.silenceMs = silenceMs || FRAME_SILENCE_MS;
    this.frame = null;
    this.tunnelURL = null;
    this.path = null;
    // A route waiting for a token: from the launcher's hash on load, or
    // from the frame announcing an expired session.
    this.pending = null;
    this.renewing = false;
    this.silenceTimer = null;
    this.onMessage = (event) => this.handleMessage(event);
  }

  get isOpen() {
    return Boolean(this.frame);
  }

  /** Open path from the tunnel in the frame, redeeming token into it if given. */
  open(tunnelURL, path, token) {
    const target = sanitizeNext(path);
    if (!target) return false;
    if (!tunnelURL) {
      this.pending = target;
      this.show(target);
      this.setStatus(this.strings.noTunnel);
      return true;
    }
    this.show(target);
    this.load(tunnelURL, target, token);
    return true;
  }

  /**
   * Remember a route to open once discovery delivers a tunnel and token.
   * Nothing is shown yet: until then the user may still have to unlock the
   * vault, and the overlay would cover that screen.
   */
  openLater(path) {
    const target = sanitizeNext(path);
    if (!target) return false;
    this.pending = target;
    return true;
  }

  /**
   * Called after every discovery answer. Finishes a pending open or a session
   * renewal, and moves the frame to a rotated tunnel.
   */
  onDiscovery(tunnelURL) {
    if (!tunnelURL) return;
    if (this.pending) {
      const target = this.pending;
      this.pending = null;
      this.show(target);
      this.load(tunnelURL, target, this.hooks.takeToken());
      return;
    }
    if (this.isOpen && originOf(tunnelURL) !== originOf(this.tunnelURL)) {
      this.load(tunnelURL, this.path, this.hooks.takeToken());
    }
  }

  load(tunnelURL, path, token) {
    this.clearSilence();
    this.removeFrame();
    this.tunnelURL = tunnelURL;
    this.path = path;
    const frame = this.doc.createElement("iframe");
    frame.name = "dl_conn_embed_" + Date.now().toString(36);
    frame.className = "embed-frame";
    frame.title = this.title.textContent || this.strings.fallbackTitle;
    // allow-same-origin is safe here only because the frame's origin (the
    // tunnel) differs from this page's; without it the app has no cookies.
    // No allow-top-navigation: a framed app cannot navigate this page away.
    frame.setAttribute("sandbox",
      "allow-scripts allow-same-origin allow-forms allow-popups " +
      "allow-popups-to-escape-sandbox allow-downloads allow-modals");
    // The passkey page runs in this frame. Its origin is named because the
    // default ('src') means nothing for a frame loaded by a form post.
    frame.setAttribute("allow",
      "fullscreen; clipboard-write; publickey-credentials-get " + originOf(tunnelURL));
    frame.setAttribute("referrerpolicy", "no-referrer");
    this.frameWrap.appendChild(frame);
    this.frame = frame;
    this.setStatus(this.strings.loading);
    this.setHash(path);
    // The form must target a frame that is already in the document.
    if (!(token && redeemToken(tunnelURL, token, path, frame.name))) {
      frame.src = serviceHref(tunnelURL, path);
    }
    this.silenceTimer = setTimeout(() => {
      this.silenceTimer = null;
      this.setStatus(this.strings.silent);
    }, this.silenceMs);
  }

  handleMessage(event) {
    if (!this.frame) return;
    const msg = parseFrameMessage(event, originOf(this.tunnelURL), this.frame.contentWindow);
    if (!msg) return;
    if (msg.type === "dl_conn:nav") {
      this.clearSilence();
      this.renewing = false;
      this.path = msg.path;
      this.setStatus("");
      this.setHash(msg.path);
      return;
    }
    // auth-required. One renewal per load: a second refusal right after a
    // fresh token means the daemon will not embed (no or another
    // embedOrigin), and asking again would loop.
    this.clearSilence();
    if (this.renewing) {
      this.renewing = false;
      this.setStatus(this.strings.renewFailed);
      return;
    }
    this.renewing = true;
    this.pending = msg.path;
    this.setStatus(this.strings.renewing);
    this.hooks.requestToken();
  }

  reload() {
    if (this.tunnelURL && this.path) this.load(this.tunnelURL, this.path, this.hooks.takeToken());
  }

  openInTab() {
    const path = this.path || this.pending;
    this.close();
    if (path) this.hooks.openInTab(path);
  }

  close() {
    this.clearSilence();
    this.removeFrame();
    this.pending = null;
    this.renewing = false;
    this.path = null;
    if (this.root) this.root.classList.add("hidden");
    if (this.doc.body) this.doc.body.classList.remove("embed-open");
    if (this.win) this.win.removeEventListener("message", this.onMessage);
    if (this.history && this.location) {
      try {
        this.history.replaceState(null, "", this.location.pathname + this.location.search);
      } catch { /* sandboxed or file: URL */ }
    }
  }

  show(path) {
    this.title.textContent = (this.hooks.describe && this.hooks.describe(path)) || this.strings.fallbackTitle;
    if (this.root.classList.contains("hidden")) {
      this.root.classList.remove("hidden");
      if (this.doc.body) this.doc.body.classList.add("embed-open");
      if (this.win) this.win.addEventListener("message", this.onMessage);
    }
  }

  setStatus(text) {
    if (this.status) this.status.textContent = text;
  }

  setHash(path) {
    if (!this.history || !this.location) return;
    // replaceState, not pushState: the frame's own navigations already add
    // to the joint session history, and a second entry per route would make
    // Back need two presses.
    try {
      this.history.replaceState(null, "", this.location.pathname + this.location.search + hashForPath(path));
    } catch { /* sandboxed or file: URL */ }
  }

  removeFrame() {
    if (this.frame) {
      this.frame.remove();
      this.frame = null;
    }
  }

  clearSilence() {
    if (this.silenceTimer) {
      clearTimeout(this.silenceTimer);
      this.silenceTimer = null;
    }
  }
}
