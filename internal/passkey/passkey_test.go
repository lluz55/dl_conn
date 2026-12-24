package passkey

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dl_conn/internal/auth"

	"github.com/fxamacker/cbor/v2"
)

const (
	testOrigin = "https://dl.example.ts.net"
	testEmbed  = "https://launcher.example"
	alice      = "aa00000000000000000000000000000000000000000000000000000000000001"
	bob        = "bb00000000000000000000000000000000000000000000000000000000000002"
)

// device is a software authenticator holding one credential.
type device struct {
	key     *ecdsa.PrivateKey
	id      []byte
	counter uint32
	// What the browser would report; tests change them to misbehave.
	origin    string
	topOrigin string
	flags     byte
}

func newDevice(t *testing.T) *device {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	return &device{key: key, id: id, origin: testOrigin, flags: 0x05} // user present + verified
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func (d *device) clientData(typ, challenge string) []byte {
	m := map[string]any{"type": typ, "challenge": challenge, "origin": d.origin, "crossOrigin": d.topOrigin != ""}
	if d.topOrigin != "" {
		m["topOrigin"] = d.topOrigin
	}
	raw, _ := json.Marshal(m)
	return raw
}

func (d *device) authData(flags byte) []byte {
	d.counter++
	rp := sha256.Sum256([]byte("dl.example.ts.net"))
	return binary.BigEndian.AppendUint32(append(rp[:], flags), d.counter)
}

func (d *device) create(t *testing.T, challenge string) map[string]any {
	t.Helper()
	point, err := d.key.PublicKey.Bytes() // 0x04 || X || Y
	if err != nil {
		t.Fatal(err)
	}
	cose, err := cbor.Marshal(map[int]any{1: 2, 3: -7, -1: 1, -2: point[1:33], -3: point[33:]})
	if err != nil {
		t.Fatal(err)
	}
	ad := append(d.authData(d.flags|0x40), make([]byte, 16)...)
	ad = binary.BigEndian.AppendUint16(ad, uint16(len(d.id)))
	ad = append(append(ad, d.id...), cose...)
	att, err := cbor.Marshal(map[string]any{"fmt": "none", "attStmt": map[string]any{}, "authData": ad})
	if err != nil {
		t.Fatal(err)
	}
	return map[string]any{"id": b64(d.id), "rawId": b64(d.id), "type": "public-key", "response": map[string]any{
		"clientDataJSON": b64(d.clientData("webauthn.create", challenge)), "attestationObject": b64(att),
	}}
}

func (d *device) get(t *testing.T, challenge string) map[string]any {
	t.Helper()
	ad, cd := d.authData(d.flags), d.clientData("webauthn.get", challenge)
	cdHash := sha256.Sum256(cd)
	sum := sha256.Sum256(append(append([]byte{}, ad...), cdHash[:]...))
	sig, err := ecdsa.SignASN1(rand.Reader, d.key, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return map[string]any{"id": b64(d.id), "rawId": b64(d.id), "type": "public-key", "response": map[string]any{
		"clientDataJSON": b64(cd), "authenticatorData": b64(ad), "signature": b64(sig),
	}}
}

type env struct {
	t     *testing.T
	store *Store
	sm    *auth.SessionManager
	h     *Handler
}

func newEnv(t *testing.T) *env {
	t.Helper()
	sm := auth.NewSessionManagerWithOptions(time.Hour, auth.Options{
		EmbedOrigin: testEmbed,
		Passkey:     &auth.PasskeyPolicy{ExemptPrefixes: []string{"/store"}, SensitiveIdle: time.Hour},
	})
	st := NewStore(filepath.Join(t.TempDir(), "passkeys.json"))
	h, err := NewHandler(st, sm, testOrigin)
	if err != nil {
		t.Fatal(err)
	}
	return &env{t, st, sm, h}
}

// login is the Nostr half: a live session that no passkey has verified.
func (e *env) login(pubKey string) string {
	return e.sm.CreateSessionFor(httptest.NewRequest("POST", "/auth", nil), pubKey)
}

func withCookie(r *http.Request, session string) *http.Request {
	if session != "" {
		r.AddCookie(&http.Cookie{Name: "dl_conn_session", Value: session})
	}
	return r
}

func (e *env) post(action, session string, body any) (int, map[string]any, *http.Response) {
	e.t.Helper()
	raw, _ := json.Marshal(body)
	r := withCookie(httptest.NewRequest("POST", auth.PasskeyPath+action, bytes.NewReader(raw)), session)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		e.t.Fatalf("%s: body %q is not JSON", action, w.Body.String())
	}
	return w.Code, out, w.Result()
}

func challengeOf(t *testing.T, out map[string]any) string {
	t.Helper()
	pk, _ := out["publicKey"].(map[string]any)
	c, _ := pk["challenge"].(string)
	if c == "" {
		t.Fatalf("no challenge in %v", out)
	}
	return c
}

// enroll registers d for pubKey and returns the recovery codes shown.
func (e *env) enroll(pubKey string, d *device) []string {
	e.t.Helper()
	code, err := e.store.CreateEnrollment(pubKey, "test", time.Minute)
	if err != nil {
		e.t.Fatal(err)
	}
	status, out, _ := e.post("register/begin", "", map[string]string{"code": code})
	if status != 200 {
		e.t.Fatalf("register/begin = %d %v", status, out)
	}
	status, out, _ = e.post("register/finish", "", map[string]any{"code": code, "credential": d.create(e.t, challengeOf(e.t, out))})
	if status != 200 {
		e.t.Fatalf("register/finish = %d %v", status, out)
	}
	var codes []string
	if list, ok := out["recoveryCodes"].([]any); ok {
		for _, c := range list {
			codes = append(codes, c.(string))
		}
	}
	return codes
}

// verify runs the login ceremony and returns the status and session cookie.
func (e *env) verify(session string, d *device) (int, string) {
	e.t.Helper()
	status, out, _ := e.post("login/begin", session, nil)
	if status != 200 {
		return status, ""
	}
	status, _, res := e.post("login/finish", session, d.get(e.t, challengeOf(e.t, out)))
	for _, c := range res.Cookies() {
		if c.Name == "dl_conn_session" {
			return status, c.Value
		}
	}
	return status, ""
}

func (e *env) full(session string) bool {
	return e.sm.ValidateSession(withCookie(httptest.NewRequest("GET", "/x", nil), session))
}

func TestLogin_VerifiesAndRotatesTheSession(t *testing.T) {
	e, d := newEnv(t), newDevice(t)
	if codes := e.enroll(alice, d); len(codes) != recoveryCodeCount {
		t.Fatalf("got %d recovery codes, want %d", len(codes), recoveryCodeCount)
	}
	before := e.login(alice)
	if e.full(before) {
		t.Fatal("the Nostr login alone must not open the daemon")
	}
	status, after := e.verify(before, d)
	if status != 200 || after == "" || after == before {
		t.Fatalf("verify = %d, cookie %q; want 200 and a new session ID", status, after)
	}
	if !e.full(after) {
		t.Error("verified session is refused")
	}
	if e.full(before) {
		t.Error("the pre-verification session ID still works")
	}
	u, _ := e.store.User(alice)
	if u.Credentials[0].LastUsedAt.IsZero() || u.Credentials[0].Data.Authenticator.SignCount != 2 {
		t.Errorf("use not recorded: %+v", u.Credentials[0].Data.Authenticator)
	}
}

func TestLogin_Rejections(t *testing.T) {
	e, d, other := newEnv(t), newDevice(t), newDevice(t)
	e.enroll(alice, d)
	e.enroll(bob, other)

	cases := []struct {
		name string
		use  func() *device
	}{
		{"another user's passkey", func() *device { return other }},
		{"unregistered passkey", func() *device { return newDevice(t) }},
		{"right ID, wrong key", func() *device { f := newDevice(t); f.id = d.id; return f }},
		{"another origin", func() *device { c := *d; c.origin = "https://evil.example"; return &c }},
		{"framed by another site", func() *device { c := *d; c.topOrigin = "https://evil.example"; return &c }},
		{"user not verified", func() *device { c := *d; c.flags = 0x01; return &c }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := e.login(alice)
			status, cookie := e.verify(s, tc.use())
			if status != http.StatusForbidden || cookie != "" || e.full(s) {
				t.Errorf("status = %d cookie = %q full = %v, want a refusal", status, cookie, e.full(s))
			}
		})
	}
	t.Run("cloned authenticator", func(t *testing.T) {
		clone := *d
		if status, _ := e.verify(e.login(alice), d); status != 200 {
			t.Fatalf("original = %d", status)
		}
		if status, _ := e.verify(e.login(alice), &clone); status != http.StatusForbidden {
			t.Errorf("clone = %d, want 403", status)
		}
	})
}

func TestLogin_ChallengeIsSingleUseAndSessionBound(t *testing.T) {
	e, d := newEnv(t), newDevice(t)
	e.enroll(alice, d)
	victim, attacker := e.login(alice), e.login(alice)

	_, out, _ := e.post("login/begin", victim, nil)
	answer := d.get(t, challengeOf(t, out))
	if status, _, _ := e.post("login/finish", attacker, answer); status == 200 {
		t.Error("an answer was accepted on a session that did not ask for it")
	}
	if status, _, _ := e.post("login/finish", victim, answer); status != 200 {
		t.Fatalf("legitimate answer = %d", status)
	}
	again := e.login(alice)
	if status, _, _ := e.post("login/finish", again, answer); status == 200 {
		t.Error("a used answer was accepted again")
	}
}

func TestLogin_InsideTheLauncherFrame(t *testing.T) {
	e, d := newEnv(t), newDevice(t)
	e.enroll(alice, d)
	r := httptest.NewRequest("POST", "/auth", nil)
	r.Header.Set("Origin", testEmbed)
	r.Header.Set("Sec-Fetch-Mode", "navigate")
	r.Header.Set("Sec-Fetch-Dest", "iframe")
	id := e.sm.CreateSessionFor(r, alice)

	d.topOrigin = testEmbed
	call := func(action string, body any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(body)
		r := httptest.NewRequest("POST", auth.PasskeyPath+action, bytes.NewReader(raw))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		r.AddCookie(&http.Cookie{Name: auth.EmbedCookieName, Value: id})
		w := httptest.NewRecorder()
		e.h.ServeHTTP(w, r)
		return w
	}
	var out map[string]any
	_ = json.Unmarshal(call("login/begin", nil).Body.Bytes(), &out)
	w := call("login/finish", d.get(t, challengeOf(t, out)))
	cookies := w.Result().Cookies()
	if w.Code != 200 || len(cookies) != 1 || cookies[0].Name != auth.EmbedCookieName || !cookies[0].Partitioned {
		t.Errorf("status = %d cookies = %v, want 200 and a rotated embed cookie", w.Code, cookies)
	}
}

func TestLogin_WithoutSessionOrPasskey(t *testing.T) {
	e := newEnv(t)
	if status, out, _ := e.post("login/begin", "", nil); status != 401 || out["error"] != "no_session" {
		t.Errorf("no session: %d %v", status, out)
	}
	if status, out, _ := e.post("login/begin", e.login(alice), nil); status != 409 || out["error"] != "no_passkey" {
		t.Errorf("no passkey: %d %v", status, out)
	}
}

func TestRecoveryCode_WorksOnceForItsOwner(t *testing.T) {
	e := newEnv(t)
	codes := e.enroll(alice, newDevice(t))
	e.enroll(bob, newDevice(t))

	if status, _, _ := e.post("recover", e.login(bob), map[string]string{"code": codes[0]}); status != 403 {
		t.Errorf("another user's code = %d, want 403", status)
	}
	if status, _, _ := e.post("recover", e.login(alice), map[string]string{"code": ""}); status != 403 {
		t.Errorf("empty code = %d, want 403", status)
	}
	typed := " " + strings.ToUpper(strings.ReplaceAll(codes[0], "-", " ")) + " "
	if status, _, _ := e.post("recover", e.login(alice), map[string]string{"code": typed}); status != 200 {
		t.Errorf("own code = %d, want 200", status)
	}
	if status, _, _ := e.post("recover", e.login(alice), map[string]string{"code": codes[0]}); status != 403 {
		t.Errorf("reused code = %d, want 403", status)
	}
}

func TestEnrollment_CodeIsRequiredSingleUseAndExpires(t *testing.T) {
	e, d := newEnv(t), newDevice(t)
	if status, _, _ := e.post("register/begin", e.login(alice), map[string]string{"code": "guess"}); status != 403 {
		t.Errorf("guessed code = %d, want 403", status)
	}
	expired, _ := e.store.CreateEnrollment(alice, "old", -time.Second)
	if status, _, _ := e.post("register/begin", "", map[string]string{"code": expired}); status != 403 {
		t.Errorf("expired code = %d, want 403", status)
	}

	code, _ := e.store.CreateEnrollment(alice, "phone", time.Minute)
	_, out, _ := e.post("register/begin", "", map[string]string{"code": code})
	body := map[string]any{"code": code, "credential": d.create(t, challengeOf(t, out))}
	if status, _, _ := e.post("register/finish", "", body); status != 200 {
		t.Fatalf("register/finish = %d", status)
	}
	if status, _, _ := e.post("register/finish", "", body); status != 403 {
		t.Errorf("reused code = %d, want 403", status)
	}
	if codes := e.enroll(alice, newDevice(t)); len(codes) != 0 {
		t.Error("a second passkey must not replace the recovery codes")
	}
	raw, _ := os.ReadFile(e.store.path)
	if bytes.Contains(raw, []byte(code)) {
		t.Error("the enrollment code is stored in the clear")
	}
}

func TestRevoke_StopsThePasskey(t *testing.T) {
	e, d := newEnv(t), newDevice(t)
	e.enroll(alice, d)
	if _, err := e.store.Revoke(""); err == nil {
		t.Error("an empty prefix must not match")
	}
	s := e.login(alice)
	_, out, _ := e.post("login/begin", s, nil)
	if _, err := e.store.Revoke(b64(d.id)[:8]); err != nil {
		t.Fatal(err)
	}
	if status, _, _ := e.post("login/finish", s, d.get(t, challengeOf(t, out))); status == 200 || e.full(s) {
		t.Error("a passkey revoked during the ceremony was accepted")
	}
	if status, out, _ := e.post("login/begin", s, nil); status != 409 {
		t.Errorf("after revoke: %d %v, want 409", status, out)
	}
}

func TestStore_BrokenFileFailsClosed(t *testing.T) {
	e := newEnv(t)
	if err := os.WriteFile(e.store.path, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if status, _, _ := e.post("login/begin", e.login(alice), nil); status != 500 {
		t.Errorf("status = %d, want 500", status)
	}
	if _, err := e.store.CreateEnrollment(alice, "x", time.Minute); err == nil {
		t.Error("a broken file must not be overwritten")
	}
}

func TestStore_FileIsPrivate(t *testing.T) {
	e := newEnv(t)
	e.enroll(alice, newDevice(t))
	st, err := os.Stat(e.store.path)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v err = %v, want 0600", st.Mode(), err)
	}
}

func TestAPI_RefusesNonJSONAndGet(t *testing.T) {
	e := newEnv(t)
	r := withCookie(httptest.NewRequest("POST", auth.PasskeyPath+"recover", strings.NewReader("code=x")), e.login(alice))
	r.Header.Set("Content-Type", "text/plain")
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	if w.Code != http.StatusUnsupportedMediaType {
		t.Errorf("text/plain = %d, want 415", w.Code)
	}
	w = httptest.NewRecorder()
	e.h.ServeHTTP(w, httptest.NewRequest("GET", auth.PasskeyPath+"login/begin", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET = %d, want 405", w.Code)
	}
}

func TestPage_FramedOnlyByTheLauncher(t *testing.T) {
	e := newEnv(t)
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, httptest.NewRequest("GET", auth.PasskeyPath+"?next=/frigate/", nil))
	if csp := w.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'self' "+testEmbed) {
		t.Errorf("CSP = %q", csp)
	}
}
