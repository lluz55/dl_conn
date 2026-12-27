package proxy

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"dl_conn/internal/auth"
	"dl_conn/internal/config"
)

// dyingDevice stays paired for the first left checks and is then removed.
type dyingDevice struct{ left, checks int }

func (d *dyingDevice) Alive(string, string) bool {
	d.checks++
	return d.checks <= d.left
}

func (d *dyingDevice) End(string) {}

// A device removed at any point between the session check and the start of the
// proxying must not get a request through: nothing would cut it later.
func TestSessionEndingBeforeProxyingIsRefused(t *testing.T) {
	var reached atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer backend.Close()
	u, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatal(err)
	}

	serve := func(path string, left int) (status, checks int) {
		device := &dyingDevice{left: left}
		sm := auth.NewSessionManager(time.Hour)
		sm.SetDevices(device)
		req := httptest.NewRequest(http.MethodGet, path, nil)
		sm.AddDeviceSession(req, "value", "device")
		req.AddCookie(&http.Cookie{Name: auth.DeviceCookieName, Value: "value"})
		var h http.Handler = NewDynamicPortProxy(sm, 9099, nil)
		if path == "/app/" {
			h = NewRouter([]config.ServiceConfig{{ID: "app", Prefix: "/app", Target: backend.URL,
				StripPrefix: true}}, sm)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w.Code, device.checks
	}

	for _, path := range []string{"/app/", "/local/" + u.Port() + "/"} {
		reached.Store(0)
		status, checks := serve(path, 1000)
		if status != http.StatusNoContent || reached.Load() != 1 {
			t.Fatalf("%s while paired: status %d, reached %d", path, status, reached.Load())
		}
		if checks < 2 {
			t.Fatalf("%s: %d checks, want the session read again before proxying", path, checks)
		}
		reached.Store(0)
		for left := range checks {
			if status, _ := serve(path, left); status != http.StatusForbidden || reached.Load() != 0 {
				t.Errorf("%s removed after %d checks: status %d, reached %d", path, left, status, reached.Load())
			}
		}
	}
}
