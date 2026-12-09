/* frame_bridge.js — the framed app's half of embedding.
 *
 * Not part of the SPA. The daemon injects this file as the first element of
 * <head> in every proxied HTML page navigated into an <iframe> while
 * auth.embedOrigin is set (internal/proxy/embed.go), and also uses it as the
 * whole body of the "session expired" answer to a framed navigation
 * (internal/auth/embed.go). It is a classic script, not a module: it has to
 * run synchronously, before the app's own scripts, to wrap history.pushState
 * ahead of any router that keeps a reference to it.
 *
 * The embedding page (web/js/embed_view.js) cannot read a cross-origin
 * frame's location, so this tells it — and only it: every message is posted
 * with the embedding origin as targetOrigin, so a frame that ended up under
 * some other parent delivers nothing.
 *
 * Messages:
 *   { type: "dl_conn:nav", path }           the frame's route, on load and
 *                                           on every client-side navigation
 *   { type: "dl_conn:auth-required", path } the frame has no session; path
 *                                           is where it was headed
 */
(function () {
  "use strict";
  var script = document.currentScript;
  if (!script || window.parent === window) return;
  var origin = script.getAttribute("data-embed-origin");
  if (!origin) return;

  function post(type, path) {
    try {
      window.parent.postMessage({ type: type, path: path }, origin);
    } catch (_) {
      /* a parent on another origin drops the message; nothing to do */
    }
  }

  if (script.hasAttribute("data-auth-required")) {
    post("dl_conn:auth-required", script.getAttribute("data-auth-required") || "/");
    return;
  }

  function report() {
    post("dl_conn:nav", location.pathname + location.search + location.hash);
  }

  ["pushState", "replaceState"].forEach(function (name) {
    var original = history[name];
    if (typeof original !== "function") return;
    history[name] = function () {
      var result = original.apply(this, arguments);
      report();
      return result;
    };
  });
  window.addEventListener("popstate", report);
  window.addEventListener("hashchange", report);
  report();
})();
