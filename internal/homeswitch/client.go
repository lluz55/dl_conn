// Package homeswitch exposes the home's Zigbee switches on the dashboard. It
// talks to zigbee2mqtt's own WebSocket API (the one its frontend uses), so it
// needs neither an MQTT client nor broker credentials.
package homeswitch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"sort"
	"strings"
	"sync"
	"time"

	"dl_conn/internal/config"

	"github.com/gorilla/websocket"
)

const (
	pingInterval = 25 * time.Second
	readTimeout  = 60 * time.Second
	writeTimeout = 5 * time.Second
	// confirmTimeout bounds how long Set waits for the device to report the
	// requested state. Zigbee answers in well under a second when the device
	// is powered; past this it is out of reach.
	confirmTimeout = 5 * time.Second
	maxBackoff     = 30 * time.Second
	// bridge/devices carries every device definition and runs to megabytes.
	maxMessageBytes = 32 << 20
)

var (
	ErrUnknown      = errors.New("unknown switch")
	ErrDisconnected = errors.New("zigbee2mqtt is not connected")
	ErrNeedsConfirm = errors.New("turning this switch off needs confirmation")
	ErrNoAnswer     = errors.New("the switch did not confirm the change")
)

// Switch is one on/off control as the dashboard sees it.
type Switch struct {
	ID string `json:"id"`
	// Name is what the dashboard shows: the user's title, else DefaultName.
	Name        string `json:"name"`
	DefaultName string `json:"defaultName"`
	// On is null until the device's state is known.
	On *bool `json:"on"`
	// Available is false only when zigbee2mqtt reports the device offline;
	// its availability feature is optional, and silence means "unknown".
	Available bool `json:"available"`
	// ConfirmOff asks the UI to confirm before turning this one off.
	ConfirmOff bool `json:"confirmOff"`
}

type control struct {
	id, device, property string
	name                 string
	on, off              json.RawMessage
	confirmOff           bool
}

// Client mirrors zigbee2mqtt's switches and publishes commands to it.
type Client struct {
	cfg config.HomeSwitchesConfig

	mu       sync.Mutex
	conn     *websocket.Conn
	controls []control
	states   map[string]map[string]json.RawMessage // device → property → value
	offline  map[string]bool
	// changed is closed and replaced on every update, waking Set.
	changed chan struct{}

	names          map[string]string // ieee → friendly name, per bridge/devices
	pair           pairingState
	requests       map[string]*request // transaction → awaiting reply
	requestTimeout time.Duration

	// titles outlive reconnects and absent devices, so reset leaves them.
	titles  map[string]string // switch id → user title, guarded by mu
	store   TitleStore        // nil: titles cannot be edited
	titleMu sync.Mutex        // serializes title writes

	writeMu sync.Mutex
}

func NewClient(cfg config.HomeSwitchesConfig) *Client {
	c := &Client{
		cfg: cfg, changed: make(chan struct{}),
		requests: make(map[string]*request), requestTimeout: requestTimeout,
	}
	c.reset()
	return c
}

func (c *Client) reset() {
	c.states = make(map[string]map[string]json.RawMessage)
	c.offline = make(map[string]bool)
	c.names = make(map[string]string)
}

// Run keeps the connection alive until ctx is done.
func (c *Client) Run(ctx context.Context) {
	backoff := time.Second
	failing := false
	for ctx.Err() == nil {
		connected, err := c.session(ctx)
		if ctx.Err() != nil {
			return
		}
		if connected {
			backoff, failing = time.Second, false
		}
		// One line per outage: an offline bridge must not flood the log. The
		// URL is left out because it may carry an auth token.
		if !failing {
			log.Printf("home switches: zigbee2mqtt connection lost, retrying: %v", redact(err, c.cfg.URL))
			failing = true
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

func redact(err error, url string) string {
	if err == nil {
		return "closed"
	}
	return strings.ReplaceAll(err.Error(), url, "[zigbee2mqtt]")
}

func (c *Client) session(ctx context.Context) (connected bool, err error) {
	dialer := websocket.Dialer{HandshakeTimeout: 10 * time.Second}
	conn, resp, err := dialer.DialContext(ctx, c.cfg.URL, nil)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = conn.Close() }()

	conn.SetReadLimit(maxMessageBytes)
	_ = conn.SetReadDeadline(time.Now().Add(readTimeout))
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(readTimeout))
	})

	c.mu.Lock()
	c.conn = conn
	c.reset()
	c.notifyLocked()
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.conn = nil
		c.failRequestsLocked()
		c.notifyLocked()
		c.mu.Unlock()
	}()
	log.Println("home switches: connected to zigbee2mqtt")

	done := make(chan struct{})
	defer close(done)
	go func() {
		ticker := time.NewTicker(pingInterval)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				_ = conn.Close()
				return
			case <-ticker.C:
				_ = conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(writeTimeout))
			}
		}
	}()

	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return true, err
		}
		_ = conn.SetReadDeadline(time.Now().Add(readTimeout))
		c.handle(data)
	}
}

func (c *Client) notifyLocked() {
	close(c.changed)
	c.changed = make(chan struct{})
}

func (c *Client) handle(data []byte) {
	var msg struct {
		Topic   string          `json:"topic"`
		Payload json.RawMessage `json:"payload"`
	}
	if json.Unmarshal(data, &msg) != nil || msg.Topic == "" {
		return
	}

	if msg.Topic == "bridge/devices" {
		controls, err := parseDevices(msg.Payload, c.cfg.Devices)
		if err != nil {
			log.Printf("home switches: ignoring malformed device list: %v", err)
			return
		}
		names := deviceNames(msg.Payload)
		c.mu.Lock()
		c.controls = controls
		c.syncNamesLocked(names)
		c.notifyLocked()
		c.mu.Unlock()
		return
	}
	if strings.HasPrefix(msg.Topic, "bridge/") {
		c.handleBridge(msg.Topic, msg.Payload)
		return
	}

	if device, ok := strings.CutSuffix(msg.Topic, "/availability"); ok {
		var a struct {
			State string `json:"state"`
		}
		if json.Unmarshal(msg.Payload, &a) == nil && a.State != "" {
			c.mu.Lock()
			c.offline[device] = a.State == "offline"
			c.notifyLocked()
			c.mu.Unlock()
		}
		return
	}

	var props map[string]json.RawMessage
	if json.Unmarshal(msg.Payload, &props) != nil {
		return // non-object payloads are not device state
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	state := c.states[msg.Topic]
	if state == nil {
		state = make(map[string]json.RawMessage, len(props))
		c.states[msg.Topic] = state
	}
	for k, v := range props {
		state[k] = v
	}
	c.notifyLocked()
}

// List returns the switches and whether zigbee2mqtt is connected.
func (c *Client) List() ([]Switch, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]Switch, 0, len(c.controls))
	for _, ctl := range c.controls {
		out = append(out, c.viewLocked(ctl))
	}
	sort.SliceStable(out, func(i, j int) bool {
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out, c.conn != nil
}

func (c *Client) viewLocked(ctl control) Switch {
	s := Switch{
		ID: ctl.id, Name: ctl.name, DefaultName: ctl.name, ConfirmOff: ctl.confirmOff,
		Available: !c.offline[ctl.device],
	}
	if title := c.titles[ctl.id]; title != "" {
		s.Name = title
	}
	v := c.states[ctl.device][ctl.property]
	if sameJSON(v, ctl.on) {
		on := true
		s.On = &on
	} else if sameJSON(v, ctl.off) {
		on := false
		s.On = &on
	}
	return s
}

func (c *Client) findLocked(id string) (control, bool) {
	for _, ctl := range c.controls {
		if ctl.id == id {
			return ctl, true
		}
	}
	return control{}, false
}

// Set turns a switch on or off and waits for the device to report the new
// state, so a nil error means the relay really moved. The target is an absolute
// state rather than a toggle: a repeated request cannot undo itself.
func (c *Client) Set(ctx context.Context, id string, on, confirmed bool) (Switch, error) {
	c.mu.Lock()
	ctl, ok := c.findLocked(id)
	conn := c.conn
	c.mu.Unlock()
	if conn == nil {
		return Switch{}, ErrDisconnected
	}
	if !ok {
		return Switch{}, ErrUnknown
	}
	if ctl.confirmOff && !on && !confirmed {
		return Switch{}, ErrNeedsConfirm
	}

	value := ctl.off
	if on {
		value = ctl.on
	}
	msg := map[string]any{
		"topic":   ctl.device + "/set",
		"payload": map[string]json.RawMessage{ctl.property: value},
	}
	c.writeMu.Lock()
	_ = conn.SetWriteDeadline(time.Now().Add(writeTimeout))
	err := conn.WriteJSON(msg)
	c.writeMu.Unlock()
	if err != nil {
		return Switch{}, ErrDisconnected
	}

	timeout := time.NewTimer(confirmTimeout)
	defer timeout.Stop()
	for {
		c.mu.Lock()
		s := c.viewLocked(ctl)
		changed, alive := c.changed, c.conn == conn
		c.mu.Unlock()
		if !alive {
			return Switch{}, ErrDisconnected
		}
		if s.On != nil && *s.On == on {
			return s, nil
		}
		select {
		case <-changed:
		case <-timeout.C:
			return s, ErrNoAnswer
		case <-ctx.Done():
			return s, ctx.Err()
		}
	}
}

func sameJSON(a, b json.RawMessage) bool {
	return len(a) > 0 && bytes.Equal(bytes.TrimSpace(a), bytes.TrimSpace(b))
}

const accessSet = 2 // zigbee2mqtt "access" bit: the property can be written

type exposedFeature struct {
	Name     string          `json:"name"`
	Property string          `json:"property"`
	Access   int             `json:"access"`
	ValueOn  json.RawMessage `json:"value_on"`
	ValueOff json.RawMessage `json:"value_off"`
}

type expose struct {
	Type     string           `json:"type"`
	Endpoint string           `json:"endpoint"`
	Features []exposedFeature `json:"features"`
}

type switchFeature struct {
	endpoint string
	exposedFeature
}

// writableSwitches picks the writable on/off controls out of a definition.
// Only "switch" exposes count: other writable binaries (child lock, LED
// indicator) are settings.
func writableSwitches(exposes []expose) []switchFeature {
	var out []switchFeature
	for _, e := range exposes {
		if e.Type != "switch" {
			continue
		}
		for _, f := range e.Features {
			if f.Name != "state" || f.Access&accessSet == 0 || len(f.ValueOn) == 0 || len(f.ValueOff) == 0 {
				continue
			}
			out = append(out, switchFeature{e.Endpoint, f})
		}
	}
	return out
}

// deviceNames maps each device's address to its friendly name. The payload was
// already validated by parseDevices.
func deviceNames(raw json.RawMessage) map[string]string {
	var devices []struct {
		IEEE string `json:"ieee_address"`
		Name string `json:"friendly_name"`
	}
	_ = json.Unmarshal(raw, &devices)
	names := make(map[string]string, len(devices))
	for _, d := range devices {
		names[d.IEEE] = d.Name
	}
	return names
}

// parseDevices extracts the writable on/off switches.
func parseDevices(raw json.RawMessage, overrides []config.HomeSwitchDevice) ([]control, error) {
	var devices []struct {
		IEEE       string `json:"ieee_address"`
		Name       string `json:"friendly_name"`
		Disabled   bool   `json:"disabled"`
		Definition *struct {
			Exposes []expose `json:"exposes"`
		} `json:"definition"`
	}
	if err := json.Unmarshal(raw, &devices); err != nil {
		return nil, err
	}

	controls := []control{}
	for _, d := range devices {
		if d.Disabled || d.Definition == nil {
			continue
		}
		for _, f := range writableSwitches(d.Definition.Exposes) {
			ctl := control{
				id:       d.IEEE + "/" + f.Property,
				device:   d.Name,
				property: f.Property,
				name:     displayName(d.Name, f.endpoint),
				on:       f.ValueOn,
				off:      f.ValueOff,
			}
			if applyOverrides(&ctl, f.endpoint, overrides) {
				controls = append(controls, ctl)
			}
		}
	}
	sort.SliceStable(controls, func(i, j int) bool {
		return strings.ToLower(controls[i].name) < strings.ToLower(controls[j].name)
	})
	return controls, nil
}

// applyOverrides applies matching config entries in order and reports whether
// the switch should be shown.
func applyOverrides(ctl *control, endpoint string, overrides []config.HomeSwitchDevice) bool {
	visible := true
	for _, o := range overrides {
		if o.Device != ctl.device || (o.Endpoint != "" && o.Endpoint != endpoint) {
			continue
		}
		if o.Name != "" {
			ctl.name = o.Name
			if o.Endpoint == "" && endpoint != "" {
				ctl.name += " " + strings.TrimPrefix(endpoint, "l")
			}
		}
		ctl.confirmOff = ctl.confirmOff || o.ConfirmOff
		if o.Hidden {
			visible = false
		}
	}
	return visible
}

// displayName turns "switch.living_room" + "l2" into "Living room 2".
func displayName(friendly, endpoint string) string {
	name := strings.TrimPrefix(friendly, "switch.")
	name = strings.TrimSpace(strings.ReplaceAll(name, "_", " "))
	if name == "" {
		name = friendly
	}
	runes := []rune(name)
	if len(runes) > 0 {
		name = strings.ToUpper(string(runes[0])) + string(runes[1:])
	}
	if endpoint != "" {
		name += " " + strings.TrimPrefix(endpoint, "l")
	}
	return name
}
