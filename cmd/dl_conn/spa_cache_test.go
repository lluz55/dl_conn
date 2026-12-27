package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"dl_conn/internal/config"
	"dl_conn/internal/proxy"
)

const epochDate = "Thu, 01 Jan 1970 00:00:01 GMT"

// writeStoreFile writes a file with mtime 1, as in the Nix store.
func writeStoreFile(t *testing.T, dir, name, content string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, time.Unix(1, 0), time.Unix(1, 0)); err != nil {
		t.Fatal(err)
	}
}

func spaRequest(h http.Handler, method, target string, header ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, nil)
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func newSPA(t *testing.T) (string, http.Handler) {
	t.Helper()
	dir := t.TempDir()
	writeStoreFile(t, dir, "index.html", "<html>spa</html>")
	writeStoreFile(t, dir, "app.js", "// old")
	return dir, securityHeaders(clearStaleCache(spaFileServer(noDirListing{http.Dir(dir)})))
}

func TestSPACacheHeaders(t *testing.T) {
	_, h := newSPA(t)
	for _, target := range []string{"/", "/app.js"} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			w := spaRequest(h, method, target)
			if w.Code != http.StatusOK {
				t.Fatalf("%s %s = %d, want 200", method, target, w.Code)
			}
			if got := w.Header().Get("Cache-Control"); got != "no-cache" {
				t.Errorf("%s %s Cache-Control = %q", method, target, got)
			}
			if got := w.Header().Get("Etag"); len(got) != 34 {
				t.Errorf("%s %s Etag = %q, want a quoted hash", method, target, got)
			}
			if got := w.Header().Get("Last-Modified"); got != "" {
				t.Errorf("%s %s Last-Modified = %q, want none", method, target, got)
			}
			if w.Header().Get("Content-Security-Policy") == "" {
				t.Errorf("%s %s lost the security headers", method, target)
			}
		}
	}
}

func TestSPACacheRevalidation(t *testing.T) {
	dir, h := newSPA(t)
	tag := spaRequest(h, http.MethodGet, "/app.js").Header().Get("Etag")

	if w := spaRequest(h, http.MethodGet, "/app.js", "If-None-Match", tag); w.Code != http.StatusNotModified {
		t.Errorf("unchanged If-None-Match = %d, want 304", w.Code)
	}

	writeStoreFile(t, dir, "app.js", "// new content")

	for _, header := range [][]string{
		{"If-Modified-Since", epochDate},
		{"If-Unmodified-Since", epochDate},
		{"If-None-Match", tag},
		{"Range", "bytes=0-1", "If-Range", epochDate},
	} {
		w := spaRequest(h, http.MethodGet, "/app.js", header...)
		if w.Code != http.StatusOK || w.Body.String() != "// new content" {
			t.Errorf("%v = %d %q, want 200 with the new content", header, w.Code, w.Body.String())
		}
		if got := w.Header().Get("Etag"); got == "" || got == tag {
			t.Errorf("%v Etag = %q, want a new one", header, got)
		}
	}
}

func TestSPAClearSiteData(t *testing.T) {
	_, h := newSPA(t)
	w := spaRequest(h, http.MethodGet, "/", "If-Modified-Since", epochDate)
	if got := w.Header().Values("Clear-Site-Data"); w.Code != http.StatusOK || len(got) != 1 || got[0] != `"cache"` {
		t.Errorf("stale GET / = %d Clear-Site-Data %q, want 200 and only \"cache\"", w.Code, got)
	}

	static := http.StripPrefix("/_static/", h)
	for name, w := range map[string]*httptest.ResponseRecorder{
		"plain /":        spaRequest(h, http.MethodGet, "/"),
		"etag /":         spaRequest(h, http.MethodGet, "/", "If-None-Match", `"x"`),
		"stale /app.js":  spaRequest(h, http.MethodGet, "/app.js", "If-Modified-Since", epochDate),
		"stale /_static": spaRequest(static, http.MethodGet, "/_static/app.js", "If-Modified-Since", epochDate),
	} {
		if got := w.Header().Get("Clear-Site-Data"); got != "" {
			t.Errorf("%s: Clear-Site-Data = %q, want none", name, got)
		}
	}
}

func TestSPACacheErrorsAndRange(t *testing.T) {
	dir, h := newSPA(t)
	writeStoreFile(t, dir, "js/a.js", "// a")

	for target, code := range map[string]int{
		"/missing.js": http.StatusNotFound,
		"/js/":        http.StatusNotFound,
		"/js":         http.StatusNotFound,
		"/app.js/":    http.StatusMovedPermanently,
		"/index.html": http.StatusMovedPermanently,
	} {
		w := spaRequest(h, http.MethodGet, target)
		if w.Code != code || w.Header().Get("Etag") != "" {
			t.Errorf("GET %s = %d Etag %q, want %d without Etag", target, w.Code, w.Header().Get("Etag"), code)
		}
	}

	w := spaRequest(h, http.MethodGet, "/app.js", "Range", "bytes=3-5")
	if w.Code != http.StatusPartialContent || w.Body.String() != "old" {
		t.Errorf("Range = %d %q, want 206 \"old\"", w.Code, w.Body.String())
	}
	tag := w.Header().Get("Etag")
	if w := spaRequest(h, http.MethodGet, "/app.js", "Range", "bytes=3-5", "If-Range", tag); w.Code != http.StatusPartialContent {
		t.Errorf("Range with matching If-Range = %d, want 206", w.Code)
	}
}

func TestSPACacheLeavesProxiedServicesAlone(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Last-Modified", epochDate)
		_, _ = io.WriteString(w, "backend")
	}))
	defer backend.Close()

	dir, h := newSPA(t)
	router := proxy.NewRouter([]config.ServiceConfig{{ID: "svc", Prefix: "/svc", Target: backend.URL}}, nil)
	front := proxy.RootFallback(router, h, http.Dir(dir))

	// Web app manifests are the one proxied path that needs no session.
	w := spaRequest(front, http.MethodGet, "/svc/app.webmanifest", "If-Modified-Since", epochDate)
	if w.Code != http.StatusOK || w.Body.String() != "backend" {
		t.Fatalf("proxied GET = %d %q", w.Code, w.Body.String())
	}
	if w.Header().Get("Last-Modified") != epochDate {
		t.Errorf("Last-Modified = %q, want the backend's", w.Header().Get("Last-Modified"))
	}
	if got := w.Header().Get("Cache-Control"); got == "no-cache" {
		t.Errorf("Cache-Control = %q on a proxied response", got)
	}
	for _, name := range []string{"Etag", "Clear-Site-Data"} {
		if got := w.Header().Get(name); got != "" {
			t.Errorf("%s = %q on a proxied response", name, got)
		}
	}
}
