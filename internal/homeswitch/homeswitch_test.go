package homeswitch

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"dl_conn/internal/auth"
	"dl_conn/internal/config"

	"github.com/gorilla/websocket"
)

const devicesMsg = `{"topic":"bridge/devices","payload":[
 {"ieee_address":"0x0","friendly_name":"Coordinator","definition":null},
 {"ieee_address":"0x1","friendly_name":"switch.bedroom","definition":{"exposes":[
   {"type":"switch","features":[{"name":"state","property":"state","access":7,"value_on":"ON","value_off":"OFF"}]},
   {"type":"binary","name":"child_lock","property":"child_lock","access":3}]}},
 {"ieee_address":"0x2","friendly_name":"hall","definition":{"exposes":[
   {"type":"switch","endpoint":"l1","features":[{"name":"state","property":"state_l1","access":7,"value_on":"ON","value_off":"OFF"}]},
   {"type":"switch","endpoint":"l2","features":[{"name":"state","property":"state_l2","access":7,"value_on":"ON","value_off":"OFF"}]}]}},
 {"ieee_address":"0x3","friendly_name":"server_plug","definition":{"exposes":[
   {"type":"switch","features":[{"name":"state","property":"state","access":7,"value_on":"ON","value_off":"OFF"}]}]}},
 {"ieee_address":"0x4","friendly_name":"dead","definition":{"exposes":[
   {"type":"switch","features":[{"name":"state","property":"state","access":7,"value_on":"ON","value_off":"OFF"}]}]}},
 {"ieee_address":"0x5","friendly_name":"button","definition":{"exposes":[{"type":"enum","property":"action","access":1}]}}
]}`

// fakeBridge speaks zigbee2mqtt's WebSocket protocol; every device but "dead"
// echoes the state it is told to take.
func fakeBridge(t *testing.T) string {
	t.Helper()
	up := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		for _, m := range []string{
			devicesMsg,
			`{"topic":"switch.bedroom","payload":{"state":"ON","linkquality":10}}`,
			`{"topic":"hall","payload":{"state_l1":"OFF","state_l2":"ON"}}`,
			`{"topic":"server_plug","payload":{"state":"ON"}}`,
			`{"topic":"dead","payload":{"state":"OFF"}}`,
			`{"topic":"dead/availability","payload":{"state":"offline"}}`,
		} {
			_ = conn.WriteMessage(websocket.TextMessage, []byte(m))
		}
		for {
			var cmd struct {
				Topic   string          `json:"topic"`
				Payload json.RawMessage `json:"payload"`
			}
			if conn.ReadJSON(&cmd) != nil {
				return
			}
			device := strings.TrimSuffix(cmd.Topic, "/set")
			if device != "dead" {
				_ = conn.WriteJSON(map[string]any{"topic": device, "payload": cmd.Payload})
			}
		}
	}))
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http")
}

func startClient(t *testing.T, devices ...config.HomeSwitchDevice) *Client {
	t.Helper()
	c := NewClient(config.HomeSwitchesConfig{URL: fakeBridge(t), Devices: devices})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go c.Run(ctx)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if s, ok := find(c, "0x4/state"); ok && !s.Available {
			return c // the last seeded message has been applied
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("client never received the seeded state")
	return nil
}

func find(c *Client, id string) (Switch, bool) {
	list, _ := c.List()
	for _, s := range list {
		if s.ID == id {
			return s, true
		}
	}
	return Switch{}, false
}

func TestListReadsSwitchesOnly(t *testing.T) {
	c := startClient(t,
		config.HomeSwitchDevice{Device: "hall", Endpoint: "l1", Name: "Corredor"},
		config.HomeSwitchDevice{Device: "hall", Endpoint: "l2", Hidden: true},
	)
	list, connected := c.List()
	if !connected {
		t.Fatal("want connected")
	}
	var names []string
	for _, s := range list {
		names = append(names, s.Name)
	}
	if got := strings.Join(names, ","); got != "Bedroom,Corredor,Dead,Server plug" {
		t.Fatalf("names = %s", got)
	}
	if s, _ := find(c, "0x1/state"); s.On == nil || !*s.On {
		t.Fatalf("bedroom should be on: %+v", s)
	}
	if s, _ := find(c, "0x2/state_l1"); s.On == nil || *s.On {
		t.Fatalf("hall l1 should be off: %+v", s)
	}
}

func TestSetMovesOnlyTheRequestedEndpoint(t *testing.T) {
	c := startClient(t)
	s, err := c.Set(context.Background(), "0x2/state_l1", true, false)
	if err != nil || s.On == nil || !*s.On {
		t.Fatalf("set: %+v, %v", s, err)
	}
	if other, _ := find(c, "0x2/state_l2"); other.On == nil || !*other.On {
		t.Fatalf("l2 changed: %+v", other)
	}
}

func TestSetFailures(t *testing.T) {
	c := startClient(t, config.HomeSwitchDevice{Device: "server_plug", ConfirmOff: true})
	ctx := context.Background()
	if _, err := c.Set(ctx, "nope", true, false); err != ErrUnknown {
		t.Fatalf("unknown: %v", err)
	}
	if _, err := c.Set(ctx, "0x3/state", false, false); err != ErrNeedsConfirm {
		t.Fatalf("unconfirmed: %v", err)
	}
	if s, _ := find(c, "0x3/state"); !*s.On {
		t.Fatal("the protected switch moved without confirmation")
	}
	if _, err := c.Set(ctx, "0x3/state", false, true); err != nil {
		t.Fatalf("confirmed: %v", err)
	}
	short, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if _, err := c.Set(short, "0x4/state", true, false); err == nil {
		t.Fatal("a silent device must not be reported as switched")
	}
	idle := NewClient(config.HomeSwitchesConfig{URL: "ws://127.0.0.1:1"})
	if _, err := idle.Set(ctx, "0x1/state", true, false); err != ErrDisconnected {
		t.Fatalf("disconnected: %v", err)
	}
}

func TestHandlerAuth(t *testing.T) {
	c := startClient(t)
	sm := auth.NewSessionManager(time.Hour)
	tm := auth.NewTokenManager(time.Minute)
	h := NewHandler(c, sm, tm, time.Hour)

	do := func(method, path, body string, hdr map[string]string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		for k, v := range hdr {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	set := `{"id":"0x1/state","on":false}`

	if w := do("GET", Path, "", nil); w.Code != 401 {
		t.Fatalf("anonymous GET = %d", w.Code)
	}
	if w := do("POST", Path, set, nil); w.Code != 401 {
		t.Fatalf("anonymous POST = %d", w.Code)
	}

	token, _, _ := tm.Issue()
	bearerToken := map[string]string{"Authorization": "Bearer " + token}
	if w := do("POST", Path, set, bearerToken); w.Code != 401 {
		t.Fatalf("a raw token must not move a switch, got %d", w.Code)
	}
	w := do("POST", KeyPath, "", bearerToken)
	var issued struct{ Key string }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &issued) != nil || issued.Key == "" {
		t.Fatalf("key = %d %s", w.Code, w.Body)
	}
	if !tm.Consume(token) {
		t.Fatal("issuing a key must leave the token usable to open a service")
	}
	if w := do("POST", KeyPath, "", bearerToken); w.Code != 401 {
		t.Fatalf("a redeemed token must not issue keys, got %d", w.Code)
	}
	key := map[string]string{"Authorization": "Bearer " + issued.Key, "Origin": "https://x.github.io", "Sec-Fetch-Site": "cross-site"}
	if w := do("POST", Path, set, key); w.Code != 200 || !strings.Contains(w.Body.String(), `"on":false`) {
		t.Fatalf("key POST = %d %s", w.Code, w.Body)
	}
	if w := do("POST", Path, `{"id":"0x1/state"}`, key); w.Code != 400 {
		t.Fatalf("missing on = %d", w.Code)
	}

	// The key opens this API and nothing else.
	probe := httptest.NewRequest("GET", "/hass/", nil)
	probe.Header.Set("Authorization", "Bearer "+issued.Key)
	if sm.ValidateSession(probe) {
		t.Fatal("the key must not be a session")
	}

	// Session cookie: same-origin works, cross-site (CSRF) does not.
	id := sm.CreateSession(httptest.NewRequest("GET", "/", nil))
	cookie := "dl_conn_session=" + id
	if w := do("POST", Path, set, map[string]string{"Cookie": cookie, "Sec-Fetch-Site": "same-origin"}); w.Code != 200 {
		t.Fatalf("session POST = %d", w.Code)
	}
	if w := do("POST", Path, set, map[string]string{"Cookie": cookie, "Sec-Fetch-Site": "cross-site"}); w.Code != 401 {
		t.Fatalf("cross-site cookie POST = %d", w.Code)
	}

	off := NewHandler(nil, sm, tm, time.Hour)
	rec := httptest.NewRecorder()
	off.ServeHTTP(rec, httptest.NewRequest("GET", Path, nil))
	if rec.Code != 404 {
		t.Fatalf("unconfigured = %d", rec.Code)
	}
}
