package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestSessionCookieFetchSite pins which requests the Lax session cookie may
// authenticate. Same-site origins (other nodes of the tailnet under ts.net,
// sibling subdomains of a named tunnel zone) receive Lax cookies from the
// browser, so the server refuses them for anything but a safe navigation.
func TestSessionCookieFetchSite(t *testing.T) {
	sm := NewSessionManager(time.Hour)
	seed := httptest.NewRequest("GET", "/", nil)
	seed.RemoteAddr = "127.0.0.1:1000"
	id := sm.CreateSession(seed)

	cases := []struct {
		name    string
		method  string
		headers map[string]string
		want    bool
	}{
		{"no metadata, no origin (curl, native app)", "GET", nil, true},
		{"same-origin fetch", "POST", map[string]string{"Sec-Fetch-Site": "same-origin", "Sec-Fetch-Mode": "cors"}, true},
		{"user-initiated navigation", "GET", map[string]string{"Sec-Fetch-Site": "none", "Sec-Fetch-Mode": "navigate"}, true},
		{"cross-site link click (launcher card)", "GET", map[string]string{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "navigate"}, true},
		{"same-site link click", "GET", map[string]string{"Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "navigate"}, true},
		{"same-site fetch (CORS read of telemetry)", "GET", map[string]string{"Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "cors"}, false},
		{"same-site form POST", "POST", map[string]string{"Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "navigate"}, false},
		{"same-site websocket (Firefox)", "GET", map[string]string{"Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "websocket", "Upgrade": "websocket"}, false},
		{"websocket without metadata, own origin (Chromium)", "GET", map[string]string{"Origin": "https://dl.example", "Upgrade": "websocket"}, true},
		{"websocket without metadata, sibling origin", "GET", map[string]string{"Origin": "https://n100.example", "Upgrade": "websocket"}, false},
		{"opaque origin", "POST", map[string]string{"Origin": "null"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, "https://dl.example/frigate/api", nil)
			r.RemoteAddr = "127.0.0.1:2000"
			r.AddCookie(&http.Cookie{Name: "dl_conn_session", Value: id})
			for k, v := range tc.headers {
				r.Header.Set(k, v)
			}
			if got := sm.ValidateSession(r); got != tc.want {
				t.Errorf("ValidateSession = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestSessionBearerUnaffectedByFetchSite: the Authorization header is not
// ambient, so it is not a CSRF vector and keeps working from any context.
func TestSessionBearerUnaffectedByFetchSite(t *testing.T) {
	sm := NewSessionManager(time.Hour)
	seed := httptest.NewRequest("GET", "/", nil)
	seed.RemoteAddr = "127.0.0.1:1000"
	id := sm.CreateSession(seed)

	r := httptest.NewRequest("GET", "https://dl.example/api/host/telemetry", nil)
	r.RemoteAddr = "127.0.0.1:2000"
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	r.Header.Set("Sec-Fetch-Mode", "cors")
	r.Header.Set("Authorization", "Bearer "+id)
	if !sm.ValidateSession(r) {
		t.Fatal("bearer session refused on a cross-site request")
	}
}
