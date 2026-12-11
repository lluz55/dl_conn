package proxy

import (
	"net/http"
	"strings"
)

// sharedCacheHeaders let an origin steer a CDN separately from the browser
// (CDN-Cache-Control and Cloudflare-CDN-Cache-Control take precedence over
// Cache-Control at Cloudflare's edge). A proxied service has no business
// steering the edge in front of dl_conn, so they never leave the proxy.
var sharedCacheHeaders = []string{"CDN-Cache-Control", "Cloudflare-CDN-Cache-Control", "Surrogate-Control"}

// forcePrivateCaching keeps a proxied response out of every shared cache.
//
// Every proxied response is behind the session check, but a CDN caches by URL
// and ignores cookies: on a zone with default caching (a named tunnel on the
// operator's own domain), an authenticated GET of a static-looking URL such as
// a camera snapshot (.jpg) would be stored at Cloudflare's edge and then served
// to anyone requesting the same URL, without the request ever reaching dl_conn.
// "private" forbids shared caches while leaving the browser's own cache alone;
// a response that already says no-store or private is left as is.
func forcePrivateCaching(h http.Header) {
	for _, name := range sharedCacheHeaders {
		h.Del(name)
	}
	var kept []string
	for _, v := range h.Values("Cache-Control") {
		for _, d := range strings.Split(v, ",") {
			d = strings.TrimSpace(d)
			if d == "" {
				continue
			}
			name := strings.ToLower(d)
			if i := strings.IndexByte(name, '='); i >= 0 {
				name = strings.TrimSpace(name[:i])
			}
			switch name {
			case "no-store", "private":
				return
			case "public", "s-maxage", "proxy-revalidate":
				// Shared-cache-only directives; meaningless once private.
				continue
			}
			kept = append(kept, d)
		}
	}
	h.Set("Cache-Control", strings.Join(append([]string{"private"}, kept...), ", "))
}
