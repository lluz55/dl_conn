package auth

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

const testEmbedOrigin = "https://lluz55.github.io"

func newEmbedSessions() *SessionManager {
	return NewSessionManagerWithOptions(time.Hour, Options{AnonymizeLogs: true, EmbedOrigin: testEmbedOrigin})
}

// frameRedemption builds the request a browser sends when the embedding page
// submits the /auth form into its <iframe>.
func frameRedemption(token, origin string) *http.Request {
	body := url.Values{"token": {token}, "redirect": {"/frigate/review"}}.Encode()
	r := httptest.NewRequest(http.MethodPost, "/auth", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Sec-Fetch-Mode", "navigate")
	r.Header.Set("Sec-Fetch-Dest", "iframe")
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	r.Header.Set("Origin", origin)
	return r
}

func findCookie(cookies []*http.Cookie, name string) *http.Cookie {
	for _, c := range cookies {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func TestEmbedRedemptionIssuesPartitionedCookie(t *testing.T) {
	sm := newEmbedSessions()
	tm := NewTokenManager(time.Minute)
	h := NewAuthHandler(tm, sm)
	token, _, _ := tm.Issue()

	w := httptest.NewRecorder()
	h.HandleAuth(w, frameRedemption(token, testEmbedOrigin))

	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/frigate/review" {
		t.Fatalf("status = %d location = %q, want 303 to /frigate/review", w.Code, w.Header().Get("Location"))
	}
	cookies := w.Result().Cookies()
	if findCookie(cookies, "dl_conn_session") != nil {
		t.Error("frame redemption set the top-level session cookie")
	}
	c := findCookie(cookies, EmbedCookieName)
	if c == nil {
		t.Fatal("no embed cookie issued")
	}
	if c.SameSite != http.SameSiteNoneMode || !c.Partitioned || !c.Secure || !c.HttpOnly || c.Path != "/" {
		t.Errorf("embed cookie attrs = %+v, want None+Partitioned+Secure+HttpOnly at /", c)
	}
}

func TestEmbedRedemptionFromOtherOriginIsNotEmbedded(t *testing.T) {
	sm := newEmbedSessions()
	tm := NewTokenManager(time.Minute)
	h := NewAuthHandler(tm, sm)
	token, _, _ := tm.Issue()

	w := httptest.NewRecorder()
	h.HandleAuth(w, frameRedemption(token, "https://evil.example"))

	if findCookie(w.Result().Cookies(), EmbedCookieName) != nil {
		t.Fatal("a frame on a foreign origin was issued the embed cookie")
	}
}

func TestEmbedRedemptionFailureTellsTheEmbeddingPage(t *testing.T) {
	sm := newEmbedSessions()
	h := NewAuthHandler(NewTokenManager(time.Minute), sm)

	w := httptest.NewRecorder()
	h.HandleAuth(w, frameRedemption("spent-or-unknown", testEmbedOrigin))

	if w.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, FrameBridgePath) || !strings.Contains(body, `data-auth-required="/frigate/review"`) {
		t.Errorf("body = %q, want the frame bridge announcing /frigate/review", body)
	}
	if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'self' "+testEmbedOrigin) {
		t.Errorf("CSP = %q, want frame-ancestors for the embedding origin", csp)
	}
}

func TestEmbedCookieOnlyOnNonCSRFRequests(t *testing.T) {
	sm := newEmbedSessions()
	id := sm.CreateSession(httptest.NewRequest(http.MethodGet, "/", nil))

	req := func(method string, headers map[string]string) *http.Request {
		r := httptest.NewRequest(method, "/frigate/api/events", nil)
		r.AddCookie(&http.Cookie{Name: EmbedCookieName, Value: id})
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		return r
	}
	cases := []struct {
		name    string
		r       *http.Request
		allowed bool
	}{
		{"same-origin fetch from the framed app", req("POST", map[string]string{"Sec-Fetch-Site": "same-origin", "Sec-Fetch-Mode": "cors"}), true},
		{"same-origin websocket", req("GET", map[string]string{"Sec-Fetch-Site": "same-origin", "Sec-Fetch-Mode": "websocket", "Upgrade": "websocket"}), true},
		{"frame GET navigation", req("GET", map[string]string{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "iframe"}), true},
		{"cross-site fetch", req("POST", map[string]string{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "cors"}), false},
		{"cross-site POST into a frame", req("POST", map[string]string{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "iframe"}), false},
		{"same-site (another tunnel)", req("GET", map[string]string{"Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "cors"}), false},
		{"no fetch metadata, no Origin", req("POST", nil), false},
		{"no fetch metadata, foreign Origin", req("POST", map[string]string{"Origin": "https://evil.example"}), false},
		{"no fetch metadata, own Origin", req("POST", map[string]string{"Origin": "http://example.com"}), true},
	}
	for _, tc := range cases {
		if got := sm.ValidateSession(tc.r); got != tc.allowed {
			t.Errorf("%s: ValidateSession = %v, want %v", tc.name, got, tc.allowed)
		}
	}
}

func TestEmbedCookieIgnoredWhenEmbeddingOff(t *testing.T) {
	sm := NewSessionManager(time.Hour)
	id := sm.CreateSession(httptest.NewRequest(http.MethodGet, "/", nil))
	r := httptest.NewRequest(http.MethodGet, "/frigate/", nil)
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	r.AddCookie(&http.Cookie{Name: EmbedCookieName, Value: id})
	if sm.ValidateSession(r) {
		t.Fatal("embed cookie accepted with embedding disabled")
	}
}
