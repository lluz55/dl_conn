/**
 * api_client.js — the SPA's half of dl_conn's HTTP auth surface.
 *
 * Two things live here, both of them about *how* a credential travels rather
 * than about what it authorizes:
 *
 *  1. Token redemption. A one-time token used to be handed to the daemon in a
 *     query string, which put it in the browser's history, in cloudflared's
 *     and the backend's access logs, and in the Referer of whatever the
 *     landing page loaded. The daemon still accepts that form (with a Sunset
 *     header) but the SPA's own redemption path does neither: it submits a
 *     hidden <form method="POST"> whose body carries the token, and the
 *     daemon answers 303 to the destination — a top-level navigation, so
 *     the Set-Cookie on that response lands in a first-party context and
 *     travels with the redirect to the service. That first-party property
 *     is the whole reason this is a form submission and not a fetch():
 *     modern Chrome blocks the cross-origin Set-Cookie from a fetch() when
 *     the SPA is hosted on a different origin than the tunnel (e.g. GitHub
 *     Pages), which is what made a click on a service card bounce the user
 *     back to the login page after a successful login. The URL the browser
 *     ends up on still carries no credential at all.
 *
 *  2. Step-up proofs. Endpoints the operator marks as sensitive want a
 *     short-lived proof in addition to the session (see
 *     docs/okf/concepts/security.md). The proof lives in memory only — it is
 *     bound to one session and dies with it, so persisting it would only
 *     widen the window it is meant to narrow.
 *
 * Neither helper throws: every failure resolves to a value the caller can
 * degrade from, because both run on the path that opens a service and a
 * thrown error there is a dead end for the user.
 */

/** Daemon path that mints a step-up proof for the current session. */
export const STEP_UP_PATH = "/api/auth/stepup";

/** Request header carrying a step-up proof. */
export const STEP_UP_HEADER = "X-Dl-Conn-StepUp";

/** How long a proof is treated as usable client-side.
 *
 *  Matches the daemon's 5-minute window, minus a margin: sending a proof the
 *  server considers expired produces a 401 that looks like a broken feature,
 *  while a client that refreshes slightly early costs one extra round trip. */
export const STEP_UP_TTL_MS = 4 * 60 * 1000;

/**
 * Destination for a service, with no credential in it.
 *
 * The token is not part of this URL by design. Once it has been redeemed, the
 * session cookie is what authorizes the request, and a link that can be
 * bookmarked, shared, middle-clicked or opened in a new tab should not be
 * carrying a one-time secret that the recipient cannot use anyway.
 */
export function serviceHref(tunnelURL, redirectPath) {
  if (!tunnelURL) return redirectPath || "/";
  return tunnelURL.replace(/\/+$/, "") + (redirectPath || "/");
}

/**
 * Drops the new tab's handle back to this page.
 *
 * `window.open` is called without `noopener` so the window stays in the
 * name map and the form submission can reach it (see redeemToken), which
 * would otherwise leave the service page with a live `window.opener` into
 * the SPA — a cross-origin page can still *navigate* its opener even when
 * it cannot read it, so that is a real handle and not a formality.
 * `opener` is a cross-origin-writable attribute, so assigning null severs
 * the link in both directions. Best effort by design: a browser that
 * refuses the write is not a reason to skip the redemption.
 */
function severOpener(win) {
  try {
    win.opener = null;
  } catch {
    /* the browser refused the write; the navigation still has to happen */
  }
}

/**
 * Redeem a one-time token by submitting a hidden <form method="POST"> to
 * /auth, so the token never appears in a URL and the Set-Cookie on the
 * response lands in a first-party context.
 *
 * The form is submitted programmatically: that is a top-level navigation,
 * the same way a clicked link is, so the browser navigates this tab (or the
 * new tab named by `target`) to the daemon, the response carries a
 * Set-Cookie that establishes the session, and a 303 follows to the
 * destination. The token stays in the form body — not in the action URL —
 * so it never reaches browser history, cloudflared's access log, or the
 * Referer of whatever the landing page loads.
 *
 * A fetch() with `mode: "no-cors"` was the previous shape of this helper,
 * and it works when the SPA and the tunnel live on the same origin (the
 * daemon-served copy of the SPA). It breaks when they don't, because
 * modern Chrome blocks the cross-origin Set-Cookie from a fetch(): the
 * fetch() is a sub-resource request, the response lands in the third-party
 * cookie bucket, and the next navigation to the service has no session —
 * the symptom was a click on a service card bouncing back to the login
 * page right after a successful login. The form submission is a real
 * navigation, so the destination origin becomes first-party for cookie
 * purposes and the Set-Cookie sticks.
 *
 * When a new tab is requested (target === "_blank"), the new window is
 * pre-opened via `window.open` before the form is submitted, and the form
 * targets the opened window by name. Two reasons this is more reliable
 * than just `form.target = "_blank"` + `form.submit()`:
 *  1. `window.open` inside the click that triggered the redemption is the
 *     canonical user-gesture-bound popup opener; a bare `form.submit()`
 *     with `target="_blank"` is not always recognized as user-initiated
 *     and the popup blocker may leave the new tab at about:blank.
 *  2. Naming the window guarantees the form's navigation lands on the
 *     window `window.open` already opened, instead of spawning a second
 *     one.
 *
 * The pre-open MUST NOT ask for `noopener`/`noreferrer`, even though the
 * opened window ends up on the tunnel's origin. Chromium does not put a
 * window opened with `noopener` into the browsing-context name map, so the
 * form's `target` resolves to nothing; a form submission naming a window
 * that does not exist is a new-window navigation, the popup blocker drops
 * it, and the redemption silently never happens — the user gets a blank
 * about:blank tab, no Set-Cookie, and no service. Measured: Chromium 152
 * drops the POST entirely while Firefox 155 performs it, so the failure is
 * silent and browser-specific. The isolation `noopener` was meant to
 * provide is restored explicitly by severing `opener` on the returned
 * proxy (see severOpener) — that leaves the service page no handle back to
 * the SPA, which is what the feature was actually for.
 *
 * The form is positioned off-screen rather than display:none: browsers
 * refuse to submit a form whose computed display is none in some paths
 * (even with target="_blank"), and the form's inputs are all hidden
 * anyway, so no flicker is visible to the user either way.
 *
 * @param {string} tunnelURL   tunnel origin (e.g. "https://x.trycloudflare.com")
 * @param {string} token        one-time token to redeem
 * @param {string} redirectPath same-origin destination (e.g. "/hass/")
 * @param {string} [target]     "_blank" opens a new tab; anything else
 *                              (or omitted) navigates the current tab.
 * @returns {boolean} true when the form was submitted; false when no token
 *   or no tunnelURL was supplied, so a caller can early-out without
 *   triggering a navigation that has nothing to do.
 */
export function redeemToken(tunnelURL, token, redirectPath, target) {
  if (!tunnelURL || !token) return false;

  // Pre-open the window when a new tab is requested, so the form
  // submission has a target window whose user-gesture context is
  // already established (see the function comment for why this is needed).
  // A unique name makes the form's submission target exactly this window
  // instead of opening a sibling one.
  let targetName = target || "";
  if (target === "_blank") {
    targetName = "dl_conn_" + Date.now() + "_" + Math.random().toString(36).slice(2);
    const opened = window.open("", targetName);
    if (!opened) {
      // The popup blocker refused the window, so there is nothing for the
      // form to target and the submission would be dropped for the same
      // reason as above. Redeem in the current tab instead: leaving the
      // click with no visible effect is the one outcome the user cannot
      // act on.
      return redeemToken(tunnelURL, token, redirectPath);
    }
    severOpener(opened);
  }

  const form = document.createElement("form");
  form.method = "POST";
  form.action = tunnelURL.replace(/\/+$/, "") + "/auth";
  form.style.position = "absolute";
  form.style.left = "-9999px";
  form.style.top = "0";
  form.target = targetName;

  const tokenInput = document.createElement("input");
  tokenInput.type = "hidden";
  tokenInput.name = "token";
  tokenInput.value = token;
  form.appendChild(tokenInput);

  if (redirectPath) {
    const redirectInput = document.createElement("input");
    redirectInput.type = "hidden";
    redirectInput.name = "redirect";
    redirectInput.value = redirectPath;
    form.appendChild(redirectInput);
  }

  document.body.appendChild(form);
  // form.submit() initiates the navigation synchronously; the form is
  // left in place for the brief lifetime of the navigation, and the
  // browser discards the document on unload.
  form.submit();
  return true;
}

/**
 * Redeem the token by submitting the form, opening the service in a new
 * tab (when `target === "_blank"`) or in the current tab (default).
 *
 * The form submission is itself the navigation, so the caller does not
 * need to follow up with window.open / window.location.assign — the
 * browser navigates to /auth, the daemon answers 303 to the destination,
 * and the browser follows the redirect. `redirectPath` is for the daemon
 * only; it never reaches the URL the browser ends up on.
 *
 * Kept as a separate function for symmetry with the old fetch-based
 * redeemAndOpen — it exists so callers that want a new tab can write
 * `redeemAndOpen(tunnel, token, "/hass/", "_blank")` and callers that
 * want the same tab can write `redeemAndOpen(tunnel, token, "/hass/")`,
 * without having to know that the implementation is a form submit.
 */
export function redeemAndOpen(tunnelURL, token, redirectPath, target) {
  return redeemToken(tunnelURL, token, redirectPath, target);
}

/**
 * In-memory holder for the current step-up proof.
 *
 * A module-level singleton rather than a field on SessionManager: the proof is
 * a per-request credential, not session state, and it must never reach
 * localStorage — unlike the vault key, there is nothing here worth surviving a
 * reload, and something worth surviving a reload is something worth stealing.
 */
let stepUpValue = null;
let stepUpExpiresAt = 0;

/** Returns the proof to attach to a sensitive request, or null. */
export function getStepUpHeader() {
  if (!stepUpValue) return null;
  if (Date.now() >= stepUpExpiresAt) {
    stepUpValue = null;
    return null;
  }
  return { [STEP_UP_HEADER]: stepUpValue };
}

/** Forgets the proof — on lock, on logout, on identity change. */
export function clearStepUp() {
  stepUpValue = null;
  stepUpExpiresAt = 0;
}

/**
 * Fetches a fresh proof from the daemon and remembers it until it is close to
 * expiring.
 *
 * @param {string} tunnelURL tunnel origin
 * @param {typeof fetch} [fetchImpl] injected in tests
 * @returns {Promise<string|null>} the proof, or null when the endpoint is not
 *   enabled, refused, or unreachable — all of which mean "send no proof", and
 *   the daemon then answers exactly as it did before step-up existed.
 */
export async function requestStepUp(tunnelURL, fetchImpl) {
  if (!tunnelURL) return null;
  const doFetch = fetchImpl || fetch;
  try {
    const response = await doFetch(
      tunnelURL.replace(/\/+$/, "") + STEP_UP_PATH,
      { method: "POST", mode: "no-cors", credentials: "include" }
    );
    if (!response || response.status === 404) return null;
    const payload = await response.json();
    if (!payload || !payload.value) return null;
    stepUpValue = payload.value;
    const ttl = Number(payload.ttlSec) > 0 ? Number(payload.ttlSec) : STEP_UP_TTL_MS / 1000;
    stepUpExpiresAt = Date.now() + ttl * 1000 - STEP_UP_MARGIN_MS;
    return stepUpValue;
  } catch {
    return null;
  }
}

/** Safety margin subtracted from the server's TTL when caching the proof. */
const STEP_UP_MARGIN_MS = 30 * 1000;

/**
 * Opens an empty tab inside the click that asked for it, for a form to target
 * later. Returns its name, or "" (this tab) when the popup blocker refuses.
 */
export function preopenTab() {
  const name = "dl_conn_" + Date.now() + "_" + Math.random().toString(36).slice(2);
  const opened = window.open("", name);
  if (!opened) return "";
  severOpener(opened);
  return name;
}

/**
 * Navigates target through /auth with a paired device's session ticket: a form
 * POST, so the ticket is in no URL and the cookie lands first-party.
 */
export function submitTicket(authUrl, ticket, next, target) {
  const form = document.createElement("form");
  form.method = "POST";
  form.action = authUrl;
  form.target = target || "";
  form.hidden = true;
  for (const [name, value] of Object.entries({ ticket, next })) {
    const input = document.createElement("input");
    input.type = "hidden";
    input.name = name;
    input.value = value;
    form.appendChild(input);
  }
  document.body.appendChild(form);
  form.submit();
}
