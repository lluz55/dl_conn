package auth

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func passkeyManager(maxAge time.Duration) *SessionManager {
	return NewSessionManagerWithOptions(time.Hour, Options{MaxAge: maxAge, Passkey: &PasskeyPolicy{
		ExemptPrefixes:    []string{"/store"},
		SensitivePrefixes: []string{"/zellij"},
		SensitiveIdle:     time.Hour,
	}})
}

func sessionRequest(id string) *http.Request {
	r := httptest.NewRequest("GET", "/x", nil)
	r.AddCookie(&http.Cookie{Name: "dl_conn_session", Value: id})
	return r
}

func TestNeedFor(t *testing.T) {
	sm := passkeyManager(0)
	for prefix, want := range map[string]Need{
		"/store": NeedSession, "/storefront": NeedVerified, "/frigate": NeedVerified,
		"/zellij": NeedRecent, "/zellij2": NeedVerified,
	} {
		if got := sm.NeedFor(prefix); got != want {
			t.Errorf("NeedFor(%q) = %v, want %v", prefix, got, want)
		}
	}
	if got := NewSessionManager(time.Hour).NeedFor("/zellij"); got != NeedSession {
		t.Errorf("without a policy NeedFor = %v, want NeedSession", got)
	}
}

func TestAuthorize_Levels(t *testing.T) {
	sm := passkeyManager(0)
	id := sm.CreateSessionFor(httptest.NewRequest("GET", "/", nil), "pub")
	check := func(when string, id string, want ...Verdict) {
		t.Helper()
		for need, v := range want {
			if got := sm.Authorize(sessionRequest(id), Need(need)); got != v {
				t.Errorf("%s: need %d = %v, want %v", when, need, got, v)
			}
		}
	}
	check("no session", "nope", Denied, Denied, Denied)
	check("Nostr login only", id, Granted, PasskeyNeeded, PasskeyNeeded)

	w := httptest.NewRecorder()
	if !sm.MarkVerified(w, sessionRequest(id), id, "cred") {
		t.Fatal("MarkVerified failed")
	}
	id = w.Result().Cookies()[0].Value
	check("verified", id, Granted, Granted, Granted)

	sm.mu.Lock()
	sm.sessions[id].sensitiveAt = time.Now().Add(-2 * time.Hour)
	sm.mu.Unlock()
	check("sensitive window over", id, Granted, Granted, PasskeyNeeded)

	w = httptest.NewRecorder()
	if !sm.MarkVerified(w, sessionRequest(id), id, "cred") || len(w.Result().Cookies()) != 0 {
		t.Error("a repeated check must keep the session ID")
	}
	check("checked again", id, Granted, Granted, Granted)
}

func TestSession_AbsoluteLifetime(t *testing.T) {
	sm := passkeyManager(12 * time.Hour)
	id := sm.CreateSessionFor(httptest.NewRequest("GET", "/", nil), "pub")
	sm.mu.Lock()
	sm.sessions[id].CreatedAt = time.Now().Add(-13 * time.Hour) // still active: LastSeen is now
	sm.mu.Unlock()
	if v := sm.Authorize(sessionRequest(id), NeedSession); v != Denied {
		t.Errorf("verdict = %v, want Denied past the absolute lifetime", v)
	}
}

func TestPrune(t *testing.T) {
	sm := passkeyManager(0)
	r := httptest.NewRequest("GET", "/", nil)
	keep, drop := sm.CreateSessionFor(r, "keep"), sm.CreateSessionFor(r, "drop")
	if n := sm.Prune(func(s Session) bool { return s.PubKey == "keep" }); n != 1 {
		t.Errorf("pruned %d, want 1", n)
	}
	if sm.Authorize(sessionRequest(keep), NeedSession) != Granted || sm.Authorize(sessionRequest(drop), NeedSession) != Denied {
		t.Error("the wrong session was pruned")
	}
}

// TestHandleAuth_PasskeyLanding covers where each kind of client lands after
// the Nostr login, and that the session inherits the token's identity.
func TestHandleAuth_PasskeyLanding(t *testing.T) {
	sm := passkeyManager(0)
	tm := NewTokenManager(time.Minute)
	h := NewAuthHandler(tm, sm)

	redeem := func(redirect string) *httptest.ResponseRecorder {
		token, _, _ := tm.IssueFor("pub")
		body := url.Values{"token": {token}, "redirect": {redirect}}.Encode()
		r := httptest.NewRequest("POST", "/auth", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Sec-Fetch-Mode", "navigate")
		r.Header.Set("Sec-Fetch-Dest", "document")
		w := httptest.NewRecorder()
		h.HandleAuth(w, r)
		return w
	}
	w := redeem("/frigate/?a=1")
	if loc := w.Header().Get("Location"); loc != "/auth/passkey/?next=%2Ffrigate%2F%3Fa%3D1" {
		t.Errorf("Location = %q, want the passkey page", loc)
	}
	s, ok := sm.Current(sessionRequest(w.Result().Cookies()[0].Value))
	if !ok || s.PubKey != "pub" || s.Verified {
		t.Errorf("session = %+v, want pub, unverified", s)
	}
	if loc := redeem("/store/apps").Header().Get("Location"); loc != "/store/apps" {
		t.Errorf("Location = %q, want the exempt destination", loc)
	}

	// The native store client: token in a header, no browser involved.
	token, _, _ := tm.IssueFor("pub")
	r := httptest.NewRequest("POST", "/auth", nil)
	r.Header.Set(TokenHeader, token)
	w = httptest.NewRecorder()
	h.HandleAuth(w, r)
	if w.Code != http.StatusOK || len(w.Result().Cookies()) != 1 {
		t.Errorf("header redemption = %d with %d cookies, want 200 with 1", w.Code, len(w.Result().Cookies()))
	}
}
