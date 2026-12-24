/* passkey.js — the passkey step after the Nostr login.
 *
 * Runs only on the page the daemon serves at /auth/passkey/ (see
 * internal/passkey/handler.go), on the tunnel's own origin, because a passkey
 * is bound to that hostname. Not related to webauthn_manager.js, which
 * unlocks the local vault on the launcher and proves nothing to the daemon.
 *
 * Two modes: verifying (the default, returns to ?next=) and registering
 * (#enroll=<code>, from the link `dl_conn passkey enroll` prints).
 */

import { sanitizeNext } from "./return_to.js";

export const PASSKEY_STRINGS = {
  title: "Confirme com a passkey",
  intro: "Use a biometria ou o PIN deste aparelho para continuar.",
  verify: "Usar passkey",
  useRecovery: "Usar código de recuperação",
  recoveryLabel: "Código de recuperação",
  recoverySubmit: "Entrar com o código",
  enrollTitle: "Cadastrar passkey",
  enrollIntro: "Este aparelho passará a confirmar seus acessos.",
  enroll: "Cadastrar neste aparelho",
  enrolled: "Passkey cadastrada.",
  recoveryIntro: "Guarde estes códigos fora deste aparelho. Cada um vale uma vez e eles não serão mostrados de novo.",
  open: "Abrir o dl_conn",
  waiting: "Aguardando confirmação…",
  unsupported: "Este navegador não tem suporte a passkeys.",
  errors: {
    no_passkey: "Esta chave ainda não tem passkey. No host, rode: dl_conn passkey enroll --npub <npub>",
    invalid_code: "Link inválido ou expirado. Gere outro no host.",
    expired: "O tempo acabou. Tente de novo.",
    rejected: "Não foi possível confirmar. Tente de novo.",
    cancelled: "Confirmação cancelada. Tente de novo.",
    already: "Este aparelho já está cadastrado.",
    generic: "Algo deu errado. Tente de novo.",
  },
};

export function fromBase64Url(text) {
  const bin = atob(text.replace(/-/g, "+").replace(/_/g, "/"));
  return Uint8Array.from(bin, (c) => c.charCodeAt(0));
}

export function toBase64Url(buffer) {
  let bin = "";
  for (const b of new Uint8Array(buffer)) bin += String.fromCharCode(b);
  return btoa(bin).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

const decodeIds = (list) => (list || []).map((c) => ({ ...c, id: fromBase64Url(c.id) }));

/** Server JSON → navigator.credentials.get() options. */
export function decodeRequest(publicKey) {
  return {
    ...publicKey,
    challenge: fromBase64Url(publicKey.challenge),
    allowCredentials: decodeIds(publicKey.allowCredentials),
  };
}

/** Server JSON → navigator.credentials.create() options. */
export function decodeCreation(publicKey) {
  return {
    ...publicKey,
    challenge: fromBase64Url(publicKey.challenge),
    user: { ...publicKey.user, id: fromBase64Url(publicKey.user.id) },
    excludeCredentials: decodeIds(publicKey.excludeCredentials),
  };
}

/** PublicKeyCredential → the JSON the daemon parses, for both ceremonies. */
export function encodeCredential(cred) {
  const response = {};
  for (const key of ["clientDataJSON", "attestationObject", "authenticatorData", "signature", "userHandle"]) {
    if (cred.response[key]) response[key] = toBase64Url(cred.response[key]);
  }
  if (typeof cred.response.getTransports === "function") response.transports = cred.response.getTransports();
  return {
    id: cred.id,
    rawId: toBase64Url(cred.rawId),
    type: cred.type,
    authenticatorAttachment: cred.authenticatorAttachment || undefined,
    clientExtensionResults: cred.getClientExtensionResults ? cred.getClientExtensionResults() : {},
    response,
  };
}

/** The enrollment code in a location hash, or null. */
export function enrollCode(hash) {
  const m = /^#enroll=([A-Za-z0-9_-]+)$/.exec(hash || "");
  return m ? m[1] : null;
}

/** POST to the passkey API. Resolves to the body; rejects with Error(code). */
export async function api(action, body, fetchFn = fetch) {
  let res;
  let data = {};
  try {
    res = await fetchFn("/auth/passkey/" + action, {
      method: "POST",
      credentials: "same-origin",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body || {}),
    });
    data = await res.json();
  } catch {
    if (!res || res.ok) throw new Error("generic");
  }
  if (!res.ok) throw new Error(data.error || "generic");
  return data;
}

/** User-facing text for a failure from api() or navigator.credentials. */
export function errorText(err, strings = PASSKEY_STRINGS) {
  if (err && err.name === "NotAllowedError") return strings.errors.cancelled;
  if (err && err.name === "InvalidStateError") return strings.errors.already;
  const code = err && err.message;
  return Object.hasOwn(strings.errors, code) ? strings.errors[code] : strings.errors.generic;
}

export async function verify(fetchFn = fetch, credentials = navigator.credentials) {
  const options = await api("login/begin", {}, fetchFn);
  const cred = await credentials.get({ publicKey: decodeRequest(options.publicKey) });
  await api("login/finish", encodeCredential(cred), fetchFn);
}

export async function register(code, fetchFn = fetch, credentials = navigator.credentials) {
  const options = await api("register/begin", { code }, fetchFn);
  const cred = await credentials.create({ publicKey: decodeCreation(options.publicKey) });
  const done = await api("register/finish", { code, credential: encodeCredential(cred) }, fetchFn);
  return done.recoveryCodes || [];
}

function el(tag, className, text) {
  const node = document.createElement(tag);
  if (className) node.className = className;
  if (text) node.textContent = text;
  return node;
}

function start(root) {
  const S = PASSKEY_STRINGS;
  const next = sanitizeNext(new URLSearchParams(location.search).get("next") || "") || "/";
  const code = enrollCode(location.hash);
  const card = el("div", "card passkey-card");
  const title = el("h1", "passkey-title", code ? S.enrollTitle : S.title);
  const intro = el("p", "card-sub", code ? S.enrollIntro : S.intro);
  const actions = el("div", "btn-stack");
  const status = el("p", "card-sub");
  status.setAttribute("role", "status");
  card.append(title, intro, actions, status);
  root.replaceChildren(card);

  // Inside the launcher's frame, tell the launcher the route being opened
  // and, with no session, let it fetch a fresh one (see embed_view.js).
  const embedOrigin = document.querySelector('meta[name="dl-conn-embed-origin"]').content;
  const framed = window.parent !== window;
  const post = (type) => {
    if (framed && embedOrigin) window.parent.postMessage({ type, path: next }, embedOrigin);
  };

  const run = async (task) => {
    const buttons = [...actions.querySelectorAll("button")];
    buttons.forEach((b) => { b.disabled = true; });
    status.textContent = S.waiting;
    try {
      await task();
      status.textContent = "";
    } catch (err) {
      if (err && err.message === "no_session") {
        if (framed) post("dl_conn:auth-required");
        else location.replace("/?next=" + encodeURIComponent(next));
        return;
      }
      status.textContent = errorText(err);
    } finally {
      buttons.forEach((b) => { b.disabled = false; });
    }
  };
  const button = (label, className, onClick) => {
    const b = el("button", "btn btn-full " + className, label);
    b.type = "button";
    b.addEventListener("click", onClick);
    return b;
  };

  if (!window.PublicKeyCredential) {
    status.textContent = S.unsupported;
    if (code) return;
  }
  if (code) {
    actions.append(button(S.enroll, "btn-primary", () => run(async () => {
      const codes = await register(code);
      history.replaceState(null, "", location.pathname);
      title.textContent = S.enrolled;
      intro.textContent = codes.length ? S.recoveryIntro : "";
      const open = el("a", "btn btn-full btn-primary", S.open);
      open.href = "/";
      actions.replaceChildren(open);
      if (codes.length) actions.prepend(el("pre", "passkey-codes", codes.join("\n")));
    })));
    return;
  }

  post("dl_conn:nav");
  const leave = () => location.replace(next);
  actions.append(
    button(S.verify, "btn-primary", () => run(async () => { await verify(); leave(); })),
    button(S.useRecovery, "btn-ghost", (event) => {
      event.currentTarget.remove();
      const label = el("label", "field");
      const input = el("input", "nsid-input");
      input.autocomplete = "off";
      input.spellcheck = false;
      label.append(el("span", "field-label", S.recoveryLabel), input);
      actions.append(label, button(S.recoverySubmit, "btn-tonal",
        () => run(async () => { await api("recover", { code: input.value }); leave(); })));
      input.focus();
    }),
  );
}

if (typeof document !== "undefined") {
  const root = document.getElementById("passkey");
  if (root) start(root);
}
