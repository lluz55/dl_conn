package auth

import (
	"crypto/rand"
	"encoding/base64"
	"sync"
	"time"
)

// TokenManager issues and validates one-time-use tokens with strict TTL.
type TokenManager struct {
	mu      sync.Mutex
	tokens  map[string]tokenEntry
	ttl     time.Duration
}

type tokenEntry struct {
	createdAt time.Time
	used      bool
	pubKey    string
}

// NewTokenManager creates a TokenManager with the given one-time token TTL.
func NewTokenManager(ttl time.Duration) *TokenManager {
	return &TokenManager{
		tokens: make(map[string]tokenEntry),
		ttl:    ttl,
	}
}

// Issue creates a new cryptographically-secure one-time token.
func (m *TokenManager) Issue() (string, time.Duration, error) {
	return m.IssueFor("")
}

// IssueFor is Issue for a known Nostr identity (hex pubkey), which the
// session created from the token inherits.
func (m *TokenManager) IssueFor(pubKey string) (string, time.Duration, error) {
	b := make([]byte, 32) // 256-bit CSPRNG
	if _, err := rand.Read(b); err != nil {
		return "", 0, err
	}
	token := base64.URLEncoding.EncodeToString(b)

	m.mu.Lock()
	m.tokens[token] = tokenEntry{createdAt: time.Now(), pubKey: pubKey}
	m.mu.Unlock()

	return token, m.ttl, nil
}

// ConsumeResult explains why Consume rejected a token, distinguishing an
// unknown token from one that expired or was already used once.
type ConsumeResult int

const (
	ConsumeOK ConsumeResult = iota
	ConsumeUnknown
	ConsumeAlreadyUsed
	ConsumeExpired
)

// Consume validates and marks a token as used. Returns false if the token
// is invalid, expired, or already consumed.
func (m *TokenManager) Consume(token string) bool {
	ok, _ := m.ConsumeWithReason(token)
	return ok
}

// ConsumeWithReason behaves like Consume but also reports the reason for
// rejection, so callers can log/return a precise diagnosis instead of a
// generic "invalid or expired" message.
func (m *TokenManager) ConsumeWithReason(token string) (bool, ConsumeResult) {
	_, reason := m.Redeem(token)
	return reason == ConsumeOK, reason
}

// Redeem is ConsumeWithReason plus the identity the token was issued to.
func (m *TokenManager) Redeem(token string) (pubKey string, reason ConsumeResult) {
	m.mu.Lock()
	defer m.mu.Unlock()

	entry, ok := m.tokens[token]
	if !ok {
		return "", ConsumeUnknown
	}
	if entry.used {
		return "", ConsumeAlreadyUsed
	}
	if time.Since(entry.createdAt) > m.ttl {
		delete(m.tokens, token)
		return "", ConsumeExpired
	}
	entry.used = true
	m.tokens[token] = entry
	return entry.pubKey, ConsumeOK
}

// Validate reports whether token is a valid, unexpired token.
// Tokens stay valid for read-only telemetry access throughout their TTL,
// even after being consumed for a top-level service redemption.
func (m *TokenManager) Validate(token string) bool {
	if token == "" {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	entry, ok := m.tokens[token]
	if !ok {
		return false
	}
	if time.Since(entry.createdAt) > m.ttl {
		delete(m.tokens, token)
		return false
	}
	return true
}

// Cleanup removes expired tokens.
func (m *TokenManager) Cleanup() {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	for k, v := range m.tokens {
		if now.Sub(v.createdAt) > m.ttl {
			delete(m.tokens, k)
		}
	}
}

