package homeswitch

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"dl_conn/internal/auth"
	"dl_conn/internal/config"

	"github.com/gorilla/websocket"
)

const (
	newIEEE  = "0x00124b0000000001"
	secret   = "s3cr3t-network-key"
	plugDef  = `{"model":"TS011F","vendor":"Tuya","description":"Smart plug","exposes":[{"type":"switch","features":[{"name":"state","property":"state","access":7,"value_on":"ON","value_off":"OFF"}]}]}`
	oldEntry = `{"ieee_address":"0x1","friendly_name":"switch.bedroom","definition":` + plugDef + `}`
)

type bridgeRequest struct {
	Topic   string         `json:"topic"`
	Payload map[string]any `json:"payload"`
}

// pairingBridge is a scriptable zigbee2mqtt: tests push messages and answer
// requests through reply.
type pairingBridge struct {
	t   *testing.T
	url string

	mu   sync.Mutex
	conn *websocket.Conn
	// reply answers a request; "silent" sends nothing and "drop" hangs up.
	reply    string
	requests []bridgeRequest
	// listFirst sends the updated bridge/devices before a rename reply.
	listFirst bool
}

func newPairingBridge(t *testing.T) *pairingBridge {
	b := &pairingBridge{t: t, reply: "ok"}
	up := websocket.Upgrader{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		b.mu.Lock()
		b.conn = conn
		b.mu.Unlock()
		b.push("bridge/info", `{"permit_join":false,"config":{"advanced":{"network_key":"`+secret+`"}}}`)
		b.push("bridge/devices", `[`+oldEntry+`]`)
		b.push("switch.bedroom", `{"state":"ON"}`)
		for {
			var req bridgeRequest
			if conn.ReadJSON(&req) != nil {
				return
			}
			b.mu.Lock()
			b.requests = append(b.requests, req)
			mode, listFirst := b.reply, b.listFirst
			b.mu.Unlock()
			if to, ok := req.Payload["to"].(string); ok && listFirst {
				b.push("bridge/devices", devicesWith(to))
			}
			switch mode {
			case "silent":
			case "drop":
				return
			default:
				res := map[string]any{"status": "ok", "transaction": req.Payload["transaction"], "data": map[string]any{}}
				if mode != "ok" {
					res["status"], res["error"] = "error", mode
				}
				raw, _ := json.Marshal(res)
				b.push(strings.Replace(req.Topic, "/request/", "/response/", 1), string(raw))
			}
		}
	}))
	t.Cleanup(srv.Close)
	b.url = "ws" + strings.TrimPrefix(srv.URL, "http")
	return b
}

func (b *pairingBridge) push(topic, payload string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	_ = b.conn.WriteJSON(map[string]any{"topic": topic, "payload": json.RawMessage(payload)})
}

func (b *pairingBridge) setReply(mode string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.reply = mode
}

func (b *pairingBridge) sent() []bridgeRequest {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]bridgeRequest(nil), b.requests...)
}

func (b *pairingBridge) join(ieee, name string) {
	b.push("bridge/event", `{"type":"device_joined","data":{"friendly_name":"`+name+`","ieee_address":"`+ieee+`"}}`)
}

func (b *pairingBridge) interview(ieee, name, status string) {
	def := "null"
	if status == "successful" {
		def = plugDef
	}
	b.push("bridge/event", `{"type":"device_interview","data":{"friendly_name":"`+name+`","ieee_address":"`+ieee+
		`","status":"`+status+`","supported":true,"definition":`+def+`}}`)
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for " + what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func startPairing(t *testing.T) (*pairingBridge, *Client) {
	t.Helper()
	b := newPairingBridge(t)
	c := NewClient(config.HomeSwitchesConfig{URL: b.url})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go c.Run(ctx)
	waitFor(t, "the seeded state", func() bool {
		s, ok := find(c, "0x1/state")
		return ok && s.On != nil
	})
	return b, c
}

func entry(c *Client, ieee string) (PairingDevice, bool) {
	for _, d := range c.Pairing().Devices {
		if d.IEEE == ieee {
			return d, true
		}
	}
	return PairingDevice{}, false
}

func waitStatus(t *testing.T, c *Client, ieee, status string) {
	t.Helper()
	waitFor(t, ieee+" "+status, func() bool { d, ok := entry(c, ieee); return ok && d.Status == status })
}

// addDevice opens the network and walks a new plug through its interview.
func addDevice(t *testing.T, b *pairingBridge, c *Client) {
	t.Helper()
	if err := c.SetPairing(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	b.join(newIEEE, newIEEE)
	b.interview(newIEEE, newIEEE, "successful")
	waitStatus(t, c, newIEEE, statusReady)
}

func devicesWith(name string) string {
	return `[` + oldEntry + `,{"ieee_address":"` + newIEEE + `","friendly_name":"` + name + `","definition":` + plugDef + `}]`
}

func TestPairingOpenAndClose(t *testing.T) {
	b, c := startPairing(t)
	ctx := context.Background()
	if p := c.Pairing(); p.Active || p.Devices == nil {
		t.Fatalf("idle: %+v", p)
	}
	if err := c.SetPairing(ctx, true); err != nil {
		t.Fatal(err)
	}
	// No bridge/info yet: the reply alone must be enough.
	if p := c.Pairing(); !p.Active || p.SecondsLeft < 118 || p.SecondsLeft > 120 {
		t.Fatalf("open: %+v", p)
	}
	if err := c.SetPairing(ctx, false); err != nil {
		t.Fatal(err)
	}
	if p := c.Pairing(); p.Active || p.SecondsLeft != 0 {
		t.Fatalf("closed: %+v", p)
	}
	sent := b.sent()
	if len(sent) != 2 || sent[0].Topic != "bridge/request/permit_join" || sent[0].Payload["time"] != float64(120) ||
		sent[1].Payload["time"] != float64(0) || sent[0].Payload["transaction"] == sent[1].Payload["transaction"] {
		t.Fatalf("requests: %+v", sent)
	}
}

func TestPairingFollowsOthersAndClearsOnNewWindow(t *testing.T) {
	b, c := startPairing(t)
	open := func(d time.Duration) {
		end, _ := json.Marshal(time.Now().Add(d).UnixMilli())
		b.push("bridge/info", `{"permit_join":true,"permit_join_end":`+string(end)+`}`)
	}
	closed := func() { b.push("bridge/info", `{"permit_join":false}`) }

	b.join("0xaa", "0xaa") // network closed: not listed
	open(time.Minute)
	b.join(newIEEE, newIEEE)
	waitStatus(t, c, newIEEE, statusJoined)
	if _, ok := entry(c, "0xaa"); ok {
		t.Fatal("a device seen while closed was listed")
	}
	open(3 * time.Minute) // extending keeps the list
	waitFor(t, "extension", func() bool { return c.Pairing().SecondsLeft > 120 })
	if _, ok := entry(c, newIEEE); !ok {
		t.Fatal("extending the window cleared the list")
	}
	closed()
	waitFor(t, "close", func() bool { return !c.Pairing().Active })
	b.interview(newIEEE, newIEEE, "started")
	waitStatus(t, c, newIEEE, statusInterviewing)
	b.interview(newIEEE, newIEEE, "failed")
	waitStatus(t, c, newIEEE, statusFailed)

	open(time.Minute)
	waitFor(t, "clear", func() bool { p := c.Pairing(); return p.Active && len(p.Devices) == 0 })

	for i := 0; i < maxPairingDevices+1; i++ {
		ieee := "0x" + strings.Repeat("b", i+1)
		b.join(ieee, ieee)
	}
	waitFor(t, "cap", func() bool { _, ok := entry(c, "0x"+strings.Repeat("b", maxPairingDevices+1)); return ok })
	if n := len(c.Pairing().Devices); n != maxPairingDevices {
		t.Fatalf("cap: %d", n)
	}
	b.push("bridge/event", `{"type":"device_leave","data":{"ieee_address":"0xbb","friendly_name":"0xbb"}}`)
	waitFor(t, "leave", func() bool { _, ok := entry(c, "0xbb"); return !ok })

	c.mu.Lock()
	c.pair.end = time.Now().Add(-pairingRetention)
	c.mu.Unlock()
	if p := c.Pairing(); len(p.Devices) != 0 {
		t.Fatalf("retention: %+v", p)
	}
}

func TestRenameCarriesState(t *testing.T) {
	// bridge/devices may land before or after the rename reply.
	for _, devicesFirst := range []bool{false, true} {
		b, c := startPairing(t)
		b.mu.Lock()
		b.listFirst = devicesFirst
		b.mu.Unlock()
		addDevice(t, b, c)
		d, _ := entry(c, newIEEE)
		if d.Switches != 1 || !d.Supported || !d.Renamable || d.Model != "TS011F" || d.Vendor != "Tuya" {
			t.Fatalf("entry: %+v", d)
		}
		b.push("bridge/devices", devicesWith(newIEEE))
		b.push(newIEEE, `{"state":"ON"}`)
		on := func(name string) bool {
			s, ok := find(c, newIEEE+"/state")
			return ok && s.Name == name && s.On != nil && *s.On
		}
		waitFor(t, "the new switch", func() bool { return on(newIEEE) })

		for i, name := range []string{"Tomada", "Tomada da sala"} { // then fix a typo
			from := newIEEE
			if i > 0 {
				from = "Tomada"
			}
			if err := c.Rename(context.Background(), newIEEE, " "+name+" "); err != nil {
				t.Fatal(err)
			}
			if d, _ := entry(c, newIEEE); d.Name != name || !d.Renamable {
				t.Fatalf("after %s: %+v", name, d)
			}
			if !devicesFirst {
				b.push("bridge/devices", devicesWith(name))
			}
			waitFor(t, "state under "+name, func() bool { return on(name) })
			c.mu.Lock()
			_, stale := c.states[from]
			c.mu.Unlock()
			if stale {
				t.Fatalf("stale state under %s", from)
			}
		}
		last := b.sent()[len(b.sent())-1]
		if last.Topic != "bridge/request/device/rename" || last.Payload["from"] != newIEEE || last.Payload["to"] != "Tomada da sala" {
			t.Fatalf("request: %+v", last)
		}
	}
}

func TestMergeKeepsNewerState(t *testing.T) {
	c := NewClient(config.HomeSwitchesConfig{})
	c.names = map[string]string{"0x9": "old"}
	c.states["old"] = map[string]json.RawMessage{"state": []byte(`"OFF"`), "power": []byte(`1`)}
	c.states["new"] = map[string]json.RawMessage{"state": []byte(`"ON"`)}
	c.syncNamesLocked(map[string]string{"0x9": "new"})
	if string(c.states["new"]["state"]) != `"ON"` || string(c.states["new"]["power"]) != `1` || c.states["old"] != nil {
		t.Fatalf("states: %v", c.states)
	}
}

func TestRenameRefusals(t *testing.T) {
	b, c := startPairing(t)
	ctx := context.Background()
	want := func(err, target error) {
		t.Helper()
		if !errors.Is(err, target) {
			t.Fatalf("err = %v, want %v", err, target)
		}
	}
	want(c.Rename(ctx, "0x1", "Outro"), ErrUnknownDevice) // existing device
	if err := c.SetPairing(ctx, true); err != nil {
		t.Fatal(err)
	}
	b.join("0x1", "switch.bedroom") // an existing device re-pairing
	b.join(newIEEE, newIEEE)
	waitStatus(t, c, newIEEE, statusJoined)
	want(c.Rename(ctx, "0x1", "Outro"), ErrNotRenamable)
	want(c.Rename(ctx, newIEEE, "Outro"), ErrStillPairing)
	b.interview(newIEEE, newIEEE, "started")
	waitStatus(t, c, newIEEE, statusInterviewing)
	want(c.Rename(ctx, newIEEE, "Outro"), ErrStillPairing)
	b.interview(newIEEE, newIEEE, "successful")
	waitStatus(t, c, newIEEE, statusReady)

	for _, bad := range []string{"", "  ", strings.Repeat("á", 65), "a/b", "a+b", "a#", "a\nb", "Bridge", "0x00124B00000000ff"} {
		want(c.Rename(ctx, newIEEE, bad), ErrBadName)
	}
	want(c.Rename(ctx, newIEEE, "Switch.Bedroom"), ErrNameTaken)
	before := len(b.sent())

	b.setReply("friendly_name 'x' is already in use")
	want(c.Rename(ctx, newIEEE, "x"), ErrNameTaken)
	b.setReply("boom")
	want(c.Rename(ctx, newIEEE, "x"), ErrBridge)
	if d, _ := entry(c, newIEEE); d.Name != newIEEE {
		t.Fatalf("a refused rename changed the entry: %+v", d)
	}
	b.setReply("silent")
	c.requestTimeout = 50 * time.Millisecond
	want(c.Rename(ctx, newIEEE, "x"), ErrNoReply)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	want(c.Rename(cancelled, newIEEE, "x"), context.Canceled)
	waitFor(t, "the silent requests", func() bool { return len(b.sent()) == before+4 })
	c.requestTimeout = 5 * time.Second
	b.setReply("drop")
	want(c.SetPairing(ctx, false), ErrDisconnected)
	if len(b.sent()) != before+5 {
		t.Fatalf("requests sent: %d, want %d", len(b.sent()), before+5)
	}
	c.mu.Lock()
	leaked := len(c.requests)
	c.mu.Unlock()
	if leaked != 0 {
		t.Fatalf("%d requests leaked", leaked)
	}
	// The list survives the reconnect.
	if _, ok := entry(c, newIEEE); !ok {
		t.Fatal("reconnecting dropped the list")
	}

	idle := NewClient(config.HomeSwitchesConfig{URL: "ws://127.0.0.1:1"})
	want(idle.SetPairing(ctx, true), ErrDisconnected)
	want(idle.Rename(ctx, newIEEE, "x"), ErrDisconnected)
}

func TestPairingHandler(t *testing.T) {
	b, c := startPairing(t)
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
		if strings.Contains(w.Body.String(), secret) {
			t.Fatal("bridge/info secret leaked: " + w.Body.String())
		}
		return w
	}
	expect := func(code int, method, path, body, bearer string) string {
		t.Helper()
		w := do(h, method, path, body, bearer)
		if w.Code != code {
			t.Fatalf("%s %s %s = %d %s, want %d", method, path, body, w.Code, w.Body, code)
		}
		return w.Body.String()
	}

	token, _, _ := tm.Issue()
	var issued struct{ Key string }
	if err := json.Unmarshal([]byte(expect(200, "POST", KeyPath, "", token)), &issued); err != nil {
		t.Fatal(err)
	}
	key := issued.Key
	open, name := `{"active":true}`, `{"ieee":"`+newIEEE+`","name":"Tomada"}`

	for path, body := range map[string]string{PairingPath: open, DevicesPath: name} {
		expect(401, "POST", path, body, "")
		expect(401, "POST", path, body, token)
		expect(405, "GET", path, "", key)
		off := NewHandler(nil, sm, tm, time.Hour)
		if w := do(off, "POST", path, body, key); w.Code != 404 {
			t.Fatalf("unconfigured %s = %d", path, w.Code)
		}
	}
	if len(b.sent()) != 0 {
		t.Fatal("an unauthorized request reached the bridge")
	}
	expect(400, "POST", PairingPath, `{}`, key)
	expect(400, "POST", DevicesPath, `{"ieee":"0x1"}`, key)
	if body := expect(200, "POST", PairingPath, open, key); !strings.Contains(body, `"active":true`) || !strings.Contains(body, `"devices":[]`) {
		t.Fatal(body)
	}
	expect(404, "POST", DevicesPath, name, key)
	b.join(newIEEE, newIEEE)
	waitStatus(t, c, newIEEE, statusJoined)
	expect(409, "POST", DevicesPath, name, key)
	b.interview(newIEEE, newIEEE, "successful")
	waitStatus(t, c, newIEEE, statusReady)
	expect(400, "POST", DevicesPath, `{"ieee":"`+newIEEE+`","name":"a/b"}`, key)
	b.setReply("boom")
	if body := expect(502, "POST", DevicesPath, name, key); strings.Contains(body, "boom") {
		t.Fatal("raw bridge error echoed: " + body)
	}
	b.setReply("ok")
	if body := expect(200, "POST", DevicesPath, name, key); !strings.Contains(body, `"name":"Tomada"`) {
		t.Fatal(body)
	}
	if body := expect(200, "GET", Path, "", key); !strings.Contains(body, `"pairing":{"active":true`) {
		t.Fatal(body)
	}
}
