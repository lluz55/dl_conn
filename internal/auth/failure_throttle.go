package auth

import (
	"context"
	"log"
	"sync"
	"time"
)

// failureThrottle bounds how fast /auth answers *failed* redemptions.
//
// Only failures are charged. A token is 256 bits from a CSPRNG, so guessing
// one is not a threat any rate limit needs to stop; what an unauthenticated
// caller can actually force is work and log volume. Charging successes as
// well made the limiter a lockout primitive the moment the per-client key
// stopped naming a client: behind Tailscale Funnel every request arrives from
// 127.0.0.1, so one stranger posting junk tokens drained the single shared
// bucket and the owner's own Nostr-issued token was answered 429. A valid
// token now never meets the limiter, whatever anyone else is doing, and no
// spoofable header is needed to keep it that way.
//
// Two buckets: per client address (meaningful behind Cloudflare, where
// ClientIP is the real caller) and one global bucket, which caps the total
// failure rate when an attacker rotates addresses. Behind a front that hides
// the client the two collapse into one, which is now harmless.
type failureThrottle struct {
	perClient *RateLimiter
	global    *RateLimiter

	logMu      sync.Mutex
	lastLog    time.Time
	suppressed int
}

// globalFailureKey is the single key of the global bucket.
const globalFailureKey = "*"

// globalFailureFactor sizes the global bucket relative to the per-client one:
// several clients failing at once (a phone and a laptop both opening a stale
// link) must not trip it, a scan from many addresses must.
const globalFailureFactor = 10

func newFailureThrottle(perSec float64, burst int) *failureThrottle {
	if perSec <= 0 {
		perSec = defaultRatePerSec
	}
	if burst <= 0 {
		burst = defaultRateBurst
	}
	return &failureThrottle{
		perClient: NewRateLimiter(perSec, burst, rateLimiterIdleTTL),
		global:    NewRateLimiter(perSec*globalFailureFactor, burst*globalFailureFactor, rateLimiterIdleTTL),
	}
}

// allow charges one failed redemption to key and reports whether it is still
// within budget. A refusal from the per-client bucket is not charged to the
// global one, so a single noisy client cannot drain the budget of others any
// faster than its own limit lets it.
func (f *failureThrottle) allow(key string) bool {
	if !f.perClient.Allow(key) {
		return false
	}
	return f.global.Allow(globalFailureKey)
}

// logThrottled writes at most one line per second about throttled failures,
// with a count of the ones it swallowed: an attacker who is being throttled
// must not be able to turn the journal into the resource they exhaust.
func (f *failureThrottle) logThrottled(remote, tokenPrefix string) {
	now := time.Now()
	f.logMu.Lock()
	if now.Sub(f.lastLog) < time.Second {
		f.suppressed++
		f.logMu.Unlock()
		return
	}
	suppressed := f.suppressed
	f.suppressed = 0
	f.lastLog = now
	f.logMu.Unlock()
	log.Printf("auth throttled: remote=%s token_prefix=%s suppressed_since_last=%d",
		remote, tokenPrefix, suppressed)
}

// runCleanup reclaims idle buckets in both limiters until ctx is done.
func (f *failureThrottle) runCleanup(ctx context.Context) {
	go f.global.RunCleanup(ctx)
	f.perClient.RunCleanup(ctx)
}
