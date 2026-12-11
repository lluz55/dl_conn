package proxy

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"dl_conn/internal/auth"
	"dl_conn/internal/config"
)

func TestForcePrivateCaching(t *testing.T) {
	cases := []struct {
		in   []string
		want string
	}{
		{nil, "private"},
		{[]string{"max-age=600"}, "private, max-age=600"},
		{[]string{"public, max-age=31536000, immutable"}, "private, max-age=31536000, immutable"},
		{[]string{"public", "s-maxage=60, max-age=10"}, "private, max-age=10"},
		{[]string{"no-cache"}, "private, no-cache"},
		{[]string{"no-store"}, "no-store"},
		{[]string{"Private, max-age=5"}, "Private, max-age=5"},
		{[]string{"max-age=5, no-store"}, "max-age=5, no-store"},
	}
	for _, c := range cases {
		h := http.Header{}
		for _, v := range c.in {
			h.Add("Cache-Control", v)
		}
		forcePrivateCaching(h)
		if got := h.Get("Cache-Control"); got != c.want || len(h.Values("Cache-Control")) != 1 {
			t.Errorf("%q: Cache-Control = %q (%d values), want %q", c.in, got, len(h.Values("Cache-Control")), c.want)
		}
	}
}

func TestForcePrivateCaching_DropsCDNHeaders(t *testing.T) {
	h := http.Header{}
	h.Set("CDN-Cache-Control", "max-age=3600")
	h.Set("Cloudflare-CDN-Cache-Control", "max-age=3600")
	h.Set("Surrogate-Control", "max-age=3600")
	forcePrivateCaching(h)
	for _, name := range sharedCacheHeaders {
		if h.Get(name) != "" {
			t.Errorf("%s survived", name)
		}
	}
}

// End to end through the router: an authenticated snapshot whose upstream asks
// for public caching must leave the proxy marked private.
func TestRouter_ProxiedResponsesArePrivate(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.Header().Set("CDN-Cache-Control", "max-age=86400")
		_, _ = w.Write([]byte("jpeg"))
	}))
	defer backend.Close()
	rt, sm := newCacheTestRouter(t, backend.URL)
	req := httptest.NewRequest(http.MethodGet, "/cam/api/events/1/snapshot.jpg", nil)
	req.AddCookie(&http.Cookie{Name: "dl_conn_session", Value: sm})
	rec := httptest.NewRecorder()
	rt.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if got := rec.Header().Get("Cache-Control"); got != "private, max-age=86400" {
		t.Errorf("Cache-Control = %q", got)
	}
	if rec.Header().Get("CDN-Cache-Control") != "" {
		t.Error("CDN-Cache-Control reached the client")
	}
}

func newCacheTestRouter(t *testing.T, target string) (*Router, string) {
	t.Helper()
	sm := auth.NewSessionManagerWithOptions(time.Hour, auth.Options{AnonymizeLogs: true})
	rt := NewRouter([]config.ServiceConfig{
		{ID: "cam", Name: "Cam", Prefix: "/cam", Target: target, StripPrefix: true},
	}, sm)
	return rt, sm.CreateSession(httptest.NewRequest(http.MethodGet, "/", nil))
}
