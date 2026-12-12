package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestNoDirListing: files and directories with an index.html are served, a
// bare directory is a 404 rather than a listing of its contents.
func TestNoDirListing(t *testing.T) {
	dir := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(filepath.Join(dir, "index.html"), []byte("<html>spa</html>"), 0o644))
	must(os.MkdirAll(filepath.Join(dir, "js"), 0o755))
	must(os.WriteFile(filepath.Join(dir, "js", "app.js"), []byte("// js"), 0o644))

	srv := http.FileServer(noDirListing{http.Dir(dir)})
	get := func(p string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, httptest.NewRequest(http.MethodGet, p, nil))
		return w
	}

	if w := get("/"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "spa") {
		t.Errorf("GET / = %d %q, want the index", w.Code, w.Body.String())
	}
	if w := get("/js/app.js"); w.Code != http.StatusOK {
		t.Errorf("GET /js/app.js = %d, want 200", w.Code)
	}
	if w := get("/js/"); w.Code != http.StatusNotFound || strings.Contains(w.Body.String(), "app.js") {
		t.Errorf("GET /js/ = %d %q, want 404 without a listing", w.Code, w.Body.String())
	}
}
