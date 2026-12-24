package auth

import (
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Access levels. The Nostr login proves possession of a key; with a passkey
// policy configured, that alone opens only the exempt prefixes, and
// everything else also needs a passkey verified on this session.

// Need is what a route requires of a session.
type Need int

const (
	// NeedSession accepts any live session (exempt prefixes).
	NeedSession Need = iota
	// NeedVerified requires a session whose passkey was verified.
	NeedVerified
	// NeedRecent additionally requires that the passkey was verified, or a
	// NeedRecent route used, within PasskeyPolicy.SensitiveIdle.
	NeedRecent
)

// Verdict is the answer to an access check.
type Verdict int

const (
	// Denied: no usable session.
	Denied Verdict = iota
	// PasskeyNeeded: the session is live but a passkey check is due.
	PasskeyNeeded
	// Granted: the request may proceed.
	Granted
)

// PasskeyPath is where the passkey page and its API live.
const PasskeyPath = "/auth/passkey/"

// PasskeyPolicy says which routes the Nostr login alone does not open.
type PasskeyPolicy struct {
	// ExemptPrefixes open with the Nostr login alone, for clients that
	// cannot do WebAuthn.
	ExemptPrefixes []string
	// SensitivePrefixes ask for the passkey again after SensitiveIdle
	// without use.
	SensitivePrefixes []string
	SensitiveIdle     time.Duration
}

// NeedFor returns what the service mounted at prefix requires. Without a
// policy every service opens with a session, as before passkeys existed.
func (sm *SessionManager) NeedFor(prefix string) Need {
	if sm.passkey == nil {
		return NeedSession
	}
	if underAny(prefix, sm.passkey.SensitivePrefixes) {
		return NeedRecent
	}
	if underAny(prefix, sm.passkey.ExemptPrefixes) {
		return NeedSession
	}
	return NeedVerified
}

// PasskeyRequired reports whether a passkey policy is in force.
func (sm *SessionManager) PasskeyRequired() bool {
	return sm.passkey != nil
}

// Authorize checks r's session against need, sliding its expiration forward
// when the session is live.
func (sm *SessionManager) Authorize(r *http.Request, need Need) Verdict {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	s := sm.liveLocked(r)
	if s == nil {
		return Denied
	}
	if sm.passkey == nil || need == NeedSession {
		return Granted
	}
	if !s.Verified {
		return PasskeyNeeded
	}
	if need == NeedRecent {
		now := time.Now()
		if now.Sub(s.sensitiveAt) > sm.passkey.SensitiveIdle {
			return PasskeyNeeded
		}
		s.sensitiveAt = now
	}
	return Granted
}

// Current returns a copy of r's live session.
func (sm *SessionManager) Current(r *http.Request) (Session, bool) {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	s := sm.liveLocked(r)
	if s == nil {
		return Session{}, false
	}
	return *s, true
}

// MarkVerified records a passkey verification on r's session, which must
// still be the session id the ceremony was started for.
//
// The first verification also replaces the session ID and cookie, so an ID
// captured (or planted) before it never gains the higher level. The absolute
// lifetime keeps counting from the Nostr login.
func (sm *SessionManager) MarkVerified(w http.ResponseWriter, r *http.Request, id, credentialID string) bool {
	newID := randomID()
	sm.mu.Lock()
	s := sm.liveLocked(r)
	if s == nil || s.ID != id {
		sm.mu.Unlock()
		return false
	}
	rotate := !s.Verified
	s.Verified = true
	s.CredentialID = credentialID
	s.sensitiveAt = time.Now()
	if rotate {
		delete(sm.sessions, s.ID)
		s.ID = newID
		sm.sessions[newID] = s
	}
	embedded := s.Embedded
	sm.mu.Unlock()

	if rotate {
		if embedded {
			sm.SetEmbedCookie(w, newID)
		} else {
			sm.SetSessionCookie(w, newID)
		}
	}
	return true
}

// Prune drops every session keep rejects and returns how many went. It is
// how removing an npub or a passkey takes effect on people already logged in.
func (sm *SessionManager) Prune(keep func(Session) bool) int {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	n := 0
	for id, s := range sm.sessions {
		if !keep(*s) {
			delete(sm.sessions, id)
			n++
		}
	}
	return n
}

// LoginTarget is where a browser goes right after the Nostr login: the
// destination itself, or the passkey page when the destination needs one.
func (sm *SessionManager) LoginTarget(redirect string) string {
	target := SafeRedirect(redirect)
	if sm.passkey == nil {
		return target
	}
	u, err := url.Parse(target)
	if err == nil && underAny(u.Path, sm.passkey.ExemptPrefixes) {
		return target
	}
	return PasskeyURL(target)
}

// PasskeyURL is the passkey page, returning to next afterwards.
func PasskeyURL(next string) string {
	return PasskeyPath + "?" + NextParam + "=" + url.QueryEscape(SafeRedirect(next))
}

// RedirectToPasskey sends a page navigation to the passkey page.
func RedirectToPasskey(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, PasskeyURL(RequestTarget(r)), http.StatusSeeOther)
}

// WritePasskeyRequired answers a request that cannot be redirected.
func WritePasskeyRequired(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusForbidden)
	_, _ = w.Write([]byte(`{"error":"forbidden: passkey required"}`))
}

// liveLocked returns r's session if it exists, is within both its idle and
// absolute lifetimes, and comes from the client that created it. It slides
// the idle expiration. sm.mu must be held for writing.
func (sm *SessionManager) liveLocked(r *http.Request) *Session {
	id := sm.GetSessionID(r)
	if id == "" {
		return nil
	}
	s, ok := sm.sessions[id]
	if !ok {
		return nil
	}
	now := time.Now()
	if sm.expired(s, now) {
		delete(sm.sessions, id)
		return nil
	}
	if ip := ClientIP(r); !sameClient(s.IP, ip) {
		// Not deleted: a stolen cookie shouldn't be able to evict the
		// legitimate session, and a legitimate client whose address
		// genuinely changed (Wi-Fi/cellular handoff, ISP re-IP) just needs
		// to redeem a fresh token rather than losing the session outright.
		log.Printf("session denied: id_prefix=%s bound_ip=%s request_ip=%s reason=ip mismatch",
			TokenPrefix(id), sm.logIP(s.IP), sm.logIP(ip))
		return nil
	}
	s.LastSeen = now // sliding renewal
	return s
}

// expired reports whether a session is past its idle or absolute lifetime.
func (sm *SessionManager) expired(s *Session, now time.Time) bool {
	return now.Sub(s.LastSeen) > sm.ttl || (sm.maxAge > 0 && now.Sub(s.CreatedAt) > sm.maxAge)
}

// underAny reports whether path is one of prefixes or below one, on a
// segment boundary.
func underAny(path string, prefixes []string) bool {
	for _, p := range prefixes {
		if path == p || strings.HasPrefix(path, p+"/") {
			return true
		}
	}
	return false
}
