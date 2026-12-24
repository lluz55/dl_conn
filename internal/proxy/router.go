package proxy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"dl_conn/internal/auth"
	"dl_conn/internal/config"
)

// Router multiplexes requests to configured services with Zero-Trust auth.
type Router struct {
	mu       sync.RWMutex
	services []config.ServiceConfig
	sessions *auth.SessionManager
	proxies  map[string]*httputil.ReverseProxy
}

// NewRouter creates a new reverse proxy router.
func NewRouter(services []config.ServiceConfig, sessions *auth.SessionManager) *Router {
	rt := &Router{
		services: services,
		sessions: sessions,
		proxies:  make(map[string]*httputil.ReverseProxy),
	}
	for i := range services {
		rt.buildProxy(i)
	}
	return rt
}

// UpdateServices replaces the configured services and rebuilds reverse proxies atomically.
func (rt *Router) UpdateServices(services []config.ServiceConfig) {
	rt.mu.Lock()
	defer rt.mu.Unlock()

	newServices := make([]config.ServiceConfig, len(services))
	copy(newServices, services)
	rt.services = newServices
	rt.proxies = make(map[string]*httputil.ReverseProxy, len(services))
	for i := range rt.services {
		rt.buildProxy(i)
	}
}

// Services returns a copy of current configured services.
func (rt *Router) Services() []config.ServiceConfig {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	res := make([]config.ServiceConfig, len(rt.services))
	copy(res, rt.services)
	return res
}

// buildProxy creates or rebuilds the reverse proxy for service at index i.
func (rt *Router) buildProxy(i int) {
	svc := &rt.services[i]
	target, _ := url.Parse(svc.Target)
	proxy := httputil.NewSingleHostReverseProxy(target)
	origDir := proxy.Director //nolint:staticcheck // NewSingleHostReverseProxy still wires request rewriting through Director; this router customizes that path deliberately.
	prefix := svc.Prefix
	stripPrefix := svc.StripPrefix
	rootPaths := svc.RootPaths
	forwardedFor := svc.SendsForwardedFor()
	forwardAuthorization := svc.ForwardAuthorization
	originHost := svc.OriginHost
	svcID := svc.ID
	proxy.Director = func(req *http.Request) { //nolint:staticcheck // See the Director compatibility note above.
		// Captured before origDir, which is free to rewrite req.Host.
		publicHost := req.Host
		origDir(req)
		// Proxy authentication and configured-service credentials belong to
		// dl_conn, not to the proxied backend. "Authorization: Bearer
		// <sessionID>" is a credential this daemon issued (GetSessionID
		// accepts it as an alternative to the session cookie), so forwarding
		// it hands a live, tunnel-wide session to whatever process sits behind
		// the prefix — which can then replay it against dl_conn's own
		// protected routes. A backend that is genuinely meant to receive a
		// caller-supplied credential opts in explicitly.
		if !forwardAuthorization {
			req.Header.Del("Authorization")
		}
		// Root-relative dsh APIs need a root-scoped cookie. Never forward
		// that credential to another proxied service on the shared origin.
		cookies := req.Cookies()
		req.Header.Del("Cookie")
		for _, cookie := range cookies {
			if strings.HasPrefix(cookie.Name, "dsh-auth-") &&
				(svc.LaunchTokenFile == "" || cookie.Name != launchCookieName(svc)) {
				continue
			}
			req.AddCookie(cookie)
		}
		stripDaemonCredentials(req)
		// X-Forwarded-For is deliberately not set here: ReverseProxy
		// appends the client IP itself after the Director runs, and doing
		// it here too produced "127.0.0.1:50586, 127.0.0.1" — RemoteAddr
		// carries a port, which makes the whole header unparseable. Home
		// Assistant answers 400 Bad Request to a malformed one.
		//
		// A nil map entry is how ReverseProxy is told to leave the header
		// off entirely (net/http/httputil, issue 38079); assigning it here
		// also drops any X-Forwarded-For the client sent us. See
		// ServiceConfig.ForwardedFor for when a backend needs that.
		if !forwardedFor {
			req.Header["X-Forwarded-For"] = nil
		}
		req.Header.Set("X-Forwarded-Proto", "https")
		// Always the authority the browser actually asked for, even when
		// originHost replaces the Host header below: this is the only place
		// the public hostname survives, and an app-aware backend builds its
		// absolute URLs from it.
		req.Header.Set("X-Forwarded-Host", publicHost)
		// See ServiceConfig.OriginHost: present the request as if it had
		// arrived directly at the backend, so a Host-fenced API stops
		// answering 403 through the tunnel. Origin and Sec-Fetch-Site go
		// with it — left behind they'd name the public origin and
		// contradict the Host we just wrote, which such a fence reads as a
		// cross-origin request and refuses.
		if originHost != "" {
			req.Host = originHost
			req.Header.Set("Host", originHost)
			req.Header.Del("Origin")
			req.Header.Del("Sec-Fetch-Site")
		}
		// De-facto standard header (used by Frigate, Home Assistant
		// ingress, etc.) telling an app-aware backend what public
		// prefix it's mounted under, so it can generate correct
		// asset/API/WebSocket URLs itself instead of assuming root.
		// Backends that don't recognize it just ignore it.
		if prefix != "" {
			req.Header.Set("X-Ingress-Path", prefix)
		}
		if stripPrefix {
			req.URL.Path = strings.TrimPrefix(req.URL.Path, prefix)
			if req.URL.Path == "" || !strings.HasPrefix(req.URL.Path, "/") {
				req.URL.Path = "/" + strings.TrimPrefix(req.URL.Path, "/")
			}
		}
		req.URL.Path = liftRootPath(req.URL.Path, rootPaths)
		// Rewritten responses below assume uncompressed bodies; ask the
		// upstream not to compress so ModifyResponse doesn't have to
		// gunzip/brotli-decode before patching asset paths.
		req.Header.Del("Accept-Encoding")
	}
	proxy.ModifyResponse = func(resp *http.Response) error {
		forcePrivateCaching(resp.Header)
		stripDaemonSetCookies(resp.Header)
		if prefix != "" {
			relocateRedirect(resp, prefix)
		}
		embedOrigin := rt.embedOrigin()
		if embedOrigin != "" {
			applyFrameAncestors(resp.Header, embedOrigin)
		}
		contentType := resp.Header.Get("Content-Type")
		rewrite := prefix != "" && isRewritableContentType(contentType)
		inject := embedOrigin != "" && isEmbedNavContext(resp.Request.Context()) &&
			isHTML(contentType) && resp.Header.Get("Content-Encoding") == ""
		if !rewrite && !inject {
			return nil
		}
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return err
		}
		_ = resp.Body.Close()
		rewritten := body
		if rewrite {
			rewritten = rewriteAssetPaths(rewritten, prefix)
			if isHTML(contentType) {
				rewritten = credentialManifestLinks(rewritten)
			}
		}
		if inject {
			rewritten = injectFrameBridge(rewritten, embedOrigin)
		}
		resp.Body = io.NopCloser(bytes.NewReader(rewritten))
		resp.ContentLength = int64(len(rewritten))
		resp.Header.Set("Content-Length", strconv.Itoa(len(rewritten)))
		return nil
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, req *http.Request, err error) {
		log.Printf("proxy error: service=%s target=%s path=%q remote=%s reason=%v",
			svcID, target, req.URL.Path, rt.clientIPForLog(req), err)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(`{"error":"upstream service unavailable"}`))
	}
	rt.proxies[svc.ID] = proxy
}

// rebuildProxy is used in tests to update a service's target.
func (rt *Router) rebuildProxy(i int) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.buildProxy(i)
}

// serviceCookieName holds the id of the service a browser is currently
// using — see matchService, step 4.
const serviceCookieName = "dl_conn_svc"

// isSPAPath reports whether a path belongs to dl_conn's own frontend rather
// than to any proxied service.
func isSPAPath(path string) bool {
	return strings.HasPrefix(path, "/_static/") ||
		path == "/" || path == "/index.html" ||
		strings.HasPrefix(path, "/app.js") ||
		strings.HasPrefix(path, "/style.css")
}

// clientIPForLog renders the requesting address under the session manager's
// log policy, so every line the router writes about a caller is anonymized the
// same way the auth package's own lines are. A router built without a session
// manager (tests, and the degenerate no-auth configuration) falls back to the
// same anonymization directly rather than logging the raw address.
func (rt *Router) clientIPForLog(r *http.Request) string {
	if rt.sessions == nil {
		return auth.Anonymize(auth.ClientIP(r))
	}
	return rt.sessions.IPForLog(r)
}

// RootFallback handles everything that didn't match a service prefix
// outright. Registering the SPA file server on "/" alone is not enough: a
// proxied SPA mounted under a prefix still asks for some sub-resources at
// the origin root (see matchService), and those requests would be answered
// with the file server's 404 without ever reaching the proxy.
//
// files is the same filesystem static serves from, consulted first: dl_conn's
// own frontend owns every path it actually has a file for, and nothing a
// proxied service does can take those over. Only what the SPA has no answer
// for is offered to the router.
func RootFallback(rt *Router, static http.Handler, files http.FileSystem) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (r.URL.Path == "/" || r.URL.Path == "/index.html") && r.URL.Query().Get("next") != "" {
			if rt != nil && rt.sessions != nil && rt.sessions.ValidateSession(r) {
				if target := auth.SafeRedirect(r.URL.Query().Get("next")); target != "/" {
					w.Header().Set("Cache-Control", "no-store")
					http.Redirect(w, r, target, http.StatusSeeOther)
					return
				}
			}
		}
		if !isSPAPath(r.URL.Path) && !servesFile(files, r.URL.Path) && rt.matchService(r) != nil {
			rt.ServeHTTP(w, r)
			return
		}
		static.ServeHTTP(w, r)
	})
}

// servesFile reports whether the SPA filesystem has a regular file at path.
func servesFile(files http.FileSystem, path string) bool {
	if files == nil {
		return false
	}
	f, err := files.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	return err == nil && !st.IsDir()
}

// ServeHTTP routes requests through the Zero-Trust proxy.
func (rt *Router) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// /auth endpoint bypasses auth middleware
	if r.URL.Path == "/auth" || strings.HasPrefix(r.URL.Path, "/auth?") {
		return // handled by AuthHandler
	}

	// Static files and SPA shell
	if isSPAPath(r.URL.Path) {
		return // handled by static file server
	}

	// Zero-Trust: every other request requires a valid session, with no
	// exemption by path. The caller picks the path, and a backend with a
	// catch-all route answers any of them, so a suffix says nothing about what
	// the request reaches. Web app manifests, which browsers fetch without
	// credentials by default, are handled by credentialManifestLinks.
	//
	// How much of a session depends on the service the request resolves to,
	// not on the path as typed: a root-absolute "/api/…" is attributed by
	// Referer or cookie, both chosen by the caller.
	svc := rt.matchService(r)
	verdict := auth.Denied
	if rt.sessions != nil {
		verdict = rt.sessions.Authorize(r, rt.needFor(svc))
	}
	if verdict == auth.PasskeyNeeded {
		if rt.isPageNavigation(r) {
			auth.RedirectToPasskey(w, r)
			return
		}
		auth.WritePasskeyRequired(w)
		return
	}
	if verdict != auth.Granted {
		log.Printf("auth denied: path=%q remote=%s reason=missing or invalid session",
			r.URL.Path, rt.clientIPForLog(r))
		// A person opening a stale link (expired session, bookmarked
		// "/frigate/") gets the login page with their destination attached
		// instead of an error they can't act on. Everything else — XHR,
		// assets, WebSocket upgrades — still gets the parseable 403; see
		// auth.IsDocumentNavigation for why that split is load-bearing.
		if auth.IsDocumentNavigation(r) {
			auth.RedirectToLogin(w, r, auth.RequestTarget(r))
			return
		}
		// The embedded counterpart: the login page cannot be shown in a
		// frame, so the embedding page is told to redeem a fresh token.
		if rt.isEmbeddedNavigation(r) {
			auth.WriteFrameAuthRequired(w, rt.embedOrigin(), auth.RequestTarget(r))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"forbidden: authenticate at /auth"}`))
		return
	}

	// Route to service based on prefix
	if svc == nil {
		log.Printf("route not found: path=%q remote=%s reason=no configured service prefix matches",
			r.URL.Path, rt.clientIPForLog(r))
		http.NotFound(w, r)
		return
	}

	// Remember what the browser is looking at before answering, so both the
	// redirect below and the page it lands on carry the cookie.
	if rt.isPageNavigation(r) && !svc.Hidden && matchPathPrefix(r.URL.Path, svc.Prefix) {
		rt.setServiceCookie(w, r, svc.ID)
	}

	if rt.bootstrapLaunchSession(w, r, svc) {
		return
	}

	if target := trailingSlashRedirect(r, svc, rt.isPageNavigation(r)); target != "" {
		http.Redirect(w, r, target, http.StatusFound)
		return
	}

	if rt.isEmbeddedNavigation(r) {
		r = r.WithContext(context.WithValue(r.Context(), embedNavKey{}, true))
	}

	rt.mu.RLock()
	proxy := rt.proxies[svc.ID]
	rt.mu.RUnlock()
	if proxy == nil {
		log.Printf("proxy not initialized: service=%s path=%q remote=%s",
			svc.ID, r.URL.Path, rt.clientIPForLog(r))
		http.Error(w, "proxy not initialized", http.StatusInternalServerError)
		return
	}

	proxy.ServeHTTP(w, r)
}

// needFor returns the access level a matched service requires. A service
// sharing its backend with a sensitive one (a hidden "/api" route next to its
// visible prefix) is as sensitive as that one.
func (rt *Router) needFor(svc *config.ServiceConfig) auth.Need {
	if svc == nil {
		return auth.NeedVerified
	}
	need := rt.sessions.NeedFor(svc.Prefix)
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	for i := range rt.services {
		if rt.services[i].Target == svc.Target {
			if n := rt.sessions.NeedFor(rt.services[i].Prefix); n > need && n == auth.NeedRecent {
				need = n
			}
		}
	}
	return need
}

const maxLaunchURLBytes = 4096

// bootstrapLaunchSession exchanges a service's process-launch token locally
// and returns only its signed browser cookie to the authenticated caller.
// Keeping the token on loopback prevents disclosure in Cloudflare and browser
// URL logs. true means the response has been written.
func (rt *Router) bootstrapLaunchSession(w http.ResponseWriter, r *http.Request, svc *config.ServiceConfig) bool {
	if svc.LaunchTokenFile == "" || r.Method != http.MethodGet ||
		(r.URL.Path != svc.Prefix && r.URL.Path != svc.Prefix+"/") ||
		r.URL.RawQuery != "" || !rt.isPageNavigation(r) || hasBootstrappedLaunchSession(r, svc) {
		return false
	}

	data, err := os.ReadFile(svc.LaunchTokenFile)
	if err != nil || len(data) == 0 || len(data) > maxLaunchURLBytes {
		log.Printf("launch bootstrap failed: service=%s stage=read", svc.ID)
		http.Error(w, "upstream authentication unavailable", http.StatusServiceUnavailable)
		return true
	}
	launchURL, err := url.Parse(strings.TrimSpace(string(data)))
	target, targetErr := url.Parse(svc.Target)
	if err != nil || targetErr != nil || launchURL.Scheme != target.Scheme ||
		launchURL.Host != target.Host || launchURL.Path != "/" || launchURL.Fragment != "" ||
		len(launchURL.Query()["token"]) != 1 || launchURL.Query().Get("token") == "" {
		log.Printf("launch bootstrap failed: service=%s stage=validate", svc.ID)
		http.Error(w, "upstream authentication unavailable", http.StatusServiceUnavailable)
		return true
	}

	client := &http.Client{
		Timeout:       5 * time.Second,
		Transport:     &http.Transport{Proxy: nil},
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, launchURL.String(), nil)
	if err != nil {
		http.Error(w, "upstream authentication unavailable", http.StatusServiceUnavailable)
		return true
	}
	if svc.OriginHost != "" {
		req.Host = svc.OriginHost
	}
	resp, err := client.Do(req)
	if err != nil {
		log.Printf("launch bootstrap failed: service=%s stage=redeem", svc.ID)
		http.Error(w, "upstream authentication unavailable", http.StatusBadGateway)
		return true
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusSeeOther {
		log.Printf("launch bootstrap failed: service=%s stage=redeem status=%d", svc.ID, resp.StatusCode)
		http.Error(w, "upstream authentication unavailable", http.StatusBadGateway)
		return true
	}

	cookies := resp.Cookies()
	if len(cookies) != 1 || cookies[0].Name != launchCookieName(svc) || cookies[0].Domain != "" || !cookies[0].HttpOnly {
		log.Printf("launch bootstrap failed: service=%s stage=cookie", svc.ID)
		http.Error(w, "upstream authentication unavailable", http.StatusBadGateway)
		return true
	}
	cookie := cookies[0]
	// Expire the former path-scoped cookie to avoid duplicate credentials.
	http.SetCookie(w, &http.Cookie{Name: cookie.Name, Path: svc.Prefix + "/", MaxAge: -1, Secure: true, HttpOnly: true})
	cookie.Path = "/"
	cookie.Secure = true
	cookie.HttpOnly = true
	// Discovery starts on a different origin (the GitHub Pages frontend).
	// Strict cookies are withheld during that cross-site redirect chain,
	// causing another bootstrap on every GET. Lax permits top-level safe
	// navigation while retaining protection against cross-site subrequests.
	// Inside an embedded frame Lax is never sent, so there it is
	// None+Partitioned (see frameCookieAttrs).
	sameSite, partitioned := rt.frameCookieAttrs(r)
	cookie.SameSite = sameSite
	cookie.Partitioned = partitioned
	http.SetCookie(w, cookie)
	// This marker distinguishes a root-scoped cookie issued by this proxy from
	// the legacy prefix-scoped cookie. Without it, an existing legacy cookie on
	// /dsh/ would suppress the migration bootstrap and root-relative APIs would
	// continue to receive no credential.
	http.SetCookie(w, &http.Cookie{
		Name:        launchBootstrapCookieName(svc),
		Value:       "1",
		Path:        svc.Prefix + "/",
		Expires:     cookie.Expires,
		MaxAge:      cookie.MaxAge,
		Secure:      true,
		HttpOnly:    true,
		SameSite:    sameSite,
		Partitioned: partitioned,
	})
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Location", svc.Prefix+"/")
	w.WriteHeader(http.StatusSeeOther)
	return true
}

func launchCookieName(svc *config.ServiceConfig) string {
	authority := svc.OriginHost
	if authority == "" {
		u, _ := url.Parse(svc.Target)
		authority = u.Host
	}
	sum := sha256.Sum256([]byte(authority))
	return "dsh-auth-" + base64.RawURLEncoding.EncodeToString(sum[:])
}

func launchBootstrapCookieName(svc *config.ServiceConfig) string {
	return "dl_conn_launch_" + strings.TrimPrefix(launchCookieName(svc), "dsh-auth-")
}

func hasBootstrappedLaunchSession(r *http.Request, svc *config.ServiceConfig) bool {
	authCookie, authErr := r.Cookie(launchCookieName(svc))
	marker, markerErr := r.Cookie(launchBootstrapCookieName(svc))
	return authErr == nil && authCookie.Value != "" && markerErr == nil && marker.Value == "1"
}

// matchService decides which service a request belongs to. A request under a
// service's own prefix is unambiguous; everything else is a root-absolute
// sub-resource from a proxied frontend that doesn't know it's mounted under
// one ("/assets/…", "/static/…", "/onboarding.html", "/favicon.ico"), and has
// to be attributed by context:
//
//  1. a visible service's prefix — explicit, always wins;
//  2. the Referer, when the browser sends one: the page that issued the
//     request names its own service;
//  3. a declared root directory (see ServiceConfig.RootPaths);
//  4. the service this browser is currently using (see serviceCookieName),
//     which is what carries a backend that serves its whole frontend from
//     the origin root and suppresses Referer — Home Assistant does both;
//  5. a hidden service's prefix, the borrowed root-level route of some other
//     service's frontend. Last, because the browser's current service is the
//     better answer when both could claim the path: "/api/…" belongs to
//     Frigate's hidden route by default, but to Home Assistant while that is
//     what the browser is looking at.
func (rt *Router) matchService(r *http.Request) *config.ServiceConfig {
	rt.mu.RLock()
	defer rt.mu.RUnlock()

	if svc := rt.matchPrefix(r.URL.Path, false); svc != nil {
		svcCopy := *svc
		return &svcCopy
	}
	if ref := r.Referer(); ref != "" {
		if refURL, err := url.Parse(ref); err == nil {
			if svc := rt.matchPrefix(refURL.Path, false); svc != nil {
				svcCopy := *svc
				return &svcCopy
			}
		}
	}
	if svc := rt.matchRootPath(r.URL.Path); svc != nil {
		svcCopy := *svc
		return &svcCopy
	}
	if svc := rt.matchServiceCookie(r); svc != nil {
		svcCopy := *svc
		return &svcCopy
	}
	if svc := rt.matchPrefix(r.URL.Path, true); svc != nil {
		svcCopy := *svc
		return &svcCopy
	}
	return nil
}

// matchServiceCookie resolves the service a browser is currently using, as
// recorded by setServiceCookie.
func (rt *Router) matchServiceCookie(r *http.Request) *config.ServiceConfig {
	c, err := r.Cookie(serviceCookieName)
	if err != nil || c.Value == "" {
		return nil
	}
	for i := range rt.services {
		if rt.services[i].ID == c.Value && !rt.services[i].Hidden {
			return &rt.services[i]
		}
	}
	return nil
}

// setServiceCookie records which service the browser is now looking at, so
// the root-absolute requests its page is about to make can be attributed to
// it. Written on document navigations only — a sub-resource fetch doesn't
// change which app the user is in — and never for a hidden service, which is
// plumbing rather than something to be "in".
func (rt *Router) setServiceCookie(w http.ResponseWriter, r *http.Request, id string) {
	sameSite, partitioned := rt.frameCookieAttrs(r)
	http.SetCookie(w, &http.Cookie{
		Name:        serviceCookieName,
		Value:       id,
		Path:        "/",
		HttpOnly:    true,
		Secure:      true,
		SameSite:    sameSite,
		Partitioned: partitioned,
	})
}

// isDocumentNavigation reports whether a request is a browser navigating to a
// page, as opposed to a sub-resource fetch, an API call, or a protocol
// upgrade. Only a navigation says anything about which app the user is in,
// and only a navigation can be answered with a redirect.
//
// Single definition shared with the auth package: the service cookie, the
// trailing-slash redirect, and the login redirect all hinge on the same
// question, and answering it differently in two places is how one of them
// silently starts redirecting an XHR.
func isDocumentNavigation(r *http.Request) bool {
	return auth.IsDocumentNavigation(r)
}

// trailingSlashRedirect returns the URL a document request for a service's
// bare prefix should be sent to, or "" when the request should be proxied as
// is. A mount prefix is a directory, and the browser has to know that:
// everything a proxied SPA resolves against the document path — its relative
// sub-resource URLs, and its client-side router's basename — loses the last
// segment without the trailing slash. Frigate's is a hard failure rather
// than a degradation: served at "/frigate" it sets basename "/frigate/",
// React Router's invariant that the location starts with the basename
// throws, and the page renders blank with an empty #root. The same redirect
// nginx issues for a directory fixes it for any client, including links
// built elsewhere.
//
// Only document navigations are redirected: an API root or a WebSocket
// handshake on a bare prefix means that exact path (a browser can't follow
// a redirect on an upgrade request at all), and hidden services are
// plumbing, never something a user navigates to.
func trailingSlashRedirect(r *http.Request, svc *config.ServiceConfig, navigation bool) string {
	if svc.Hidden || r.URL.Path != svc.Prefix || !navigation {
		return ""
	}
	target := svc.Prefix + "/"
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	return target
}

// matchRootPath finds the service declaring a RootPaths entry that path
// starts with.
func (rt *Router) matchRootPath(path string) *config.ServiceConfig {
	for i := range rt.services {
		for _, rp := range rt.services[i].RootPaths {
			if strings.HasPrefix(path, rp) {
				return &rt.services[i]
			}
		}
	}
	return nil
}

// liftRootPath moves a declared root directory (see ServiceConfig.RootPaths)
// back to the root of the upstream path: "/settings/locales/en/common.json"
// -> "/locales/en/common.json". A frontend resolving a document-relative
// sub-resource URL against its current SPA route asks for the directory at
// whatever depth that route happens to have, and the backend only serves it
// at the root. The last occurrence wins, so a route segment that repeats the
// directory name can't strand the real one.
func liftRootPath(path string, rootPaths []string) string {
	for _, rp := range rootPaths {
		if i := strings.LastIndex(path, rp); i > 0 {
			return path[i:]
		}
	}
	return path
}

// isRewritableContentType reports whether a response body is text-based
// markup/style/script where a root-absolute "/assets/…" reference could
// plausibly appear and need rewriting. Deliberately excludes JSON/binary
// content types so API payloads and images are never touched.
func isRewritableContentType(contentType string) bool {
	ct := strings.ToLower(contentType)
	for _, prefix := range []string{"text/html", "text/css", "text/javascript", "application/javascript", "application/manifest+json"} {
		if strings.HasPrefix(ct, prefix) {
			return true
		}
	}
	return false
}

// rootPathFamilies are well-known root-absolute directories SPAs reference
// as literal strings — a Vite build's own asset imports ("/assets/…") and,
// separately, i18next-http-backend's default loadPath template
// ("/locales/{{lng}}/{{ns}}.json") are both plain string constants baked
// into the bundle, not runtime-computed like the WebSocket URL was. Add
// more here if another literal root reference turns up.
var rootPathFamilies = []string{"/assets/", "/locales/"}

// rewriteAssetPaths patches root-absolute references (see rootPathFamilies)
// emitted by SPAs that don't know they're mounted under a prefix (Vite-built
// frontends like Frigate's are the common case):
// "/assets/main.js" -> "/frigate/assets/main.js". Only rewrites occurrences
// preceded by a quote or CSS url() paren, so it can't mangle unrelated text
// that merely contains one of these substrings.
func rewriteAssetPaths(body []byte, prefix string) []byte {
	for _, family := range rootPathFamilies {
		replacement := []byte(prefix + family)
		for _, q := range []string{`"`, `'`, "`", "("} {
			delim := []byte(q + family)
			body = bytes.ReplaceAll(body, delim, append([]byte(q), replacement...))
		}
	}
	return body
}

// manifestLink matches a <link> tag whose rel is "manifest".
var manifestLink = regexp.MustCompile(`(?i)<link(\s[^>]*)?\srel\s*=\s*(?:"manifest"|'manifest'|manifest\b)[^>]*`)

// credentialManifestLinks makes the browser send the session cookie when it
// fetches a proxied page's web app manifest. The default for
// <link rel="manifest"> is a request without credentials, which the session
// check refuses; crossorigin="use-credentials" is the opt-in.
//
// The attribute goes first because HTML keeps the first of two duplicates, so
// it wins over a crossorigin the page already has. A manifest on another
// origin is left alone: it needs no dl_conn session, and asking for
// credentials there would fail CORS.
func credentialManifestLinks(body []byte) []byte {
	return manifestLink.ReplaceAllFunc(body, func(tag []byte) []byte {
		if bytes.Contains(tag, []byte("//")) {
			return tag
		}
		const open = len("<link")
		out := append([]byte{}, tag[:open]...)
		out = append(out, ` crossorigin="use-credentials"`...)
		return append(out, tag[open:]...)
	})
}

// relocateRedirect rewrites a backend's root-absolute Location header back
// into the service's mount prefix: "/" -> "/dsh/", "/foo" -> "/dsh/foo".
//
// A backend that doesn't know it's mounted under a prefix redirects within
// its own root, which through this proxy lands the browser on the dl_conn
// dashboard instead of back in the app. The DeepSeek Harness token exchange
// is the known case: it answers GET /dsh/?token=... with 303 Location: /,
// so the browser gets the session cookie and then leaves the app.
//
// Only root-absolute targets are touched. An absolute URL naming another
// origin is an intentional off-site redirect, and a relative target already
// resolves against the current directory.
func relocateRedirect(resp *http.Response, prefix string) {
	if resp.StatusCode < 300 || resp.StatusCode >= 400 {
		return
	}
	loc := resp.Header.Get("Location")
	// "//host/path" is protocol-relative: another origin, not our root.
	if !strings.HasPrefix(loc, "/") || strings.HasPrefix(loc, "//") {
		return
	}
	if strings.HasPrefix(loc, prefix+"/") || loc == prefix {
		return
	}
	if loc == "/" {
		resp.Header.Set("Location", prefix+"/")
		return
	}
	resp.Header.Set("Location", prefix+loc)
}

// matchPathPrefix reports whether path matches prefix on a segment boundary:
// either path == prefix, or path starts with prefix + "/". If prefix itself
// ends with "/", strings.HasPrefix is sufficient.
func matchPathPrefix(path, prefix string) bool {
	if !strings.HasPrefix(path, prefix) {
		return false
	}
	if len(path) == len(prefix) {
		return true
	}
	if strings.HasSuffix(prefix, "/") {
		return true
	}
	return path[len(prefix)] == '/'
}

// matchPrefix finds the first service whose Prefix matches path on a
// segment boundary, among the services whose Hidden flag matches hidden.
func (rt *Router) matchPrefix(path string, hidden bool) *config.ServiceConfig {
	for i := range rt.services {
		if rt.services[i].Hidden == hidden && matchPathPrefix(path, rt.services[i].Prefix) {
			return &rt.services[i]
		}
	}
	return nil
}

// RequireAuth middleware for protected routes.
func (rt *Router) RequireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !rt.sessions.ValidateSession(r) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":"forbidden"}`))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// NewContext returns a background context for the proxy.
func (rt *Router) NewContext() context.Context {
	return context.Background()
}
