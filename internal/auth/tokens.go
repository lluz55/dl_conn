package auth

import (
	"crypto/rand"
	"encoding/base64"
	"sync"
	"time"
)

// TokenManager issues and validates one-time-use tokens with strict TTL.
type TokenManager struct {
	mu     sync.Mutex
	tokens map[string]tokenEntry
	ttl    time.Duration
}

type tokenEntry struct {
	createdAt time.Time
	used      bool
	owner     string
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
	b := make([]byte, 32) // 256-bit CSPRNG
	if _, err := rand.Read(b); err != nil {
		return "", 0, err
	}
	token := base64.URLEncoding.EncodeToString(b)

	m.mu.Lock()
	m.tokens[token] = tokenEntry{createdAt: time.Now()}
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
	m.mu.Lock()
	defer m.mu.Unlock()

	entry, ok := m.tokens[token]
	if !ok {
		return false, ConsumeUnknown
	}
	if entry.used {
		return false, ConsumeAlreadyUsed
	}
	if time.Since(entry.createdAt) > m.ttl {
		delete(m.tokens, token)
		return false, ConsumeExpired
	}
	entry.used = true
	m.tokens[token] = entry
	return true, ConsumeOK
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

// ValidateUnused reports whether token is valid, unexpired and not yet
// redeemed, without consuming it. It is for trading a token for something
// longer-lived, where accepting an already-used one would undo its one-time
// guarantee.
func (m *TokenManager) ValidateUnused(token string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	entry, ok := m.tokens[token]
	return ok && !entry.used && time.Since(entry.createdAt) <= m.ttl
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

// IssueFor is Issue for the npub that asked, so that removing it also ends the
// token. LEGACY-NPUB
func (m *TokenManager) IssueFor(owner string) (string, time.Duration, error) {
	token, ttl, err := m.Issue()
	if err != nil {
		return "", 0, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	entry := m.tokens[token]
	entry.owner = owner
	m.tokens[token] = entry
	return token, ttl, nil
}

// Owner returns the npub a token was issued to, "" if unknown.
func (m *TokenManager) Owner(token string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.tokens[token].owner
}

// RevokeOwner forgets the tokens of an npub.
func (m *TokenManager) RevokeOwner(owner string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, v := range m.tokens {
		if v.owner == owner {
			delete(m.tokens, k)
		}
	}
}

// RevokeAll forgets every token.
func (m *TokenManager) RevokeAll() {
	m.mu.Lock()
	defer m.mu.Unlock()
	clear(m.tokens)
}
