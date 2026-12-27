package proxy

import (
	"net/http"
	"strings"

	"dl_conn/internal/auth"

	"github.com/lluz55/dl_framework_nostr/pkg/link"
)

// isDaemonCookie reports whether a cookie belongs to dl_conn itself rather
// than to any proxied service. The session cookies are bearer credentials of
// tunnel-wide scope: a backend that receives one (in its request, its access
// log, or a compromised IoT box on the LAN like Home Assistant or
// Zigbee2MQTT) can replay it through the public front, and behind Tailscale
// Funnel the session's address binding cannot tell the difference because
// every client is 127.0.0.1.
func isDaemonCookie(name string) bool {
	switch name {
	case auth.DeviceCookieName, auth.LegacyCookieName, auth.EmbedCookieName, serviceCookieName:
		return true
	}
	return strings.HasPrefix(name, "dl_conn_launch_")
}

// upstreamIdentityHeaders are request headers that name a caller to a
// backend that trusts its front, and that only the front may set. Tailscale's
// own proxy strips and re-sets them, but dl_conn's listener is also reachable
// without Tailscale (LAN, other loopback clients), and dl_conn — not the
// client — is the authentication layer for every service behind it.
var upstreamIdentityHeaders = []string{
	"Tailscale-User-Login",
	"Tailscale-User-Name",
	"Tailscale-User-Profile-Pic",
	"Tailscale-Headers-Info",
	"Tailscale-App-Capabilities",
	auth.TokenHeader,
	auth.StepUpHeader,
	// A signed request is a credential of the daemon (link.AuthHeader).
	link.AuthHeader,
}

// stripDaemonCredentials removes everything dl_conn uses to authenticate a
// caller from a request about to be forwarded to a backend: its own cookies,
// the one-time token and step-up headers, and front-asserted identity
// headers. Other cookies (the backend's own) are kept in their original
// order.
func stripDaemonCredentials(req *http.Request) {
	for _, h := range upstreamIdentityHeaders {
		req.Header.Del(h)
	}
	cookies := req.Cookies()
	keep := cookies[:0]
	dropped := false
	for _, c := range cookies {
		if isDaemonCookie(c.Name) {
			dropped = true
			continue
		}
		keep = append(keep, c)
	}
	if !dropped {
		return
	}
	req.Header.Del("Cookie")
	for _, c := range keep {
		req.AddCookie(c)
	}
}

// stripDaemonSetCookies drops Set-Cookie lines in a backend response that
// would write one of dl_conn's own cookies. Every service is proxied on the
// tunnel origin, so a backend answering `Set-Cookie: dl_conn_session=…;
// Path=/` would otherwise plant a session of its choosing in the browser
// (session fixation) or log the user out of the tunnel.
func stripDaemonSetCookies(h http.Header) {
	lines := h.Values("Set-Cookie")
	if len(lines) == 0 {
		return
	}
	keep := lines[:0:0]
	for _, line := range lines {
		c, err := http.ParseSetCookie(line)
		if err == nil && isDaemonCookie(c.Name) {
			continue
		}
		keep = append(keep, line)
	}
	if len(keep) == len(lines) {
		return
	}
	h.Del("Set-Cookie")
	for _, line := range keep {
		h.Add("Set-Cookie", line)
	}
}

// stripSessionBearer drops an Authorization header that carries a session of
// this daemon, even for a service that receives the header on purpose.
func stripSessionBearer(req *http.Request, sessions *auth.SessionManager) {
	scheme, value, _ := strings.Cut(req.Header.Get("Authorization"), " ")
	if sessions != nil && strings.EqualFold(scheme, "bearer") && sessions.IsCredential(strings.TrimSpace(value)) {
		req.Header.Del("Authorization")
	}
}
