package homeswitch

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gorilla/websocket"
)

const (
	// pairingDuration is how long one request opens the Zigbee network for.
	// Short and fixed: while open, any device in radio range can join.
	pairingDuration = 120 * time.Second
	// pairingRetention keeps the found devices around after the window closes,
	// long enough to name them.
	pairingRetention  = 10 * time.Minute
	maxPairingDevices = 32
	maxNameRunes      = 64
	requestTimeout    = 10 * time.Second
)

// Status of a device found while the network was open.
const (
	statusJoined       = "joined"
	statusInterviewing = "interviewing"
	statusReady        = "ready"
	statusFailed       = "failed"
)

var (
	ErrUnknownDevice = errors.New("unknown pairing device")
	ErrNotRenamable  = errors.New("only newly added devices can be named here")
	ErrStillPairing  = errors.New("the device is still being configured")
	ErrBadName       = errors.New("invalid device name")
	ErrNameTaken     = errors.New("the name is already in use")
	ErrBridge        = errors.New("zigbee2mqtt refused the request")
	ErrNoReply       = errors.New("zigbee2mqtt did not reply")
)

var ieeePattern = regexp.MustCompile(`(?i)^0x[0-9a-f]{16}$`)

// PairingDevice is a device that showed up while the network was open.
type PairingDevice struct {
	IEEE        string `json:"ieee"`
	Name        string `json:"name"`
	Status      string `json:"status"`
	Supported   bool   `json:"supported"`
	Model       string `json:"model"`
	Vendor      string `json:"vendor"`
	Description string `json:"description"`
	Switches    int    `json:"switches"`
	// Renamable is true only for a device that joined under its default name:
	// renaming an established one would break whatever refers to it.
	Renamable bool `json:"renamable"`
}

// Pairing is the state of the join window as the dashboard sees it.
type Pairing struct {
	Active bool `json:"active"`
	// SecondsLeft is computed here because browser clocks drift.
	SecondsLeft int             `json:"secondsLeft"`
	Devices     []PairingDevice `json:"devices"`
}

type pairingState struct {
	end     time.Time        // end of the current or last window
	devices []*PairingDevice // join order
}

func (p *pairingState) open(now time.Time) bool { return now.Before(p.end) }

func (p *pairingState) expire(now time.Time) {
	if !p.end.IsZero() && now.Sub(p.end) >= pairingRetention {
		p.devices = nil
	}
}

// setWindow records that the network opened until end, or closed (zero end).
// Only a new window clears the list: extending an open one keeps it.
func (p *pairingState) setWindow(end time.Time) {
	now := time.Now()
	switch {
	case end.After(now):
		if !p.open(now) {
			p.devices = nil
		}
		p.end = end
	case p.open(now):
		p.end = now
	}
}

func (p *pairingState) find(ieee string) (int, *PairingDevice) {
	for i, d := range p.devices {
		if d.IEEE == ieee {
			return i, d
		}
	}
	return -1, nil
}

// request is a bridge request awaiting its reply.
type request struct {
	// apply runs under mu on the read loop when the reply is "ok", so the
	// state changes before any later message is handled.
	apply func()
	// reply carries the bridge's error text ("" on success) and is closed
	// when the connection drops.
	reply chan string
}

func (c *Client) failRequestsLocked() {
	for id, req := range c.requests {
		close(req.reply)
		delete(c.requests, id)
	}
}

// Pairing returns the join window and the devices found through it.
func (c *Client) Pairing() Pairing {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	c.pair.expire(now)
	out := Pairing{Devices: make([]PairingDevice, 0, len(c.pair.devices))}
	for _, d := range c.pair.devices {
		out.Devices = append(out.Devices, *d)
	}
	if c.conn != nil && c.pair.open(now) {
		out.Active = true
		out.SecondsLeft = max(0, int(math.Ceil(c.pair.end.Sub(now).Seconds())))
	}
	return out
}

// SetPairing opens the Zigbee network for pairingDuration, or closes it.
func (c *Client) SetPairing(ctx context.Context, active bool) error {
	seconds := 0
	if active {
		seconds = int(pairingDuration / time.Second)
	}
	c.mu.Lock()
	conn := c.conn
	c.mu.Unlock()
	return c.roundTrip(ctx, conn, "bridge/request/permit_join", map[string]any{"time": seconds}, func() {
		// bridge/info may still be on its way.
		var end time.Time
		if active {
			end = time.Now().Add(pairingDuration)
		}
		c.pair.setWindow(end)
	})
}

// Rename names a device that has just joined.
func (c *Client) Rename(ctx context.Context, ieee, name string) error {
	name = strings.TrimSpace(name)
	if !validName(name) {
		return ErrBadName
	}

	c.mu.Lock()
	conn := c.conn
	c.pair.expire(time.Now())
	_, d := c.pair.find(ieee)
	var err error
	switch {
	case conn == nil:
		err = ErrDisconnected
	case d == nil:
		err = ErrUnknownDevice
	case !d.Renamable:
		err = ErrNotRenamable
	case d.Status != statusReady && d.Status != statusFailed:
		err = ErrStillPairing
	}
	for other, n := range c.names {
		if err == nil && other != ieee && strings.EqualFold(n, name) {
			err = ErrNameTaken
		}
	}
	same := err == nil && d.Name == name
	c.mu.Unlock()
	if err != nil || same {
		return err
	}

	payload := map[string]any{"from": ieee, "to": name}
	return c.roundTrip(ctx, conn, "bridge/request/device/rename", payload, func() {
		if _, d := c.pair.find(ieee); d != nil {
			// bridge/devices may not have arrived: copy, so the state is
			// there under both names until it does.
			c.mergeStateLocked(name, c.states[d.Name], c.offline[d.Name])
			d.Name = name
		}
	})
}

func validName(name string) bool {
	n := utf8.RuneCountInString(name)
	return n >= 1 && n <= maxNameRunes &&
		!strings.ContainsAny(name, "/+#") &&
		strings.IndexFunc(name, unicode.IsControl) < 0 &&
		!strings.EqualFold(name, "bridge") &&
		!ieeePattern.MatchString(name)
}

// roundTrip sends a bridge request and waits for the matching reply.
func (c *Client) roundTrip(ctx context.Context, conn *websocket.Conn, topic string, payload map[string]any, apply func()) error {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return err
	}
	// Replies are broadcast to every frontend client, hence a unique id.
	id := "dlconn-" + hex.EncodeToString(b)
	payload["transaction"] = id
	req := &request{apply: apply, reply: make(chan string, 1)}

	c.mu.Lock()
	if conn == nil || c.conn != conn {
		c.mu.Unlock()
		return ErrDisconnected
	}
	c.requests[id] = req
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.requests, id)
		c.mu.Unlock()
	}()

	c.writeMu.Lock()
	_ = conn.SetWriteDeadline(time.Now().Add(writeTimeout))
	err := conn.WriteJSON(map[string]any{"topic": topic, "payload": payload})
	c.writeMu.Unlock()
	if err != nil {
		return ErrDisconnected
	}

	timeout := time.NewTimer(c.requestTimeout)
	defer timeout.Stop()
	select {
	case reason, ok := <-req.reply:
		switch {
		case !ok:
			return ErrDisconnected
		case reason == "":
			return nil
		}
		log.Printf("home switches: zigbee2mqtt refused %s: %q", topic, reason)
		if strings.Contains(reason, "already in use") {
			return ErrNameTaken
		}
		return ErrBridge
	case <-timeout.C:
		return ErrNoReply
	case <-ctx.Done():
		return ctx.Err()
	}
}

// handleBridge follows the join window, the join events and request replies.
func (c *Client) handleBridge(topic string, payload json.RawMessage) {
	switch {
	case topic == "bridge/info":
		c.handleInfo(payload)
	case topic == "bridge/event":
		c.handleEvent(payload)
	case strings.HasPrefix(topic, "bridge/response/"):
		c.handleResponse(payload)
	}
}

func (c *Client) handleInfo(payload json.RawMessage) {
	// bridge/info carries the network key and other secrets: decode these two
	// fields only, and never log or forward the payload.
	var info struct {
		PermitJoin *bool   `json:"permit_join"`
		End        float64 `json:"permit_join_end"` // epoch ms
	}
	if json.Unmarshal(payload, &info) != nil || info.PermitJoin == nil {
		return
	}
	var end time.Time
	if *info.PermitJoin {
		if info.End > 0 {
			end = time.UnixMilli(int64(info.End))
		} else {
			end = time.Now().Add(pairingDuration)
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pair.setWindow(end)
	c.notifyLocked()
}

func (c *Client) handleResponse(payload json.RawMessage) {
	var r struct {
		Status      string `json:"status"`
		Error       string `json:"error"`
		Transaction string `json:"transaction"`
	}
	if json.Unmarshal(payload, &r) != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	req := c.requests[r.Transaction]
	if req == nil {
		return // someone else's request
	}
	delete(c.requests, r.Transaction)
	reason := ""
	if r.Status == "ok" {
		req.apply()
		c.notifyLocked()
	} else if reason = r.Error; reason == "" {
		reason = "unknown error"
	}
	req.reply <- reason
}

func (c *Client) handleEvent(payload json.RawMessage) {
	var e struct {
		Type string `json:"type"`
		Data struct {
			Name       string `json:"friendly_name"`
			IEEE       string `json:"ieee_address"`
			Status     string `json:"status"`
			Supported  bool   `json:"supported"`
			Definition *struct {
				Model       string   `json:"model"`
				Vendor      string   `json:"vendor"`
				Description string   `json:"description"`
				Exposes     []expose `json:"exposes"`
			} `json:"definition"`
		} `json:"data"`
	}
	if json.Unmarshal(payload, &e) != nil || e.Data.IEEE == "" {
		return
	}
	var status string
	switch {
	case e.Type == "device_joined":
		status = statusJoined
	case e.Type == "device_interview" && e.Data.Status == "started":
		status = statusInterviewing
	case e.Type == "device_interview" && e.Data.Status == "successful":
		status = statusReady
	case e.Type == "device_interview" && e.Data.Status == "failed":
		status = statusFailed
	case e.Type != "device_leave":
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	c.pair.expire(now)
	i, d := c.pair.find(e.Data.IEEE)
	if e.Type == "device_leave" {
		if d != nil {
			c.pair.devices = slices.Delete(c.pair.devices, i, i+1)
			c.notifyLocked()
		}
		return
	}
	if d == nil {
		// Only what joins through an open window is listed; later events
		// still update the entries already there.
		if !c.pair.open(now) {
			return
		}
		if len(c.pair.devices) >= maxPairingDevices {
			c.pair.devices = slices.Delete(c.pair.devices, 0, 1)
		}
		d = &PairingDevice{IEEE: e.Data.IEEE, Name: e.Data.Name, Renamable: e.Data.Name == e.Data.IEEE}
		c.pair.devices = append(c.pair.devices, d)
	}
	d.Status = status
	if e.Data.Name != "" && e.Type == "device_joined" {
		d.Name = e.Data.Name
	}
	if status == statusReady {
		d.Supported = e.Data.Supported
		if def := e.Data.Definition; def != nil {
			d.Model, d.Vendor, d.Description = def.Model, def.Vendor, def.Description
			d.Switches = len(writableSwitches(def.Exposes))
		}
	}
	c.notifyLocked()
}

// syncNamesLocked follows renames reported by bridge/devices, ours or not,
// moving the known state along so a renamed switch does not turn "unknown".
func (c *Client) syncNamesLocked(names map[string]string) {
	type moved struct {
		to      string
		state   map[string]json.RawMessage
		offline bool
	}
	var renames []moved
	var gone []string
	for ieee, name := range names {
		if old, ok := c.names[ieee]; ok && old != name {
			renames = append(renames, moved{name, c.states[old], c.offline[old]})
			gone = append(gone, old)
		}
		if _, d := c.pair.find(ieee); d != nil {
			// A list older than our rename still says the previous name; only
			// a change from what the bridge last said counts.
			if old, ok := c.names[ieee]; !ok || old != name {
				d.Name = name
			}
		}
	}
	for _, old := range gone {
		delete(c.states, old)
		delete(c.offline, old)
	}
	for _, m := range renames {
		c.mergeStateLocked(m.to, m.state, m.offline)
	}
	c.names = names
}

// mergeStateLocked fills in name's state without overwriting newer values.
func (c *Client) mergeStateLocked(name string, state map[string]json.RawMessage, offline bool) {
	if len(state) > 0 && c.states[name] == nil {
		c.states[name] = make(map[string]json.RawMessage, len(state))
	}
	for k, v := range state {
		if _, ok := c.states[name][k]; !ok {
			c.states[name][k] = v
		}
	}
	if _, ok := c.offline[name]; !ok && offline {
		c.offline[name] = true
	}
}
