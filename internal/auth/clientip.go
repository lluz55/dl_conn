package auth

import "sync/atomic"

// trustCFConnectingIP reports whether Cf-Connecting-Ip names the client. True
// by default: with a Cloudflare tunnel (quick or named) every request reaches
// dl_conn through Cloudflare's edge, which overwrites the header.
var trustCFConnectingIP atomic.Bool

func init() { trustCFConnectingIP.Store(true) }

// TrustCloudflareClientIP sets whether ClientIP honours Cf-Connecting-Ip. It
// must be false whenever the public front is not Cloudflare (e.g. Tailscale
// Funnel): nothing there strips or overwrites the header, so a client could
// pick any address it likes and use it to dodge the /auth rate limit or to
// pose as the address a session is bound to.
func TrustCloudflareClientIP(trust bool) { trustCFConnectingIP.Store(trust) }
