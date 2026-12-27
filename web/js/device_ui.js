/**
 * device_ui.js — the "Conectar aparelho", "Aparelhos" and "Aparelho removido"
 * screens. The logic is in device_link.js.
 */
import { describeError, formatCode, parseInviteText } from "./device_link.js";

const T = {
  connectTitle: "Conectar aparelho",
  removedTitle: "Aparelho removido",
  connectedTitle: "Este aparelho",
  intro: "No computador do dl_conn, rode “dl_conn pair”, ou use “Adicionar aparelho” em um aparelho já conectado.",
  connecting: "Conectando…",
  connected: "Conectado ao dl_conn.",
  confirm: (host) => "Conectar este aparelho ao dl_conn em " + host + "?",
  relays: "relays Nostr",
  removed: "Este aparelho foi removido do dl_conn. Conecte de novo para continuar.",
  badLink: "Este link é inválido ou está incompleto.",
  scanning: "Aponte a câmera para o QR do convite.",
  thisDevice: "este aparelho",
  never: "nunca usado",
  lastUse: (when) => "último uso " + when,
  rename: "Renomear",
  renameAsk: "Novo nome do aparelho:",
  remove: "Remover",
  removeAsk: (name) => "Remover “" + name + "”? Ele perde o acesso na hora.",
  validUntil: (when) => "Vale até " + when + ".",
  copied: "Link copiado.",
  expired: "O código venceu. Gere outro.",
};

/** A first guess at what to call this device. */
export function defaultName(userAgent) {
  if (/iPad/.test(userAgent)) return "iPad";
  if (/iPhone/.test(userAgent)) return "iPhone";
  if (/Android/.test(userAgent)) return /Mobile/.test(userAgent) ? "Celular Android" : "Tablet Android";
  return "Computador";
}

/** Draws QR rows ("1" is dark) with the quiet zone scanners need. */
export function drawQR(canvas, rows, scale = 4, margin = 4) {
  const size = (rows.length + 2 * margin) * scale;
  canvas.width = size;
  canvas.height = size;
  const ctx = canvas.getContext("2d");
  ctx.fillStyle = "white";
  ctx.fillRect(0, 0, size, size);
  ctx.fillStyle = "black";
  rows.forEach((row, y) => {
    for (let x = 0; x < row.length; x++) {
      if (row[x] === "1") ctx.fillRect((x + margin) * scale, (y + margin) * scale, scale, scale);
    }
  });
}

export class DeviceUI {
  /**
   * @param {object} deps
   * @param {Document} deps.doc
   * @param {import("./device_link.js").DeviceLink} deps.link
   * @param {object} deps.hooks
   *   paired() after a successful pairing; legacy() to show the old login;
   *   scan(parse) resolving with the parsed QR; retry() to reconnect
   */
  constructor({ doc, link, hooks }) {
    this.doc = doc;
    this.link = link;
    this.hooks = hooks;
    this.pendingInvite = null;
    this.invite = null;
    this.expiry = null;
    this.self = "";
    this.$ = (id) => doc.getElementById(id);
    this.$("link-name").value = defaultName(doc.defaultView.navigator.userAgent);
    const on = (id, fn) => this.$(id).addEventListener("click", fn);
    on("btn-link-scan", () => this.scan());
    on("btn-link-code", () => {
      this.$("link-code-row").classList.remove("hidden");
      this.$("link-code").focus();
    });
    on("btn-link-code-go", () => this.submitCode());
    this.$("link-code").addEventListener("keydown", (event) => {
      if (event.key === "Enter") this.submitCode();
    });
    on("btn-link-legacy", () => hooks.legacy());
    on("btn-link-confirm", () => this.pair(() => link.pair(this.pendingInvite, this.name())));
    on("btn-link-cancel", () => { this.pendingInvite = null; hooks.retry(); });
    on("btn-link-again", () => this.show("connect"));
    on("btn-link-retry", () => hooks.retry());
    on("btn-device-add", () => this.addDevice());
    on("btn-device-refresh", () => this.loadDevices());
    on("btn-device-copy", () => this.copy());
    on("btn-device-cancel", () => this.cancelInvite());
  }

  name() {
    return this.$("link-name").value.trim() || defaultName("");
  }

  status(text) {
    this.$("link-status").textContent = text;
  }

  /** view: "connect", "confirm", "connected", "removed" or "hidden". */
  show(view, { legacy, message } = {}) {
    this.$("link-section").classList.toggle("hidden", view === "hidden");
    for (const name of ["connect", "confirm", "connected", "removed"]) {
      this.$("link-" + name).classList.toggle("hidden", name !== view);
    }
    this.$("devices-section").classList.toggle("hidden", view !== "connected");
    this.$("link-title").textContent =
      view === "removed" ? T.removedTitle : view === "connected" ? T.connectedTitle : T.connectTitle;
    if (legacy !== undefined) this.$("btn-link-legacy").classList.toggle("hidden", !legacy);
    this.$("btn-link-retry").classList.add("hidden");
    this.status(message ?? { connect: T.intro, connected: T.connected, removed: T.removed }[view] ?? "");
    if (view !== "connected") this.clearInvite();
  }

  confirm(invite) {
    this.pendingInvite = invite;
    this.show("confirm");
    let host = T.relays;
    if (!this.link.isStatic) host = this.link.location.host;
    else if (invite.url) host = new URL(invite.url).host;
    this.$("link-confirm-text").textContent = T.confirm(host);
  }

  badLink() {
    this.status(T.badLink);
  }

  connected() {
    this.status(T.connected);
    this.$("btn-link-retry").classList.add("hidden");
  }

  /** A lost connection keeps everything and offers to try again. */
  error(error) {
    this.status(describeError(error));
    if (error && (error.kind === "network" || error.kind === "unauthorized" ||
        error.kind === "rate_limited" || !error.kind)) {
      this.$("btn-link-retry").classList.remove("hidden");
    }
  }

  async pair(work) {
    this.status(T.connecting);
    try {
      await work();
    } catch (error) {
      this.status(describeError(error));
      return;
    }
    this.pendingInvite = null;
    this.$("link-code").value = "";
    this.hooks.paired();
  }

  submitCode() {
    return this.pair(() => this.link.pairCode(this.$("link-code").value, this.name()));
  }

  async scan() {
    this.status(T.scanning);
    let invite;
    try {
      invite = await this.hooks.scan(parseInviteText);
    } catch (error) {
      this.status(error.message);
      return;
    }
    if (invite) await this.pair(() => this.link.pair(invite, this.name()));
  }

  async loadDevices() {
    let devices;
    try {
      this.self = (await this.link.identity())?.publicKey ?? "";
      devices = await this.link.devices();
    } catch (error) {
      this.error(error);
      return;
    }
    const list = this.$("devices-list");
    list.textContent = "";
    for (const device of devices) list.appendChild(this.deviceRow(device));
  }

  deviceRow(device) {
    const make = (tag, className, text) => {
      const node = this.doc.createElement(tag);
      node.className = className;
      if (text) node.textContent = text;
      return node;
    };
    const row = make("li", "device-row");
    const about = make("div", "device-about");
    about.appendChild(make("strong", "device-name",
      device.name + (device.pubkey === this.self ? " (" + T.thisDevice + ")" : "")));
    about.appendChild(make("span", "card-sub", device.last_seen_at
      ? T.lastUse(new Date(device.last_seen_at * 1000).toLocaleString("pt-BR"))
      : T.never));
    row.appendChild(about);
    const rename = make("button", "btn btn-tonal btn-sm", T.rename);
    rename.addEventListener("click", () => this.change(() => {
      const name = this.doc.defaultView.prompt(T.renameAsk, device.name);
      return name && name.trim() ? this.link.rename(device.pubkey, name.trim()) : null;
    }));
    const remove = make("button", "btn btn-danger-soft btn-sm", T.remove);
    remove.addEventListener("click", () => this.change(async () => {
      if (!this.doc.defaultView.confirm(T.removeAsk(device.name))) return;
      await this.link.remove(device.pubkey);
      if (device.pubkey === this.self) this.link._revoked();
    }));
    row.appendChild(rename);
    row.appendChild(remove);
    return row;
  }

  async change(work) {
    try {
      await work();
    } catch (error) {
      this.error(error);
      return;
    }
    if (await this.link.identity()) await this.loadDevices();
  }

  async addDevice() {
    const win = this.doc.defaultView;
    this.clearInvite();
    try {
      this.invite = await this.link.invite(Number(this.$("device-ttl").value),
        win.location.origin + win.location.pathname);
    } catch (error) {
      this.error(error);
      return;
    }
    drawQR(this.$("device-qr"), this.invite.rows);
    this.$("device-code").textContent = formatCode(this.invite.code);
    this.$("device-expiry").textContent =
      T.validUntil(new Date(this.invite.expiresAt * 1000).toLocaleString("pt-BR"));
    this.$("device-link").value = this.invite.link;
    this.$("device-invite").classList.remove("hidden");
    this.expiry = win.setTimeout(() => {
      this.clearInvite();
      this.status(T.expired);
    }, Math.max(0, this.invite.expiresAt * 1000 - Date.now()));
  }

  async copy() {
    this.$("device-link").select();
    try {
      await this.doc.defaultView.navigator.clipboard.writeText(this.$("device-link").value);
      this.status(T.copied);
    } catch {
      // The link stays selected for copying by hand.
    }
  }

  async cancelInvite() {
    const code = this.invite?.code;
    this.clearInvite();
    if (!code) return;
    try {
      await this.link.cancelInvite(code);
    } catch (error) {
      this.error(error);
    }
  }

  clearInvite() {
    this.doc.defaultView.clearTimeout(this.expiry);
    this.expiry = null;
    this.invite = null;
    this.$("device-invite").classList.add("hidden");
    this.$("device-link").value = "";
    this.$("device-code").textContent = "";
  }
}
