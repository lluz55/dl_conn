// Package devicelink connects dl_conn to the dl-link v1 standard: paired
// devices, their browser sessions and the relay side of pairing.
package devicelink

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"dl_conn/internal/auth"

	"github.com/lluz55/dl_framework_nostr/pkg/link"
	"github.com/lluz55/dl_framework_nostr/pkg/linkserver"
	"github.com/lluz55/dl_framework_nostr/pkg/relays"
	gonostr "github.com/nbd-wtf/go-nostr"
)

const (
	// App is the invite scheme of dl_conn.
	App = "dlconn"
	// StateFile holds devices, codes and sessions inside the state directory.
	StateFile = "link.json"
	// watchEvery is how soon a change made by the command line takes effect.
	watchEvery = time.Second
	// maxSignedBody bounds the body of the daemon's own signed routes.
	maxSignedBody = 8 << 10
)

// Options configure the link.
type Options struct {
	StateDir string
	// SecretKey is the daemon key, hex.
	SecretKey string
	Version   string
	// URLs returns the public base URLs of the daemon.
	URLs func() []string
	// Relays configured by the operator; nil means the default list, four of
	// them in use.
	Relays []string
	// TypedCodeRelays replaces where typed-code invites are published.
	TypedCodeRelays []string
	// Now replaces the clock in tests.
	Now func() time.Time
}

// Link is the dl-link side of the daemon or of its command line.
type Link struct {
	Server *linkserver.Server
	Nostr  *linkserver.Nostr
	pool   *relays.Pool
	pubKey string

	// mu serializes the changes of Refresh and PublishAddress callers.
	mu sync.Mutex
}

// New opens the state and builds the server and its relay side. It connects to
// nothing.
func New(o Options) (*Link, error) {
	pubKey, err := gonostr.GetPublicKey(o.SecretKey)
	if err != nil {
		return nil, errors.New("devicelink: invalid daemon key")
	}
	store, err := linkserver.NewFileStore(filepath.Join(o.StateDir, StateFile))
	if err != nil {
		return nil, fmt.Errorf("devicelink: state: %w", err)
	}
	configured := usableRelays(o.Relays)
	cfg := linkserver.Config{App: App, Name: "dl_conn", Version: o.Version, PubKey: pubKey,
		URLs: o.URLs, Relays: configured, Store: store, Sessions: true, Now: o.Now}
	srv, err := linkserver.New(cfg)
	// An invite has a length limit: advertise fewer relays rather than none.
	for err != nil && len(cfg.Relays) > 0 {
		cfg.Relays = slices.Clone(cfg.Relays[:len(cfg.Relays)-1])
		if srv, err = linkserver.New(cfg); err == nil {
			log.Printf("dl-link: only %d of the %d configured relays fit in pairing links",
				len(cfg.Relays), len(configured))
		}
	}
	if err != nil {
		return nil, fmt.Errorf("devicelink: %w", err)
	}
	pool := relays.New(relays.Options{Relays: configured, Active: len(configured), AuthKey: o.SecretKey})
	nostr, err := srv.Nostr(o.SecretKey, publisher{pool, o.TypedCodeRelays})
	if err != nil {
		return nil, fmt.Errorf("devicelink: %w", err)
	}
	return &Link{Server: srv, Nostr: nostr, pool: pool, pubKey: pubKey}, nil
}

// usableRelays drops what dl-link does not accept; nil means the default list.
func usableRelays(in []string) []string {
	var out []string
	for _, r := range in {
		if link.ValidRelayURL(r) {
			out = append(out, r)
		} else {
			log.Print("dl-link: ignoring a configured relay it cannot use (wss:// required)")
		}
	}
	return out
}

// publisher sends typed-code invites, the only use of PublishTo, to the
// configured list when there is one.
type publisher struct {
	pool       *relays.Pool
	typedCodes []string
}

func (p publisher) Publish(ctx context.Context, e gonostr.Event) error {
	return p.pool.Publish(ctx, e)
}

func (p publisher) PublishTo(ctx context.Context, urls []string, e gonostr.Event) error {
	if len(p.typedCodes) > 0 {
		urls = p.typedCodes
	}
	return p.pool.PublishTo(ctx, urls, e)
}

// Start listens for pairing requests and follows changes of the state file,
// until ctx ends. removed is called with each device that was removed.
func (l *Link) Start(ctx context.Context, removed func(pubkey string)) {
	l.Server.Subscribe(removed)
	go l.Server.Watch(ctx, watchEvery)
	go func() {
		err := l.pool.Subscribe(ctx, l.Nostr.Filter(), nil, l.Nostr.Handle)
		if err != nil && ctx.Err() == nil {
			log.Printf("dl-link: relay subscription ended: %v", err)
		}
	}()
}

// PublishAddress tells every device where the daemon is.
func (l *Link) PublishAddress(ctx context.Context) {
	l.mu.Lock()
	defer l.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := l.Nostr.PublishAddress(ctx); err != nil && ctx.Err() == nil {
		log.Printf("dl-link: publishing the address: %v", err)
	}
}

// call runs one of the library's session routes on behalf of r.
func (l *Link) call(r *http.Request, path string, body []byte, cookie string) *http.Response {
	req := httptest.NewRequestWithContext(r.Context(), http.MethodPost, path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: linkserver.SessionCookie, Value: cookie})
	}
	rec := httptest.NewRecorder()
	l.Server.Handler().ServeHTTP(rec, req)
	return rec.Result()
}

// Redeem implements auth.TicketRedeemer.
func (l *Link) Redeem(r *http.Request, ticket, next string) (value, device, location string, ok bool) {
	body, err := json.Marshal(map[string]string{"ticket": ticket, "next": next})
	if err != nil {
		return "", "", "", false
	}
	res := l.call(r, "/auth", body, "")
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusSeeOther {
		return "", "", "", false
	}
	for _, c := range res.Cookies() {
		if c.Name == linkserver.SessionCookie {
			value = c.Value
		}
	}
	d, err := l.session(value)
	if err != nil {
		return "", "", "", false
	}
	return value, d.PubKey, res.Header.Get("Location"), true
}

func (l *Link) session(value string) (linkserver.Device, error) {
	req := &http.Request{Header: http.Header{}}
	req.AddCookie(&http.Cookie{Name: linkserver.SessionCookie, Value: value})
	return l.Server.Session(req)
}

// Alive implements auth.DeviceSessions.
func (l *Link) Alive(value, device string) bool {
	d, err := l.session(value)
	return err == nil && d.PubKey == device
}

// End implements auth.DeviceSessions.
func (l *Link) End(value string) {
	res := l.call(&http.Request{}, "/auth/logout", nil, value)
	_ = res.Body.Close()
}

// Signed lets a request signed by a paired device through as authenticated; an
// unsigned one passes unchanged, to be judged by next.
func (l *Link) Signed(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(link.AuthHeader) == "" {
			next.ServeHTTP(w, r)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxSignedBody))
		if err != nil {
			linkserver.WriteError(w, linkserver.ErrBadRequest)
			return
		}
		d, err := l.Server.Authenticate(r, body)
		if err != nil {
			linkserver.WriteError(w, err)
			return
		}
		r = auth.WithSignedDevice(r, d.PubKey)
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
		next.ServeHTTP(w, r)
	})
}
