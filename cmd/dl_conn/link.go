package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"dl_conn/internal/auth"
	"dl_conn/internal/config"
	"dl_conn/internal/devicelink"
	"dl_conn/internal/homeswitch"
	"dl_conn/internal/nostr"

	"github.com/lluz55/dl_framework_nostr/pkg/link"
	"github.com/lluz55/dl_framework_nostr/pkg/linkcli"
	"github.com/mdp/qrterminal/v3"
	"github.com/spf13/cobra"
)

// version is set at build time from dl-conn.nix.
var version = "dev"

var stateDirFlag string

func init() {
	rootCmd.PersistentFlags().StringVar(&stateDirFlag, "state-dir", "",
		"directory of the paired devices (default: link.stateDir, $STATE_DIRECTORY, or the config's)")
	rootCmd.AddCommand(newPairCmd(), newDevicesCmd())
}

// loadNsec returns the daemon key from the config or, failing that, the flags.
func loadNsec(cfg *config.Config) (string, error) {
	nsec, err := cfg.GetNsec()
	if err == nil {
		return nsec, nil
	}
	if nsecOverride != "" {
		return nsecOverride, nil
	}
	if nsecFile == "" {
		return "", err
	}
	raw, ferr := os.ReadFile(nsecFile)
	if ferr != nil {
		return "", fmt.Errorf("reading nsec file: %w", ferr)
	}
	nsec = strings.TrimSpace(string(raw))
	// The file buffer holds the key in the clear; nothing reads it again, so
	// zero it before it becomes garbage.
	clear(raw)
	return nsec, nil
}

func resolveStateDir(cfg *config.Config) string {
	// systemd lists several directories separated by colons.
	fromEnv, _, _ := strings.Cut(os.Getenv("STATE_DIRECTORY"), ":")
	for _, dir := range []string{stateDirFlag, cfg.Link.StateDir, fromEnv} {
		if dir != "" {
			return dir
		}
	}
	return filepath.Dir(configPath)
}

// publicURLs lists where the daemon is reached: the operator's URLs, then the
// tunnel's.
func publicURLs(cfg *config.Config, tunnelURL string) []string {
	out := slices.Clone(cfg.Link.URLs)
	if tunnelURL != "" && !slices.Contains(out, tunnelURL) {
		out = append(out, tunnelURL)
	}
	return out
}

func linkOptions(cfg *config.Config, secretHex string, urls func() []string) devicelink.Options {
	o := devicelink.Options{
		StateDir: resolveStateDir(cfg), SecretKey: secretHex, Version: version, URLs: urls,
		TypedCodeRelays: cfg.Link.TypedCodeRelays,
	}
	if cfg.Nostr.RelaysConfigured {
		o.Relays = cfg.Nostr.Relays
	}
	return o
}

// webOrigins are the other sites allowed to call the signed API.
func webOrigins(cfg *config.Config) []string {
	out := slices.Clone(cfg.Link.WebOrigins)
	if cfg.Auth.EmbedOrigin != "" {
		out = append(out, cfg.Auth.EmbedOrigin)
	}
	return out
}

// legacyState follows the npub handshake across reloads and ends what belonged
// to whoever lost access. LEGACY-NPUB
type legacyState struct {
	enabled atomic.Bool

	mu       sync.Mutex
	client   *nostr.Client
	tokens   *auth.TokenManager
	sessions *auth.SessionManager
	switches *homeswitch.Handler
}

func (s *legacyState) set(enabled bool) {
	if enabled {
		log.Println("WARNING: the npub handshake is still on (auth.legacyNpubs); " +
			"pair your devices and turn it off — see docs/migracao-dl-link.md")
	}
	s.enabled.Store(enabled) // LEGACY-NPUB
}

// reload applies the allowlist and the switch of a new configuration.
func (s *legacyState) reload(cfg *config.Config) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	before := s.client.Authorized()
	if err := s.client.SetAuthorized(cfg.Nostr.AuthorizedNpubs); err != nil {
		return err
	}
	s.set(cfg.LegacyEnabled())
	if !s.enabled.Load() {
		s.tokens.RevokeAll()
		s.sessions.RevokeLegacy()
		if s.switches != nil {
			s.switches.RevokeOwner("")
		}
		return nil
	}
	after := s.client.Authorized()
	for _, owner := range before {
		if slices.Contains(after, owner) {
			continue
		}
		s.tokens.RevokeOwner(owner)
		s.sessions.RevokeOwner(owner)
		if s.switches != nil {
			s.switches.RevokeOwner(owner)
		}
	}
	return nil
}

func newPairCmd() *cobra.Command {
	var name string
	var ttl time.Duration
	cmd := &cobra.Command{
		Use:   "pair",
		Short: "Gera um código, um link e um QR para conectar um aparelho",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			args := []string{"pair", "--ttl", ttl.String()}
			if name != "" {
				args = append(args, "--name", name)
			}
			return runLinkCommand(args, cmd.OutOrStdout())
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "nome do aparelho")
	cmd.Flags().DurationVar(&ttl, "ttl", 10*time.Minute, "validade do código (até 24h)")
	return cmd
}

func newDevicesCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "devices list|rename <id> <nome>|revoke <id>",
		Short: "Aparelhos conectados",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runLinkCommand(append([]string{"devices"}, args...), cmd.OutOrStdout())
		},
	}
}

// runLinkCommand runs a pair or devices command on the daemon's state; the
// running daemon follows the state file.
func runLinkCommand(args []string, out io.Writer) error {
	cfg, err := config.LoadWithServicesDir(configPath, servicesDirFlag)
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}
	nsec, err := loadNsec(cfg)
	if err != nil {
		return err
	}
	secretHex, err := nostr.DecodeNsec(nsec)
	if err != nil {
		return errors.New("decoding nsec: invalid daemon key")
	}
	// Files written by root would be unreadable to the daemon's user.
	if err := becomeOwnerOf(resolveStateDir(cfg)); err != nil {
		return err
	}
	urls := publicURLs(cfg, currentTunnelURL(cfg))
	l, err := devicelink.New(linkOptions(cfg, secretHex, func() []string { return urls }))
	if err != nil {
		return err
	}
	return linkcli.Run(args, out, l.Server, l.Nostr, linkcli.Options{Command: "dl_conn", QR: drawQR})
}

// drawQR prints the invite as a QR code, as a web address when it has one so
// that a phone camera opens it.
func drawQR(out io.Writer, content string) {
	if inv, err := link.ParseInvite(content, devicelink.App); err == nil && inv.URL != "" {
		if web, err := inv.EncodeWeb(inv.URL); err == nil {
			content = web
			defer func() { _, _ = fmt.Fprintf(out, "Ou abra no navegador: %s\n", web) }()
		}
	}
	qrterminal.GenerateHalfBlock(content, qrterminal.M, out)
}

// currentTunnelURL asks the running daemon, falling back to the configured URL.
func currentTunnelURL(cfg *config.Config) string {
	host := cfg.Tunnel.ListenAddress
	if ip := net.ParseIP(host); ip == nil || ip.IsUnspecified() {
		host = "127.0.0.1"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	address := "http://" + net.JoinHostPort(host, strconv.Itoa(cfg.Tunnel.ListenPort)) + "/api/host/tunnel-url"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err == nil {
		if res, err := http.DefaultClient.Do(req); err == nil {
			defer func() { _ = res.Body.Close() }()
			var out struct {
				URL string `json:"url"`
			}
			if json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&out) == nil && out.URL != "" {
				return out.URL
			}
		}
	}
	return cfg.Tunnel.PublicURL
}

// becomeOwnerOf drops root to the owner of dir and makes it the working
// directory: under systemd's DynamicUser the parents of the state directory are
// closed to everyone but root.
func becomeOwnerOf(dir string) error {
	if os.Geteuid() != 0 {
		return nil
	}
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("state directory: %w", err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Uid == 0 {
		return nil
	}
	if err := os.Chdir(dir); err != nil {
		return fmt.Errorf("state directory: %w", err)
	}
	stateDirFlag = "."
	if err := syscall.Setgroups(nil); err != nil {
		return fmt.Errorf("dropping privileges: %w", err)
	}
	if err := syscall.Setgid(int(st.Gid)); err != nil {
		return fmt.Errorf("dropping privileges: %w", err)
	}
	if err := syscall.Setuid(int(st.Uid)); err != nil {
		return fmt.Errorf("dropping privileges: %w", err)
	}
	return nil
}
