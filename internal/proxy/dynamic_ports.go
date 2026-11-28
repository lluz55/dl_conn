package proxy

import (
	"fmt"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"

	"dl_conn/internal/auth"
	"dl_conn/internal/config"
)

const dynamicPortPrefix = "/local/"

// DynamicPortProxy exposes authenticated HTTP services bound to host loopback
// as /local/<port>/. It never accepts a caller-controlled host, so it cannot
// be used to pivot into the LAN or the public network.
type DynamicPortProxy struct {
	sessions *auth.SessionManager
	denied   map[int]struct{}
	allowed  [][2]int
}

// NewDynamicPortProxy builds the loopback-only dynamic proxy. It is
// default-deny: only ports matching allowedPorts ("8080" or "9000-9100") are
// forwarded; an empty list allows nothing. listenPort and its adjacent
// diagnostics port are always denied, in addition to privileged ports and the
// operator denylist, which overrides the allowlist. Invalid allowlist entries
// are ignored (config validation rejects them earlier).
func NewDynamicPortProxy(sessions *auth.SessionManager, listenPort int, deniedPorts []int, allowedPorts []string) *DynamicPortProxy {
	var allowed [][2]int
	for _, entry := range allowedPorts {
		if lo, hi, err := config.ParsePortRange(entry); err == nil {
			allowed = append(allowed, [2]int{lo, hi})
		}
	}
	denied := make(map[int]struct{}, len(deniedPorts)+2)
	for _, port := range deniedPorts {
		denied[port] = struct{}{}
	}
	denied[listenPort] = struct{}{}
	if listenPort < 65535 {
		denied[listenPort+1] = struct{}{}
	}
	return &DynamicPortProxy{sessions: sessions, denied: denied, allowed: allowed}
}

func (p *DynamicPortProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if p.sessions == nil || !p.sessions.ValidateSession(r) {
		writeDynamicPortError(w, http.StatusForbidden, "forbidden: authenticate at /auth")
		return
	}
	if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		writeDynamicPortError(w, http.StatusBadRequest, "websocket upgrades are not supported")
		return
	}

	port, upstreamPath, ok := parseDynamicPortPath(r.URL.Path)
	if !ok {
		writeDynamicPortError(w, http.StatusNotFound, "invalid local service path")
		return
	}
	if port < 1024 {
		writeDynamicPortError(w, http.StatusForbidden, "local port is denied")
		return
	}
	if _, denied := p.denied[port]; denied {
		writeDynamicPortError(w, http.StatusForbidden, "local port is denied")
		return
	}

	if !p.isAllowed(port) {
		writeDynamicPortError(w, http.StatusForbidden, "local port is not in dynamicPorts.allowedPorts")
		return
	}

	target, _ := url.Parse("http://127.0.0.1:" + strconv.Itoa(port))
	proxy := &httputil.ReverseProxy{}
	proxy.Rewrite = func(req *httputil.ProxyRequest) {
		req.SetURL(target)
		req.Out.URL.Path = upstreamPath
		req.Out.Host = target.Host
		req.Out.Header.Set("Host", target.Host)
		req.Out.Header.Set("X-Forwarded-Proto", "https")
		req.Out.Header.Set("X-Ingress-Path", dynamicPortPrefix+strconv.Itoa(port))
		req.Out.Header.Del("Origin")
		req.Out.Header.Del("Sec-Fetch-Site")
		req.SetXForwarded()

		// Proxy authentication and configured-service credentials belong to
		// dl_conn, not to an arbitrary process selected by port. GetSessionID
		// accepts "Authorization: Bearer <sessionID>" as an alternative to the
		// session cookie (see internal/auth/session.go), so a caller who
		// authenticated that way would otherwise have dl_conn's own live
		// session ID forwarded verbatim to the loopback backend, which could
		// replay it against dl_conn's protected routes.
		req.Out.Header.Del("Authorization")
		cookies := req.Out.Cookies()
		req.Out.Header.Del("Cookie")
		for _, cookie := range cookies {
			if cookie.Name == "dl_conn_session" || cookie.Name == serviceCookieName ||
				strings.HasPrefix(cookie.Name, "dsh-auth-") ||
				strings.HasPrefix(cookie.Name, "dl_conn_launch_") {
				continue
			}
			req.Out.AddCookie(cookie)
		}
	}
	proxy.ModifyResponse = func(resp *http.Response) error {
		relocateRedirect(resp, dynamicPortPrefix+strconv.Itoa(port))
		return nil
	}
	proxy.ErrorHandler = func(w http.ResponseWriter, req *http.Request, err error) {
		log.Printf("dynamic proxy error: port=%d path=%q remote=%s reason=%v",
			port, req.URL.Path, p.clientIPForLog(req), err)
		writeDynamicPortError(w, http.StatusBadGateway, "upstream service unavailable")
	}
	proxy.ServeHTTP(w, r)
}

func (p *DynamicPortProxy) isAllowed(port int) bool {
	for _, r := range p.allowed {
		if port >= r[0] && port <= r[1] {
			return true
		}
	}
	return false
}

// clientIPForLog renders the requesting address under the session manager's
// log policy, so an error line about a caller is anonymized like every other
// line the daemon writes.
func (p *DynamicPortProxy) clientIPForLog(r *http.Request) string {
	if p.sessions == nil {
		return auth.Anonymize(auth.ClientIP(r))
	}
	return p.sessions.IPForLog(r)
}

func parseDynamicPortPath(path string) (port int, upstreamPath string, ok bool) {
	if !strings.HasPrefix(path, dynamicPortPrefix) {
		return 0, "", false
	}
	rest := strings.TrimPrefix(path, dynamicPortPrefix)
	portPart, suffix, found := strings.Cut(rest, "/")
	if !found || portPart == "" {
		return 0, "", false
	}
	port, err := strconv.Atoi(portPart)
	if err != nil || port < 1 || port > 65535 {
		return 0, "", false
	}
	return port, "/" + suffix, true
}

func writeDynamicPortError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `{"error":%q}`, message)
}
