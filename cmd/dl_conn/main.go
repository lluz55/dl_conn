package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"mime"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"dl_conn/internal/auth"
	"dl_conn/internal/config"
	"dl_conn/internal/devicelink"
	"dl_conn/internal/health"
	"dl_conn/internal/homeswitch"
	"dl_conn/internal/metrics"
	"dl_conn/internal/nostr"
	"dl_conn/internal/proxy"
	"dl_conn/internal/sensors"
	"dl_conn/internal/store"
	"dl_conn/internal/telemetry"
	"dl_conn/internal/tunnel"

	"github.com/spf13/cobra"
)

var (
	rootCmd = &cobra.Command{
		Use:   "dl_conn",
		Short: "dl_conn — local services via Cloudflare Tunnel + Nostr signaling",
		RunE:  run,
	}

	configPath      string
	servicesDirFlag string
	nsecOverride    string
	nsecFile        string
	// tunnelTokenFile overrides tunnel.tokenFile, so the NixOS module can
	// point at a systemd credential (%d/...) the YAML cannot name.
	tunnelTokenFile         string
	prometheusEnabled       bool
	prometheusListenAddress string
	prometheusPort          int
	// devMockAuth gates the local UI harness (web/dev.html + web/dev/*), which
	// fakes a session and a Nostr host so the UI can be worked on without a
	// real login. Default false, and the routes are explicitly 404'd when it
	// is false — the files merely existing on disk is never enough.
	devMockAuth bool
)

func init() {
	// The SPA self-hosts its woff2 subsets (see web/vendor/fonts/); register
	// the type explicitly so the daemon's file server labels them correctly
	// regardless of what the host's /etc/mime.types knows.
	_ = mime.AddExtensionType(".woff2", "font/woff2")

	rootCmd.PersistentFlags().StringVar(&configPath, "config", "config.yaml", "path to YAML config file")
	rootCmd.PersistentFlags().StringVar(&servicesDirFlag, "services-dir", "", "path to drop-in services directory (default: <configDir>/services.d)")
	rootCmd.PersistentFlags().StringVar(&nsecOverride, "nsec", "", "override Nostr nsec")
	rootCmd.PersistentFlags().StringVar(&nsecFile, "nsec-file", "", "path to Nostr nsec secret file")
	rootCmd.PersistentFlags().StringVar(&tunnelTokenFile, "tunnel-token-file", "", "path to the named Cloudflare Tunnel token (overrides tunnel.tokenFile)")
	rootCmd.PersistentFlags().BoolVar(&prometheusEnabled, "prometheus-enabled", false, "enable the loopback-only Prometheus metrics endpoint")
	rootCmd.PersistentFlags().StringVar(&prometheusListenAddress, "prometheus-listen-address", "127.0.0.1", "loopback address for the Prometheus metrics endpoint")
	rootCmd.PersistentFlags().IntVar(&prometheusPort, "prometheus-port", 9102, "port for the Prometheus metrics endpoint")
	rootCmd.PersistentFlags().BoolVar(&devMockAuth, "dev-mock-auth", false,
		"serve the local UI harness at /dev.html (fakes login; never enable in production)")
}

func run(cmd *cobra.Command, _ []string) error {
	cfg, err := config.LoadWithServicesDir(configPath, servicesDirFlag)
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}
	if err := applyPrometheusFlagOverrides(cmd, cfg); err != nil {
		return err
	}
	log.Printf("Config loaded: %d services, %d relays, %d authorized npubs",
		len(cfg.Services), len(cfg.Nostr.Relays), len(cfg.Nostr.AuthorizedNpubs))

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Phase 2: tunnel manager
	tm := tunnel.NewManager(cfg.Tunnel.CloudflaredPath, cfg.Tunnel.ListenPort)
	if tunnelTokenFile != "" {
		cfg.Tunnel.TokenFile = tunnelTokenFile
	}
	if err := cfg.Tunnel.RequireTokenFile(); err != nil {
		return err
	}
	if cfg.Tunnel.IsNamed() {
		// Only checks that the file is there and readable; the token itself
		// is read by cloudflared and never enters this process.
		f, err := os.Open(cfg.Tunnel.TokenFile)
		if err != nil {
			return fmt.Errorf("tunnel token file: %w", err)
		}
		_ = f.Close()
		tm.WithNamedTunnel(cfg.Tunnel.PublicURL, cfg.Tunnel.TokenFile)
		log.Printf("Named tunnel: serving %s (fixed hostname)", cfg.Tunnel.PublicURL)
	}
	if cfg.Tunnel.IsExternal() {
		tm.WithExternalURL(cfg.Tunnel.PublicURL)
		log.Printf("External front: advertising %s (no cloudflared; e.g. Tailscale Funnel -> :%d)", cfg.Tunnel.PublicURL, cfg.Tunnel.ListenPort)
	}
	// Cf-Connecting-Ip is only trustworthy when Cloudflare's edge is the one
	// path in; behind any other front the client sets it.
	auth.TrustCloudflareClientIP(cfg.Tunnel.BehindCloudflare())
	if !cfg.Tunnel.BehindCloudflare() {
		log.Println("Cf-Connecting-Ip ignored: client address comes from the connection only")
	}
	if err := tm.Start(ctx); err != nil {
		return fmt.Errorf("starting tunnel: %w", err)
	}
	defer func() {
		_ = tm.Shutdown(ctx)
	}()

	urlCh := tm.URL()
	var tunnelURL string

	// Wait for tunnel URL or timeout before starting auth/proxy/nostr
	// so the response payload includes the real URL.
	select {
	case tunnelURL = <-urlCh:
		log.Printf("Tunnel URL: %s", tunnelURL)
	case <-time.After(15 * time.Second):
		log.Println("WARNING: tunnel URL not received within 15s, proceeding without it")
	case <-ctx.Done():
		return nil
	}

	// Phase 4: auth + proxy
	tokenMgr := auth.NewTokenManager(cfg.Auth.TokenTTL)
	sessionMgr := auth.NewSessionManagerWithOptions(cfg.Auth.SessionTTL, auth.Options{
		AnonymizeLogs: cfg.Auth.LogsIPs(),
		Partitioned:   cfg.Auth.PartitionedCookies,
		EmbedOrigin:   cfg.Auth.EmbedOrigin,
		MaxAge:        cfg.Auth.SessionMaxAge,
	})
	if cfg.Auth.EmbedOrigin != "" {
		log.Printf("embedding enabled: proxied services may be framed by %s", cfg.Auth.EmbedOrigin)
	}
	tokenMgrCleanup(ctx, tokenMgr)
	sessionMgrCleanup(ctx, sessionMgr)

	authHandler := auth.NewAuthHandlerWithRateLimit(tokenMgr, sessionMgr,
		cfg.Auth.RateLimitPerSec, cfg.Auth.RateLimitBurst)
	// The rate-limit buckets are keyed by client address, which is
	// caller-controlled, so idle ones are reclaimed on a timer. RunCleanup
	// blocks until ctx is done, so it has to run in its own goroutine —
	// calling it inline here would freeze the rest of main() (startDiagnostics,
	// the handler.Serve goroutine, the HTTP server) on the rate limiter's select
	// loop, and the daemon would never listen on anything. See fba5aa1e.
	go authHandler.RunCleanup(ctx)

	// Step-up: a per-process secret that signs short-lived proofs for the
	// session (see auth.StepUp). Nothing is enabled unless the operator
	// names the routes in auth.stepUpProtected.
	stepUp, err := auth.NewStepUp()
	if err != nil {
		return fmt.Errorf("creating step-up verifier: %w", err)
	}

	// Map services for the Nostr response. Hidden services (extra root-level
	// routes a backend's own frontend needs, e.g. Frigate's "/api"/"/ws")
	// are proxied but aren't a distinct thing the user should see or click.
	visibleServices, serviceInfos := buildServiceInfos(cfg.Services)

	// Phase 3: Nostr signaling
	nsec, err := loadNsec(cfg)
	if err != nil {
		return err
	}
	nsecHex, err := nostr.DecodeNsec(nsec)
	if err != nil {
		return fmt.Errorf("decoding nsec: %w", err)
	}
	// The decoded key is the one piece of state in this process that must not
	// outlive its use. It is copied into a buffer this function owns, handed
	// to the client constructor, and that buffer is zeroed the moment the
	// constructor returns — including when it returns an error, which is the
	// path a misconfigured key takes and the one a plain early return would
	// have left holding the secret.
	//
	// The nsec strings themselves cannot be zeroed: a Go string is immutable,
	// so the copies held by the config and the CLI flag stay in the heap until
	// the GC collects them. This is a mitigation, not a guarantee — an
	// attacker with ptrace reads the key whenever it is loaded.
	nsecBytes := []byte(nsecHex)
	client, err := newNostrClient(nsecBytes, cfg.Nostr.Relays, cfg.Nostr.AuthorizedNpubs, cfg.Nostr.FallbackNip04)
	if err != nil {
		return fmt.Errorf("creating nostr client: %w", err)
	}

	// Health monitor: services are advertised as "unknown" until a probe
	// confirms the local target answers, so the dashboard never shows green
	// for something that was merely configured.
	monitor := health.New(visibleServices)

	// SQLite store, opened once and shared by everything that remembers
	// something: telemetry samples, service probe history and tunnel
	// incarnations. It is opened unconditionally because the health monitor
	// records into it even when telemetry itself is disabled — gating the
	// store on cfg.Telemetry.Enabled would silently drop the availability
	// history for anyone who turned the host charts off.
	dbPath := filepath.Join(filepath.Dir(configPath), "telemetry.db")
	histStore, err := store.New(dbPath)
	if err != nil {
		log.Printf("history store init failed (%v): service availability and tunnel history will be unavailable", err)
		histStore = nil
	} else {
		defer func() { _ = histStore.Close() }()
		// Registered *after* Close because defers run LIFO: a clean stop
		// should end its own tunnel incarnation while the database is still
		// open, rather than leaving the row open until the next start repairs
		// it (which would report a tunnel as still alive for the whole gap
		// between two daemon runs).
		defer func() { _ = histStore.CloseOpenTunnelIncarnation(time.Now()) }()
		monitor.WithRecorder(histStore)
		tm.WithRecorder(histStore)
	}
	go monitor.Run(ctx)

	// Host telemetry collector (opt-in via config, default enabled).
	var telCollector *sensors.Collector
	if cfg.Telemetry.Enabled {
		interval := time.Duration(cfg.Telemetry.IntervalSeconds) * time.Second
		telCollector = sensors.NewCollector(interval)
		if histStore != nil {
			telCollector.WithPersist(func(snap sensors.Snapshot) {
				_ = histStore.Insert(snap)
			})
		}
		// Prune old samples hourly. One retention setting governs the whole
		// database, so the event histories are pruned on the same tick as the
		// samples — a row type that outlived its neighbours would grow without
		// bound on a host that stays up.
		if histStore != nil {
			retention := time.Duration(cfg.Telemetry.RetentionDays) * 24 * time.Hour
			go func() {
				ticker := time.NewTicker(time.Hour)
				defer ticker.Stop()
				for {
					select {
					case <-ctx.Done():
						return
					case <-ticker.C:
						_ = histStore.Prune(retention)
					}
				}
			}()
		}
		go telCollector.Run(ctx)
	}

	handler := nostr.NewHandler(client, tokenMgr, tunnelURL, serviceInfos)
	handler.SetStatusFunc(monitor.Status)
	handler.SetProbeAll(monitor.ProbeAll)

	// dl-link: paired devices, their sessions and pairing over relays.
	dl, err := devicelink.New(linkOptions(cfg, nsecHex, func() []string {
		return publicURLs(cfg, handler.TunnelURL())
	}))
	if err != nil {
		return err
	}
	sessionMgr.SetDevices(dl)
	legacy := &legacyState{client: client, tokens: tokenMgr, sessions: sessionMgr}
	legacy.set(cfg.LegacyEnabled())
	handler.SetEnabled(legacy.enabled.Load) // LEGACY-NPUB
	authHandler.WithTickets(dl).WithLegacy(legacy.enabled.Load)
	dl.Start(ctx, sessionMgr.RevokeOwner)
	if telCollector != nil && cfg.Telemetry.ExposeViaNostr {
		handler.SetTelemetryFunc(func() *nostr.HostTelemetry {
			snap := telCollector.Latest()
			if snap == nil {
				return nil
			}
			ht := &nostr.HostTelemetry{
				SampledAt: snap.SampledAt.Format(time.RFC3339),
				UptimeSec: snap.UptimeSec,
			}
			if snap.CPU != nil {
				ht.CpuTempC = snap.CPU.TempC
				ht.CpuLoad1 = snap.CPU.Load1
				ht.CpuLoad5 = snap.CPU.Load5
				ht.CpuLoad15 = snap.CPU.Load15
				ht.CpuFreqMHz = snap.CPU.FreqMHz
			}
			if snap.Memory != nil {
				ht.RamUsedPct = snap.Memory.UsedPct
				ht.RamUsedMB = snap.Memory.UsedMB
				ht.RamTotalMB = snap.Memory.TotalMB
			}
			if len(snap.Disks) > 0 {
				ht.DiskUsedPct = snap.Disks[0].UsedPct
				ht.DiskUsedMB = snap.Disks[0].UsedMB
				ht.DiskTotalMB = snap.Disks[0].TotalMB
				ht.Mountpoint = snap.Disks[0].Mountpoint
			}
			if snap.GPU != nil {
				ht.GpuTempC = snap.GPU.TempC
				ht.GpuUtilPct = snap.GPU.UtilPct
			}
			if snap.Battery != nil && snap.Battery.Available {
				ht.BattCapacityPct = snap.Battery.CapacityPct
				ht.BattStatus = snap.Battery.Status
			}
			return ht
		})
	}

	// Loopback-only diagnostics (see startDiagnostics). Derived from the
	// listen port so it needs no configuration of its own.
	startDiagnostics(ctx, fmt.Sprintf("127.0.0.1:%d", cfg.Tunnel.ListenPort+1), tm, client, handler)

	visibleServiceIDs := make([]string, len(visibleServices))
	for i, svc := range visibleServices {
		visibleServiceIDs[i] = svc.ID
	}
	promHandler := metrics.NewHandler(metrics.Sources{
		TunnelStatus:    tm.Status,
		AdvertisedURL:   handler.TunnelURL,
		NostrStats:      handler.Stats,
		AuthorizedNpubs: client.AuthorizedCount,
		ServiceStatus:   monitor.Status,
		ServiceIDs:      visibleServiceIDs,
	})
	if err := startPrometheus(ctx, cfg.Prometheus, promHandler); err != nil {
		return err
	}

	// Don't answer discovery DMs until the tunnel is confirmed reachable —
	// cloudflared printing the ephemeral hostname doesn't mean Cloudflare's
	// edge has finished routing to it yet. Until then, requests just go
	// unanswered, which the frontend already treats as "host offline" and
	// retries/times out on — no protocol change needed for this to work.
	// (The HTTP server below starts concurrently with this wait; by the
	// time the tunnel is actually reachable, :9099 is already listening.)
	go func() {
		if tunnelURL == "" {
			log.Println("No tunnel URL available — enabling discovery responses without a readiness check")
		} else {
			awaitTunnelReady(ctx, "main tunnel", tunnelURL)
		}
		go dl.PublishAddress(ctx)
		handler.Serve(ctx)
	}()

	// cloudflared restarting mints a new ephemeral hostname and the previous
	// one stops routing at once, so keep consuming the channel: without this
	// the daemon would answer discovery with the first URL forever.
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case newURL := <-urlCh:
				if newURL == "" || newURL == handler.TunnelURL() {
					continue
				}
				log.Printf("Tunnel URL rotated to %s — verifying reachability before advertising it", newURL)
				awaitTunnelReady(ctx, "rotated tunnel", newURL)
				handler.SetTunnelURL(newURL)
				log.Printf("Now advertising %s to clients", newURL)
				dl.PublishAddress(ctx)
			}
		}
	}()

	// HTTP server: serve web + proxy + auth + tunnel target
	router := proxy.NewRouter(cfg.Services, sessionMgr)

	reloadServices := func() {
		newCfg, err := config.LoadWithServicesDir(configPath, servicesDirFlag)
		if err != nil {
			log.Printf("reload failed: %v", err)
			return
		}
		if err := legacy.reload(newCfg); err != nil {
			log.Printf("reload SetAuthorized failed: %v", err)
		} else {
			log.Printf("Allowlist reloaded: %d authorized npubs (including host)", client.AuthorizedCount())
		}
		router.UpdateServices(newCfg.Services)
		visible, infos := buildServiceInfos(newCfg.Services)
		monitor.UpdateServices(visible)
		handler.UpdateServices(infos)
		log.Printf("Services reloaded: %d total (%d visible)", len(newCfg.Services), len(visible))
	}

	// SIGHUP hot-reloads authorized npubs and services without restarting the
	// daemon (tunnel URL, relays, and active sessions remain intact).
	hupCh := make(chan os.Signal, 1)
	signal.Notify(hupCh, syscall.SIGHUP)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-hupCh:
				log.Println("Received SIGHUP — reloading configuration and services...")
				reloadServices()
			}
		}
	}()

	// Automatic detection of drop-in changes without requiring root or signals
	watchDir := config.ResolveServicesDir(configPath, cfg.ServicesDir, servicesDirFlag)
	if watchDir == "" && configPath != "" {
		watchDir = filepath.Join(filepath.Dir(configPath), "services.d")
	}
	if watchDir != "" {
		go watchServicesDir(ctx, watchDir, reloadServices)
	}

	mux := http.NewServeMux()

	// SPA static files. The catch-all pattern also has to let root-absolute
	// sub-resource requests from proxied SPAs through to the router — see
	// proxy.RootFallback.
	// SPA location: DL_CONN_WEB_DIR (set by the Nix package and module to
	// ${package}/share/web) wins; the local-dev convention ./web is the
	// fallback -- the latter is what `go run ./cmd/dl_conn` from a worktree
	// expects, and what the daemon does by default when neither an env var
	// nor an installed package is present. See dl-conn.nix + nixos/module.nix
	// for the deploy side; see s17 + the 2026-10-03 log entry for why this
	// fallback alone used to silently 404 everything under systemd.
	webDir := os.Getenv("DL_CONN_WEB_DIR")
	if webDir == "" {
		webDir = filepath.Join(".", "web")
	}
	// The harness lives outside webDir on purpose — see the /dev/ block below.
	// Overridable so an installed package can find it next to the SPA.
	harnessDir := os.Getenv("DL_CONN_HARNESS_DIR")
	if harnessDir == "" {
		harnessDir = filepath.Join(".", "harness")
	}
	fs := securityHeaders(clearStaleCache(spaFileServer(noDirListing{http.Dir(webDir)})))
	mux.Handle("/", proxy.RootFallback(router, fs, http.Dir(webDir)))

	// Local UI harness — opt-in, and off by default.
	//
	// /dev/ serves the harness/ directory, which is deliberately *outside*
	// webDir. That placement is the actual safety property, and it was found
	// the hard way: with the harness inside web/, RootFallback served it to
	// anyone, because isSPAPath() whitelists only "/", "/index.html",
	// "/app.js", "/style.css" and "/_static/", so every *other* file present
	// in webDir falls through to the static handler. An explicit 404 route
	// does not fix that on its own — a binary built before this change has no
	// such route and happily served web/dev.html without the flag. Two
	// consequences drove the move out of web/:
	//
	//   - the protection holds for any binary, current or stale, because
	//     there is simply nothing in web/ to serve;
	//   - web/ is what ships in build/web.tar.gz, and dev-only files have no
	//     business in a release artifact.
	//
	// The harness changes no security property: it fakes browser-local state
	// only, so a daemon session is still required for anything real.
	if devMockAuth {
		log.Println("WARNING: --dev-mock-auth is on; /dev/ serves a faked session. Do not use in production.")
		// Same file server and headers as the SPA, so the harness keeps the
		// identical CSP — it must not be a way around the real policy.
		// The prefix must be stripped before the FileServer runs, or it would
		// look for harness/dev/<name> and 404 on every real file.
		//
		// No rewrite of the bare directory to index.html: http.FileServer
		// already serves index.html for a directory that has one (and only
		// falls back to a listing when it does not), and asking for
		// index.html explicitly makes it 301 to "./" instead — which, with
		// the prefix rewrite, is a loop.
		//
		// harness/config.json is served by the same handler, on purpose. The
		// SPA loads "./config.json" relative to the document, so from /dev/
		// that lands here — and startNostr() refuses to run until
		// state.config.hostNpub is set. Aliasing web/config.json would have
		// made the harness depend on a real npub being present, which is
		// exactly what the harness exists to avoid. See harness/config.json.
		mux.Handle("/dev/", securityHeaders(http.StripPrefix("/dev",
			spaFileServer(http.Dir(harnessDir)))))
	} else {
		// Defense in depth on top of the directory move: even if a harness
		// file were ever copied into web/, these routes would 404 rather
		// than reach the static handler.
		mux.HandleFunc("/dev/", func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "not found", http.StatusNotFound)
		})
		mux.HandleFunc("/dev.html", func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "not found", http.StatusNotFound)
		})
	}

	// Auth endpoints
	mux.HandleFunc("/auth", authHandler.HandleAuth)
	mux.HandleFunc("/auth/logout", authHandler.HandleLogout)
	mux.Handle("/_static/", http.StripPrefix("/_static/", fs))

	// Step-up proof endpoint. Registered unconditionally: minting a proof is
	// only meaningful for a caller that already has a session, and a route
	// that appears and disappears with the config would make the frontend
	// guess whether 404 means "not enabled" or "not allowed".
	mux.Handle(auth.StepUpPath, dl.Signed(auth.NewStepUpHandler(sessionMgr, stepUp)))

	// Dynamic loopback services use the same Zero-Trust session as configured
	// services. The handler owns only /local/<port>/ and never accepts a host.
	dynamicProxy := proxy.NewDynamicPortProxy(sessionMgr, cfg.Tunnel.ListenPort, cfg.DynamicPorts.DeniedPorts)
	mux.Handle("/local/", dynamicProxy)

	// Service routes through the proxy (Zero-Trust). Each prefix is
	// registered both bare and with a trailing slash: ServeMux only treats
	// the trailing-slash form as a subtree match, but a bare request for
	// e.g. "/ws" (a WebSocket upgrade, which can't follow the 301 ServeMux
	// would otherwise issue to "/ws/") needs the exact pattern too.
	for _, svc := range cfg.Services {
		mux.Handle(svc.Prefix, router)
		mux.Handle(svc.Prefix+"/", router)
	}

	// Host telemetry (requires session, and a step-up proof when the
	// operator put this route in auth.stepUpProtected)
	//
	// Both routes are served by one handler: /api/host/telemetry answers the
	// point-in-time snapshot and its ?from=&to= sample range, /api/host/history
	// answers the service-availability and tunnel-incarnation series. Sharing
	// it means one credential check, one rate-limit budget and one set of CORS
	// headers instead of two endpoints held identical by hand. The handler
	// dispatches on the path suffix, so each route is only registered when the
	// data it serves can actually exist.
	if telCollector != nil || histStore != nil {
		telHandler := telemetry.NewHandler(telCollector, sessionMgr).WithTokens(tokenMgr)
		// Hand the store over so the route can also answer ?from=&to= with a
		// real range from telemetry_samples. Without this the handler only
		// serves the latest snapshot and answers 501 to a range request.
		if histStore != nil {
			telHandler = telHandler.WithStore(histStore)
		}
		if telCollector != nil {
			if cfg.Auth.RequiresStepUp("/api/host/telemetry") {
				telHandler = telHandler.WithStepUp(stepUp)
				log.Println("Telemetry requires a step-up proof (auth.stepUpProtected)")
			}
			mux.Handle("/api/host/telemetry", dl.Signed(telHandler))
		}
		// The history route is gated on its own step-up entry, so an operator
		// can lock the service-availability and tunnel history down without
		// also locking down the live chart. Default: follows the telemetry
		// route's setting, which is the safer of the two defaults.
		historyPath := "/api/host/history"
		if cfg.Auth.RequiresStepUp(historyPath) || (telCollector != nil && cfg.Auth.RequiresStepUp("/api/host/telemetry")) {
			telHandler = telHandler.WithStepUp(stepUp)
		}
		mux.Handle(historyPath, dl.Signed(telHandler))
		// Same caveat as authHandler.RunCleanup above — RunCleanup blocks until
		// ctx is done and would freeze the rest of startup if called inline.
		go telHandler.RunCleanup(ctx)
	}

	// Home switches. The routes exist even when the feature is off, so they
	// answer 404 rather than falling through to a service proxied at "/api".
	var switches *homeswitch.Client
	if cfg.HomeSwitches.URL != "" {
		switches = homeswitch.NewClient(cfg.HomeSwitches)
		// A nil *store.Store must not reach the interface as non-nil.
		if histStore != nil {
			switches.WithTitles(histStore)
		}
		go switches.Run(ctx)
	}
	switchHandler := homeswitch.NewHandler(switches, sessionMgr, tokenMgr, cfg.Auth.SessionTTL)
	legacy.mu.Lock()
	legacy.switches = switchHandler
	legacy.mu.Unlock()
	signed := dl.Signed(switchHandler)
	mux.Handle(homeswitch.Path, signed)
	mux.Handle(homeswitch.KeyPath, signed)
	mux.Handle(homeswitch.PairingPath, signed)
	mux.Handle(homeswitch.DevicesPath, signed)
	mux.Handle(homeswitch.TitlePath, signed)
	go switchHandler.RunCleanup(ctx)

	// Tunnel URL: returns the current trycloudflare.com URL advertised via
	// Nostr. Plain HTTP, no session — the URL is already public (Nostr
	// discovery publishes it to every authorized npub), so wrapping this in
	// session auth would only block the on-host scripts that need it.
	//
	// Use case: a systemd.path watches dl_conn state and triggers a script
	// that reads this endpoint, then writes PI_WEB_ALLOWED_HOSTS for any
	// service whose backend fences on Host (e.g. @agegr/pi-web). The
	// handler is read-only; it never blocks the tunnel or Nostr loop.
	mux.HandleFunc("/api/host/tunnel-url", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"url": handler.TunnelURL(),
		})
	})

	// Paired devices: what the page needs besides the dl-link routes.
	for path, h := range dl.API(func() any {
		return map[string]any{
			"tunnel_url":     handler.TunnelURL(),
			"services":       handler.Services(),
			"host_telemetry": handler.Telemetry(),
		}
	}, legacy.enabled.Load) {
		mux.Handle(path, h)
	}

	// Health check
	mux.HandleFunc("/_healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})

	server := &http.Server{
		Addr:    cfg.ListenAddr(),
		Handler: loggingMiddleware(dl.Front(mux, router.Claims, webOrigins(cfg)), sessionMgr),
		// Only the headers are time-boxed (slowloris). A whole-request
		// ReadTimeout would also cut request bodies, i.e. any upload to a
		// proxied service (an APK publish to dl_store) slower than the limit.
		ReadHeaderTimeout: 30 * time.Second,
		WriteTimeout:      0, // unlimited for streaming
		IdleTimeout:       120 * time.Second,
	}

	// Start HTTP server (listens on localhost, cloudflared tunnels to it)
	go func() {
		log.Printf("HTTP server listening on %s", cfg.ListenAddr())
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("server error: %v", err)
		}
	}()

	<-ctx.Done()
	log.Println("Shutting down...")
	_ = server.Shutdown(context.Background())
	return nil
}

// awaitTunnelReady blocks until Cloudflare's edge routes url to the origin,
// or the readiness budget runs out. Timing out is not fatal: advertising a
// URL that is merely slow to propagate beats advertising one that is
// certainly dead.
func awaitTunnelReady(ctx context.Context, label, url string) {
	log.Printf("%s: waiting for the tunnel to become reachable through Cloudflare's edge...", label)
	onAttempt, lastDetail := readinessLogger(label)
	if tunnel.WaitReady(ctx, url+"/_healthz", tunnel.DefaultReadyTimeout, onAttempt) {
		log.Printf("%s: reachable", label)
		return
	}
	log.Printf("WARNING: %s readiness check timed out after %s (last: %s) — advertising it anyway", label, tunnel.DefaultReadyTimeout, *lastDetail)
}

// readinessLogger builds a tunnel.WaitReady progress callback for label:
// logs the very first attempt immediately (so a hung wait shows *something*
// right away — DNS failure vs. a real HTTP status look very different) and
// then throttles to roughly every 30s so a long wait doesn't spam the log
// once a second. The returned pointer always holds the most recent detail,
// for the caller to report if WaitReady ultimately times out.
func readinessLogger(label string) (onAttempt func(elapsed time.Duration, detail string), lastDetail *string) {
	var attempts int
	detail := "no attempt made yet"
	lastDetail = &detail
	onAttempt = func(elapsed time.Duration, d string) {
		attempts++
		*lastDetail = d
		if attempts == 1 || attempts%30 == 0 {
			log.Printf("%s: still waiting after %s (%s)", label, elapsed.Round(time.Second), d)
		}
	}
	return onAttempt, lastDetail
}

// spaCSP mirrors the <meta> policy in web/index.html. The meta tag is what
// protects the GitHub Pages copy, which has no way to set headers; this header
// covers the copy served by the daemon and additionally carries frame-ancestors,
// which browsers ignore when it arrives via <meta>.
//
// It is applied only to the SPA. Proxied services (Home Assistant, Frigate)
// ship their own markup and would break under this policy.
const spaCSP = "default-src 'self'; " +
	"script-src 'self'; " +
	"style-src 'self'; " +
	"img-src 'self' data: blob:; " +
	"media-src 'self' blob:; " +
	"font-src 'self'; " +
	"connect-src 'self' https: wss:; " +
	"form-action 'self' https:; " +
	"frame-ancestors 'none'; " +
	"base-uri 'none'; " +
	"object-src 'none'"

// hstsValue pins the ephemeral tunnel hostname to HTTPS for two years.
// trycloudflare.com is served over HTTPS only and is covered by the
// includeSubDomains preload list, so a browser that has seen this once will
// refuse to try the origin over plain HTTP even if something in the path
// (a captive portal, a misconfigured LAN shortcut) answers there.
const hstsValue = "max-age=63072000; includeSubDomains"

// permissionsPolicy denies every powerful device API the SPA has no use for.
// camera=(self) stays allowed because the QR scanner calls getUserMedia when
// the user asks to read an nsec from a QR code; everything else is off, so a
// page that ends up loaded on this origin cannot ask for the microphone, the
// user's location, a payment card, or a USB device.
const permissionsPolicy = "camera=(self), microphone=(), geolocation=(), payment=(), usb=(), " +
	"magnetometer=(), gyroscope=(), accelerometer=()"

// securityHeaders wraps the SPA file server with the response headers that
// keep the origin holding the user's key material hard to attack.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", spaCSP)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Permissions-Policy", permissionsPolicy)
		// HSTS only over HTTPS. Over LAN HTTP the header is ignored by
		// browsers, and sending it anyway would make a browser that has
		// cached it refuse the plain-HTTP origin later — the exact downgrade
		// the header is supposed to prevent, caused by the daemon itself.
		if isHTTPSRequest(r) {
			h.Set("Strict-Transport-Security", hstsValue)
		}
		next.ServeHTTP(w, r)
	})
}

// isHTTPSRequest reports whether the client reached this server over TLS,
// directly or through the tunnel. dl_conn itself is always spoken to over
// loopback by cloudflared, so the connection is never the client's TLS — the
// only evidence is what the edge told us, and X-Forwarded-Proto is set by
// cloudflared rather than by anything a client can reach past the edge.
func isHTTPSRequest(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// statusRecorder captures the response status code for logging.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (rec *statusRecorder) WriteHeader(status int) {
	rec.status = status
	rec.ResponseWriter.WriteHeader(status)
}

// Hijack lets a WebSocket upgrade through. httputil.ReverseProxy takes over
// the raw connection to switch protocols, and a wrapper that only satisfies
// http.ResponseWriter turns every upgrade into "can't switch protocols using
// non-Hijacker ResponseWriter type" — a 502 the browser reports as a failed
// handshake. Recording 101 here also keeps the access log honest: the
// upgrade response is written straight to the connection, never through
// WriteHeader.
func (rec *statusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hj, ok := rec.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, fmt.Errorf("underlying ResponseWriter %T is not an http.Hijacker", rec.ResponseWriter)
	}
	conn, brw, err := hj.Hijack()
	if err == nil {
		rec.status = http.StatusSwitchingProtocols
	}
	return conn, brw, err
}

// Unwrap exposes the underlying ResponseWriter to http.ResponseController,
// so the capabilities this wrapper doesn't implement itself — flushing above
// all, which is what keeps Frigate's live MJPEG/event streams moving instead
// of sitting in a buffer — keep working through the middleware.
func (rec *statusRecorder) Unwrap() http.ResponseWriter {
	return rec.ResponseWriter
}

// loggingMiddleware writes one access-log line per request. The client
// address goes through the session manager so auth.logIPs applies here too.
func loggingMiddleware(next http.Handler, sm *auth.SessionManager) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		log.Printf("%s %s remote=%s status=%d duration=%s",
			r.Method, r.URL.Path, sm.IPForLog(r), rec.status, time.Since(start))
	})
}

func tokenMgrCleanup(ctx context.Context, tm *auth.TokenManager) {
	go func() {
		ticker := time.NewTicker(1 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				tm.Cleanup()
			}
		}
	}()
}

func sessionMgrCleanup(ctx context.Context, sm *auth.SessionManager) {
	go func() {
		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				sm.Cleanup()
			}
		}
	}()
}

// newNostrClient builds the signaling client and wipes the buffer holding the
// private key, whatever the outcome.
//
// The decoded key is the one piece of state in this process that must never
// outlive its use, and the nsec string that produced it is still sitting in
// the runtime's heap from the config read. go-nostr keeps the copy it needs;
// this zeroes ours as soon as it has one, so a core dump or a /proc/<pid>/mem
// read taken afterwards finds an empty buffer rather than the key. It is a
// mitigation, not a guarantee — an attacker who can ptrace the process can
// read the key at any point, including while it is legitimately loaded.
func newNostrClient(secret []byte, relays, authorizedNpubs []string, fallbackNip04 bool) (*nostr.Client, error) {
	client, err := nostr.NewClient(string(secret), relays, authorizedNpubs, fallbackNip04)
	clear(secret)
	return client, err
}

func buildServiceInfos(services []config.ServiceConfig) ([]config.ServiceConfig, []nostr.ServiceInfo) {
	visibleServices := make([]config.ServiceConfig, 0, len(services))
	for _, s := range services {
		if !s.Hidden {
			visibleServices = append(visibleServices, s)
		}
	}
	serviceInfos := make([]nostr.ServiceInfo, len(visibleServices))
	for i, s := range visibleServices {
		serviceInfos[i] = nostr.ServiceInfo{
			ID:          s.ID,
			Name:        s.Name,
			Icon:        s.Icon,
			Description: s.Description,
			Prefix:      s.Prefix,
			Websocket:   s.Websocket,
			Status:      health.StatusUnknown,
		}
	}
	return visibleServices, serviceInfos
}

func watchServicesDir(ctx context.Context, dir string, onReload func()) {
	watchServicesDirWithInterval(ctx, dir, 3*time.Second, onReload)
}

func watchServicesDirWithInterval(ctx context.Context, dir string, interval time.Duration, onReload func()) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	lastFingerprint := dirFingerprint(dir)

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			current := dirFingerprint(dir)
			if current != lastFingerprint {
				lastFingerprint = current
				log.Printf("Detected change in services directory %s — reloading...", dir)
				onReload()
			}
		}
	}
}

func dirFingerprint(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Name() < entries[j].Name()
	})
	var b strings.Builder
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") || strings.HasSuffix(name, "~") || strings.HasSuffix(name, ".bak") || strings.HasSuffix(name, ".tmp") {
			continue
		}
		ext := strings.ToLower(filepath.Ext(name))
		if ext != ".yaml" && ext != ".yml" {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		fmt.Fprintf(&b, "%s:%d:%d;", name, fi.ModTime().UnixNano(), fi.Size())
	}
	return b.String()
}

func main() {
	if err := rootCmd.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
