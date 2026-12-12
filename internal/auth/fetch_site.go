package auth

import (
	"net/http"
	"net/url"
	"strings"
)

// sessionCookieUsable reports whether the SameSite=Lax session cookie may
// authenticate r. It is the server-side half of SameSite, for the case the
// browser's half does not cover: requests from *same-site* origins.
//
// Lax only withholds the cookie from cross-site subrequests, and "site" is
// the registrable domain. Under Tailscale Funnel that is tailXXXX.ts.net
// (the Public Suffix List lists ts.net, not *.ts.net), so every other node
// of the tailnet that serves anything — `tailscale serve`, another Funnel —
// is same-site with dl_conn; under the named tunnel every sibling
// subdomain of the zone is. A page there could POST to a proxied service,
// read /api/host/telemetry through its reflected CORS, or open a WebSocket
// to a terminal (Zellij, dsh) with the user's session attached — and for
// services with originHost the backend cannot catch it, because the proxy
// removes Origin before forwarding.
//
// The cookie therefore counts only on:
//   - same-origin requests and user-initiated ones (Sec-Fetch-Site
//     same-origin / none);
//   - safe-method navigations from elsewhere, which is the Lax contract the
//     launcher relies on (clicking a service card on GitHub Pages);
//   - requests without fetch metadata (old browsers, native clients, and the
//     Chromium WebSocket handshake) whose Origin, if any, is this host.
func sessionCookieUsable(r *http.Request) bool {
	switch strings.ToLower(r.Header.Get("Sec-Fetch-Site")) {
	case "same-origin", "none":
		return true
	case "":
		return originIsHost(r)
	default:
		return isSafeNavigation(r)
	}
}

// originIsHost reports whether r carries no Origin, or one naming the host it
// was sent to. "null" (sandboxed or privacy-redirected contexts) is foreign.
func originIsHost(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	return err == nil && u.Host != "" && strings.EqualFold(u.Host, r.Host)
}

// isSafeNavigation reports whether r is a GET/HEAD navigation of a document
// or frame.
func isSafeNavigation(r *http.Request) bool {
	return (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
		strings.EqualFold(r.Header.Get("Sec-Fetch-Mode"), "navigate")
}
