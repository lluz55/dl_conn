package proxy

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"dl_conn/internal/auth"
	"dl_conn/internal/config"
)

// TestPasskeyPolicy_PerService covers what a session opens before and after
// the passkey check, including the routes attributed by Referer or cookie.
func TestPasskeyPolicy_PerService(t *testing.T) {
	newBackend := func() *httptest.Server {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
		t.Cleanup(s.Close)
		return s
	}
	store, term, frigate := newBackend(), newBackend(), newBackend()
	services := []config.ServiceConfig{
		{ID: "store", Prefix: "/store", Target: store.URL, StripPrefix: true, Hidden: true},
		{ID: "term", Prefix: "/term", Target: term.URL, StripPrefix: true, Websocket: true},
		{ID: "term-api", Prefix: "/term-api", Target: term.URL, Hidden: true},
		{ID: "frigate", Prefix: "/frigate", Target: frigate.URL, StripPrefix: true},
	}
	const idle = time.Second
	sm := auth.NewSessionManagerWithOptions(time.Hour, auth.Options{Passkey: &auth.PasskeyPolicy{
		ExemptPrefixes: []string{"/store"}, SensitivePrefixes: []string{"/term"}, SensitiveIdle: idle,
	}})
	mux := http.NewServeMux()
	rt := NewRouter(services, sm)
	mux.Handle("/", RootFallback(rt, http.NotFoundHandler(), nil))
	mux.Handle("/local/", NewDynamicPortProxy(sm, 9099, nil))

	get := func(id, path string, headers ...string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		r.AddCookie(&http.Cookie{Name: "dl_conn_session", Value: id})
		for i := 0; i < len(headers); i += 2 {
			r.Header.Add(headers[i], headers[i+1])
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	want := func(when string, w *httptest.ResponseRecorder, code int) {
		t.Helper()
		if w.Code != code {
			t.Errorf("%s: status = %d, want %d", when, w.Code, code)
		}
	}

	id := sm.CreateSessionFor(httptest.NewRequest("GET", "/", nil), "pub")
	want("store before passkey", get(id, "/store/apps"), 200)
	for _, path := range []string{
		"/frigate/", "/frigate/x.webmanifest", "/term/", "/term-api/x", "/local/3001/",
		"/storefront", "/store/../term/",
	} {
		if w := get(id, path); w.Code == 200 {
			t.Errorf("%s opened before the passkey check", path)
		}
	}
	want("terminal backend with a borrowed Referer", get(id, "/term-api/x", "Referer", "https://t/store/", "Cookie", "dl_conn_svc=store"), 403)
	ws := get(id, "/term/ws", "Connection", "Upgrade", "Upgrade", "websocket")
	want("websocket before passkey", ws, 403)
	if !strings.Contains(ws.Body.String(), "passkey required") {
		t.Errorf("body = %q", ws.Body.String())
	}
	nav := get(id, "/term/?a=1", "Sec-Fetch-Mode", "navigate", "Sec-Fetch-Dest", "document", "Sec-Fetch-Site", "same-origin")
	want("navigation before passkey", nav, 303)
	if loc := nav.Header().Get("Location"); loc != "/auth/passkey/?next=%2Fterm%2F%3Fa%3D1" {
		t.Errorf("Location = %q", loc)
	}

	r := httptest.NewRequest("POST", "/", nil)
	r.AddCookie(&http.Cookie{Name: "dl_conn_session", Value: id})
	w := httptest.NewRecorder()
	if !sm.MarkVerified(w, r, id, "cred") {
		t.Fatal("MarkVerified failed")
	}
	id = w.Result().Cookies()[0].Value
	want("terminal after passkey", get(id, "/term/"), 200)
	want("frigate after passkey", get(id, "/frigate/"), 200)

	time.Sleep(idle + 100*time.Millisecond)
	want("frigate when idle", get(id, "/frigate/"), 200)
	want("terminal when idle", get(id, "/term/"), 403)
	want("terminal backend through another prefix", get(id, "/term-api/x"), 403)
	want("terminal through the service cookie", get(id, "/api/run", "Cookie", "dl_conn_svc=term"), 403)
	want("dynamic port when idle", get(id, "/local/3001/"), 403)
}
