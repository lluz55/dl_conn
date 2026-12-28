package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"dl_conn/internal/nostr"

	"github.com/lluz55/dl_framework_nostr/pkg/link"
	"github.com/spf13/viper"

	"gopkg.in/yaml.v3"
)

// NostrConfig holds Nostr signaling configuration.
type NostrConfig struct {
	Nsec            string   `mapstructure:"nsec"`
	NsecFile        string   `mapstructure:"nsecFile"`
	Relays          []string `mapstructure:"relays"`
	AuthorizedNpubs []string `mapstructure:"authorizedNpubs"`
	FallbackNip04   bool     `mapstructure:"fallbackNip04"`
	// RelaysConfigured is set by Load when the operator listed relays.
	RelaysConfigured bool `mapstructure:"-"`
}

// TunnelConfig holds Cloudflare Tunnel settings.
type TunnelConfig struct {
	ListenPort int `mapstructure:"listenPort"`
	// ListenAddress is the IP the HTTP server binds. Empty keeps the
	// historical all-interfaces bind (LAN access over plain HTTP). Every
	// front dl_conn supports — cloudflared, Tailscale Funnel — reaches it on
	// 127.0.0.1, so "127.0.0.1" takes the daemon off the LAN entirely.
	ListenAddress     string        `mapstructure:"listenAddress"`
	CloudflaredPath   string        `mapstructure:"cloudflaredPath"`
	AutoStart         bool          `mapstructure:"autoStart"`
	InactivityTimeout time.Duration `mapstructure:"inactivityTimeout"`

	// Mode selects how cloudflared is run. "quick" (the default) asks for an
	// ephemeral *.trycloudflare.com hostname that changes on every restart.
	// "named" runs a pre-provisioned, remotely managed Cloudflare Tunnel
	// whose hostname (PublicURL) never changes; it needs a Cloudflare zone.
	// "external" runs no cloudflared at all: something else (e.g. Tailscale
	// Funnel) publishes PublicURL and forwards it to listenPort, and dl_conn
	// only advertises it. Cf-Connecting-Ip is not trusted in this mode.
	Mode string `mapstructure:"mode"`
	// PublicURL is the fixed https origin a named tunnel is routed to (e.g.
	// "https://dl.example.com"). Required for, and only valid with, "named"
	// and "external".
	PublicURL string `mapstructure:"publicURL"`
	// TokenFile is the path to the named tunnel's connector token. It is
	// handed to cloudflared as --token-file and never read or logged by
	// dl_conn itself. --tunnel-token-file overrides it.
	TokenFile string `mapstructure:"tokenFile"`
}

// ServiceConfig describes a single proxied service.
type ServiceConfig struct {
	ID   string `mapstructure:"id" yaml:"id"`
	Name string `mapstructure:"name" yaml:"name"`
	Icon string `mapstructure:"icon" yaml:"icon"`
	// Description is optional, free-form text shown under the service's name
	// on the dashboard. Purely cosmetic — never used for routing.
	Description string `mapstructure:"description" yaml:"description"`
	Prefix      string `mapstructure:"prefix" yaml:"prefix"`
	Target      string `mapstructure:"target" yaml:"target"`
	StripPrefix bool   `mapstructure:"stripPrefix" yaml:"stripPrefix"`
	Websocket   bool   `mapstructure:"websocket" yaml:"websocket"`
	// Hidden excludes the service from Nostr discovery and health-status
	// reporting while still proxying it. For a backend whose frontend needs
	// extra root-level routes (e.g. Frigate's own "/api"/"/ws", unaware of
	// its "/frigate" mount prefix), those routes point at the same target
	// but aren't a distinct service the user should see or click into.
	Hidden bool `mapstructure:"hidden" yaml:"hidden"`
	// RootPaths lists sub-resource directories this backend serves from its
	// own root but whose frontend asks for at the wrong place once mounted
	// under Prefix. Frigate's i18next config is the known case: its
	// loadPath is "locales/{{lng}}/{{ns}}.json" — document-relative, so the
	// browser resolves it against whatever SPA route is currently in the
	// address bar ("/frigate/settings/cameras" → "/frigate/settings/locales/…").
	// Declaring "/locales/" lets the router recognize such a request
	// wherever it lands and rewrite it back to the backend's root form.
	// Each entry must start and end with "/".
	RootPaths []string `mapstructure:"rootPaths" yaml:"rootPaths"`
	// ForwardedFor controls whether the proxy sends X-Forwarded-For to this
	// backend. Unset means yes, which is what a reverse proxy should do:
	// the header carries the visitor's real IP down the chain (cloudflared
	// → dl_conn → backend). Set it to false for a backend that refuses
	// requests carrying the header unless the proxy is on an allowlist it
	// keeps — Home Assistant answers 400 Bad Request to every request when
	// "use_x_forwarded_for" is on and dl_conn's address isn't in its
	// "trusted_proxies". Suppressing the header is the workaround when the
	// backend's own config is out of reach; the backend then sees every
	// request as coming from dl_conn itself.
	ForwardedFor *bool `mapstructure:"forwardedFor" yaml:"forwardedFor"`
	// OriginHost makes the proxy present this request to the backend as if it
	// had arrived directly at the backend's own address: the Host header is
	// replaced with this authority, and the browser's Origin and
	// Sec-Fetch-Site headers are dropped.
	//
	// This exists for a backend that fences its API on the Host header to
	// defend against DNS rebinding — the DeepSeek Harness (`dsh web`) is the
	// known case: it accepts /api only when Host is loopback (or one of its
	// --trusted-host authorities) and refuses anything whose Origin names a
	// different origin. Behind this proxy the browser sends the public tunnel
	// hostname in both, so every API call and the WebSocket upgrade get 403
	// while the HTML itself loads fine.
	//
	// Naming the backend's own authority here satisfies that fence without
	// pinning the tunnel hostname anywhere, which is what makes it work with
	// the ephemeral trycloudflare.com URLs that change on every restart.
	// Dropping Origin is safe for the same reason the backend accepts its
	// absence: a cross-site request from a malicious page still fails, because
	// reaching this proxy at all requires the dl_conn session cookie, which is
	// SameSite and never attached to such a request.
	//
	// Use "host:port" (or bare "host"); the value must match what the backend
	// considers its own authority. Empty means pass the browser's Host through
	// unchanged, which is the correct default for every ordinary backend.
	OriginHost string `mapstructure:"originHost" yaml:"originHost"`
	// LaunchTokenFile enables an authenticated, server-side browser-session
	// bootstrap for services such as dsh. The file contains the local launch
	// URL printed by the service (including its token). dl_conn reads and
	// redeems it only after its own Zero-Trust session has been validated, so
	// the token never crosses the public tunnel.
	LaunchTokenFile string `mapstructure:"launchTokenFile" yaml:"launchTokenFile"`
	// ForwardAuthorization passes the caller's Authorization header through to
	// this backend instead of stripping it.
	//
	// Stripping is the default because "Authorization: Bearer <sessionID>" is
	// a credential dl_conn itself issued (see auth.SessionManager.GetSessionID):
	// forwarding it verbatim hands a live, tunnel-wide session to whatever
	// process is behind the prefix, which can then replay it against dl_conn's
	// own protected routes. Only a backend that is *supposed* to receive a
	// caller-supplied credential — one behind its own HTTP Basic auth, say —
	// has any business seeing it, and the operator opting in is stating that
	// the backend is trusted with it.
	ForwardAuthorization bool `mapstructure:"forwardAuthorization" yaml:"forwardAuthorization"`
}

// SendsForwardedFor reports whether X-Forwarded-For should be passed to this
// service. Absent configuration means yes.
func (s *ServiceConfig) SendsForwardedFor() bool {
	return s.ForwardedFor == nil || *s.ForwardedFor
}

// UnmarshalYAML implements custom unmarshaling for ServiceConfig to tolerate
// camelCase, snake_case, and all-lowercase variants for YAML keys in drop-ins.
func (s *ServiceConfig) UnmarshalYAML(value *yaml.Node) error {
	type plain ServiceConfig
	if err := value.Decode((*plain)(s)); err != nil {
		return err
	}

	if value.Kind == yaml.MappingNode {
		for i := 0; i < len(value.Content); i += 2 {
			key := strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(value.Content[i].Value, "_", ""), "-", ""))
			val := value.Content[i+1]
			switch key {
			case "stripprefix":
				_ = val.Decode(&s.StripPrefix)
			case "originhost":
				_ = val.Decode(&s.OriginHost)
			case "launchtokenfile":
				_ = val.Decode(&s.LaunchTokenFile)
			case "forwardauthorization":
				_ = val.Decode(&s.ForwardAuthorization)
			case "rootpaths":
				_ = val.Decode(&s.RootPaths)
			case "forwardedfor":
				_ = val.Decode(&s.ForwardedFor)
			case "websocket":
				_ = val.Decode(&s.Websocket)
			case "hidden":
				_ = val.Decode(&s.Hidden)
			case "id":
				_ = val.Decode(&s.ID)
			case "name":
				_ = val.Decode(&s.Name)
			case "icon":
				_ = val.Decode(&s.Icon)
			case "description":
				_ = val.Decode(&s.Description)
			case "prefix":
				_ = val.Decode(&s.Prefix)
			case "target":
				_ = val.Decode(&s.Target)
			}
		}
	}
	return nil
}

// DynamicPortsConfig controls the authenticated /local/<port>/ proxy.
// Ports below 1024, the daemon's own listeners, and SSH are always denied;
// DeniedPorts lets operators add host-specific sensitive ports.
type DynamicPortsConfig struct {
	DeniedPorts []int `mapstructure:"deniedPorts"`
}

// AuthConfig holds token and session TTLs and the edge-hardening knobs that
// bound what an unauthenticated caller can do to the daemon.
type AuthConfig struct {
	TokenTTL   time.Duration `mapstructure:"tokenTTL"`
	SessionTTL time.Duration `mapstructure:"sessionTTL"`
	// RateLimitPerSec and RateLimitBurst bound how fast a single client
	// address may hit /auth. Redeeming a token mints a session and mutates
	// the in-memory session map; without a ceiling, anyone who can reach the
	// tunnel can turn the endpoint into a token-guessing oracle (or simply
	// churn sessions) as fast as the network allows. Zero means default.
	RateLimitPerSec float64 `mapstructure:"rateLimitPerSec"`
	RateLimitBurst  int     `mapstructure:"rateLimitBurst"`
	// LogIPs controls how client addresses are written to the daemon log.
	// nil (absent) means log them anonymized — IPv4 truncated to its network
	// and IPv6 to its /48 — which keeps the log useful for correlating a
	// session's own requests while dropping the personally identifying tail
	// that log shipping (journalctl → Loki/Sentry) would otherwise fan out.
	// Explicit false writes "[redacted]" instead; true also anonymizes, it
	// simply states the intent. See auth.Anonymize.
	LogIPs *bool `mapstructure:"logIPs"`
	// PartitionedCookies adds the CHIPS "Partitioned" attribute to the
	// cookies dl_conn issues, so they are keyed by the top-level site
	// embedding the tunnel in an iframe rather than by the shared public
	// suffix of trycloudflare.com. This matters because every ephemeral
	// tunnel lives under the same registrable domain: an unpartitioned
	// cookie set by one tunnel is offered to every other tunnel a user
	// visits. Browsers ignore the attribute when they don't implement it, so
	// it is safe to set unconditionally — but it is opt-in here to keep
	// older clients (which never send it back) on the plain path until
	// CHIPS support is worth relying on.
	PartitionedCookies bool `mapstructure:"partitionedCookies"`
	// EmbedOrigin is the one origin (e.g. "https://lluz55.github.io") allowed
	// to show proxied services inside an <iframe>. Empty (the default) keeps
	// embedding off. When set, a token redeemed from a frame on that origin
	// issues a separate SameSite=None; Partitioned session cookie, every
	// proxied response carries frame-ancestors for 'self' and this origin,
	// and framed HTML pages get the frame bridge injected so the embedding
	// page can follow the app's route. See docs/okf/concepts/security.md.
	EmbedOrigin string `mapstructure:"embedOrigin"`
	// StepUpProtected lists the endpoints that additionally require a
	// step-up proof. Empty (the default) keeps every route protected by the
	// session alone, which is today's behavior.
	StepUpProtected []string `mapstructure:"stepUpProtected"`
	// SessionMaxAge is the absolute lifetime of a browser session; it can
	// only be lowered from the 24 h default. SessionTTL is its idle limit.
	SessionMaxAge time.Duration `mapstructure:"sessionMaxAge"`
	// LegacyNpubs keeps the npub allowlist, the kind 4 handshake and its
	// one-time tokens working. Absent means on while authorizedNpubs is not
	// empty. LEGACY-NPUB
	LegacyNpubs *bool `mapstructure:"legacyNpubs"`
}

// LogsIPs reports whether client addresses are anonymized in the daemon log.
// Absent configuration means anonymized, not plaintext.
func (a *AuthConfig) LogsIPs() bool {
	return a.LogIPs == nil || *a.LogIPs
}

// RequiresStepUp reports whether path is in the step-up-protected set. The
// match is exact: the list names concrete daemon routes, and a prefix rule
// would silently protect more than the operator wrote.
func (a *AuthConfig) RequiresStepUp(path string) bool {
	for _, p := range a.StepUpProtected {
		if p == path {
			return true
		}
	}
	return false
}

// LegacyEnabled reports whether the npub handshake and its tokens work.
// LEGACY-NPUB
func (c *Config) LegacyEnabled() bool {
	if c.Auth.LegacyNpubs != nil {
		return *c.Auth.LegacyNpubs
	}
	return len(c.Nostr.AuthorizedNpubs) > 0
}

// LinkConfig configures device pairing (dl-link).
type LinkConfig struct {
	// StateDir holds link.json (devices, codes, sessions). Empty means
	// $STATE_DIRECTORY, else the directory of the config file.
	StateDir string `mapstructure:"stateDir"`
	// URLs are further public base URLs of the daemon, besides the tunnel.
	URLs []string `mapstructure:"urls"`
	// WebOrigins are origins allowed to call the signed API from another
	// site, such as the GitHub Pages copy of the page.
	WebOrigins []string `mapstructure:"webOrigins"`
	// TypedCodeRelays replaces the relays where the invite of a typed code
	// is published (default: the configured and the default relays).
	TypedCodeRelays []string `mapstructure:"typedCodeRelays"`
}

// TelemetryConfig holds host telemetry collection settings.
type TelemetryConfig struct {
	Enabled         bool `mapstructure:"enabled"`
	IntervalSeconds int  `mapstructure:"intervalSeconds"`
	RetentionDays   int  `mapstructure:"retentionDays"`
	ExposeViaNostr  bool `mapstructure:"exposeViaNostr"`
}

// PrometheusConfig controls the optional local Prometheus scrape endpoint.
type PrometheusConfig struct {
	Enabled       bool   `mapstructure:"enabled"`
	ListenAddress string `mapstructure:"listenAddress"`
	Port          int    `mapstructure:"port"`
}

// HomeSwitchesConfig enables the dashboard's switches card, backed by
// zigbee2mqtt. An empty URL keeps the feature off.
type HomeSwitchesConfig struct {
	// URL is zigbee2mqtt's WebSocket API, e.g. "ws://10.1.1.8:8080/api"
	// (append "?token=…" when its frontend has an auth_token).
	URL     string             `mapstructure:"url"`
	Devices []HomeSwitchDevice `mapstructure:"devices"`
}

// HomeSwitchDevice customizes one device; devices not listed are shown with a
// name derived from their friendly name.
type HomeSwitchDevice struct {
	// Device is the zigbee2mqtt friendly name.
	Device string `mapstructure:"device"`
	// Endpoint picks one gang of a multi-gang switch ("l1"). Empty means all.
	Endpoint string `mapstructure:"endpoint"`
	Name     string `mapstructure:"name"`
	Hidden   bool   `mapstructure:"hidden"`
	// ConfirmOff makes turning it off require an explicit confirmation, for
	// something that must not go dark by accident (e.g. this host's own plug).
	ConfirmOff bool `mapstructure:"confirmOff"`
}

func (h HomeSwitchesConfig) validate() error {
	if h.URL == "" {
		return nil
	}
	u, err := url.Parse(h.URL)
	if err != nil || (u.Scheme != "ws" && u.Scheme != "wss") || u.Host == "" {
		// The value is not echoed: it may carry a token.
		return errors.New("homeSwitches.url must be a ws:// or wss:// URL, e.g. ws://10.1.1.8:8080/api")
	}
	for i, d := range h.Devices {
		if d.Device == "" {
			return fmt.Errorf("homeSwitches.devices[%d]: device is required", i)
		}
	}
	return nil
}

// Config is the top-level configuration.
type Config struct {
	Nostr        NostrConfig        `mapstructure:"nostr"`
	Tunnel       TunnelConfig       `mapstructure:"tunnel"`
	Services     []ServiceConfig    `mapstructure:"services"`
	ServicesDir  string             `mapstructure:"servicesDir"`
	DynamicPorts DynamicPortsConfig `mapstructure:"dynamicPorts"`
	Auth         AuthConfig         `mapstructure:"auth"`
	Telemetry    TelemetryConfig    `mapstructure:"telemetry"`
	Prometheus   PrometheusConfig   `mapstructure:"prometheus"`
	HomeSwitches HomeSwitchesConfig `mapstructure:"homeSwitches"`
	Link         LinkConfig         `mapstructure:"link"`
}

// DefaultRelays are the relays used when none are configured: the dl-link
// default list.
var DefaultRelays = link.DefaultRelays()

// Load reads configuration from a YAML file and/or environment variables,
// merges drop-in services from services.d if present, validates it, and returns
// a populated Config.
func Load(configPath string) (*Config, error) {
	return LoadWithServicesDir(configPath, "")
}

// LoadWithServicesDir reads configuration, optionally overriding or scanning
// the drop-in services directory, merges services, validates, and returns Config.
func LoadWithServicesDir(configPath, servicesDirOverride string) (*Config, error) {
	v := viper.New()

	v.SetEnvPrefix("DL_CONN")
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	// Unmarshal only sees an unset key when it is bound.
	_ = v.BindEnv("auth.legacyNpubs") // LEGACY-NPUB
	v.AutomaticEnv()

	if configPath != "" {
		if _, err := os.Stat(configPath); err != nil {
			return nil, fmt.Errorf("config file not found: %w", err)
		}
		v.SetConfigFile(configPath)
		v.SetConfigType("yaml")
		if err := v.ReadInConfig(); err != nil {
			return nil, fmt.Errorf("reading config: %w", err)
		}
	}

	// defaults
	v.SetDefault("tunnel.listenPort", 9099)
	v.SetDefault("tunnel.cloudflaredPath", "cloudflared")
	v.SetDefault("tunnel.autoStart", true)
	v.SetDefault("tunnel.inactivityTimeout", "10m")
	v.SetDefault("tunnel.mode", TunnelModeQuick)
	v.SetDefault("dynamicPorts.deniedPorts", []int{22})
	v.SetDefault("auth.tokenTTL", "120s")
	v.SetDefault("auth.sessionTTL", "4h")
	v.SetDefault("auth.rateLimitPerSec", 10.0)
	v.SetDefault("auth.rateLimitBurst", 20)
	v.SetDefault("auth.partitionedCookies", false)
	v.SetDefault("auth.embedOrigin", "")
	v.SetDefault("telemetry.enabled", true)
	v.SetDefault("telemetry.intervalSeconds", 10)
	v.SetDefault("telemetry.retentionDays", 7)
	v.SetDefault("telemetry.exposeViaNostr", false)
	v.SetDefault("prometheus.enabled", false)
	v.SetDefault("prometheus.listenAddress", "127.0.0.1")
	v.SetDefault("prometheus.port", 9102)

	var cfg Config
	if err := v.Unmarshal(&cfg); err != nil {
		return nil, fmt.Errorf("decoding config: %w", err)
	}

	cfg.Nostr.RelaysConfigured = len(cfg.Nostr.Relays) > 0
	if len(cfg.Nostr.Relays) == 0 {
		cfg.Nostr.Relays = make([]string, len(DefaultRelays))
		copy(cfg.Nostr.Relays, DefaultRelays)
	}

	// re-parse duration from env strings that viper stores as string for time.Duration
	if err := parseDurations(&cfg); err != nil {
		return nil, err
	}

	// Load and merge drop-in services if directory exists
	effectiveServicesDir := ResolveServicesDir(configPath, cfg.ServicesDir, servicesDirOverride)
	if effectiveServicesDir != "" {
		dropIns, err := LoadServicesDir(effectiveServicesDir)
		if err != nil {
			return nil, err
		}
		merged, err := MergeServices(cfg.Services, dropIns)
		if err != nil {
			return nil, err
		}
		cfg.Services = merged
		cfg.ServicesDir = effectiveServicesDir
	}

	if err := cfg.Validate(); err != nil {
		return nil, err
	}

	return &cfg, nil
}

func parseDurations(cfg *Config) error {
	// viper may store durations as raw strings; re-parse if needed
	if cfg.Tunnel.InactivityTimeout == 0 {
		cfg.Tunnel.InactivityTimeout = 10 * time.Minute
	}
	if cfg.Auth.TokenTTL == 0 {
		cfg.Auth.TokenTTL = 120 * time.Second
	}
	if cfg.Auth.SessionTTL == 0 {
		cfg.Auth.SessionTTL = 4 * time.Hour
	}
	if cfg.Auth.RateLimitPerSec <= 0 {
		cfg.Auth.RateLimitPerSec = 10
	}
	if cfg.Auth.RateLimitBurst <= 0 {
		cfg.Auth.RateLimitBurst = 20
	}
	if cfg.Telemetry.IntervalSeconds == 0 {
		cfg.Telemetry.IntervalSeconds = 10
	}
	if cfg.Telemetry.RetentionDays == 0 {
		cfg.Telemetry.RetentionDays = 7
	}
	if cfg.Prometheus.ListenAddress == "" {
		cfg.Prometheus.ListenAddress = "127.0.0.1"
	}
	if cfg.Prometheus.Port == 0 {
		cfg.Prometheus.Port = 9102
	}
	return nil
}

// Validate enforces business rules on the configuration.
func (c *Config) Validate() error {
	if c.Tunnel.ListenPort < 1 || c.Tunnel.ListenPort > 65535 {
		return errors.New("tunnel.listenPort must be between 1 and 65535")
	}
	if a := c.Tunnel.ListenAddress; a != "" && net.ParseIP(a) == nil {
		return fmt.Errorf("tunnel.listenAddress must be an IP address (e.g. 127.0.0.1): %q", a)
	}
	if err := c.Prometheus.Validate(); err != nil {
		return err
	}
	if err := c.Tunnel.validate(); err != nil {
		return err
	}
	if err := c.HomeSwitches.validate(); err != nil {
		return err
	}

	for _, port := range c.DynamicPorts.DeniedPorts {
		if port < 1 || port > 65535 {
			return fmt.Errorf("dynamicPorts.deniedPorts contains invalid port: %d", port)
		}
	}

	for _, n := range c.Nostr.AuthorizedNpubs {
		if strings.TrimSpace(n) == "" {
			return errors.New("authorized_npubs contains an empty entry")
		}
	}

	if len(c.Nostr.Relays) == 0 {
		return errors.New("at least one nostr relay URL must be configured")
	}
	for _, r := range c.Nostr.Relays {
		u, err := url.Parse(r)
		if err != nil || u.Scheme == "" || u.Host == "" {
			return fmt.Errorf("invalid relay URL: %s", r)
		}
	}

	if c.Auth.EmbedOrigin != "" && !isHTTPSOrigin(c.Auth.EmbedOrigin) {
		return fmt.Errorf("auth.embedOrigin must be an https origin with no path, e.g. https://user.github.io: %q", c.Auth.EmbedOrigin)
	}

	for _, s := range c.Services {
		if err := s.Validate(); err != nil {
			return fmt.Errorf("service %q: %w", s.ID, err)
		}
	}
	if len(c.Services) == 0 {
		return errors.New("at least one service must be configured")
	}

	return nil
}

// isHTTPSOrigin reports whether s is exactly a serialized https origin —
// scheme and host, nothing after. The value is compared byte for byte with
// the browser's Origin header, which never carries a path or a trailing slash,
// so anything else would silently never match.
func isHTTPSOrigin(s string) bool {
	u, err := url.Parse(s)
	if err != nil {
		return false
	}
	return u.Scheme == "https" && u.Host != "" && u.User == nil &&
		u.Path == "" && u.RawQuery == "" && u.Fragment == "" && !u.ForceQuery
}

// Validate enforces business rules on the Prometheus listener. The endpoint is
// intentionally local-only: cloudflared reaches the main daemon listener over
// loopback, so metrics must live on their own loopback socket rather than rely
// on per-request RemoteAddr checks.
func (p PrometheusConfig) Validate() error {
	port := p.Port
	if port == 0 {
		port = 9102
	}
	if port < 1 || port > 65535 {
		return errors.New("prometheus.port must be between 1 and 65535")
	}
	addr := p.ListenAddress
	if addr == "" {
		addr = "127.0.0.1"
	}
	if !isLoopbackAddress(addr) {
		return fmt.Errorf("prometheus.listenAddress must be a loopback address, got %q", addr)
	}
	return nil
}

func isLoopbackAddress(addr string) bool {
	if strings.EqualFold(addr, "localhost") {
		return true
	}
	ip := net.ParseIP(addr)
	return ip != nil && ip.IsLoopback()
}

// reservedRoutePrefixes lists the mux patterns cmd/dl_conn/main.go registers
// unconditionally ("/auth", "/auth/logout", "/local/") before any configured
// service prefix. A configured service claiming one of these — including via
// a merged export fragment from the frontend's custom-services feature —
// would collide on http.ServeMux registration and panic the daemon at
// startup, so it is rejected here as a config error instead.
var reservedRoutePrefixes = []string{"/auth", "/local"}

func (s *ServiceConfig) Validate() error {
	if s.ID == "" {
		return errors.New("id is required")
	}
	if s.Target == "" {
		return errors.New("target is required")
	}
	u, err := url.Parse(s.Target)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("invalid target URL: %s", s.Target)
	}
	if !strings.HasPrefix(s.Prefix, "/") {
		return fmt.Errorf("prefix must start with /: %s", s.Prefix)
	}
	for _, reserved := range reservedRoutePrefixes {
		if s.Prefix == reserved || strings.HasPrefix(s.Prefix, reserved+"/") {
			return fmt.Errorf("prefix %q collides with the daemon's reserved %q route", s.Prefix, reserved)
		}
	}
	for _, rp := range s.RootPaths {
		if !strings.HasPrefix(rp, "/") || !strings.HasSuffix(rp, "/") || rp == "/" {
			return fmt.Errorf("rootPath must be a directory path like /locales/: %s", rp)
		}
	}
	if s.OriginHost != "" {
		// A bare authority only: anything carrying a scheme or a path would
		// silently produce a Host header the backend never matches, which
		// surfaces later as an opaque 403 instead of a config error here.
		if strings.Contains(s.OriginHost, "/") || strings.Contains(s.OriginHost, " ") {
			return fmt.Errorf("originHost must be a bare host[:port] authority, not a URL: %s", s.OriginHost)
		}
	}
	if s.LaunchTokenFile != "" && !filepath.IsAbs(s.LaunchTokenFile) {
		return fmt.Errorf("launchTokenFile must be an absolute path: %s", s.LaunchTokenFile)
	}
	return nil
}

// ErrNoNsec is returned when neither nsec nor nsecFile is set.
var ErrNoNsec = errors.New("no nsec configured")

// GetNsec resolves the Nostr private key from nsec or nsecFile.
func (c *Config) GetNsec() (string, error) {
	if c.Nostr.Nsec != "" {
		return c.Nostr.Nsec, nil
	}
	if c.Nostr.NsecFile != "" {
		b, err := os.ReadFile(c.Nostr.NsecFile)
		if err != nil {
			return "", fmt.Errorf("reading nsec file: %w", err)
		}
		return strings.TrimSpace(string(b)), nil
	}
	return "", ErrNoNsec
}

// PortString returns the listen port as a string for net.Listen.
func (c *Config) PortString() string {
	return strconv.Itoa(c.Tunnel.ListenPort)
}

// ListenAddr is the address the HTTP server binds: tunnel.listenAddress (all
// interfaces when empty) and tunnel.listenPort.
func (c *Config) ListenAddr() string {
	return net.JoinHostPort(c.Tunnel.ListenAddress, c.PortString())
}

// AddAuthorizedNpub appends a new npub to the authorizedNpubs list in the
// YAML config at path. It validates the npub (must be a valid bech32 npub
// decodable by DecodeNpub), normalises case via the decoder, and is
// idempotent: if the npub is already present it returns (false, nil).
//
// The file is edited in-place preserving comments and ordering using
// yaml.v3 Node APIs, then written atomically (temp → fsync → rename).
// Before the rename the result is re-parsed and validated; on failure the
// original file is untouched.
func AddAuthorizedNpub(path, npub string) (bool, error) {
	// Validate + normalise the npub.
	hexPub, err := nostr.DecodeNpub(npub)
	if err != nil {
		return false, fmt.Errorf("invalid npub %q: %w", npub, err)
	}
	normalisedNpub, err := nostr.NpubFromHex(hexPub)
	if err != nil {
		return false, fmt.Errorf("encoding npub: %w", err)
	}

	// Read + parse the YAML as a Node tree.
	unlock, err := lockEdits(path)
	if err != nil {
		return false, err
	}
	defer unlock()
	data, err := os.ReadFile(path)
	if err != nil {
		return false, fmt.Errorf("reading config: %w", err)
	}

	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return false, fmt.Errorf("parsing config: %w", err)
	}

	// Navigate: doc → first mapping → key "nostr" → mapping → key "authorizedNpubs" → sequence.
	root := doc.Content[0] // first (and only) document node
	nozKey, nostrNode := findMapKey(root, "nostr")
	if nozKey == nil {
		return false, fmt.Errorf("config has no 'nostr' key")
	}
	npubKey, listNode := findMapKey(nostrNode, "authorizedNpubs")
	if npubKey == nil {
		return false, fmt.Errorf("config has no 'nostr.authorizedNpubs' key")
	}

	// Check for duplicates (compare hex, not bech32, so case-insensitive).
	for _, item := range listNode.Content {
		existing := strings.TrimSpace(item.Value)
		if existing == "" {
			continue
		}
		existingHex, err := nostr.DecodeNpub(existing)
		if err != nil {
			continue // skip malformed entries
		}
		if existingHex == hexPub {
			return false, nil // already present
		}
	}

	// Append the new npub.
	listNode.Content = append(listNode.Content, &yaml.Node{
		Kind:  yaml.ScalarNode,
		Tag:   "!!str",
		Value: normalisedNpub,
	})

	// Marshal back to bytes.
	newData, err := yaml.Marshal(&doc)
	if err != nil {
		return false, fmt.Errorf("marshalling config: %w", err)
	}

	// Validate the result before writing.
	if err := validateConfigBytes(newData); err != nil {
		return false, fmt.Errorf("resulting config is invalid, aborting: %w", err)
	}

	// Atomic write: temp file in same dir → fsync → rename.
	if err := atomicWrite(path, newData); err != nil {
		return false, err
	}

	return true, nil
}

// findMapKey searches a YAML mapping node for a key with the given name and
// returns both the key node and the value node. Returns (nil, nil) if not found.
func findMapKey(mapping *yaml.Node, key string) (*yaml.Node, *yaml.Node) {
	if mapping.Kind != yaml.MappingNode {
		return nil, nil
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			return mapping.Content[i], mapping.Content[i+1]
		}
	}
	return nil, nil
}

// validateConfigBytes parses the YAML bytes via viper+Config.Validate to
// catch structural errors before overwriting the file.
func validateConfigBytes(data []byte) error {
	tmpFile, err := os.CreateTemp("", "dl-conn-validate-*.yaml")
	if err != nil {
		return err
	}
	tmpPath := tmpFile.Name()
	defer func() { _ = os.Remove(tmpPath) }()

	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		return err
	}
	if err := tmpFile.Close(); err != nil {
		return err
	}

	_, err = Load(tmpPath)
	return err
}

// atomicWrite writes data to path atomically via temp+fsync+rename, preserving
// the original file's permissions.
func atomicWrite(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmpFile, err := os.CreateTemp(dir, ".dl-conn-*.yaml.tmp")
	if err != nil {
		return fmt.Errorf("creating temp file: %w", err)
	}
	tmpPath := tmpFile.Name()

	// Preserve original permissions.
	if info, err := os.Stat(path); err == nil {
		_ = tmpFile.Chmod(info.Mode())
		keepOwner(tmpFile, info)
	}

	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("writing temp file: %w", err)
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("fsync temp file: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("closing temp file: %w", err)
	}

	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("renaming temp file: %w", err)
	}
	return nil
}

// Tunnel modes accepted in tunnel.mode.
const (
	TunnelModeQuick    = "quick"
	TunnelModeNamed    = "named"
	TunnelModeExternal = "external"
)

// IsNamed reports whether the tunnel runs as a named Cloudflare Tunnel.
func (t TunnelConfig) IsNamed() bool { return t.Mode == TunnelModeNamed }

// IsExternal reports whether the public URL is served by something other than
// cloudflared (dl_conn starts no tunnel process).
func (t TunnelConfig) IsExternal() bool { return t.Mode == TunnelModeExternal }

// BehindCloudflare reports whether every request reaches dl_conn through
// Cloudflare's edge, the only case where Cf-Connecting-Ip can be trusted.
func (t TunnelConfig) BehindCloudflare() bool { return !t.IsExternal() }

// validate checks the mode-specific fields. The token file is deliberately not
// required here: it may come from --tunnel-token-file instead, so the caller
// checks it once flags are merged (see RequireTokenFile).
func (t TunnelConfig) validate() error {
	switch t.Mode {
	case "", TunnelModeQuick:
		if t.PublicURL != "" || t.TokenFile != "" {
			return errors.New("tunnel.publicURL and tunnel.tokenFile are only valid with tunnel.mode: named or external")
		}
	case TunnelModeNamed:
		if !isHTTPSOrigin(t.PublicURL) {
			return fmt.Errorf("tunnel.publicURL must be an https origin with no path, e.g. https://dl.example.com: %q", t.PublicURL)
		}
	case TunnelModeExternal:
		if !isHTTPSOrigin(t.PublicURL) {
			return fmt.Errorf("tunnel.publicURL must be an https origin with no path, e.g. https://host.tailnet.ts.net: %q", t.PublicURL)
		}
		if t.TokenFile != "" {
			return errors.New("tunnel.tokenFile is only valid with tunnel.mode: named")
		}
	default:
		return fmt.Errorf("tunnel.mode must be %q, %q or %q: %q", TunnelModeQuick, TunnelModeNamed, TunnelModeExternal, t.Mode)
	}
	return nil
}

// RequireTokenFile fails when a named tunnel has no connector token to run
// with. Call it after command-line overrides have been applied.
func (t TunnelConfig) RequireTokenFile() error {
	if t.IsNamed() && strings.TrimSpace(t.TokenFile) == "" {
		return errors.New("tunnel.mode named needs a connector token: set tunnel.tokenFile or pass --tunnel-token-file")
	}
	return nil
}

// RemoveAuthorizedNpub deletes npub from nostr.authorizedNpubs, atomically and
// keeping comments. It reports whether it was there. LEGACY-NPUB
func RemoveAuthorizedNpub(path, npub string) (bool, error) {
	hexPub, err := nostr.DecodeNpub(npub)
	if err != nil {
		return false, fmt.Errorf("invalid npub: %w", err)
	}
	unlock, err := lockEdits(path)
	if err != nil {
		return false, err
	}
	defer unlock()
	data, err := os.ReadFile(path)
	if err != nil {
		return false, fmt.Errorf("reading config: %w", err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return false, fmt.Errorf("parsing config: %w", err)
	}
	if len(doc.Content) == 0 {
		return false, errors.New("config is empty")
	}
	_, nostrNode := findMapKey(doc.Content[0], "nostr")
	if nostrNode == nil {
		return false, errors.New("config has no 'nostr' key")
	}
	_, list := findMapKey(nostrNode, "authorizedNpubs")
	if list == nil {
		return false, nil
	}
	kept := list.Content[:0:0]
	for _, item := range list.Content {
		if h, err := nostr.DecodeNpub(strings.TrimSpace(item.Value)); err != nil || h != hexPub {
			kept = append(kept, item)
		}
	}
	if len(kept) == len(list.Content) {
		return false, nil
	}
	list.Content = kept
	out, err := yaml.Marshal(&doc)
	if err != nil {
		return false, fmt.Errorf("marshalling config: %w", err)
	}
	return true, replaceConfig(path, out)
}

// replaceConfig validates data as a whole configuration and writes it.
func replaceConfig(path string, data []byte) error {
	if err := validateConfigBytes(data); err != nil {
		return fmt.Errorf("resulting config is invalid, aborting: %w", err)
	}
	return atomicWrite(path, data)
}
