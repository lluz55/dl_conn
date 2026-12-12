package proxy

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"dl_conn/internal/auth"
)

// daemonCredentialRequest decorates req with every credential dl_conn owns,
// plus one cookie that belongs to the backend.
func daemonCredentialRequest(req *http.Request, sessionID string) {
	req.AddCookie(&http.Cookie{Name: "dl_conn_session", Value: sessionID})
	req.AddCookie(&http.Cookie{Name: auth.EmbedCookieName, Value: "embed-session"})
	req.AddCookie(&http.Cookie{Name: serviceCookieName, Value: "hass"})
	req.AddCookie(&http.Cookie{Name: "dl_conn_launch_abc", Value: "1"})
	req.AddCookie(&http.Cookie{Name: "app_session", Value: "backend-owned"})
	req.Header.Set(auth.TokenHeader, "one-time-token")
	req.Header.Set(auth.StepUpHeader, "proof")
	req.Header.Set("Tailscale-User-Login", "owner@example.com")
	req.Header.Set("Tailscale-App-Capabilities", `{"admin":true}`)
}

// assertNoDaemonCredentials checks what a backend received.
func assertNoDaemonCredentials(t *testing.T, got *http.Request) {
	t.Helper()
	if got == nil {
		t.Fatal("backend was never reached")
	}
	for _, c := range got.Cookies() {
		if isDaemonCookie(c.Name) {
			t.Errorf("backend received dl_conn cookie %s", c.Name)
		}
	}
	if c, err := got.Cookie("app_session"); err != nil || c.Value != "backend-owned" {
		t.Errorf("backend's own cookie lost: %v", err)
	}
	for _, h := range upstreamIdentityHeaders {
		if v := got.Header.Get(h); v != "" {
			t.Errorf("backend received %s: %q", h, v)
		}
	}
}

// TestRouter_StripsDaemonCredentials: the session cookie is a tunnel-wide
// bearer credential; no configured backend may see it.
func TestRouter_StripsDaemonCredentials(t *testing.T) {
	var got *http.Request
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Clone(r.Context())
		w.WriteHeader(http.StatusOK)
	}))
	defer backend.Close()

	sm := auth.NewSessionManager(4 * time.Hour)
	services := testServices()
	for i := range services {
		if services[i].ID == "hass" {
			services[i].Target = backend.URL
		}
	}
	rt := NewRouter(services, sm)
	sid := sm.CreateSession(httptest.NewRequest("GET", "/", nil))

	req := httptest.NewRequest("GET", "/hass/api/states", nil)
	daemonCredentialRequest(req, sid)
	w := httptest.NewRecorder()
	rt.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", w.Code)
	}
	assertNoDaemonCredentials(t, got)
}

// TestDynamicPortProxy_StripsDaemonCredentials: the same holds for an
// arbitrary loopback port, including the embed cookie it used to forward.
func TestDynamicPortProxy_StripsDaemonCredentials(t *testing.T) {
	var got *http.Request
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Clone(r.Context())
		w.WriteHeader(http.StatusNoContent)
	}))
	defer backend.Close()
	u, _ := url.Parse(backend.URL)
	port, _ := strconv.Atoi(u.Port())

	sm := auth.NewSessionManager(time.Hour)
	sid := sm.CreateSession(httptest.NewRequest(http.MethodGet, "/", nil))
	h := NewDynamicPortProxy(sm, 9099, nil)
	req := httptest.NewRequest(http.MethodGet, "/local/"+strconv.Itoa(port)+"/x", nil)
	daemonCredentialRequest(req, sid)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", w.Code)
	}
	assertNoDaemonCredentials(t, got)
}

func TestStripDaemonSetCookies(t *testing.T) {
	h := http.Header{}
	h.Add("Set-Cookie", "dl_conn_session=attacker; Path=/; Secure")
	h.Add("Set-Cookie", "frigate_token=abc; Path=/frigate")
	h.Add("Set-Cookie", auth.EmbedCookieName+"=x; Path=/")
	h.Add("Set-Cookie", "dl_conn_launch_frigate=1; Path=/")
	h.Add("Set-Cookie", "dl_conn_svc=evil; Path=/")
	stripDaemonSetCookies(h)
	got := h.Values("Set-Cookie")
	if len(got) != 1 || !strings.HasPrefix(got[0], "frigate_token=") {
		t.Fatalf("Set-Cookie after strip = %q, want only the backend's own cookie", got)
	}

	clean := http.Header{}
	clean.Add("Set-Cookie", "a=1")
	stripDaemonSetCookies(clean)
	if v := clean.Values("Set-Cookie"); len(v) != 1 || v[0] != "a=1" {
		t.Fatalf("unrelated Set-Cookie changed: %q", v)
	}
}
