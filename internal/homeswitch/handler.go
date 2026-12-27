package homeswitch

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"dl_conn/internal/auth"
)

const (
	// Path lists the switches (GET) and sets one (POST).
	Path = "/api/home/switches"
	// KeyPath trades an unused one-time token for a switches-only key.
	KeyPath = "/api/home/switches/key"
	// PairingPath opens and closes the Zigbee network (POST).
	PairingPath = "/api/home/switches/pairing"
	// DevicesPath names a newly added device (POST).
	DevicesPath = "/api/home/switches/devices"
	// TitlePath sets the title the dashboard shows for a switch (POST).
	TitlePath = "/api/home/switches/title"

	maxBodyBytes = 1024
	maxKeys      = 256
)

// Handler serves the switches API.
//
// Callers authenticate with the dl_conn session, or with an access key: the
// GitHub Pages launcher is cross-site, so its requests never carry the session
// cookie, and the one-time token it holds dies in two minutes or as soon as a
// service is opened. The key it trades the token for lives as long as a
// session but opens nothing except this API. It travels only in the
// Authorization header, so it is not a CSRF vector.
type Handler struct {
	client   *Client
	sessions *auth.SessionManager
	tokens   *auth.TokenManager
	limiter  *auth.RateLimiter
	keyTTL   time.Duration

	mu   sync.Mutex
	keys map[string]accessKey
}

// accessKey is a switches-only key and the npub behind it. LEGACY-NPUB
type accessKey struct {
	expires time.Time
	owner   string
}

// RevokeOwner forgets the keys of an npub; "" forgets all of them.
func (h *Handler) RevokeOwner(owner string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for k, v := range h.keys {
		if owner == "" || v.owner == owner {
			delete(h.keys, k)
		}
	}
}

// NewHandler builds the API. A nil client means the feature is not configured:
// the routes then answer 404 instead of falling through to a proxied "/api".
func NewHandler(c *Client, sm *auth.SessionManager, tm *auth.TokenManager, keyTTL time.Duration) *Handler {
	return &Handler{
		client: c, sessions: sm, tokens: tm, keyTTL: keyTTL,
		limiter: auth.NewRateLimiter(5, 15, 5*time.Minute),
		keys:    make(map[string]accessKey),
	}
}

// RunCleanup reclaims idle rate-limit buckets until ctx is done.
func (h *Handler) RunCleanup(ctx context.Context) { h.limiter.RunCleanup(ctx) }

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	// "*" without Allow-Credentials: another origin can only get in by
	// presenting a credential itself, never by riding on a cookie.
	w.Header().Set("Access-Control-Allow-Origin", "*")
	if r.Method == http.MethodOptions {
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
		w.Header().Set("Access-Control-Max-Age", "86400")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if h.client == nil {
		writeError(w, http.StatusNotFound, "home switches are not configured")
		return
	}
	if r.URL.Path == KeyPath {
		h.serveKey(w, r)
		return
	}

	credential, ok := h.authorize(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if !h.limiter.Allow(credential) {
		auth.AllowTooManyRequests(w)
		return
	}
	var post http.HandlerFunc
	switch r.URL.Path {
	case PairingPath:
		post = h.servePairing
	case DevicesPath:
		post = h.serveRename
	case TitlePath:
		post = h.serveTitle
	}
	if post != nil {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		post(w, r)
		return
	}
	switch r.Method {
	case http.MethodGet:
		switches, connected := h.client.List()
		writeJSON(w, http.StatusOK, map[string]any{
			"connected": connected, "switches": switches, "pairing": h.client.Pairing(),
		})
	case http.MethodPost:
		h.serveSet(w, r)
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (h *Handler) servePairing(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Active *bool `json:"active"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes)).Decode(&req); err != nil || req.Active == nil {
		writeError(w, http.StatusBadRequest, `want {"active": bool}`)
		return
	}
	if err := h.client.SetPairing(r.Context(), *req.Active); err != nil {
		writeBridgeError(w, err)
		return
	}
	log.Printf("home switch pairing: active=%t remote=%s", *req.Active, h.sessions.IPForLog(r))
	writeJSON(w, http.StatusOK, h.client.Pairing())
}

func (h *Handler) serveRename(w http.ResponseWriter, r *http.Request) {
	var req struct {
		IEEE string `json:"ieee"`
		Name string `json:"name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes)).Decode(&req); err != nil || req.IEEE == "" || req.Name == "" {
		writeError(w, http.StatusBadRequest, `want {"ieee": string, "name": string}`)
		return
	}
	if err := h.client.Rename(r.Context(), req.IEEE, req.Name); err != nil {
		writeBridgeError(w, err)
		return
	}
	log.Printf("home switch rename: ieee=%q name=%q remote=%s", req.IEEE, strings.TrimSpace(req.Name), h.sessions.IPForLog(r))
	writeJSON(w, http.StatusOK, h.client.Pairing())
}

func (h *Handler) serveTitle(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID    string  `json:"id"`
		Title *string `json:"title"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes)).Decode(&req); err != nil || req.ID == "" || req.Title == nil {
		writeError(w, http.StatusBadRequest, `want {"id": string, "title": string}`)
		return
	}
	s, err := h.client.SetTitle(req.ID, *req.Title)
	if err != nil {
		code, msg := http.StatusInternalServerError, ErrTitleNotSaved.Error()
		switch {
		case errors.Is(err, ErrBadTitle):
			code, msg = http.StatusBadRequest, err.Error()
		case errors.Is(err, ErrUnknown):
			code, msg = http.StatusNotFound, err.Error()
		case errors.Is(err, ErrTitlesUnavailable):
			code, msg = http.StatusServiceUnavailable, err.Error()
		default:
			log.Printf("home switch title: %v", err)
		}
		writeError(w, code, msg)
		return
	}
	log.Printf("home switch title: id=%q name=%q remote=%s", s.ID, s.Name, h.sessions.IPForLog(r))
	writeJSON(w, http.StatusOK, s)
}

// writeBridgeError maps pairing failures. The errors are this package's own,
// so no raw bridge text reaches the client.
func writeBridgeError(w http.ResponseWriter, err error) {
	code := http.StatusGatewayTimeout
	switch {
	case errors.Is(err, ErrBadName):
		code = http.StatusBadRequest
	case errors.Is(err, ErrUnknownDevice):
		code = http.StatusNotFound
	case errors.Is(err, ErrNotRenamable), errors.Is(err, ErrStillPairing), errors.Is(err, ErrNameTaken):
		code = http.StatusConflict
	case errors.Is(err, ErrBridge):
		code = http.StatusBadGateway
	case errors.Is(err, ErrDisconnected):
		code = http.StatusServiceUnavailable
	}
	writeError(w, code, err.Error())
}

func (h *Handler) authorize(r *http.Request) (string, bool) {
	if key := bearer(r); key != "" && h.validKey(key) {
		return key, true
	}
	if h.sessions.ValidateSession(r) {
		return h.sessions.GetSessionID(r), true
	}
	return "", false
}

func (h *Handler) serveSet(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID      string `json:"id"`
		On      *bool  `json:"on"`
		Confirm bool   `json:"confirm"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes)).Decode(&req); err != nil || req.ID == "" || req.On == nil {
		writeError(w, http.StatusBadRequest, `want {"id": string, "on": bool}`)
		return
	}
	s, err := h.client.Set(r.Context(), req.ID, *req.On, req.Confirm)
	if err != nil {
		code := http.StatusGatewayTimeout
		switch {
		case errors.Is(err, ErrUnknown):
			code = http.StatusNotFound
		case errors.Is(err, ErrNeedsConfirm):
			code = http.StatusConflict
		case errors.Is(err, ErrDisconnected):
			code = http.StatusServiceUnavailable
		}
		writeError(w, code, err.Error())
		return
	}
	log.Printf("home switch set: name=%q on=%t remote=%s", s.Name, *req.On, h.sessions.IPForLog(r))
	writeJSON(w, http.StatusOK, s)
}

// serveKey issues an access key. The token is checked but not consumed, so it
// can still open a service afterwards; one that was already redeemed is
// refused, which keeps a token leaked after use worthless.
func (h *Handler) serveKey(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	token := bearer(r)
	if !h.tokens.ValidateUnused(token) {
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if !h.limiter.Allow(token) {
		auth.AllowTooManyRequests(w)
		return
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		writeError(w, http.StatusInternalServerError, "could not issue a key")
		return
	}
	key := base64.RawURLEncoding.EncodeToString(b)

	now := time.Now()
	h.mu.Lock()
	var oldest string
	for k, v := range h.keys {
		if now.After(v.expires) {
			delete(h.keys, k)
		} else if oldest == "" || v.expires.Before(h.keys[oldest].expires) {
			oldest = k
		}
	}
	if len(h.keys) >= maxKeys {
		delete(h.keys, oldest)
	}
	h.keys[key] = accessKey{expires: now.Add(min(h.keyTTL, auth.MaxLifetime)), owner: h.tokens.Owner(token)}
	h.mu.Unlock()

	writeJSON(w, http.StatusOK, map[string]string{"key": key})
}

func (h *Handler) validKey(key string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	v, ok := h.keys[key]
	if ok && time.Now().After(v.expires) {
		delete(h.keys, key)
		return false
	}
	return ok
}

func bearer(r *http.Request) string {
	scheme, value, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "bearer") {
		return ""
	}
	return strings.TrimSpace(value)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}
