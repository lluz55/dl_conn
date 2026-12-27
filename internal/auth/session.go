package auth

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"log"
	"net"
	"net/http"
	"slices"
	"sync"
	"time"
)

// Ceilings of every browser session. Configuration may lower them, not raise
// them.
const (
	MaxIdle     = 4 * time.Hour
	MaxLifetime = 24 * time.Hour
)

// Cookie names. DeviceCookieName holds a session of a paired device,
// LegacyCookieName one opened by the npub handshake.
const (
	DeviceCookieName = "__Host-dl_session"
	LegacyCookieName = "dl_conn_session" // LEGACY-NPUB
)

// SessionManager manages browser sessions: a sliding idle limit, an absolute
// limit, and an owner (a paired device or a legacy npub) whose removal ends the
// session and everything still running under it.
type SessionManager struct {
	mu       sync.Mutex
	sessions map[string]*Session
	ttl      time.Duration
	maxAge   time.Duration
	now      func() time.Time
	// devices backs the sessions of paired devices; nil without dl-link.
	devices DeviceSessions
	// anonymizeLogs and partitioned mirror the operator's auth.* settings
	// (see config.AuthConfig). They are read-only after construction.
	anonymizeLogs bool
	partitioned   bool
	embedOrigin   string
}

// DeviceSessions is the persistent side of the sessions of paired devices.
type DeviceSessions interface {
	// Alive reports whether the session still exists and its device is still
	// paired.
	Alive(value, device string) bool
	// End forgets the session.
	End(value string)
}

// Options configures a SessionManager beyond its TTL. The zero value is the
// hardened default: addresses anonymized in the log, no Partitioned attribute.
type Options struct {
	// AnonymizeLogs writes client addresses truncated to their network
	// prefix rather than in full. See Anonymize.
	AnonymizeLogs bool
	// Partitioned adds the CHIPS attribute to every cookie issued.
	Partitioned bool
	// EmbedOrigin is the origin allowed to frame proxied services; empty
	// disables embedding. See embed.go.
	EmbedOrigin string
	// MaxAge is the absolute lifetime of a session; zero or anything above
	// MaxLifetime means MaxLifetime.
	MaxAge time.Duration
	// Now replaces the clock in tests.
	Now func() time.Time
}

// Session represents an authenticated user session.
type Session struct {
	ID        string
	CreatedAt time.Time
	LastSeen  time.Time
	// IP is the client address that redeemed the credential to create this
	// session (see ClientIP). ValidateSession requires every later request
	// carrying the session cookie to come from the same address, so a
	// copied/leaked cookie alone isn't enough to keep the tunnel-wide access
	// it grants — see docs/okf/concepts/security.md.
	IP string
	// Owner is the public key of the device or npub the session belongs to.
	Owner string
	// Device marks a session of a paired device.
	Device bool

	ctx    context.Context
	cancel context.CancelFunc
}

// NewSessionManager creates a SessionManager with the given idle limit.
func NewSessionManager(ttl time.Duration) *SessionManager {
	return NewSessionManagerWithOptions(ttl, Options{AnonymizeLogs: true})
}

// NewSessionManagerWithOptions creates a SessionManager with an explicit idle
// limit and hardening policy.
func NewSessionManagerWithOptions(ttl time.Duration, opts Options) *SessionManager {
	if ttl <= 0 || ttl > MaxIdle {
		ttl = MaxIdle
	}
	if opts.MaxAge <= 0 || opts.MaxAge > MaxLifetime {
		opts.MaxAge = MaxLifetime
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	sm := &SessionManager{
		sessions:      make(map[string]*Session),
		ttl:           ttl,
		maxAge:        opts.MaxAge,
		now:           opts.Now,
		anonymizeLogs: opts.AnonymizeLogs,
		partitioned:   opts.Partitioned,
		embedOrigin:   opts.EmbedOrigin,
	}
	go sm.cleanupLoop()
	return sm
}

// SetDevices connects the sessions of paired devices to their store.
func (sm *SessionManager) SetDevices(d DeviceSessions) {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	sm.devices = d
}

// Lifetimes returns the idle and absolute limits in force.
func (sm *SessionManager) Lifetimes() (idle, absolute time.Duration) { return sm.ttl, sm.maxAge }

// CreateSession creates a new session without an owner, bound to r's client
// address, and returns its ID.
func (sm *SessionManager) CreateSession(r *http.Request) string {
	return sm.CreateOwnedSession(r, "")
}

// CreateOwnedSession is CreateSession for the npub that was issued the token.
func (sm *SessionManager) CreateOwnedSession(r *http.Request, owner string) string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	id := base64.URLEncoding.EncodeToString(b)
	sm.add(&Session{ID: id, IP: ClientIP(r), Owner: owner})
	return id
}

// AddDeviceSession registers the session a paired device just opened.
func (sm *SessionManager) AddDeviceSession(r *http.Request, value, device string) {
	sm.add(&Session{ID: value, IP: ClientIP(r), Owner: device, Device: true})
}

func (sm *SessionManager) add(s *Session) {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	now := sm.now()
	s.CreatedAt, s.LastSeen = now, now
	// The ceiling also cuts what is still running under the session.
	s.ctx, s.cancel = context.WithTimeout(context.Background(), sm.maxAge)
	sm.sessions[s.ID] = s
}

type signedDeviceKey struct{}

// WithSignedDevice marks r as signed by a paired device, which then counts as
// authenticated. Only the code that verified the signature may call it.
func WithSignedDevice(r *http.Request, device string) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), signedDeviceKey{}, device))
}

func signedDevice(r *http.Request) string {
	device, _ := r.Context().Value(signedDeviceKey{}).(string)
	return device
}

// credentials lists the session values r presents where each may be used, in
// order of preference.
func (sm *SessionManager) credentials(r *http.Request) []string {
	var out []string
	add := func(v string) {
		if v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	if sessionCookieUsable(r) {
		for _, name := range []string{DeviceCookieName, LegacyCookieName} {
			for _, c := range r.CookiesNamed(name) {
				add(c.Value)
			}
		}
	}
	// The embedded-frame cookie, only where it is not a CSRF vector.
	add(sm.embedSessionID(r))
	if authHeader := r.Header.Get("Authorization"); len(authHeader) > 7 && authHeader[:7] == "Bearer " {
		add(authHeader[7:])
	}
	return out
}

// lookup returns the live session of value, forgetting an expired one.
func (sm *SessionManager) lookup(value, ip string) (Session, bool) {
	sm.mu.Lock()
	s, ok := sm.sessions[value]
	if !ok {
		sm.mu.Unlock()
		return Session{}, false
	}
	now := sm.now()
	if now.Sub(s.LastSeen) >= sm.ttl || now.Sub(s.CreatedAt) >= sm.maxAge {
		sm.mu.Unlock()
		sm.Invalidate(value)
		return Session{}, false
	}
	if !sameClient(s.IP, ip) {
		// Not deleted: a stolen cookie shouldn't be able to evict the
		// legitimate session, and a legitimate client whose address
		// genuinely changed (Wi-Fi/cellular handoff, ISP re-IP) just needs
		// to open a fresh session rather than losing this one outright.
		log.Printf("session denied: id_prefix=%s bound_ip=%s request_ip=%s reason=ip mismatch",
			TokenPrefix(value), sm.logIP(s.IP), sm.logIP(ip))
		sm.mu.Unlock()
		return Session{}, false
	}
	found, devices := *s, sm.devices
	sm.mu.Unlock()
	// The store is read outside the lock: it is a file.
	if found.Device && (devices == nil || !devices.Alive(value, found.Owner)) {
		sm.Invalidate(value)
		return Session{}, false
	}
	sm.mu.Lock()
	if s := sm.sessions[value]; s != nil {
		s.LastSeen = now // sliding renewal
	}
	sm.mu.Unlock()
	return found, true
}

func (sm *SessionManager) session(r *http.Request) (Session, bool) {
	ip := ClientIP(r)
	for _, value := range sm.credentials(r) {
		if s, ok := sm.lookup(value, ip); ok {
			return s, true
		}
	}
	return Session{}, false
}

// ValidateSession reports whether r is signed by a paired device or carries a
// live session, sliding its idle limit forward.
func (sm *SessionManager) ValidateSession(r *http.Request) bool {
	if signedDevice(r) != "" {
		return true
	}
	_, ok := sm.session(r)
	return ok
}

// Invalidate removes a session immediately, regardless of its limits, and cuts
// what runs under it.
func (sm *SessionManager) Invalidate(sessionID string) {
	if sessionID == "" {
		return
	}
	sm.mu.Lock()
	s := sm.sessions[sessionID]
	delete(sm.sessions, sessionID)
	devices := sm.devices
	sm.mu.Unlock()
	if s == nil {
		return
	}
	s.cancel()
	if s.Device && devices != nil {
		devices.End(sessionID)
	}
}

// Logout ends every session r presents.
func (sm *SessionManager) Logout(r *http.Request) {
	for _, value := range sm.credentials(r) {
		sm.Invalidate(value)
	}
}

// RevokeOwner ends every session of a device or npub.
func (sm *SessionManager) RevokeOwner(owner string) {
	if owner == "" {
		return
	}
	sm.revoke(func(s *Session) bool { return s.Owner == owner })
}

// RevokeLegacy ends every session that does not belong to a paired device.
func (sm *SessionManager) RevokeLegacy() {
	sm.revoke(func(s *Session) bool { return !s.Device })
}

func (sm *SessionManager) revoke(match func(*Session) bool) {
	var ids []string
	sm.mu.Lock()
	for id, s := range sm.sessions {
		if match(s) {
			ids = append(ids, id)
		}
	}
	sm.mu.Unlock()
	for _, id := range ids {
		sm.Invalidate(id)
	}
}

// Guard ties a proxied request to the session that authorized it: when the
// session ends (removal, logout, absolute limit) the request is cancelled and
// its connection cut, WebSockets and streams included. The caller must serve
// the returned writer and request, and call done when finished. ok is false
// when r has no live session, also if it ended just after ValidateSession: the
// request must then be refused, or it would run with nothing to cut it.
func (sm *SessionManager) Guard(w http.ResponseWriter, r *http.Request) (
	_ http.ResponseWriter, _ *http.Request, done func(), ok bool) {
	s, ok := sm.session(r)
	if !ok {
		return w, r, func() {}, false
	}
	ctx, cancel := context.WithCancel(r.Context())
	g := &guardedWriter{ResponseWriter: w}
	stop := context.AfterFunc(s.ctx, func() {
		cancel()
		g.cut()
	})
	return g, r.WithContext(ctx), func() {
		stop()
		cancel()
	}, true
}

// guardedWriter remembers a hijacked connection, so that it can be closed.
type guardedWriter struct {
	http.ResponseWriter
	mu   sync.Mutex
	conn net.Conn
	dead bool
}

// Hijack implements http.Hijacker for protocol upgrades.
func (g *guardedWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, brw, err := http.NewResponseController(g.ResponseWriter).Hijack()
	if err != nil {
		return nil, nil, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.conn = conn
	if g.dead {
		_ = conn.Close()
	}
	return conn, brw, nil
}

// Unwrap keeps flushing and deadlines available.
func (g *guardedWriter) Unwrap() http.ResponseWriter { return g.ResponseWriter }

func (g *guardedWriter) cut() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.dead = true
	if g.conn != nil {
		_ = g.conn.Close()
		return
	}
	// Unblocks a write to a client that stopped reading.
	_ = http.NewResponseController(g.ResponseWriter).SetWriteDeadline(time.Now())
}

// IsCredential reports whether value is a session this daemon issued.
func (sm *SessionManager) IsCredential(value string) bool {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	_, ok := sm.sessions[value]
	return ok
}

// sameClient reports whether ip a and ip b should be treated as the same
// client for session binding. IPv6 is compared by its /64 routing prefix
// rather than byte-for-byte: RFC 4941 privacy extensions rotate the
// interface identifier (the low 64 bits) on a timer, independent of any
// actual network change, and that rotation lands mid-session on mobile
// carriers — it was showing up as "session denied: reason=ip mismatch" on
// every websocket reconnect for a client whose address hadn't meaningfully
// changed, which broke the Hermes chat websocket entirely for anyone not on
// a static-prefix connection. IPv4 has no equivalent rotation, so it still
// requires an exact match.
func sameClient(a, b string) bool {
	if a == b {
		return true
	}
	ipA, ipB := net.ParseIP(a), net.ParseIP(b)
	if ipA == nil || ipB == nil {
		return false
	}
	if ipA.To4() != nil || ipB.To4() != nil {
		return false // exact match already failed above
	}
	mask := net.CIDRMask(64, 128)
	return ipA.Mask(mask).Equal(ipB.Mask(mask))
}

// ClientIP extracts the address of the actual client that reached
// cloudflared, not the tunnel-local connection that reaches dl_conn itself
// (cloudflared always connects to the origin over localhost, so RemoteAddr
// alone is useless for this — every request would look like it came from
// the same machine). Cloudflare's edge sets Cf-Connecting-Ip on every
// request that reaches cloudflared and it cannot be spoofed by the client
// past the edge, which is the only path into dl_conn's HTTP server.
//
// Deliberately not falling back to X-Forwarded-For: unlike Cf-Connecting-Ip
// it's an ordinary header cloudflared just passes through, so anyone talking
// to dl_conn directly (LAN access without going through the tunnel) could
// set it themselves and impersonate any address. RemoteAddr is the only safe
// fallback for that case.
//
// Behind a front that is not Cloudflare the header is client-controlled and is
// ignored altogether (see TrustCloudflareClientIP).
func ClientIP(r *http.Request) string {
	if trustCFConnectingIP.Load() {
		if ip := r.Header.Get("Cf-Connecting-Ip"); ip != "" {
			return ip
		}
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

// SetSessionCookie writes a secure session cookie to the response.
func (sm *SessionManager) SetSessionCookie(w http.ResponseWriter, sessionID string) {
	cookie := &http.Cookie{
		Name:        LegacyCookieName,
		Value:       sessionID,
		Path:        "/",
		HttpOnly:    true,
		Secure:      true,
		SameSite:    http.SameSiteLaxMode,
		MaxAge:      int(sm.ttl.Seconds()),
		Partitioned: sm.partitioned,
	}
	http.SetCookie(w, cookie)
}

// ClearSessionCookie overwrites the session cookie with an already-expired
// one, so the browser drops it immediately instead of resending an
// invalidated session ID on its next request.
func (sm *SessionManager) ClearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:        LegacyCookieName,
		Value:       "",
		Path:        "/",
		HttpOnly:    true,
		Secure:      true,
		SameSite:    http.SameSiteLaxMode,
		MaxAge:      -1,
		Partitioned: sm.partitioned,
	})
}

// CookiesPartitioned reports whether the cookies this manager issues carry
// the CHIPS Partitioned attribute. Callers outside the auth package use it for
// the other credentials dl_conn hands the browser (the service cookie, the
// dsh launch cookie), which belong to the same trust decision and must be
// partitioned or not together.
func (sm *SessionManager) CookiesPartitioned() bool {
	return sm.partitioned
}

// GetSessionID returns the identity r authenticates with: the signing device,
// else the live session value, else the first value presented.
func (sm *SessionManager) GetSessionID(r *http.Request) string {
	if device := signedDevice(r); device != "" {
		return device
	}
	if s, ok := sm.session(r); ok {
		return s.ID
	}
	if c := sm.credentials(r); len(c) > 0 {
		return c[0]
	}
	return ""
}

func (sm *SessionManager) cleanupLoop() {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for range ticker.C {
		sm.Cleanup()
	}
}

// Cleanup removes expired sessions.
func (sm *SessionManager) Cleanup() {
	sm.mu.Lock()
	now := sm.now()
	var ids []string
	for id, s := range sm.sessions {
		if now.Sub(s.LastSeen) >= sm.ttl || now.Sub(s.CreatedAt) >= sm.maxAge {
			ids = append(ids, id)
		}
	}
	sm.mu.Unlock()
	for _, id := range ids {
		sm.Invalidate(id)
	}
}
