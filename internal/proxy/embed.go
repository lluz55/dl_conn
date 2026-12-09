package proxy

import (
	"bytes"
	"context"
	"html"
	"net/http"
	"strings"

	"dl_conn/internal/auth"
)

// Proxy half of embedding (see internal/auth/embed.go for the cookie half).
// With auth.embedOrigin set, every proxied response may be framed by 'self'
// and that origin only, and an HTML page navigated into a frame gets the
// frame bridge injected so the embedding page can follow the app's route.

// embedNavKey marks a request context as an embedded-frame navigation, so
// ModifyResponse (which only sees the outbound request) knows to inject.
type embedNavKey struct{}

// embedOrigin returns the configured embedding origin, or "".
func (rt *Router) embedOrigin() string {
	if rt.sessions == nil {
		return ""
	}
	return rt.sessions.EmbedOrigin()
}

// isEmbeddedNavigation reports whether r navigates an <iframe> while
// embedding is on. Such a navigation is a page load in its own right — it
// decides which service the frame is in, gets the trailing-slash redirect,
// and bootstraps launch sessions — so it is treated like a top-level one
// wherever that question is asked.
func (rt *Router) isEmbeddedNavigation(r *http.Request) bool {
	return rt.embedOrigin() != "" && auth.IsFrameNavigation(r)
}

// isPageNavigation is a document navigation, top-level or embedded.
func (rt *Router) isPageNavigation(r *http.Request) bool {
	return isDocumentNavigation(r) || rt.isEmbeddedNavigation(r)
}

// frameCookieAttrs returns the SameSite/Partitioned pair for a cookie issued
// on this request. A Lax cookie set from inside a cross-site frame is dropped
// by the browser, so the frame's cookies are SameSite=None and partitioned
// by the embedding site.
func (rt *Router) frameCookieAttrs(r *http.Request) (http.SameSite, bool) {
	if rt.isEmbeddedNavigation(r) {
		return http.SameSiteNoneMode, true
	}
	return http.SameSiteLaxMode, false
}

// applyFrameAncestors restricts who may frame a proxied response to 'self'
// and the embedding origin.
//
// The backend's own framing rules are replaced rather than combined: a
// second CSP header intersects with the first, so an app sending
// frame-ancestors 'none' (or X-Frame-Options: DENY) would stay unframeable
// no matter what is added here. The rest of the backend's CSP is kept.
func applyFrameAncestors(h http.Header, embedOrigin string) {
	h.Del("X-Frame-Options")
	policies := h.Values("Content-Security-Policy")
	h.Del("Content-Security-Policy")
	for _, policy := range policies {
		if kept := stripDirective(policy, "frame-ancestors"); kept != "" {
			h.Add("Content-Security-Policy", kept)
		}
	}
	h.Add("Content-Security-Policy", auth.FrameAncestors(embedOrigin))
}

// stripDirective removes one directive from a CSP policy string.
func stripDirective(policy, name string) string {
	var kept []string
	for _, d := range strings.Split(policy, ";") {
		d = strings.TrimSpace(d)
		if d == "" {
			continue
		}
		fields := strings.Fields(d)
		if strings.EqualFold(fields[0], name) {
			continue
		}
		kept = append(kept, d)
	}
	return strings.Join(kept, "; ")
}

// isHTML reports whether a Content-Type is an HTML document.
func isHTML(contentType string) bool {
	return strings.HasPrefix(strings.ToLower(contentType), "text/html")
}

// isEmbedNavContext reports whether a request context was marked by
// ServeHTTP as an embedded-frame navigation.
func isEmbedNavContext(ctx context.Context) bool {
	v, _ := ctx.Value(embedNavKey{}).(bool)
	return v
}

// injectFrameBridge inserts the frame bridge as the first element of <head>,
// ahead of the app's own scripts: it wraps history.pushState, and a router
// that grabs a reference before the wrap would navigate unseen.
//
// An external script rather than an inline one, so it passes a backend CSP
// that allows 'self' scripts without 'unsafe-inline'. A document without a
// <head> tag is returned unchanged — no bridge means only that the embedding
// page does not follow the route, which is the safe failure.
func injectFrameBridge(body []byte, embedOrigin string) []byte {
	lower := bytes.ToLower(body)
	start := bytes.Index(lower, []byte("<head"))
	if start < 0 {
		return body
	}
	// "<header" is not "<head".
	if next := start + len("<head"); next < len(lower) && lower[next] != '>' && !isHTMLSpace(lower[next]) {
		return body
	}
	end := bytes.IndexByte(lower[start:], '>')
	if end < 0 {
		return body
	}
	at := start + end + 1
	tag := `<script src="` + auth.FrameBridgePath + `" data-embed-origin="` + html.EscapeString(embedOrigin) + `"></script>`
	out := make([]byte, 0, len(body)+len(tag))
	out = append(out, body[:at]...)
	out = append(out, tag...)
	return append(out, body[at:]...)
}

func isHTMLSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f'
}
