package auth

import (
	"html"
	"net/http"
	"net/url"
	"strings"
)

// Embedding: proxied services shown inside an <iframe> on one configured
// origin (auth.embedOrigin — the SPA on GitHub Pages), so the address bar
// stays on a fixed URL while the data still travels over the tunnel.
//
// Inside such a frame every request to the tunnel is cross-site, so the
// SameSite=Lax session cookie is never sent and the frame cannot hold a
// session at all. The frame gets its own cookie instead, SameSite=None and
// always Partitioned (CHIPS): the browser keys it by the top-level site, so
// it exists only inside frames on the embedding origin and never in a
// top-level tab. It is a separate name rather than a second flavor of
// dl_conn_session so that a browser without CHIPS, which drops the
// Partitioned attribute, cannot end up with the main session downgraded to
// SameSite=None.
//
// SameSite=None means the browser no longer refuses to attach the cookie to
// cross-site requests, so the server does it instead (see embedCookieUsable):
// the cookie only counts on requests the frame's own document makes, or on
// the frame's GET navigation itself. A cross-site POST, fetch or WebSocket —
// from the embedding page or from anywhere else — is answered as if there
// were no session.

// EmbedCookieName is the session cookie issued to an embedded frame.
const EmbedCookieName = "dl_conn_embed"

// FrameBridgePath is the SPA file injected into framed HTML pages. It mirrors
// the frame's route to the embedding page through postMessage, and announces
// an expired session so the embedding page can redeem a fresh token.
const FrameBridgePath = "/js/frame_bridge.js"

// isFrameRequest reports whether fetch metadata says the request navigates an
// <iframe>. Unlike the top-level check there is no Accept fallback: every
// browser that implements CHIPS sends fetch metadata, and a frame is exactly
// the case that must not be guessed.
func isFrameRequest(r *http.Request) bool {
	return strings.EqualFold(r.Header.Get("Sec-Fetch-Mode"), "navigate") &&
		strings.EqualFold(r.Header.Get("Sec-Fetch-Dest"), "iframe")
}

// IsFrameNavigation reports whether a request is a GET/HEAD navigation of an
// <iframe>.
func IsFrameNavigation(r *http.Request) bool {
	return (r.Method == http.MethodGet || r.Method == http.MethodHead) && isFrameRequest(r)
}

// IsFrameFormSubmission reports whether a POST is a form submission targeting
// an <iframe> — how the embedding page redeems a token into its frame.
func IsFrameFormSubmission(r *http.Request) bool {
	return r.Method == http.MethodPost && isFrameRequest(r)
}

// EmbedOrigin returns the origin allowed to frame proxied services, or "" when
// embedding is off.
func (sm *SessionManager) EmbedOrigin() string {
	return sm.embedOrigin
}

// EmbedRedemption reports whether a /auth request is a token redemption into
// a frame on the configured embedding origin. A POST navigation always
// carries Origin, so this one, unlike the frame's later GETs, can be pinned
// to the embedding page.
func (sm *SessionManager) EmbedRedemption(r *http.Request) bool {
	return sm.embedOrigin != "" && IsFrameFormSubmission(r) &&
		r.Header.Get("Origin") == sm.embedOrigin
}

// SetEmbedCookie writes the embedded-frame session cookie.
func (sm *SessionManager) SetEmbedCookie(w http.ResponseWriter, sessionID string) {
	http.SetCookie(w, &http.Cookie{
		Name:        EmbedCookieName,
		Value:       sessionID,
		Path:        "/",
		HttpOnly:    true,
		Secure:      true,
		SameSite:    http.SameSiteNoneMode,
		MaxAge:      int(sm.ttl.Seconds()),
		Partitioned: true,
	})
}

// embedSessionID returns the embedded-frame session ID when the request may
// use it, or "".
func (sm *SessionManager) embedSessionID(r *http.Request) string {
	if sm.embedOrigin == "" || !embedCookieUsable(r) {
		return ""
	}
	c, err := r.Cookie(EmbedCookieName)
	if err != nil {
		return ""
	}
	return c.Value
}

// embedCookieUsable reports whether a request may authenticate with the
// SameSite=None embed cookie: same-origin requests (everything the framed app
// itself does), and the frame's own GET navigation, which is cross-site by
// construction but safe-method and only rendered where frame-ancestors allows.
//
// A request without Sec-Fetch-Site falls back to Origin, which page script
// cannot forge; with neither, it is refused.
func embedCookieUsable(r *http.Request) bool {
	switch strings.ToLower(r.Header.Get("Sec-Fetch-Site")) {
	case "same-origin":
		return true
	case "":
		origin := r.Header.Get("Origin")
		if origin == "" {
			return false
		}
		u, err := url.Parse(origin)
		return err == nil && u.Host == r.Host
	default:
		return IsFrameNavigation(r)
	}
}

// FrameAncestors is the frame-ancestors source list for an embedding origin.
func FrameAncestors(embedOrigin string) string {
	return "frame-ancestors 'self' " + embedOrigin
}

// WriteFrameAuthRequired answers a framed navigation that has no session.
//
// A redirect to the login page is useless inside a frame (the SPA forbids
// being framed, and the user would not act on a login form in there anyway),
// and the embedding page cannot read the status of a cross-origin frame. So
// the answer is a page whose only content is the frame bridge, which tells
// the embedding page the session is gone and where the frame was headed.
func WriteFrameAuthRequired(w http.ResponseWriter, embedOrigin, next string) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy",
		"default-src 'none'; script-src 'self'; base-uri 'none'; "+FrameAncestors(embedOrigin))
	w.WriteHeader(http.StatusUnauthorized)
	_, _ = w.Write([]byte(`<!doctype html><html><head><meta charset="utf-8">` +
		`<script src="` + FrameBridgePath + `" data-embed-origin="` + html.EscapeString(embedOrigin) +
		`" data-auth-required="` + html.EscapeString(SafeRedirect(next)) + `"></script>` +
		`</head><body></body></html>`))
}
