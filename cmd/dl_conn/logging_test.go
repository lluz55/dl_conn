package main

import (
	"bytes"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"dl_conn/internal/auth"
)

// The access-log wrapper sits in front of every proxied request, so a
// ResponseWriter it can't hand over kills WebSocket upgrades: Frigate's
// event socket came back as a 502 ("can't switch protocols using
// non-Hijacker ResponseWriter type *main.statusRecorder") for every attempt.
func TestLoggingMiddleware_AllowsWebSocketUpgrade(t *testing.T) {
	upgrader := websocket.Upgrader{}
	srv := httptest.NewServer(loggingMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade failed: %v", err)
			return
		}
		defer func() { _ = conn.Close() }()
		_ = conn.WriteMessage(websocket.TextMessage, []byte("hello"))
	}), testSessionManager()))
	defer srv.Close()

	c, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer func() { _ = c.Close() }()

	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, msg, err := c.ReadMessage()
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(msg) != "hello" {
		t.Errorf("message = %q, want %q", msg, "hello")
	}
}

// A hijacked connection never goes through WriteHeader, so without the
// recorder noticing the handover the access log would report the upgrade as
// a plain 200.
func TestStatusRecorder_RecordsUpgradeAndUnwraps(t *testing.T) {
	done := make(chan struct{})
	var rec *statusRecorder
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		rec = &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		if rec.Unwrap() != w {
			t.Error("Unwrap did not return the wrapped ResponseWriter")
		}
		conn, _, err := rec.Hijack()
		if err != nil {
			t.Errorf("Hijack failed: %v", err)
			return
		}
		_ = conn.Close()
	}))
	defer srv.Close()

	resp, err := http.Get(srv.URL)
	if err == nil {
		_ = resp.Body.Close()
	}
	<-done
	if rec == nil || rec.status != http.StatusSwitchingProtocols {
		t.Errorf("recorded status = %v, want %d", rec, http.StatusSwitchingProtocols)
	}
}

func testSessionManager() *auth.SessionManager {
	return auth.NewSessionManagerWithOptions(time.Minute, auth.Options{AnonymizeLogs: true})
}

// The access log is the noisiest place a client address lands; it must follow
// auth.logIPs like every other log line instead of printing RemoteAddr raw.
func TestLoggingMiddleware_AnonymizesRemote(t *testing.T) {
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)

	h := loggingMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}), testSessionManager())
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.RemoteAddr = "203.0.113.77:51234"
	h.ServeHTTP(httptest.NewRecorder(), req)

	line := buf.String()
	if strings.Contains(line, "203.0.113.77") || strings.Contains(line, "51234") {
		t.Fatalf("access log leaked the raw address: %q", line)
	}
	if !strings.Contains(line, "remote=203.0.113.") {
		t.Fatalf("access log lost the anonymized address: %q", line)
	}
}
