package apps

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type fakeTokens map[string]bool

func (f fakeTokens) Validate(t string) bool { return f[t] }

type noSession struct{}

func (noSession) ValidateSession(*http.Request) bool { return false }

func newTestHandler(t *testing.T, max int64) *Handler {
	t.Helper()
	s, err := NewStore(t.TempDir(), max)
	if err != nil {
		t.Fatal(err)
	}
	return NewHandler(s, noSession{}, fakeTokens{"good": true})
}

func do(h http.Handler, method, path, token string, body []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

var apk = append([]byte("PK\x03\x04"), bytes.Repeat([]byte{1}, 100)...)

func TestUploadListDownload(t *testing.T) {
	h := newTestHandler(t, 1<<20)
	rec := do(h, http.MethodPut, "/api/apps/com.example.app/1.2.3?notes=hi", "good", apk)
	if rec.Code != http.StatusCreated {
		t.Fatalf("upload: %d %s", rec.Code, rec.Body)
	}
	var rel Release
	_ = json.Unmarshal(rec.Body.Bytes(), &rel)
	if rel.Size != int64(len(apk)) || rel.Notes != "hi" || len(rel.SHA256) != 64 {
		t.Fatalf("bad release %+v", rel)
	}

	rec = do(h, http.MethodGet, "/api/apps", "good", nil)
	var rels []Release
	_ = json.Unmarshal(rec.Body.Bytes(), &rels)
	if len(rels) != 1 || rels[0].Version != "1.2.3" {
		t.Fatalf("list: %s", rec.Body)
	}

	rec = do(h, http.MethodGet, "/api/apps/com.example.app/1.2.3.apk", "good", nil)
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), apk) {
		t.Fatalf("download: %d", rec.Code)
	}
}

func TestRejections(t *testing.T) {
	h := newTestHandler(t, 50)
	cases := []struct {
		name, method, path, token string
		body                      []byte
		want                      int
	}{
		{"no token", http.MethodGet, "/api/apps", "", nil, 401},
		{"bad token", http.MethodGet, "/api/apps", "nope", nil, 401},
		{"traversal", http.MethodPut, "/api/apps/..%2F..%2Fetc/1", "good", apk[:20], 404},
		{"dotdot id", http.MethodPut, "/api/apps/a..b/1", "good", apk[:20], 400},
		{"not zip", http.MethodPut, "/api/apps/a/1", "good", []byte("hello"), 400},
		{"too large", http.MethodPut, "/api/apps/a/1", "good", apk, 413},
		{"missing", http.MethodGet, "/api/apps/a/9.apk", "good", nil, 404},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rec := do(h, c.method, c.path, c.token, c.body)
			if rec.Code != c.want {
				t.Fatalf("got %d want %d: %s", rec.Code, c.want, strings.TrimSpace(rec.Body.String()))
			}
		})
	}
}
