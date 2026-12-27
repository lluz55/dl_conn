/**
 * device_link.js — this page as a paired device (dl-link v1): its key, pairing,
 * browser sessions and signed requests. No DOM; device_ui.js draws it.
 *
 * Served by the daemon ("daemon" mode) everything goes to the page's own
 * origin. On a static copy ("static" mode) the library finds the daemon: over
 * relays while pairing, then at the addresses it announces.
 */
import {
  LinkClient, IndexedDbIdentityStore, formatCode, normalizeCode, parseInvite, takeInviteFromLocation,
} from "../vendor/dl-link-0.2.0.mjs";

export const APP = "dlconn";
export const INFO_PATH = "/api/link/info";
export const OVERVIEW_PATH = "/api/link/overview";

export { formatCode };

/** In daemon mode the stored addresses give way to the page's origin. */
export function originStore(store, origin) {
  return {
    async load() {
      const data = await store.load();
      if (data === null) return null;
      const stored = JSON.parse(data);
      if (stored.identity) stored.identity.urls = [origin];
      return JSON.stringify(stored);
    },
    save: (data) => store.save(data),
    clear: () => store.clear(),
  };
}

/** A short text in Portuguese for what went wrong. */
export function describeError(error) {
  switch (error && error.kind) {
    case "unauthorized":
      return error.clockSkew
        ? "O relógio deste aparelho está errado. Acerte a hora e tente de novo."
        : "O dl_conn não aceitou o pedido. Tente de novo.";
    case "revoked": return "Este aparelho foi removido.";
    case "pending": return "Aguardando aprovação neste dl_conn.";
    case "forbidden": return "Sem permissão para isso.";
    case "pair_failed": return "Código inválido, usado ou vencido. Gere outro.";
    case "rate_limited": return "Muitas tentativas. Aguarde um instante.";
    case "not_found": return "Código não encontrado. Confira e tente de novo.";
    case "network": return "Sem conexão com o dl_conn. Tente de novo.";
    case "invalid": return "Link ou código inválido.";
    default: return "Não foi possível concluir. Tente de novo.";
  }
}

/** The kind used for errors this page raises itself. */
function failure(kind) {
  return Object.assign(new Error(kind), { kind });
}

export class DeviceLink {
  /**
   * @param {object} deps
   * @param {Location} deps.location
   * @param {History} deps.history
   * @param {boolean} deps.isStatic the page is not served by the daemon
   * @param {object} [deps.store] identity store, IndexedDB by default
   * @param {typeof fetch} [deps.fetch]
   * @param {Function} [deps.WebSocket]
   * @param {readonly string[]} [deps.relays] replaces the default list
   */
  constructor({ location, history, isStatic, store, fetch: fetchImpl, WebSocket: socket, relays }) {
    this.location = location;
    this.history = history;
    this.isStatic = Boolean(isStatic);
    this.origin = location.origin;
    this.fetchImpl = fetchImpl || ((...args) => fetch(...args));
    const base = store || new IndexedDbIdentityStore(APP);
    this.client = new LinkClient({
      app: APP,
      store: this.isStatic ? base : originStore(base, this.origin),
      fetch: this.fetchImpl,
      ...(socket ? { WebSocket: socket } : {}),
      ...(relays ? { defaultRelays: relays } : {}),
    });
    this.info = null;
    this.onRevoked = null;
    this.subscription = null;
  }

  /**
   * Takes the invite of a "#/pair?" address. It leaves the history at once.
   * Returns null without one; {error} for a bad one.
   */
  takeInvite() {
    try {
      const invite = takeInviteFromLocation(this.location, this.history, APP);
      return invite ? { invite } : null;
    } catch (error) {
      return { error };
    }
  }

  /** What the daemon says about itself; null on a static copy or offline. */
  async loadInfo() {
    if (this.isStatic) return null;
    try {
      const response = await this.fetchImpl(this.origin + INFO_PATH, { cache: "no-store" });
      if (!response.ok) return null;
      const info = await response.json();
      this.info = typeof info.legacy === "boolean" ? info : null;
    } catch {
      this.info = null;
    }
    return this.info;
  }

  identity() {
    return this.client.identity();
  }

  /** Pairs with a scanned or linked invite (text or parsed). */
  async pair(invite, name) {
    let inv = typeof invite === "string" ? parseInviteText(invite) : invite;
    if (!this.isStatic) {
      const info = this.info || (await this.loadInfo());
      if (!info) throw failure("network");
      // This page belongs to one daemon; its own origin is how to reach it.
      if (inv.server !== info.pubkey) throw failure("invalid");
      inv = { ...inv, url: this.origin };
    }
    return this.client.pair(inv, { name, platform: "web", appVersion: "" });
  }

  /** Pairs with a typed code. */
  async pairCode(code, name) {
    const clean = normalizeCode(code); // throws "invalid"
    if (this.isStatic) return this.pair(await this.client.findInvite(clean), name);
    const info = this.info || (await this.loadInfo());
    if (!info) throw failure("network");
    return this.pair({ app: APP, server: info.pubkey, code: clean, relays: [], url: this.origin }, name);
  }

  /** Repeats a pairing whose answer was lost; else the identity, or null. */
  resume() {
    return this.client.resumePairing();
  }

  forget() {
    this.stopListening();
    return this.client.forget();
  }

  /** Follows removal and new addresses over relays; only a static copy needs it. */
  async listen({ onAddress } = {}) {
    this.stopListening();
    if (!this.isStatic) return;
    this.subscription = await this.client.listen({
      onRevoked: () => this._revoked(),
      onAddress,
    });
  }

  stopListening() {
    if (this.subscription) this.subscription.close();
    this.subscription = null;
  }

  _revoked() {
    this.stopListening();
    if (this.onRevoked) this.onRevoked();
  }

  /** Runs a client call, reporting removal. A 401 erases nothing. */
  async _guard(work) {
    try {
      return await work();
    } catch (error) {
      if (error && error.kind === "revoked") this._revoked();
      throw error;
    }
  }

  /**
   * A signed request with the shape of fetch(): a refusal resolves with its
   * status, and only a lost connection rejects.
   */
  async signedFetch(url, init = {}) {
    const { pathname, search } = new URL(url, this.origin);
    try {
      return await this._guard(() => this.client.request(
        init.method || "GET", pathname + search, init.body, init.headers || {}));
    } catch (error) {
      if (!error || !error.status) throw error;
      return { ok: false, status: error.status, json: async () => ({ error: error.kind }) };
    }
  }

  async _json(method, path, body) {
    const response = await this._guard(() => this.client.request(
      method, path, body && JSON.stringify(body),
      body ? { "Content-Type": "application/json" } : {}));
    return response.json();
  }

  overview() {
    return this._json("GET", OVERVIEW_PATH);
  }

  devices() {
    return this._guard(() => this.client.devices());
  }

  rename(pubkey, name) {
    return this._guard(() => this.client.renameDevice(pubkey, name));
  }

  remove(pubkey) {
    return this._guard(() => this.client.removeDevice(pubkey));
  }

  /** A code for another device, with the link and QR a phone camera opens. */
  async invite(ttl, pageURL) {
    const made = await this._guard(() => this.client.pairCode({ ttl }));
    const link = webLink(made.link, pageURL);
    const { rows } = await this._json("POST", "/api/link/qr", { content: link });
    return { code: made.code, link, expiresAt: made.expires_at, rows };
  }

  cancelInvite(code) {
    return this._json("POST", "/api/link/invite/cancel", { code });
  }

  ticket() {
    return this._guard(() => this.client.sessionTicket());
  }

  /**
   * Opens the browser session of the page's own origin, without navigating.
   * The answer is a redirect that is not followed; it carries the cookie. Not
   * following it hides its status, so only a refusal has one to read.
   */
  async openOwnSession() {
    if (this.isStatic) return false;
    const { ticket } = await this.ticket();
    let response;
    try {
      response = await this.fetchImpl(this.origin + "/auth", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ ticket }),
        credentials: "same-origin",
        redirect: "manual",
      });
    } catch {
      throw failure("network");
    }
    if (response.status === 401) throw failure("unauthorized");
    if (response.status === 429) throw failure("rate_limited");
    if (response.status >= 400) throw failure("network");
    return true;
  }
}

/**
 * What to show on load. A link is confirmed first, even on a paired page; a
 * saved vault keeps the old login in sight while the daemon allows it.
 */
export function bootView({ invite, identity, legacy, hasVault }) {
  if (invite) return invite.error ? "connect" : "confirm";
  if (identity) return "connected";
  return legacy && hasVault ? "legacy" : "connect";
}

/** An invite from a QR or a pasted link, in the app or the web form. */
export function parseInviteText(text) {
  const value = String(text || "").trim();
  const at = value.indexOf("#/pair?");
  return parseInvite(at >= 0 ? APP + "://pair?" + value.slice(at + "#/pair?".length) : value, APP);
}

/**
 * The https form of an invite: on the daemon's address when the invite has one,
 * so a phone camera opens the right page.
 */
export function webLink(link, pageURL) {
  const query = link.slice(link.indexOf("?") + 1);
  const url = new URLSearchParams(query).get("u");
  const base = url && url.startsWith("https://") ? url : pageURL;
  return base.replace(/#.*$/, "").replace(/\/?$/, "/") + "#/pair?" + query;
}
