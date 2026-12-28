package main

// Administration on the host, as commands for scripts and as `admin tui` for
// people. Both call the functions in this file, in link.go, npubsedit.go and
// keygen.go.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"dl_conn/internal/config"
	"dl_conn/internal/nostr"

	"github.com/lluz55/dl_framework_nostr/pkg/admintui"
	"github.com/spf13/cobra"
)

var errInitialised = errors.New("o dl_conn já foi iniciado: nada foi alterado")

// --- the state directory ------------------------------------------------------

// movedFrom is the state directory, as given and resolved, once it became the
// working directory. Its parents may be closed to the service's user.
var movedFrom []string

func absPath(p string) string {
	if p == "" {
		return ""
	}
	if a, err := filepath.Abs(p); err == nil {
		return a
	}
	return p
}

// enterStateDir drops root to the owner of dir before anything is written
// there: files written by root would be unreadable to the daemon's user.
func enterStateDir(dir string) error {
	from := []string{absPath(dir)}
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		from = append(from, absPath(real))
	}
	file, services := absPath(configPath), absPath(servicesDirFlag)
	moved, err := admintui.DropToOwner(dir)
	if err != nil {
		return err
	}
	if moved != dir {
		stateDirFlag, movedFrom = moved, from
		configPath, servicesDirFlag = localPath(file), localPath(services)
		// The caller's temporary directory may be closed to the service's user.
		if f, err := os.CreateTemp("", "dl-conn-*"); err != nil {
			_ = os.Unsetenv("TMPDIR")
		} else {
			_ = f.Close()
			_ = os.Remove(f.Name())
		}
	}
	return nil
}

// enterStateDirIfThere is enterStateDir for a directory that may not exist yet.
func enterStateDirIfThere(dir string) error {
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return enterStateDir(dir)
}

// localPath is how to open a path after enterStateDir.
func localPath(path string) string {
	for _, dir := range movedFrom {
		if rel, err := filepath.Rel(dir, path); err == nil && filepath.IsLocal(rel) {
			return rel
		}
	}
	return path
}

// storedPath is how to write a path in a file that the daemon reads.
func storedPath(path string) string {
	if len(movedFrom) > 0 && !filepath.IsAbs(path) {
		return filepath.Join(movedFrom[0], path)
	}
	return absPath(path)
}

// stateDirOf is where the state is, or will be.
func stateDirOf(cfg *config.Config) string {
	if cfg == nil {
		cfg = &config.Config{}
	}
	return resolveStateDir(cfg)
}

// --- configuration and key ----------------------------------------------------

// loadState reads the configuration; nil when there is no file yet.
func loadState() (*config.Config, error) {
	if _, err := os.Stat(configPath); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	cfg, err := config.LoadWithServicesDir(configPath, servicesDirFlag)
	if err != nil {
		return nil, fmt.Errorf("loading config: %w", err)
	}
	return cfg, nil
}

// daemonKey returns the daemon key in hex and the npub, both empty when there
// is no key yet. A key that is there and cannot be read is an error.
func daemonKey(cfg *config.Config) (secretHex, npub string, err error) {
	if cfg == nil {
		return "", "", nil
	}
	nsec, err := loadNsec(cfg)
	if errors.Is(err, config.ErrNoNsec) || errors.Is(err, fs.ErrNotExist) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	pair, err := nostr.DeriveKeyPair(nsec)
	if err != nil {
		return "", "", errors.New("decoding nsec: invalid daemon key")
	}
	return pair.PrivateKeyHex, pair.Npub, nil
}

// --- first use ----------------------------------------------------------------

// firstService is the service that a new configuration starts with.
func firstService(id, target string) config.ServiceConfig {
	return config.ServiceConfig{ID: id, Name: id, Prefix: "/" + id, Target: target, Websocket: true}
}

// writeKey creates the key file, or reuses the one that is there. It reports
// whether it created it.
func writeKey(path string) (nsec string, created bool, err error) {
	pair, err := nostr.GenerateKeyPair()
	if err != nil {
		return "", false, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		raw, err := os.ReadFile(path)
		if err != nil {
			return "", false, fmt.Errorf("reading nsec file: %w", err)
		}
		nsec = strings.TrimSpace(string(raw))
		if _, err := nostr.DecodeNsec(nsec); err != nil {
			return "", false, fmt.Errorf("%s exists and is not a key: left as it is", path)
		}
		return nsec, false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("creating the key file: %w", err)
	}
	_, err = f.WriteString(pair.Nsec + "\n")
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		_ = os.Remove(path)
		return "", false, fmt.Errorf("writing the key file: %w", err)
	}
	return pair.Nsec, true, nil
}

// initDaemon creates what a first run lacks: the configuration, with service,
// and the daemon key. It never replaces either. It returns the key.
func initDaemon(service *config.ServiceConfig) (nsec string, err error) {
	cfg, err := loadState()
	if err != nil {
		return "", err
	}
	if _, npub, err := daemonKey(cfg); err != nil {
		return "", err
	} else if npub != "" {
		return "", errInitialised
	}
	named := "" // the key file that the daemon already looks for
	switch {
	case cfg != nil && cfg.Nostr.NsecFile != "":
		named = cfg.Nostr.NsecFile
	case nsecFile != "":
		named = nsecFile
	}
	keyPath := named
	if keyPath == "" {
		keyPath = filepath.Join(filepath.Dir(configPath), "nsec")
	}
	if cfg == nil {
		if service == nil {
			return "", errors.New("sem configuração: informe o primeiro serviço (--service nome=http://host:porta)")
		}
		if err := service.Validate(); err != nil {
			return "", fmt.Errorf("serviço inválido: %w", err)
		}
		if err := os.MkdirAll(filepath.Dir(configPath), 0o750); err != nil {
			return "", err
		}
	}
	nsec, created, err := writeKey(localPath(keyPath))
	if err != nil {
		return "", err
	}
	switch {
	case cfg == nil:
		err = config.Create(configPath, storedPath(keyPath), *service)
	case named == "":
		if err = config.SetNsecFile(configPath, storedPath(keyPath)); err != nil {
			err = fmt.Errorf("a configuração não aceita a chave (no NixOS, use services.dl-conn.secretFile): %w", err)
		}
	}
	if err != nil {
		if created {
			_ = os.Remove(localPath(keyPath))
		}
		return "", err
	}
	return nsec, nil
}

// --- the running daemon -------------------------------------------------------

// daemonURL is where the daemon answers on this host; offset 1 is its
// diagnostics listener. Tests replace it.
var daemonURL = func(cfg *config.Config, offset int) string {
	host := cfg.Tunnel.ListenAddress
	if ip := net.ParseIP(host); ip == nil || ip.IsUnspecified() || offset != 0 {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(cfg.Tunnel.ListenPort+offset))
}

func daemonGet(ctx context.Context, url string, timeout time.Duration) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status %d", res.StatusCode)
	}
	return io.ReadAll(io.LimitReader(res.Body, 1<<20))
}

func daemonRunning(ctx context.Context, cfg *config.Config) bool {
	_, err := daemonGet(ctx, daemonURL(cfg, 0)+"/_healthz", 2*time.Second)
	return err == nil
}

// diagnostics returns the daemon's own report, as served on loopback.
func diagnostics(ctx context.Context) (string, error) {
	cfg, err := loadState()
	if err != nil {
		return "", err
	}
	if cfg == nil {
		return "", errors.New("sem configuração: use `dl_conn init`")
	}
	b, err := daemonGet(ctx, daemonURL(cfg, 1)+"/debug", 15*time.Second)
	if err != nil {
		return "", errors.New("o diagnóstico não respondeu: o daemon está rodando?")
	}
	return string(b), nil
}

// --- status -------------------------------------------------------------------

func daemonStatus(ctx context.Context, shownConfig, shownState string) (admintui.StatusInfo, error) {
	var info admintui.StatusInfo
	line := func(key, value string) { info.Lines = append(info.Lines, admintui.Line{Key: key, Value: value}) }
	cfg, err := loadState()
	if err != nil {
		return info, err
	}
	line("Configuração", shownConfig)
	line("Pasta de dados", shownState)
	secretHex, npub, err := daemonKey(cfg)
	if err != nil {
		return info, err
	}
	if cfg == nil {
		line("Situação", "sem configuração nem chave: use Iniciar")
		line("Versão", version)
		return info, nil
	}
	server := "parado"
	if daemonRunning(ctx, cfg) {
		server = "rodando em " + cfg.ListenAddr()
	}
	line("Daemon", server)
	if npub == "" {
		line("Chave do daemon", "não criada: use Iniciar")
		line("Versão", version)
		return info, nil
	}
	info.Initialised = true
	line("Chave do daemon", npub)
	address := strings.Join(publicURLs(cfg, currentTunnelURL(cfg)), ", ")
	if address == "" {
		address = "nenhum"
	}
	line("Endereço", address)
	line("Serviços", strconv.Itoa(len(cfg.Services)))
	l, err := openLink(cfg, secretHex, func() []string { return nil })
	if err != nil {
		return info, err
	}
	devices, err := l.Server.Devices()
	if err != nil {
		return info, err
	}
	line("Aparelhos", strconv.Itoa(len(devices)))
	legacy := "desligado"
	if cfg.LegacyEnabled() {
		legacy = "ligado"
	}
	line("Login antigo (npub)", fmt.Sprintf("%s, %d npub(s)", legacy, len(cfg.Nostr.AuthorizedNpubs)))
	line("Versão", version)
	return info, nil
}

// --- commands -----------------------------------------------------------------

// prepare reads what only the caller may read, then leaves root for the owner
// of the state directory, if it is there.
func prepare() (cfg *config.Config, shownConfig, shownState string, err error) {
	cfg, err = loadState()
	if err != nil {
		return nil, "", "", err
	}
	shownConfig, shownState = absPath(configPath), absPath(stateDirOf(cfg))
	// The key file may be readable by root only. A missing one is for init.
	if cfg != nil {
		if nsec, err := loadNsec(cfg); err == nil {
			nsecOverride = nsec
		}
	}
	return cfg, shownConfig, shownState, nil
}

func newInitCmd() *cobra.Command {
	var service string
	cmd := &cobra.Command{
		Use:          "init",
		Short:        "Primeiro uso: cria a configuração e a chave do daemon, sem sobrescrever nada",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var first *config.ServiceConfig
			if service != "" {
				id, target, ok := strings.Cut(service, "=")
				if !ok {
					return errors.New("use --service nome=http://host:porta")
				}
				s := firstService(id, target)
				first = &s
			}
			_, _, dir, err := prepare()
			if err != nil {
				return err
			}
			if err := enterStateDirIfThere(dir); err != nil {
				return err
			}
			nsec, err := initDaemon(first)
			if err != nil {
				return err
			}
			pair, err := nostr.DeriveKeyPair(nsec)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(),
				"dl_conn iniciado, com a chave %s. Conecte um aparelho com `dl_conn pair`.\n", pair.Npub)
			return err
		},
	}
	cmd.Flags().StringVar(&service, "service", "", "primeiro serviço, como nome=http://host:porta")
	return cmd
}

func newStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:          "status",
		Short:        "Estado do daemon, da chave e dos aparelhos",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, shownConfig, dir, err := prepare()
			if err != nil {
				return err
			}
			if err := enterStateDirIfThere(dir); err != nil {
				return err
			}
			info, err := daemonStatus(cmd.Context(), shownConfig, dir)
			if err != nil {
				return err
			}
			for _, l := range info.Lines {
				if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s: %s\n", l.Key, l.Value); err != nil {
					return err
				}
			}
			return nil
		},
	}
}

func newDiagnosticsCmd() *cobra.Command {
	return &cobra.Command{
		Use:          "diagnostics",
		Short:        "Diagnóstico do daemon que está rodando (túnel, relays)",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			report, err := diagnostics(cmd.Context())
			if err != nil {
				return err
			}
			_, err = fmt.Fprint(cmd.OutOrStdout(), report)
			return err
		},
	}
}

func init() {
	rootCmd.AddCommand(newInitCmd(), newStatusCmd(), newDiagnosticsCmd(), newAdminCmd(), newNpubsHelperCmd())
}
