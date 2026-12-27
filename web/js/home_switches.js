/**
 * home_switches.js — client for the daemon's /api/home/switches.
 *
 * Keeps the switches' state and the credential that reaches them; the markup
 * is app.js's job, driven by onChange.
 *
 * On the GitHub Pages launcher the page is cross-site to the tunnel, so the
 * session cookie never travels and the one-time discovery token dies within
 * two minutes, or as soon as a service is opened. The client therefore trades
 * the token for a switches-only key, held in memory and dropped on stop().
 */

export const SWITCHES_PATH = "/api/home/switches";
export const SWITCHES_KEY_PATH = "/api/home/switches/key";
export const SWITCHES_PAIRING_PATH = "/api/home/switches/pairing";
export const SWITCHES_DEVICES_PATH = "/api/home/switches/devices";
export const SWITCHES_TITLE_PATH = "/api/home/switches/title";
export const SWITCHES_VIEW_KEY = "dl_conn_switches_view";
export const SWITCHES_POLL_MS = 5000;
/** Faster while the network is open or a device is still being configured. */
export const PAIRING_POLL_MS = 2000;

/** Minimum gap between requests for a fresh token through Nostr. */
const ACCESS_RETRY_MS = 60000;
/** A daemon without this API is given up on after this many failures. */
const MAX_FIRST_FAILURES = 3;

const ERRORS = {
  401: "Acesso expirado. Pedindo um novo ao host…",
  404: "Este interruptor não existe mais no zigbee2mqtt.",
  409: "Desligar este interruptor exige confirmação.",
  429: "Muitos comandos seguidos. Aguarde um instante.",
  503: "O zigbee2mqtt está desconectado.",
  504: "O interruptor não respondeu. Ele pode estar sem energia ou fora de alcance.",
};
const GENERIC_ERROR = "Não foi possível falar com o host.";

// The same status codes mean other things while adding a device.
const PAIRING_ERRORS = {
  ...ERRORS,
  404: "O host não permite adicionar dispositivos.",
  502: "O zigbee2mqtt recusou o pedido.",
  504: "O zigbee2mqtt não respondeu.",
};
const NAME_ERRORS = {
  ...PAIRING_ERRORS,
  400: "Nome inválido: use de 1 a 64 caracteres, sem / + #.",
  404: "Este dispositivo saiu da lista. Procure novamente.",
  409: "Nome já em uso, ou o dispositivo ainda não pode ser renomeado.",
};

const TITLE_ERRORS = {
  ...ERRORS,
  400: "Título inválido: use de 1 a 64 caracteres.",
  500: "O host não conseguiu salvar o título.",
  503: "O host não consegue salvar títulos.",
};

export const parseSwitchesView = (value) => (value === "grid" ? "grid" : "list");

/** The saved layout; storage may be missing or refuse access. */
export function loadSwitchesView(storage) {
  try {
    return parseSwitchesView((storage || globalThis.localStorage).getItem(SWITCHES_VIEW_KEY));
  } catch (_) {
    return "list";
  }
}

export function saveSwitchesView(value, storage) {
  try {
    (storage || globalThis.localStorage).setItem(SWITCHES_VIEW_KEY, parseSwitchesView(value));
  } catch (_) {
    // The choice then lasts for this page only.
  }
}

/** An older daemon sends no defaultName and cannot store titles. */
export const canEditTitle = (s) => typeof s.defaultName === "string";
export const hasCustomTitle = (s) => canEditTitle(s) && s.name !== s.defaultName;

/** The daemon's order: by shown name, ignoring case. */
export function sortSwitches(switches) {
  const key = (s) => String(s.name).toLowerCase();
  return [...switches].sort((a, b) => (key(a) < key(b) ? -1 : key(a) > key(b) ? 1 : 0));
}

/**
 * Keep the rows already on screen where they are and append new ones. Used
 * while a title is being edited: moving a DOM node blurs what is inside it.
 */
export function holdOrder(shownIds, switches) {
  const byId = new Map(switches.map((s) => [s.id, s]));
  const kept = shownIds.filter((id) => byId.has(id)).map((id) => byId.get(id));
  const shown = new Set(shownIds);
  return kept.concat(switches.filter((s) => !shown.has(s.id)));
}

export const isFinished = (d) => d.status === "ready" || d.status === "failed";

/** Only a device that joined unnamed may be named here, once configured. */
export const canName = (d) => d.renamable === true && isFinished(d);

export const showPairingPanel = (pairing) =>
  Boolean(pairing) && (pairing.active || pairing.devices.length > 0);

export function pairingPollMs(pairing) {
  const busy = pairing && (pairing.active || !pairing.devices.every(isFinished));
  return busy ? PAIRING_POLL_MS : SWITCHES_POLL_MS;
}

export function countdownText(seconds) {
  return "Rede aberta por mais " + Math.floor(seconds / 60) + ":" + String(seconds % 60).padStart(2, "0");
}

export function deviceStatusText(d) {
  const status = {
    joined: "Encontrado",
    interviewing: "Configurando…",
    ready: "Pronto",
    failed: "Falhou. Aproxime o dispositivo e tente parear de novo.",
  }[d.status] || "";
  return d.renamable ? status : status + " · Já existia e manteve o nome.";
}

export function deviceSwitchText(d) {
  if (d.status !== "ready") return "";
  if (d.switches === 1) return "1 interruptor neste cartão.";
  if (d.switches > 1) return d.switches + " interruptores neste cartão.";
  return d.supported
    ? "Não é um interruptor, então não aparece neste cartão."
    : "Sem suporte no zigbee2mqtt, então não aparece neste cartão.";
}

export class HomeSwitches {
  /**
   * @param {object} deps
   * @param {(path: string) => string} deps.endpoint resolves a daemon path
   * @param {() => string|null} deps.getToken current one-time token, if any
   * @param {() => void} deps.requestAccess asks the host for a new token
   * @param {(view: object) => void} deps.onChange renders the current state
   * @param {typeof fetch} [deps.fetchImpl] injected in tests
   */
  constructor({ endpoint, getToken, requestAccess, onChange, fetchImpl }) {
    this.endpoint = endpoint;
    this.getToken = getToken;
    this.requestAccess = requestAccess;
    this.onChange = onChange;
    this.fetchImpl = fetchImpl || ((...args) => fetch(...args));
    this.timer = null;
    this.ticker = null; // local countdown between polls
    this.interval = 0;
    this.accessAskedAt = -Infinity;
    // Bumped whenever a response already in flight stops being trustworthy:
    // a poll sent before a command must not paint the old state over it.
    this.epoch = 0;
    this._clear();
  }

  _clear() {
    this.key = null;
    this.loaded = false;
    this.connected = false;
    this.switches = [];
    this.pending = new Map(); // id → requested state
    this.error = "";
    this.failures = 0;
    this.inFlight = false;
    this.pairing = null; // null: the daemon cannot add devices
    this.pairingBusy = false;
    this.pairingError = "";
    this.naming = new Set(); // ieee
    this.nameErrors = new Map(); // ieee → message
    this.editing = null; // id whose title editor is open
    this.titleBusy = new Set(); // id
    this.titleErrors = new Map(); // id → message
  }

  _emit() {
    this.onChange({
      visible: this.loaded,
      connected: this.connected,
      switches: this.switches,
      pending: this.pending,
      error: this.error,
      pairing: this.pairing,
      pairingBusy: this.pairingBusy,
      pairingError: this.pairingError,
      naming: this.naming,
      nameErrors: this.nameErrors,
      editing: this.editing,
      titleBusy: this.titleBusy,
      titleErrors: this.titleErrors,
    });
  }

  /** Begin (or resume) polling. Safe to call on every discovery reply. */
  start() {
    this.failures = 0;
    this._schedule();
    return this.refresh();
  }

  /** Pause polling but keep the state and the key, e.g. for a hidden tab. */
  pause() {
    if (this.timer) clearInterval(this.timer);
    this.timer = null;
    this._syncTicker();
  }

  resume() {
    if (this.timer || !this.loaded) return;
    this._schedule();
    this.refresh();
  }

  /** Forget everything, including the key: lock, wipe, identity change. */
  stop() {
    this.pause();
    this.epoch++;
    this._clear();
    this._emit();
  }

  _schedule() {
    this.pause();
    this.interval = pairingPollMs(this.pairing);
    this.timer = setInterval(() => this.refresh(), this.interval);
    this._syncTicker();
  }

  /** The countdown runs only while polling and the network is open. */
  _syncTicker() {
    const run = Boolean(this.timer && this.pairing && this.pairing.active);
    if (run && !this.ticker) {
      this.ticker = setInterval(() => this._tick(), 1000);
    } else if (!run && this.ticker) {
      clearInterval(this.ticker);
      this.ticker = null;
    }
  }

  _tick() {
    if (!this.pairing || this.pairing.secondsLeft <= 0) return;
    this.pairing = { ...this.pairing, secondsLeft: this.pairing.secondsLeft - 1 };
    this._emit();
  }

  _applyPairing(p) {
    this.pairing = p && Array.isArray(p.devices) ? p : null;
    if (this.timer && this.interval !== pairingPollMs(this.pairing)) this._schedule();
    else this._syncTicker();
  }

  async _obtainKey() {
    const token = this.getToken();
    if (!token) return;
    const pending = this.pending; // replaced by stop()
    const r = await this.fetchImpl(this.endpoint(SWITCHES_KEY_PATH), {
      method: "POST",
      headers: { Authorization: "Bearer " + token },
    });
    if (!r.ok) return;
    const { key } = await r.json();
    // stop() may have run meanwhile; a locked page must not regain a key.
    if (this.pending === pending) this.key = key;
  }

  async _request(path, init = {}) {
    const send = () => {
      const headers = Object.assign({}, init.headers);
      if (this.key) headers.Authorization = "Bearer " + this.key;
      return this.fetchImpl(this.endpoint(path), Object.assign({}, init, { headers }));
    };
    const hadKey = Boolean(this.key);
    if (!hadKey) await this._obtainKey();
    let r = await send();
    if (r.status === 401 && hadKey) {
      this.key = null;
      await this._obtainKey();
      if (this.key) r = await send();
    }
    if (r.status === 401 && Date.now() - this.accessAskedAt >= ACCESS_RETRY_MS) {
      this.accessAskedAt = Date.now();
      this.requestAccess();
    }
    return r;
  }

  async refresh() {
    if (this.inFlight || this.pending.size) return;
    this.inFlight = true;
    const epoch = this.epoch;
    try {
      const r = await this._request(SWITCHES_PATH);
      if (this.epoch !== epoch) return;
      if (r.status === 404) {
        // Not configured on this host.
        this.pause();
        this.loaded = false;
        this.editing = null;
      } else if (r.ok) {
        const data = await r.json();
        if (this.epoch !== epoch) return;
        this.loaded = true;
        this.connected = data.connected === true;
        this.switches = Array.isArray(data.switches) ? data.switches : [];
        if (!this.switches.some((s) => s.id === this.editing)) this.editing = null;
        this.error = this.connected ? "" : ERRORS[503];
        this._applyPairing(data.pairing);
      } else {
        this.connected = false;
        this.error = ERRORS[r.status] || GENERIC_ERROR;
      }
    } catch (_) {
      if (this.epoch !== epoch) return;
      this.connected = false;
      this.error = GENERIC_ERROR;
      if (!this.loaded && ++this.failures >= MAX_FIRST_FAILURES) this.pause();
    } finally {
      this.inFlight = false;
    }
    this._emit();
  }

  /**
   * Turn a switch on or off. Resolves once the device confirmed or failed;
   * a failure leaves the last known state in place and sets the error.
   */
  async set(id, on, confirmed = false) {
    if (this.pending.has(id)) return;
    this.pending.set(id, on);
    this.epoch++;
    this.error = "";
    this._emit();
    const pending = this.pending;
    try {
      const r = await this._request(SWITCHES_PATH, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ id, on, confirm: confirmed }),
      });
      if (this.pending !== pending) return; // stopped meanwhile
      if (r.ok) {
        const updated = await r.json();
        this.switches = this.switches.map((s) => (s.id === id ? updated : s));
      } else {
        this.error = ERRORS[r.status] || GENERIC_ERROR;
      }
    } catch (_) {
      if (this.pending === pending) this.error = GENERIC_ERROR;
    } finally {
      pending.delete(id);
    }
    if (this.pending !== pending) return;
    this.epoch++;
    this._emit();
  }
  /** Open one title editor, closing any other. */
  openEditor(id) {
    this.editing = id;
    this.titleErrors.delete(id);
    this._emit();
  }

  closeEditor() {
    if (this.editing === null) return;
    this.titleErrors.delete(this.editing);
    this.editing = null;
    this._emit();
  }

  /** Set the title shown for a switch; an empty one restores the default. */
  async setTitle(id, title) {
    if (this.titleBusy.has(id)) return false;
    this.titleBusy.add(id);
    this.titleErrors.delete(id);
    this.epoch++;
    this._emit();
    const result = await this._command(SWITCHES_TITLE_PATH, { id, title: title.trim() }, TITLE_ERRORS);
    if (!result) return false;
    this.titleBusy.delete(id);
    this.epoch++;
    if (result.data) {
      // Only the names: the reply's on/off may be older than what is shown.
      const { name, defaultName } = result.data;
      this.switches = sortSwitches(this.switches.map((s) => (s.id === id ? { ...s, name, defaultName } : s)));
    } else {
      this.titleErrors.set(id, result.error);
    }
    this._emit();
    return Boolean(result.data);
  }

  /**
   * POST a command. Resolves to null if stop() ran meanwhile,
   * otherwise to {data} or {error}.
   */
  async _command(path, body, errors) {
    const generation = this.pending; // replaced by stop()
    let result;
    try {
      const r = await this._request(path, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(body),
      });
      result = r.ok ? { data: await r.json() } : { error: errors[r.status] || GENERIC_ERROR };
    } catch (_) {
      result = { error: GENERIC_ERROR };
    }
    return this.pending === generation ? result : null;
  }

  /** Open the Zigbee network to new devices, or close it. */
  async setPairing(active) {
    if (this.pairingBusy) return false;
    this.pairingBusy = true;
    this.pairingError = "";
    if (active) this.nameErrors = new Map();
    this.epoch++;
    this._emit();
    const result = await this._command(SWITCHES_PAIRING_PATH, { active }, PAIRING_ERRORS);
    if (!result) return false;
    this.pairingBusy = false;
    this.epoch++;
    if (result.data) this._applyPairing(result.data);
    else this.pairingError = result.error;
    this._emit();
    return Boolean(result.data);
  }

  /** Name a newly added device. */
  async nameDevice(ieee, name) {
    if (this.naming.has(ieee)) return false;
    this.naming.add(ieee);
    this.nameErrors.delete(ieee);
    this.epoch++;
    this._emit();
    const result = await this._command(SWITCHES_DEVICES_PATH, { ieee, name: name.trim() }, NAME_ERRORS);
    if (!result) return false;
    this.naming.delete(ieee);
    this.epoch++;
    if (result.data) this._applyPairing(result.data);
    else this.nameErrors.set(ieee, result.error);
    this._emit();
    if (result.data) this.refresh(); // the switch list carries the new name
    return Boolean(result.data);
  }
}
