package devicelink

import (
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/lluz55/dl_framework_nostr/pkg/link"
)

// linkRoute matches the dl-link routes under /v1. /auth and /auth/logout are
// reserved prefixes, so no service can claim them.
var linkRoute = regexp.MustCompile(`^/v1/(health|pair|pair/code|devices|devices/[0-9a-f]{64}|session)$`)

// ownAPI are the prefixes of the daemon's API, which the mux serves ahead of
// any service.
var ownAPI = []string{"/api/link/", "/api/host/", "/api/home/", "/api/auth/"}

// Front puts the dl-link routes in front of next without registering /v1 on the
// mux, so that services under /v1 keep working. Precedence on those exact paths:
// a signed request and the preflight of an allowed origin are the daemon's;
// otherwise a configured service that claims the request wins.
//
// It also answers CORS for the signed API: only the listed origins, exactly.
func (l *Link) Front(next http.Handler, claimed func(*http.Request) bool, origins []string) http.Handler {
	library := l.Server.Handler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		allowed := origin != "" && slices.Contains(origins, origin)
		preflight := r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != ""
		signed := r.Header.Get(link.AuthHeader) != ""
		ours := linkRoute.MatchString(r.URL.Path) && (signed || (preflight && allowed) || !claimed(r))
		api := slices.ContainsFunc(ownAPI, func(p string) bool { return strings.HasPrefix(r.URL.Path, p) })
		if allowed && (ours || api) {
			h := w.Header()
			h.Set("Access-Control-Allow-Origin", origin)
			h.Add("Vary", "Origin")
			h.Set("Access-Control-Allow-Headers", "X-Nostr-Auth, Content-Type, Authorization, X-Dl-Conn-StepUp")
			h.Set("Access-Control-Allow-Methods", "GET, POST, PATCH, DELETE, OPTIONS")
			if preflight {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		if ours {
			library.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}
