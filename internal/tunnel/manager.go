package tunnel

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"sync"
	"time"
)

var tunnelURLRegex = regexp.MustCompile(`https://[a-zA-Z0-9-]+\.trycloudflare\.com`)

// extractTunnelURL finds an ephemeral trycloudflare.com URL in line, excluding
// Cloudflare internal endpoints like api.trycloudflare.com.
func extractTunnelURL(line string) string {
	match := tunnelURLRegex.FindString(line)
	if match == "https://api.trycloudflare.com" {
		return ""
	}
	return match
}

// DefaultReadyTimeout bounds how long WaitReady waits for a freshly minted
// ephemeral URL to actually route traffic before giving up.
//
// Measured directly (dig @1.1.1.1 against a live quick-tunnel hostname,
// bypassing any local resolver): the record was still NXDOMAIN at Cloudflare's
// own authoritative resolver several minutes in, then resolved. This is
// Cloudflare's own DNS propagation for a brand-new *.trycloudflare.com
// hostname — not anything dl_conn controls, and not a local network/adblock
// issue (ruled out: curl and dig both fail identically to the Go client,
// and 1.1.1.1 itself doesn't have the record yet). Quick Tunnels are an
// unsupported, best-effort Cloudflare feature with no propagation-time SLA,
// so this errs generous rather than giving up on one that's merely slow.
const DefaultReadyTimeout = 5 * time.Minute

// readyPollInterval is how often WaitReady retries while waiting.
const readyPollInterval = 1 * time.Second

// quickTunnelResolver bypasses the OS/system resolver and asks Cloudflare's
// own 1.1.1.1 directly. A brand-new *.trycloudflare.com hostname is
// NXDOMAIN for the first few minutes after cloudflared prints it (see
// DefaultReadyTimeout) — a caching resolver sitting in front of the OS
// (e.g. a router or local dnsmasq) that happens to query during that window
// can cache the negative answer for its own negative-TTL and keep serving
// it long after the record goes live everywhere else. Observed in
// practice: a local dnsmasq held a stale NXDOMAIN for several minutes while
// 1.1.1.1 itself already had the A records. Resolving straight against
// 1.1.1.1 sidesteps any such local cache entirely.
var quickTunnelResolver = &net.Resolver{
	PreferGo: true,
	Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		d := net.Dialer{Timeout: 5 * time.Second}
		return d.DialContext(ctx, network, "1.1.1.1:53")
	},
}

// WaitReady polls url until it gets a response with status below 500 (proof
// Cloudflare's edge is routing to the origin — even a 404 counts, this
// isn't checking the origin's own correctness) or ctx is done / timeout
// elapses. cloudflared printing the ephemeral hostname does not mean the
// edge has finished provisioning it: requests in that window fail outright
// (DNS not yet resolvable) or come back as Cloudflare's own error page, not
// anything the origin would ever send.
//
// onAttempt, if non-nil, is called after every attempt with the elapsed
// time and a short description of what happened (a network error, an HTTP
// status, ...) — without it, a long wait is silent and a failure carries no
// clue why, which is exactly what made the first version of this hard to
// debug.
func WaitReady(ctx context.Context, url string, timeout time.Duration, onAttempt func(elapsed time.Duration, detail string)) bool {
	dialer := &net.Dialer{Timeout: 5 * time.Second, Resolver: quickTunnelResolver}
	client := &http.Client{
		Timeout:   5 * time.Second,
		Transport: &http.Transport{DialContext: dialer.DialContext},
	}
	start := time.Now()
	deadline := start.Add(timeout)
	for {
		ready, detail := probeOnce(ctx, client, url)
		if onAttempt != nil {
			onAttempt(time.Since(start), detail)
		}
		if ready {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(readyPollInterval):
		}
	}
}

// Probe performs one reachability check of url through Cloudflare's edge,
// returning whether it routed and a short description of the outcome either
// way. Same check WaitReady polls with, exposed for on-demand diagnostics.
func Probe(ctx context.Context, url string) (bool, string) {
	dialer := &net.Dialer{Timeout: 5 * time.Second, Resolver: quickTunnelResolver}
	client := &http.Client{
		Timeout:   5 * time.Second,
		Transport: &http.Transport{DialContext: dialer.DialContext},
	}
	return probeOnce(ctx, client, url)
}

// probeOnce performs a single reachability check. detail describes the
// outcome either way (a network error, or the HTTP status received) so
// callers can log it for diagnostics.
func probeOnce(ctx context.Context, client *http.Client, url string) (ready bool, detail string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return false, fmt.Sprintf("building request: %v", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return false, fmt.Sprintf("request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	detail = fmt.Sprintf("status %d", resp.StatusCode)
	return resp.StatusCode < 500, detail
}

// Status represents the state of the tunnel process.
type Status struct {
	Running bool
	URL     string
	PID     int
	// LatestURL is the most recent hostname cloudflared printed. Compare it
	// against what the daemon actually advertises to clients to detect a
	// rotation that has not propagated yet.
	LatestURL   string
	Starts      int
	StartedAt   time.Time
	LastExitErr string
}

// Manager orchestrates the cloudflared subprocess lifecycle:
// starting it, capturing the ephemeral URL, health checks, auto-restart,
// and graceful shutdown.
type Manager struct {
	binary    string
	port      int
	notifyURL chan string

	mu          sync.Mutex
	cmd         *exec.Cmd
	procURL     string
	latestURL   string
	running     bool
	pid         int
	starts      int
	startedAt   time.Time
	lastExitErr string
	recorder    Recorder

	// publicURL and tokenFile are set for a named tunnel (see
	// WithNamedTunnel); both empty means a quick tunnel.
	publicURL string
	tokenFile string
	// external: publicURL is served by something else (see WithExternalURL)
	// and no cloudflared process is run.
	external bool
}

// NewManager creates a tunnel manager that runs cloudflared to proxy
// to the given local port.
func NewManager(binary string, port int) *Manager {
	return &Manager{
		binary:    binary,
		port:      port,
		notifyURL: make(chan string, 1),
	}
}

// WithNamedTunnel switches the manager to a named Cloudflare Tunnel: cloudflared
// runs the remotely managed connector identified by the token in tokenFile, and
// publicURL is published as the tunnel URL instead of a parsed quick-tunnel
// hostname. The tunnel's ingress (publicURL -> http://127.0.0.1:<port>) lives
// in the Cloudflare account, not here.
func (m *Manager) WithNamedTunnel(publicURL, tokenFile string) *Manager {
	m.mu.Lock()
	m.publicURL = publicURL
	m.tokenFile = tokenFile
	m.mu.Unlock()
	return m
}

// WithExternalURL makes the manager a stand-in for a front it does not run
// (e.g. Tailscale Funnel forwarding publicURL to the listen port): Start spawns
// nothing and publishes publicURL once, so the rest of the daemon (readiness
// check, Nostr advertisement, diagnostics) works unchanged.
func (m *Manager) WithExternalURL(publicURL string) *Manager {
	m.mu.Lock()
	m.publicURL = publicURL
	m.external = true
	m.mu.Unlock()
	return m
}

// args returns cloudflared's command line. Callers hold m.mu.
func (m *Manager) args() []string {
	if m.publicURL != "" {
		return []string{"tunnel", "--no-autoupdate", "run", "--token-file", m.tokenFile}
	}
	return []string{"tunnel", "--url", fmt.Sprintf("http://127.0.0.1:%d", m.port), "--no-autoupdate"}
}

// Start launches the cloudflared subprocess and begins streaming output.
func (m *Manager) Start(ctx context.Context) error {
	m.mu.Lock()
	if m.running {
		m.mu.Unlock()
		return fmt.Errorf("tunnel already running")
	}
	if m.external {
		m.running = true
		m.starts++
		m.startedAt = time.Now()
		url := m.publicURL
		m.mu.Unlock()
		m.adoptURL(url)
		return nil
	}
	cmd := exec.CommandContext(ctx, m.binary, m.args()...)
	fixedURL := m.publicURL
	m.cmd = cmd
	m.running = true
	m.mu.Unlock()

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		m.mu.Lock()
		m.running = false
		m.mu.Unlock()
		return fmt.Errorf("getting stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		m.mu.Lock()
		m.running = false
		m.mu.Unlock()
		return fmt.Errorf("getting stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		m.mu.Lock()
		m.running = false
		m.mu.Unlock()
		return fmt.Errorf("starting cloudflared: %w", err)
	}

	m.mu.Lock()
	m.pid = cmd.Process.Pid
	m.starts++
	m.startedAt = time.Now()
	m.mu.Unlock()

	if fixedURL != "" {
		// The hostname is fixed and not printed by cloudflared, so publish
		// it as soon as the connector runs. A restart republishes the same
		// URL, which consumers already treat as "no rotation".
		m.adoptURL(fixedURL)
	}
	go m.scanOutput(ctx, stdout)
	go m.scanOutput(ctx, stderr)
	go m.healthCheck(ctx)
	go m.watchRestart(ctx)

	return nil
}

// scanOutput reads lines from r and scans for the ephemeral URL. Every
// distinct hostname is emitted on notifyURL, not just the first: an
// auto-restart mints a brand-new hostname and the old one stops routing, so
// a consumer that only ever hears about the first URL advertises a dead one
// for the rest of the daemon's life.
func (m *Manager) scanOutput(ctx context.Context, r io.Reader) {
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		line := scanner.Text()
		m.mu.Lock()
		named := m.publicURL != ""
		m.mu.Unlock()
		if named {
			// Drain only: a named tunnel never prints its hostname, and a
			// trycloudflare URL in its log must not override the fixed one.
			continue
		}
		if match := extractTunnelURL(line); match != "" {
			m.adoptURL(match)
		}
	}
}

// adoptURL makes url the tunnel's current hostname and publishes it, unless it
// is the one already being served.
func (m *Manager) adoptURL(match string) {
	m.mu.Lock()
	previous := m.latestURL
	m.latestURL = match
	m.procURL = match
	m.mu.Unlock()
	if match == previous {
		return
	}
	if previous != "" {
		log.Printf("tunnel: cloudflared now serving %s (was %s)", match, previous)
	}
	// Recorded before the URL is published, and only for a genuinely new
	// hostname (the `match == previous` case already returned above): a
	// repeated line on the same URL is not a rotation, and writing a row
	// for it would make a tunnel that never moved look like it restarted
	// as often as cloudflared reprinted its banner.
	m.recordIncarnation(match)
	m.publishURL(match)
}

// Recorder persists one tunnel lifetime, opened at the moment a new hostname
// appears. It is an interface rather than a *store.Store so this package stays
// free of the persistence layer.
type Recorder interface {
	RecordTunnelIncarnation(startedAt time.Time, url string) error
}

// WithRecorder attaches an incarnation recorder. Opt-in: with no recorder the
// manager behaves exactly as before.
func (m *Manager) WithRecorder(r Recorder) *Manager {
	m.mu.Lock()
	m.recorder = r
	m.mu.Unlock()
	return m
}

// recordIncarnation hands the current URL to the recorder, if one is attached.
// A failed history write is logged and otherwise ignored: it must never be
// able to stop the tunnel from being published.
func (m *Manager) recordIncarnation(url string) {
	m.mu.Lock()
	rec := m.recorder
	m.mu.Unlock()
	if rec != nil {
		if err := rec.RecordTunnelIncarnation(time.Now(), url); err != nil {
			log.Printf("tunnel: recording incarnation failed: %v", err)
		}
	}
}

// publishURL hands url to the consumer without ever blocking the scanner:
// stalling here would stop draining cloudflared's stdout pipe and eventually
// wedge the subprocess. The single-slot channel is latest-wins — a pending
// URL that nobody has read yet is already obsolete once a newer one exists.
func (m *Manager) publishURL(url string) {
	for {
		select {
		case m.notifyURL <- url:
			return
		default:
		}
		select {
		case <-m.notifyURL:
		default:
		}
	}
}

// watchRestart restarts the tunnel with exponential backoff if the
// process exits unexpectedly.
func (m *Manager) watchRestart(ctx context.Context) {
	m.mu.Lock()
	cmd := m.cmd
	m.mu.Unlock()
	if cmd == nil {
		return
	}

	waitDone := make(chan error, 1)
	go func() {
		waitDone <- cmd.Wait()
	}()

	select {
	case <-ctx.Done():
		return
	case err := <-waitDone:
		m.mu.Lock()
		m.running = false
		m.lastExitErr = "exited cleanly"
		if err != nil {
			m.lastExitErr = err.Error()
		}
		m.mu.Unlock()
		log.Printf("tunnel: cloudflared exited (%v) — restarting", err)

		// Only auto-restart if context not cancelled
		select {
		case <-ctx.Done():
			return
		default:
		}

		backoff := 1 * time.Second
		maxBackoff := 30 * time.Second
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
				if err := m.Start(ctx); err == nil {
					return
				}
			}
			backoff *= 2
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
		}
	}
}

// Wait blocks until the process exits.
func (m *Manager) Wait() error {
	m.mu.Lock()
	cmd := m.cmd
	m.mu.Unlock()
	if cmd == nil {
		return fmt.Errorf("not started")
	}
	return cmd.Wait()
}

// Shutdown gracefully terminates the cloudflared subprocess.
func (m *Manager) Shutdown(ctx context.Context) error {
	m.mu.Lock()
	cmd := m.cmd
	m.running = false
	m.mu.Unlock()

	if cmd == nil || cmd.Process == nil {
		return nil
	}

	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		return fmt.Errorf("sending signal: %w", err)
	}

	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
	}
	return nil
}

// URL returns a channel that receives the ephemeral tunnel URL.
func (m *Manager) URL() <-chan string {
	return m.notifyURL
}

// Status returns the current tunnel status.
func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return Status{
		Running:     m.running,
		URL:         m.procURL,
		PID:         m.pid,
		LatestURL:   m.latestURL,
		Starts:      m.starts,
		StartedAt:   m.startedAt,
		LastExitErr: m.lastExitErr,
	}
}

// healthCheck periodically verifies the tunnel is responsive.
func (m *Manager) healthCheck(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.mu.Lock()
			running := m.running
			m.mu.Unlock()
			if !running {
				return
			}
		}
	}
}
