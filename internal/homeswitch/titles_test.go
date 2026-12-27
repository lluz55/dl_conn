package homeswitch

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"dl_conn/internal/auth"
	"dl_conn/internal/config"
	"dl_conn/internal/store"
)

type memoryTitles struct {
	mu     sync.Mutex
	titles map[string]string
	err    error
}

func (m *memoryTitles) SwitchTitles() (map[string]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return maps.Clone(m.titles), nil
}

func (m *memoryTitles) SetSwitchTitle(id, title string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err == nil {
		m.titles[id] = title
	}
	return m.err
}

func (m *memoryTitles) DeleteSwitchTitle(id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err == nil {
		delete(m.titles, id)
	}
	return m.err
}

func names(c *Client) string {
	list, _ := c.List()
	out := make([]string, 0, len(list))
	for _, s := range list {
		out = append(out, s.Name)
	}
	return strings.Join(out, ",")
}

func titledClient(t *testing.T, s TitleStore, devices ...config.HomeSwitchDevice) *Client {
	t.Helper()
	c := startClient(t, devices...)
	// Run is already going: take the lock that guards what WithTitles writes.
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.WithTitles(s)
}

func TestTitlePrecedenceAndReset(t *testing.T) {
	m := &memoryTitles{titles: map[string]string{"gone/state": "Kept"}}
	c := titledClient(t, m, config.HomeSwitchDevice{Device: "hall", Endpoint: "l1", Name: "Corredor"})

	s, err := c.SetTitle("0x2/state_l1", "  abajur / teto ")
	if err != nil || s.Name != "abajur / teto" || s.DefaultName != "Corredor" || s.On == nil {
		t.Fatalf("set: %+v, %v", s, err)
	}
	// Only that gang changes, and the list is sorted by the shown name.
	if got := names(c); got != "abajur / teto,Bedroom,Dead,Hall 2,Server plug" {
		t.Fatalf("names = %s", got)
	}
	if s, err = c.Set(context.Background(), "0x2/state_l1", true, false); err != nil || s.Name != "abajur / teto" {
		t.Fatalf("set keeps the title: %+v, %v", s, err)
	}

	for _, reset := range []string{"   ", "Corredor"} {
		if _, err := c.SetTitle("0x2/state_l1", "Outro"); err != nil {
			t.Fatal(err)
		}
		s, err = c.SetTitle("0x2/state_l1", reset)
		if err != nil || s.Name != "Corredor" {
			t.Fatalf("reset %q: %+v, %v", reset, s, err)
		}
		if got, _ := m.SwitchTitles(); !maps.Equal(got, map[string]string{"gone/state": "Kept"}) {
			t.Fatalf("stored after %q: %v", reset, got)
		}
	}
}

func TestTitleRefusals(t *testing.T) {
	m := &memoryTitles{titles: map[string]string{}}
	c := titledClient(t, m)
	for _, title := range []string{strings.Repeat("é", maxTitleRunes+1), "a\nb", "a\x00b"} {
		if _, err := c.SetTitle("0x1/state", title); !errors.Is(err, ErrBadTitle) {
			t.Fatalf("%q: %v", title, err)
		}
	}
	if _, err := c.SetTitle("0x1/state", strings.Repeat("é", maxTitleRunes)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.SetTitle("0x9/state", "x"); !errors.Is(err, ErrUnknown) {
		t.Fatalf("unknown: %v", err)
	}

	before := names(c)
	m.err = errors.New("disk full")
	for _, title := range []string{"Novo", ""} {
		if _, err := c.SetTitle("0x1/state", title); !errors.Is(err, ErrTitleNotSaved) {
			t.Fatalf("failing store: %v", err)
		}
	}
	if names(c) != before {
		t.Fatalf("memory changed: %s", names(c))
	}

	// Without a store, everything else keeps working.
	bare := startClient(t)
	if _, err := bare.SetTitle("0x1/state", "x"); !errors.Is(err, ErrTitlesUnavailable) {
		t.Fatalf("nil store: %v", err)
	}
	if _, err := bare.Set(context.Background(), "0x1/state", false, false); err != nil {
		t.Fatal(err)
	}
}

func TestTitleSurvivesRestartReconnectAndRename(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.db")
	db, err := store.New(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()

	b := newPairingBridge(t)
	start := func() *Client {
		c := NewClient(config.HomeSwitchesConfig{URL: b.url}).WithTitles(db)
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		go c.Run(ctx)
		waitFor(t, "the seeded state", func() bool { s, ok := find(c, "0x1/state"); return ok && s.On != nil })
		return c
	}
	c := start()
	if _, err := c.SetTitle("0x1/state", "Quarto"); err != nil {
		t.Fatal(err)
	}

	// Disconnected: the id is still known.
	b.mu.Lock()
	conn := b.conn
	b.mu.Unlock()
	_ = conn.Close()
	waitFor(t, "the drop", func() bool { _, connected := c.List(); return !connected })
	if _, err := c.SetTitle("0x1/state", "Quarto 2"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the reconnect", func() bool {
		s, _ := find(c, "0x1/state")
		_, connected := c.List()
		return connected && s.On != nil
	})

	b.push("bridge/devices", `[`+strings.Replace(oldEntry, "switch.bedroom", "renamed", 1)+`]`)
	waitFor(t, "the rename", func() bool { s, _ := find(c, "0x1/state"); return s.DefaultName == "Renamed" })
	if s, _ := find(c, "0x1/state"); s.Name != "Quarto 2" {
		t.Fatalf("after rename: %+v", s)
	}

	if s, _ := find(start(), "0x1/state"); s.Name != "Quarto 2" {
		t.Fatalf("after restart: %+v", s)
	}
}

func TestTitleHandler(t *testing.T) {
	m := &memoryTitles{titles: map[string]string{}}
	c := titledClient(t, m)
	sm := auth.NewSessionManager(time.Hour)
	tm := auth.NewTokenManager(time.Minute)
	h := NewHandler(c, sm, tm, time.Hour)

	do := func(h *Handler, method, path, body, bearer string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if bearer != "" {
			r.Header.Set("Authorization", "Bearer "+bearer)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	expect := func(h *Handler, code int, method, body, bearer string) string {
		t.Helper()
		w := do(h, method, TitlePath, body, bearer)
		if w.Code != code {
			t.Fatalf("%s %s = %d %s, want %d", method, body, w.Code, w.Body, code)
		}
		return w.Body.String()
	}
	keyFor := func(h *Handler) string {
		token, _, _ := tm.Issue()
		_, after, _ := strings.Cut(do(h, http.MethodPost, KeyPath, "", token).Body.String(), `"key":"`)
		key, _, _ := strings.Cut(after, `"`)
		return key
	}
	key := keyFor(h)
	body := `{"id":"0x1/state","title":"Quarto"}`
	token, _, _ := tm.Issue()

	expect(h, 401, "POST", body, "")
	expect(h, 401, "POST", body, token)
	expect(h, 405, "GET", "", key)
	expect(h, 204, "OPTIONS", "", "")
	expect(NewHandler(nil, sm, tm, time.Hour), 404, "POST", body, key)
	if got, _ := m.SwitchTitles(); len(got) != 0 {
		t.Fatalf("a refused request wrote: %v", got)
	}

	expect(h, 400, "POST", `{"id":"0x1/state"}`, key)
	expect(h, 400, "POST", `{"title":"x"}`, key)
	expect(h, 400, "POST", `{"id":"0x1/state","title":"a\tb"}`, key)
	expect(h, 400, "POST", `{"id":"0x1/state","title":"`+strings.Repeat("a", maxBodyBytes)+`"}`, key)
	expect(h, 404, "POST", `{"id":"0x9/state","title":"x"}`, key)
	if got := expect(h, 200, "POST", body, key); !strings.Contains(got, `"name":"Quarto","defaultName":"Bedroom"`) {
		t.Fatal(got)
	}
	if got := do(h, "GET", Path, "", key).Body.String(); !strings.Contains(got, `"name":"Quarto"`) {
		t.Fatal(got)
	}
	m.err = errors.New("secret sqlite detail")
	if got := expect(h, 500, "POST", `{"id":"0x1/state","title":""}`, key); strings.Contains(got, "sqlite") {
		t.Fatal("store error echoed: " + got)
	}

	bare := NewHandler(startClient(t), sm, tm, time.Hour)
	expect(bare, 503, "POST", body, keyFor(bare))
}
