package devicelink_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"dl_conn/internal/auth"
	"dl_conn/internal/config"
	"dl_conn/internal/devicelink"
	"dl_conn/internal/proxy"

	"github.com/gorilla/websocket"
	"github.com/lluz55/dl_framework_nostr/pkg/link"
	"github.com/lluz55/dl_framework_nostr/pkg/linkserver"
	gonostr "github.com/nbd-wtf/go-nostr"
)

const embedOrigin = "https://launcher.example"

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }

func (c *clock) add(d time.Duration) { c.mu.Lock(); c.now = c.now.Add(d); c.mu.Unlock() }

// daemon assembles the parts of dl_conn a paired device talks to, in front of
// one backend that records what reaches it.
type daemon struct {
	t        *testing.T
	link     *devicelink.Link
	sessions *auth.SessionManager
	clock    *clock
	url      string
	port     int

	mu   sync.Mutex
	seen []*http.Request
}

func newDaemon(t *testing.T, services ...config.ServiceConfig) *daemon {
	t.Helper()
	d := &daemon{t: t, clock: &clock{now: time.Now()}}

	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		d.seen = append(d.seen, r.Clone(context.Background()))
		d.mu.Unlock()
		switch {
		case websocket.IsWebSocketUpgrade(r):
			conn, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = conn.Close() }()
			for {
				kind, data, err := conn.ReadMessage()
				if err != nil {
					return
				}
				_ = conn.WriteMessage(kind, data)
			}
		case strings.HasSuffix(r.URL.Path, "/stream"):
			for {
				if _, err := io.WriteString(w, "tick\n"); err != nil {
					return
				}
				w.(http.Flusher).Flush()
				select {
				case <-r.Context().Done():
					return
				case <-time.After(20 * time.Millisecond):
				}
			}
		default:
			// A backend must not be able to plant the daemon's cookies either.
			http.SetCookie(w, &http.Cookie{Name: auth.DeviceCookieName, Value: "forged", Path: "/", Secure: true})
			_, _ = io.WriteString(w, "backend:"+r.URL.Path)
		}
	}))
	t.Cleanup(backend.Close)
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(backend.URL, "http://"))
	d.port, _ = strconv.Atoi(port)

	if len(services) == 0 {
		services = []config.ServiceConfig{{ID: "app", Prefix: "/app", Target: backend.URL,
			Websocket: true, StripPrefix: true}}
	}
	for i := range services {
		services[i].Target = backend.URL
	}

	secret, err := link.NewSecretKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	d.link, err = devicelink.New(devicelink.Options{StateDir: t.TempDir(), SecretKey: secret,
		Now: d.clock.Now, Relays: []string{"ws://127.0.0.1:1"}})
	if err != nil {
		t.Fatal(err)
	}
	d.sessions = auth.NewSessionManagerWithOptions(0, auth.Options{Now: d.clock.Now, EmbedOrigin: embedOrigin})
	d.sessions.SetDevices(d.link)
	d.link.Server.Subscribe(d.sessions.RevokeOwner)

	tokens := auth.NewTokenManager(time.Minute)
	authHandler := auth.NewAuthHandler(tokens, d.sessions).WithTickets(d.link)
	router := proxy.NewRouter(services, d.sessions)
	mux := http.NewServeMux()
	mux.HandleFunc("/auth", authHandler.HandleAuth)
	mux.HandleFunc("/auth/logout", authHandler.HandleLogout)
	mux.Handle("/local/", proxy.NewDynamicPortProxy(d.sessions, 9099, nil))
	mux.Handle("/", router)
	server := httptest.NewServer(d.link.Front(mux, router.Claims, []string{embedOrigin}))
	t.Cleanup(server.Close)
	d.url = server.URL
	return d
}

func (d *daemon) backendRequests() []*http.Request {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]*http.Request(nil), d.seen...)
}

type device struct {
	d      *daemon
	secret string
	pubkey string
}

func (d *daemon) signed(secret, method, path string, body []byte) *http.Request {
	d.t.Helper()
	header, err := link.SignRequest(secret, method, d.url+path, body, d.clock.Now())
	if err != nil {
		d.t.Fatal(err)
	}
	req, _ := http.NewRequest(method, d.url+path, bytes.NewReader(body))
	req.Header.Set(link.AuthHeader, header)
	return req
}

func (d *daemon) do(req *http.Request) (*http.Response, string) {
	d.t.Helper()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		d.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	body, _ := io.ReadAll(res.Body)
	return res, string(body)
}

// pairWith spends code with a new key and returns the status.
func (d *daemon) pairWith(code string) (device, int) {
	d.t.Helper()
	secret, err := link.NewSecretKey(nil)
	if err != nil {
		d.t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]string{"code": code, "name": "test", "platform": "web", "app_version": ""})
	res, _ := d.do(d.signed(secret, "POST", "/v1/pair", body))
	pubkey, err := gonostr.GetPublicKey(secret)
	if err != nil {
		d.t.Fatal(err)
	}
	return device{d: d, secret: secret, pubkey: pubkey}, res.StatusCode
}

func (d *daemon) pair() device {
	d.t.Helper()
	code, err := d.link.Server.IssueCode(linkserver.IssueOptions{})
	if err != nil {
		d.t.Fatal(err)
	}
	dev, status := d.pairWith(code.Code)
	if status != http.StatusOK {
		d.t.Fatalf("pair: status %d", status)
	}
	return dev
}

func (x device) ticket() string {
	x.d.t.Helper()
	res, body := x.d.do(x.d.signed(x.secret, "POST", "/v1/session", nil))
	var out struct {
		Ticket string `json:"ticket"`
	}
	if res.StatusCode != http.StatusOK || json.Unmarshal([]byte(body), &out) != nil {
		x.d.t.Fatalf("ticket: status %d", res.StatusCode)
	}
	return out.Ticket
}

// session redeems a ticket on /auth and returns the cookie.
func (x device) session() *http.Cookie {
	x.d.t.Helper()
	form := url.Values{"ticket": {x.ticket()}, "next": {"/app/"}}
	req, _ := http.NewRequest("POST", x.d.url+"/auth", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, _ := x.d.do(req)
	if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != "/app/" {
		x.d.t.Fatalf("/auth: status %d location %q", res.StatusCode, res.Header.Get("Location"))
	}
	for _, c := range res.Cookies() {
		if c.Name == auth.DeviceCookieName {
			return c
		}
	}
	x.d.t.Fatal("no session cookie")
	return nil
}

func (d *daemon) get(path string, cookies ...*http.Cookie) (int, string) {
	d.t.Helper()
	req, _ := http.NewRequest("GET", d.url+path, nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	res, body := d.do(req)
	return res.StatusCode, body
}

func TestCodeSingleUseAndExpiry(t *testing.T) {
	d := newDaemon(t)
	code, err := d.link.Server.IssueCode(linkserver.IssueOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, status := d.pairWith(code.Code); status != http.StatusOK {
		t.Fatalf("first use: %d", status)
	}
	if _, status := d.pairWith(code.Code); status != http.StatusForbidden {
		t.Fatalf("second use: %d, want 403", status)
	}
	old, err := d.link.Server.IssueCode(linkserver.IssueOptions{TTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	d.clock.add(2 * time.Minute)
	if _, status := d.pairWith(old.Code); status != http.StatusForbidden {
		t.Fatalf("expired code: %d, want 403", status)
	}
}

func TestSessionCookieShape(t *testing.T) {
	d := newDaemon(t)
	c := d.pair().session()
	if !c.Secure || !c.HttpOnly || c.Path != "/" || c.Domain != "" || c.SameSite != http.SameSiteLaxMode {
		t.Fatalf("cookie attributes: %+v", c)
	}
	if status, body := d.get("/app/x", c); status != 200 || body != "backend:/x" {
		t.Fatalf("proxied: %d %q", status, body)
	}
}

func TestReplayedRequestRefused(t *testing.T) {
	d := newDaemon(t)
	dev := d.pair()
	req := d.signed(dev.secret, "GET", "/v1/devices", nil)
	again := req.Clone(context.Background())
	if res, _ := d.do(req); res.StatusCode != 200 {
		t.Fatalf("first: %d", res.StatusCode)
	}
	if res, _ := d.do(again); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("replay: %d, want 401", res.StatusCode)
	}
}

func TestRemovalEndsSocketStreamAndSession(t *testing.T) {
	d := newDaemon(t)
	a, b := d.pair(), d.pair()
	cookieA, cookieB := a.session(), b.session()

	header := http.Header{"Cookie": {cookieA.Name + "=" + cookieA.Value}}
	ws, res, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(d.url, "http")+"/app/ws", header)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	defer func() { _ = ws.Close() }()
	if err := ws.WriteMessage(websocket.TextMessage, []byte("hi")); err != nil {
		t.Fatal(err)
	}
	if _, data, err := ws.ReadMessage(); err != nil || string(data) != "hi" {
		t.Fatalf("echo: %q %v", data, err)
	}

	streamOf := func(path string, c *http.Cookie) (*bufio.Reader, func()) {
		req, _ := http.NewRequest("GET", d.url+path, nil)
		req.AddCookie(c)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		r := bufio.NewReader(res.Body)
		if line, err := r.ReadString('\n'); err != nil || line != "tick\n" {
			t.Fatalf("stream %s: %q %v", path, line, err)
		}
		return r, func() { _ = res.Body.Close() }
	}
	streamA, closeA := streamOf("/app/stream", cookieA)
	defer closeA()
	local, closeLocal := streamOf(fmt.Sprintf("/local/%d/stream", d.port), cookieA)
	defer closeLocal()
	streamB, closeB := streamOf("/app/stream", cookieB)
	defer closeB()

	if err := d.link.Server.Remove(a.pubkey); err != nil {
		t.Fatal(err)
	}

	ended := func(name string, wait func()) {
		done := make(chan struct{})
		go func() { wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatalf("%s survived the removal", name)
		}
	}
	ended("websocket", func() { _, _, _ = ws.ReadMessage() })
	ended("stream", func() { _, _ = io.Copy(io.Discard, streamA) })
	ended("local stream", func() { _, _ = io.Copy(io.Discard, local) })

	if status, _ := d.get("/app/x", cookieA); status != http.StatusForbidden {
		t.Fatalf("removed device's session: %d", status)
	}
	if status, _ := d.get("/app/x", cookieB); status != http.StatusOK {
		t.Fatalf("other device's session: %d", status)
	}
	if line, err := streamB.ReadString('\n'); err != nil || line != "tick\n" {
		t.Fatalf("other device's stream: %q %v", line, err)
	}
	if res, body := d.do(d.signed(a.secret, "GET", "/v1/devices", nil)); res.StatusCode != 403 ||
		!strings.Contains(body, "revoked") {
		t.Fatalf("removed device: %d %s", res.StatusCode, body)
	}
}

func TestCeilingWithConstantUse(t *testing.T) {
	d := newDaemon(t)
	c := d.pair().session()
	for hour := 1; hour < 24; hour++ {
		d.clock.add(time.Hour)
		if status, _ := d.get("/app/x", c); status != 200 {
			t.Fatalf("hour %d: %d", hour, status)
		}
	}
	d.clock.add(time.Hour)
	if status, _ := d.get("/app/x", c); status != http.StatusForbidden {
		t.Fatalf("after 24h: %d, want 403", status)
	}
}

func TestIdleExpiry(t *testing.T) {
	d := newDaemon(t)
	c := d.pair().session()
	d.clock.add(auth.MaxIdle + time.Second)
	if status, _ := d.get("/app/x", c); status != http.StatusForbidden {
		t.Fatalf("idle session: %d", status)
	}
}

func TestLogoutEndsSession(t *testing.T) {
	d := newDaemon(t)
	c := d.pair().session()
	req, _ := http.NewRequest("POST", d.url+"/auth/logout", nil)
	req.AddCookie(c)
	d.do(req)
	if status, _ := d.get("/app/x", c); status != http.StatusForbidden {
		t.Fatalf("after logout: %d", status)
	}
}

func TestCredentialsNeverReachBackend(t *testing.T) {
	d := newDaemon(t)
	dev := d.pair()
	c := dev.session()
	legacyID := d.sessions.CreateSession(&http.Request{RemoteAddr: "127.0.0.1:1", Header: http.Header{}})

	// The embed redemption: a form from a frame on the embedding origin.
	form := url.Values{"ticket": {dev.ticket()}, "next": {"/app/"}}
	req, _ := http.NewRequest("POST", d.url+"/auth", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", embedOrigin)
	req.Header.Set("Sec-Fetch-Dest", "iframe")
	req.Header.Set("Sec-Fetch-Mode", "navigate")
	res, _ := d.do(req)
	var embed *http.Cookie
	for _, x := range res.Cookies() {
		if x.Name == auth.DeviceCookieName {
			t.Fatal("a frame got the main cookie")
		}
		if x.Name == auth.EmbedCookieName {
			embed = x
		}
	}
	if embed == nil {
		t.Fatalf("no embed cookie (status %d)", res.StatusCode)
	}

	legacy := &http.Cookie{Name: auth.LegacyCookieName, Value: legacyID}
	for _, path := range []string{"/app/x", fmt.Sprintf("/local/%d/x", d.port)} {
		for _, headers := range []map[string]string{
			{"Cookie": c.Name + "=" + c.Value + "; " + legacy.Name + "=" + legacy.Value + "; theirs=1"},
			{"Cookie": embed.Name + "=" + embed.Value, "Sec-Fetch-Dest": "iframe", "Sec-Fetch-Mode": "navigate",
				"Sec-Fetch-Site": "same-origin"},
			{"Authorization": "Bearer " + legacyID},
		} {
			before := len(d.backendRequests())
			req := d.signed(dev.secret, "GET", path, nil)
			for k, v := range headers {
				req.Header.Set(k, v)
			}
			res, _ := d.do(req)
			if res.StatusCode != 200 {
				t.Fatalf("%s %v: %d", path, headers, res.StatusCode)
			}
			for _, x := range res.Cookies() {
				if x.Name == auth.DeviceCookieName {
					t.Fatalf("%s: a backend set the session cookie", path)
				}
			}
			got := d.backendRequests()[before]
			raw := fmt.Sprint(got.Header)
			for _, secret := range []string{c.Value, legacyID, embed.Value, "Nostr ", auth.DeviceCookieName} {
				if strings.Contains(raw, secret) || got.Header.Get(link.AuthHeader) != "" {
					t.Fatalf("%s %v: a credential reached the backend", path, headers)
				}
			}
		}
	}
}

func TestSignatureAloneDoesNotOpenServices(t *testing.T) {
	d := newDaemon(t)
	dev := d.pair()
	if res, _ := d.do(d.signed(dev.secret, "GET", "/app/x", nil)); res.StatusCode != http.StatusForbidden {
		t.Fatalf("signed request opened a service: %d", res.StatusCode)
	}
}

func TestPrecedenceAgainstServices(t *testing.T) {
	d := newDaemon(t,
		config.ServiceConfig{ID: "v1", Prefix: "/v1", StripPrefix: false},
		config.ServiceConfig{ID: "app", Prefix: "/app", StripPrefix: true})
	dev := d.pair()
	c := dev.session()

	// Signed: the daemon, even where a service claims the path.
	res, body := d.do(d.signed(dev.secret, "GET", "/v1/devices", nil))
	if res.StatusCode != 200 || !strings.Contains(body, `"devices"`) {
		t.Fatalf("signed /v1/devices: %d %s", res.StatusCode, body)
	}
	// Unsigned: the configured service keeps working, its own /v1 routes included.
	for _, path := range []string{"/v1/devices", "/v1/health", "/v1/models"} {
		if status, body := d.get(path, c); status != 200 || body != "backend:"+path {
			t.Fatalf("%s: %d %q", path, status, body)
		}
	}
	// And stays Zero-Trust.
	if status, _ := d.get("/v1/devices"); status != http.StatusForbidden {
		t.Fatalf("unauthenticated /v1/devices: %d", status)
	}
	// /auth is always the daemon's.
	if status, body := d.get("/auth", c); strings.Contains(body, "backend:") {
		t.Fatalf("/auth reached a service: %d", status)
	}

	plain := newDaemon(t)
	if status, body := plain.get("/v1/health"); status != 200 || !strings.Contains(body, `"ok":true`) {
		t.Fatalf("health: %d %s", status, body)
	}
}

func TestCORSOnlyForListedOrigins(t *testing.T) {
	d := newDaemon(t)
	for origin, want := range map[string]string{embedOrigin: embedOrigin, "https://evil.example": ""} {
		req, _ := http.NewRequest(http.MethodOptions, d.url+"/v1/devices", nil)
		req.Header.Set("Origin", origin)
		req.Header.Set("Access-Control-Request-Method", "GET")
		res, _ := d.do(req)
		if got := res.Header.Get("Access-Control-Allow-Origin"); got != want {
			t.Errorf("%s: allow-origin %q, want %q", origin, got, want)
		}
		if res.Header.Get("Access-Control-Allow-Credentials") != "" {
			t.Errorf("%s: credentials allowed", origin)
		}
	}
}
