package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dl_conn/internal/auth"
	"dl_conn/internal/config"
	"dl_conn/internal/nostr"

	gonostr "github.com/nbd-wtf/go-nostr"
	"github.com/nbd-wtf/go-nostr/nip19"
)

func testNpub(t *testing.T) (npub, pub string) {
	t.Helper()
	pub, err := gonostr.GetPublicKey(gonostr.GeneratePrivateKey())
	if err != nil {
		t.Fatal(err)
	}
	npub, err = nip19.EncodePublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return npub, pub
}

// LEGACY-NPUB: the switch is on only while there are npubs, unless said.
func TestLegacyEnabledDefault(t *testing.T) {
	no, yes := false, true
	for _, c := range []struct {
		npubs []string
		set   *bool
		want  bool
	}{
		{nil, nil, false}, {[]string{"npub"}, nil, true},
		{[]string{"npub"}, &no, false}, {nil, &yes, true},
	} {
		cfg := &config.Config{}
		cfg.Nostr.AuthorizedNpubs, cfg.Auth.LegacyNpubs = c.npubs, c.set
		if got := cfg.LegacyEnabled(); got != c.want {
			t.Errorf("npubs=%v set=%v: %v", c.npubs, c.set != nil, got)
		}
	}
}

// LEGACY-NPUB: removing an npub, or turning the switch off, ends what it opened.
func TestLegacyReloadRevokes(t *testing.T) {
	npubA, pubA := testNpub(t)
	npubB, pubB := testNpub(t)
	client, err := nostr.NewClient(gonostr.GeneratePrivateKey(), nil, []string{npubA, npubB}, false)
	if err != nil {
		t.Fatal(err)
	}
	tokens := auth.NewTokenManager(time.Minute)
	sessions := auth.NewSessionManager(time.Hour)
	state := &legacyState{client: client, tokens: tokens, sessions: sessions}
	state.set(true)
	handler := auth.NewAuthHandler(tokens, sessions).WithLegacy(state.enabled.Load)

	login := func(owner string) (*http.Cookie, string) {
		token, _, err := tokens.IssueFor(owner)
		if err != nil {
			t.Fatal(err)
		}
		spare, _, _ := tokens.IssueFor(owner)
		req := httptest.NewRequest(http.MethodGet, "/auth?token="+token, nil)
		rec := httptest.NewRecorder()
		handler.HandleAuth(rec, req)
		for _, c := range rec.Result().Cookies() {
			if c.Name == auth.LegacyCookieName {
				return c, spare
			}
		}
		t.Fatalf("no legacy session: %d", rec.Code)
		return nil, ""
	}
	valid := func(c *http.Cookie) bool {
		req := httptest.NewRequest(http.MethodGet, "/x", nil)
		req.AddCookie(c)
		return sessions.ValidateSession(req)
	}
	a, spareA := login(pubA)
	b, spareB := login(pubB)

	cfg := &config.Config{}
	cfg.Nostr.AuthorizedNpubs = []string{npubB}
	if err := state.reload(cfg); err != nil {
		t.Fatal(err)
	}
	if valid(a) || !valid(b) {
		t.Fatalf("after removing A: a=%v b=%v", valid(a), valid(b))
	}
	if tokens.Validate(spareA) || !tokens.Validate(spareB) {
		t.Fatal("tokens did not follow their owners")
	}

	off := false
	cfg.Auth.LegacyNpubs = &off
	if err := state.reload(cfg); err != nil {
		t.Fatal(err)
	}
	if valid(b) || tokens.Validate(spareB) || state.enabled.Load() {
		t.Fatal("legacy off left access behind")
	}
	token, _, _ := tokens.Issue()
	rec := httptest.NewRecorder()
	handler.HandleAuth(rec, httptest.NewRequest(http.MethodGet, "/auth?token="+token, nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("token with legacy off: %d", rec.Code)
	}
}

func TestNpubsRemove(t *testing.T) {
	npubA, _ := testNpub(t)
	npubB, _ := testNpub(t)
	path := filepath.Join(t.TempDir(), "config.yaml")
	data := "nostr:\n  # keep me\n  authorizedNpubs:\n    - " + npubA + "\n    - " + npubB +
		"\nservices:\n  - id: a\n    name: A\n    prefix: /a\n    target: http://127.0.0.1:8\n"
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	for i, want := range []bool{true, false} {
		got, err := config.RemoveAuthorizedNpub(path, npubA)
		if err != nil || got != want {
			t.Fatalf("call %d: %v %v", i, got, err)
		}
	}
	raw, _ := os.ReadFile(path)
	if strings.Contains(string(raw), npubA) || !strings.Contains(string(raw), npubB) ||
		!strings.Contains(string(raw), "keep me") {
		t.Fatalf("file:\n%s", raw)
	}
}
