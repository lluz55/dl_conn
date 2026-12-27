// Package testrelay is a minimal Nostr relay for tests on the loopback
// interface. It keeps every event in memory and is not part of the daemon.
package testrelay

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/nbd-wtf/go-nostr"
)

type subscriber struct {
	mu      sync.Mutex
	conn    *websocket.Conn
	filters map[string]nostr.Filters
}

func (s *subscriber) send(v ...any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.conn.WriteJSON(v)
}

type relay struct {
	mu     sync.Mutex
	events []nostr.Event
	subs   map[*subscriber]bool
}

// Start runs a relay until the test ends and returns its ws:// address.
func Start(t testing.TB) string {
	t.Helper()
	r := &relay{subs: map[*subscriber]bool{}}
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		conn, err := upgrader.Upgrade(w, req, nil)
		if err != nil {
			return
		}
		r.serve(&subscriber{conn: conn, filters: map[string]nostr.Filters{}})
	}))
	t.Cleanup(server.Close)
	return "ws" + strings.TrimPrefix(server.URL, "http")
}

func (r *relay) serve(s *subscriber) {
	r.mu.Lock()
	r.subs[s] = true
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.subs, s)
		r.mu.Unlock()
		_ = s.conn.Close()
	}()
	for {
		var message []json.RawMessage
		if err := s.conn.ReadJSON(&message); err != nil {
			return
		}
		if len(message) < 2 {
			continue
		}
		var label string
		_ = json.Unmarshal(message[0], &label)
		switch label {
		case "EVENT":
			var event nostr.Event
			if json.Unmarshal(message[1], &event) == nil {
				r.publish(s, event)
			}
		case "REQ":
			r.subscribe(s, message[1:])
		}
	}
}

func (r *relay) publish(from *subscriber, event nostr.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event)
	from.send("OK", event.ID, true, "")
	for s := range r.subs {
		for id, filters := range s.filters {
			if filters.Match(&event) {
				s.send("EVENT", id, event)
			}
		}
	}
}

func (r *relay) subscribe(s *subscriber, message []json.RawMessage) {
	var id string
	if json.Unmarshal(message[0], &id) != nil {
		return
	}
	var filters nostr.Filters
	for _, raw := range message[1:] {
		var f nostr.Filter
		if json.Unmarshal(raw, &f) == nil {
			filters = append(filters, f)
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	s.filters[id] = filters
	for i := range r.events {
		if filters.Match(&r.events[i]) {
			s.send("EVENT", id, r.events[i])
		}
	}
	s.send("EOSE", id)
}
