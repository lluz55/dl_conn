package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"dl_conn/internal/auth"
	"dl_conn/internal/config"
)

const testEmbedOrigin = "https://lluz55.github.io"

// embedRouter builds a router with embedding on, proxying /frigate to a
// backend that frames itself out (as many apps do) and serves an HTML page.
func embedRouter(t *testing.T) (*Router, *auth.SessionManager, string) {
	t.Helper()
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
		if strings.HasPrefix(r.URL.Path, "/api/") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"ok":true}`)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, `<!doctype html><html><head><title>app</title><script src="/assets/app.js"></script></head><body></body></html>`)
	}))
	t.Cleanup(backend.Close)

	sm := auth.NewSessionManagerWithOptions(time.Hour, auth.Options{AnonymizeLogs: true, EmbedOrigin: testEmbedOrigin})
	rt := NewRouter([]config.ServiceConfig{
		{ID: "frigate", Name: "Frigate", Prefix: "/frigate", Target: backend.URL, StripPrefix: true},
	}, sm)
	id := sm.CreateSession(httptest.NewRequest(http.MethodGet, "/", nil))
	return rt, sm, id
}

func frameNav(path, sessionID string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, path, nil)
	r.Header.Set("Sec-Fetch-Mode", "navigate")
	r.Header.Set("Sec-Fetch-Dest", "iframe")
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	if sessionID != "" {
		r.AddCookie(&http.Cookie{Name: auth.EmbedCookieName, Value: sessionID})
	}
	return r
}

func TestEmbed_FramedPageGetsBridgeAndFrameAncestors(t *testing.T) {
	rt, _, id := embedRouter(t)
	w := httptest.NewRecorder()
	rt.ServeHTTP(w, frameNav("/frigate/", id))

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	body := w.Body.String()
	tag := `<head><script src="/js/frame_bridge.js" data-embed-origin="` + testEmbedOrigin + `"></script><title>`
	if !strings.Contains(body, tag) {
		t.Errorf("bridge not injected first in <head>:\n%s", body)
	}
	if got, want := w.Header().Get("Content-Length"), strconv.Itoa(len(body)); got != want {
		t.Errorf("Content-Length = %s, want %s", got, want)
	}
	if w.Header().Get("X-Frame-Options") != "" {
		t.Error("X-Frame-Options from the backend survived")
	}
	csp := strings.Join(w.Header().Values("Content-Security-Policy"), " | ")
	if strings.Contains(csp, "'none'") || !strings.Contains(csp, "frame-ancestors 'self' "+testEmbedOrigin) ||
		!strings.Contains(csp, "default-src 'self'") {
		t.Errorf("CSP = %q, want backend policy kept and frame-ancestors replaced", csp)
	}
	svc := findCookie(w.Result().Cookies(), serviceCookieName)
	if svc == nil || svc.SameSite != http.SameSiteNoneMode || !svc.Partitioned {
		t.Errorf("service cookie = %+v, want None+Partitioned inside a frame", svc)
	}
}

func TestEmbed_SubresourcesNotInjectedButFramable(t *testing.T) {
	rt, _, id := embedRouter(t)
	r := httptest.NewRequest(http.MethodGet, "/frigate/api/events", nil)
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.Header.Set("Sec-Fetch-Mode", "cors")
	r.AddCookie(&http.Cookie{Name: auth.EmbedCookieName, Value: id})
	w := httptest.NewRecorder()
	rt.ServeHTTP(w, r)

	if w.Code != http.StatusOK || w.Body.String() != `{"ok":true}` {
		t.Fatalf("status = %d body = %q, want the untouched JSON", w.Code, w.Body.String())
	}
	if !strings.Contains(strings.Join(w.Header().Values("Content-Security-Policy"), " "), testEmbedOrigin) {
		t.Error("frame-ancestors missing on a non-HTML response")
	}
}

func TestEmbed_TopLevelPageNotInjected(t *testing.T) {
	rt, sm, _ := embedRouter(t)
	id := sm.CreateSession(httptest.NewRequest(http.MethodGet, "/", nil))
	r := httptest.NewRequest(http.MethodGet, "/frigate/", nil)
	r.Header.Set("Sec-Fetch-Mode", "navigate")
	r.Header.Set("Sec-Fetch-Dest", "document")
	r.AddCookie(&http.Cookie{Name: "dl_conn_session", Value: id})
	w := httptest.NewRecorder()
	rt.ServeHTTP(w, r)

	if strings.Contains(w.Body.String(), "frame_bridge") {
		t.Error("bridge injected into a top-level page")
	}
	if c := findCookie(w.Result().Cookies(), serviceCookieName); c == nil || c.SameSite != http.SameSiteLaxMode || c.Partitioned {
		t.Errorf("top-level service cookie = %+v, want plain Lax", c)
	}
}

func TestEmbed_UnauthenticatedFrameIsToldToReauthenticate(t *testing.T) {
	rt, _, _ := embedRouter(t)
	w := httptest.NewRecorder()
	rt.ServeHTTP(w, frameNav("/frigate/review?x=1", ""))

	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", w.Code)
	}
	if !strings.Contains(w.Body.String(), `data-auth-required="/frigate/review?x=1"`) {
		t.Errorf("body = %q, want auth-required for the requested path", w.Body.String())
	}
}

func TestEmbed_FrameTrailingSlashRedirect(t *testing.T) {
	rt, _, id := embedRouter(t)
	w := httptest.NewRecorder()
	rt.ServeHTTP(w, frameNav("/frigate", id))
	if w.Code != http.StatusFound || w.Header().Get("Location") != "/frigate/" {
		t.Errorf("status = %d location = %q, want 302 to /frigate/", w.Code, w.Header().Get("Location"))
	}
}

func TestInjectFrameBridge(t *testing.T) {
	tag := `<script src="/js/frame_bridge.js" data-embed-origin="https://a.example"></script>`
	cases := []struct{ in, want string }{
		{`<html><head><title>x</title></head>`, `<html><head>` + tag + `<title>x</title></head>`},
		{`<HTML><HEAD lang="en"><title>x</title>`, `<HTML><HEAD lang="en">` + tag + `<title>x</title>`},
		{`<html><body><header>no head</header></body>`, `<html><body><header>no head</header></body>`},
		{`no markup at all`, `no markup at all`},
	}
	for _, tc := range cases {
		if got := string(injectFrameBridge([]byte(tc.in), "https://a.example")); got != tc.want {
			t.Errorf("injectFrameBridge(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestStripDirective(t *testing.T) {
	if got := stripDirective("default-src 'self'; Frame-Ancestors 'none' ;img-src *", "frame-ancestors"); got != "default-src 'self'; img-src *" {
		t.Errorf("stripDirective = %q", got)
	}
	if got := stripDirective("frame-ancestors 'none'", "frame-ancestors"); got != "" {
		t.Errorf("stripDirective of a lone directive = %q, want empty", got)
	}
}

func findCookie(cookies []*http.Cookie, name string) *http.Cookie {
	for _, c := range cookies {
		if c.Name == name {
			return c
		}
	}
	return nil
}
