package proxy

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dl_conn/internal/auth"
	"dl_conn/internal/config"
)

// TestSessionRequired_NoPathIsExempt guards the Zero-Trust rule itself: no
// path a caller can spell reaches a backend without a session. A former
// exemption for "*.webmanifest" let anyone reach every service, WebSocket
// upgrades included, by ending the path with that suffix.
func TestSessionRequired_NoPathIsExempt(t *testing.T) {
	var hits atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer backend.Close()

	services := testServices()
	services = append(services, config.ServiceConfig{
		ID: "hidden", Name: "Hidden", Prefix: "/api", Hidden: true, Websocket: true,
	})
	for i := range services {
		services[i].Target = backend.URL
	}
	sm := auth.NewSessionManager(4 * time.Hour)
	rt := NewRouter(services, sm)
	handlers := map[string]http.Handler{
		"router":   rt,
		"fallback": RootFallback(rt, http.NotFoundHandler(), nil),
	}

	suffixes := []string{
		"", "/", "/index.html", "/x.webmanifest", "/manifest.webmanifest",
		"/api/x.webmanifest", "/ws/x.webmanifest", "/x%2ewebmanifest",
		"/manifest.json", "/favicon.ico", "/robots.txt", "/sw.js",
		"/app.js", "/style.css", "/_static/x", "/auth",
	}
	requests := []struct {
		name    string
		method  string
		headers map[string]string
	}{
		{"get", http.MethodGet, nil},
		{"head", http.MethodHead, nil},
		{"post", http.MethodPost, nil},
		{"delete", http.MethodDelete, nil},
		{"websocket", http.MethodGet, map[string]string{
			"Connection": "Upgrade", "Upgrade": "websocket",
			"Sec-WebSocket-Version": "13", "Sec-WebSocket-Key": "dGhlIHNhbXBsZSBub25jZQ==",
		}},
		{"manifest fetch", http.MethodGet, map[string]string{
			"Sec-Fetch-Dest": "manifest", "Sec-Fetch-Mode": "cors", "Sec-Fetch-Site": "same-origin",
		}},
		{"forged session", http.MethodGet, map[string]string{"Cookie": "dl_conn_session=forged"}},
	}

	for hname, h := range handlers {
		for _, svc := range services {
			for _, suffix := range suffixes {
				for _, rq := range requests {
					path := svc.Prefix + suffix
					req := httptest.NewRequest(rq.method, path, nil)
					for k, v := range rq.headers {
						req.Header.Set(k, v)
					}
					w := httptest.NewRecorder()
					h.ServeHTTP(w, req)
					if w.Code != http.StatusForbidden {
						t.Errorf("%s: %s %s: status = %d, want 403", hname, rq.name, path, w.Code)
					}
				}
			}
		}
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("backend received %d unauthenticated requests, want 0", n)
	}
}

// TestManifest_ServedWithSession covers what the exemption was for: a proxied
// PWA page links its manifest so that the browser sends the session cookie,
// and the manifest is served when it does.
func TestManifest_ServedWithSession(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".webmanifest") {
			w.Header().Set("Content-Type", "application/manifest+json")
			_, _ = w.Write([]byte(`{"name":"pwa"}`))
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<head><link rel="manifest" href="site.webmanifest"></head>`))
	}))
	defer backend.Close()

	sm := auth.NewSessionManager(4 * time.Hour)
	rt := NewRouter([]config.ServiceConfig{
		{ID: "pwa", Name: "PWA", Prefix: "/pwa", Target: backend.URL, StripPrefix: true},
	}, sm)
	sessionID := sm.CreateSession(httptest.NewRequest("GET", "/", nil))
	get := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", path, nil)
		req.AddCookie(&http.Cookie{Name: "dl_conn_session", Value: sessionID})
		w := httptest.NewRecorder()
		rt.ServeHTTP(w, req)
		return w
	}

	if body := get("/pwa/").Body.String(); !strings.Contains(body, `<link crossorigin="use-credentials" rel="manifest"`) {
		t.Errorf("page = %q, want a credentialed manifest link", body)
	}
	if w := get("/pwa/site.webmanifest"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "pwa") {
		t.Errorf("manifest: status = %d body = %q, want 200 with the manifest", w.Code, w.Body.String())
	}
}

func TestCredentialManifestLinks(t *testing.T) {
	const cred = ` crossorigin="use-credentials"`
	tests := []struct{ name, in, want string }{
		{"rel first", `<link rel="manifest" href="./m">`, `<link` + cred + ` rel="manifest" href="./m">`},
		{"href first", `<link href="/m" rel="manifest"/>`, `<link` + cred + ` href="/m" rel="manifest"/>`},
		{"single quotes", `<link rel='manifest' href='/m'>`, `<link` + cred + ` rel='manifest' href='/m'>`},
		{"unquoted, minified", `<link href=/m rel=manifest>`, `<link` + cred + ` href=/m rel=manifest>`},
		{"beats an existing crossorigin", `<link rel="manifest" crossorigin href="/m">`, `<link` + cred + ` rel="manifest" crossorigin href="/m">`},
		{"only the manifest link", `<link rel="icon" href="/i"><link rel="manifest" href="/m">`, `<link rel="icon" href="/i"><link` + cred + ` rel="manifest" href="/m">`},
		{"other origin untouched", `<link rel="manifest" href="https://cdn.example/m">`, `<link rel="manifest" href="https://cdn.example/m">`},
		{"other rel untouched", `<link rel="stylesheet" href="/manifest.css">`, `<link rel="stylesheet" href="/manifest.css">`},
	}
	for _, tt := range tests {
		if got := string(credentialManifestLinks([]byte(tt.in))); got != tt.want {
			t.Errorf("%s: got %q, want %q", tt.name, got, tt.want)
		}
	}
}
