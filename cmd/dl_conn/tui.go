package main

// `admin tui`: the same operations as the commands, on a screen. The engine is
// pkg/admintui of the dl-link library; this file declares what dl_conn has.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"dl_conn/internal/config"
	"dl_conn/internal/devicelink"
	"dl_conn/internal/nostr"

	"github.com/lluz55/dl_framework_nostr/pkg/admintui"
	"github.com/spf13/cobra"
)

const noteStopped = "O daemon não está rodando: o aparelho só conecta com ele ligado."

func newAdminCmd() *cobra.Command {
	admin := &cobra.Command{Use: "admin", Short: "Administração do daemon"}
	admin.AddCommand(&cobra.Command{
		Use:          "tui",
		Short:        "Administração numa tela do terminal",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return adminTUI(cmd.Context())
		},
	})
	return admin
}

// session is what one run of the screen holds.
type session struct {
	// shownConfig and shownState are the paths to show; after enterStateDir
	// the ones in use are relative.
	shownConfig, shownState string
	texts                   *admintui.Texts
	npubs                   npubEditor

	mu   sync.Mutex
	link *devicelink.Link
}

// newSession reads what only the caller may read. It does not drop root.
func newSession() (*session, error) {
	_, shownConfig, shownState, err := prepare()
	if err != nil {
		return nil, err
	}
	return &session{texts: admintui.Portuguese(), npubs: localNpubs{},
		shownConfig: shownConfig, shownState: shownState}, nil
}

func adminTUI(ctx context.Context) error {
	s, err := newSession()
	if err != nil {
		return err
	}
	if os.Geteuid() == 0 {
		editor, stop, err := startNpubsHelper()
		if err != nil {
			return err
		}
		defer stop()
		s.npubs = editor
	}
	// Root goes on as the owner of the data, so that it writes nothing the
	// daemon cannot read. Without root a directory that does not exist yet is
	// fine: Iniciar creates it.
	if err := enterStateDir(s.shownState); err != nil {
		return fmt.Errorf("%w (a pasta de dados precisa existir, com o dono do serviço)", err)
	}
	defer s.wait()
	if ctx == nil {
		ctx = context.Background()
	}
	return admintui.Run(ctx, s.app())
}

// wait lets what is being published go out.
func (s *session) wait() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.link != nil {
		s.link.Nostr.Wait()
	}
}

// devices opens the paired devices once. It never creates the key.
func (s *session) devices() (*devicelink.Link, *config.Config, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg, err := loadState()
	if err != nil {
		return nil, nil, err
	}
	if s.link == nil {
		secretHex, _, err := daemonKey(cfg)
		if err != nil {
			return nil, nil, err
		}
		if secretHex == "" {
			return nil, nil, errors.New("o dl_conn ainda não foi iniciado")
		}
		// Asked at each invite: the tunnel's address changes.
		s.link, err = openLink(cfg, secretHex, func() []string { return publicURLs(cfg, currentTunnelURL(cfg)) })
		if err != nil {
			return nil, nil, err
		}
	}
	return s.link, cfg, nil
}

// webPanel makes the invite of a panel open the page in a phone's camera, as
// the QR of `pair` does.
func webPanel(p *admintui.Panel, notes []string) *admintui.Panel {
	if web, ok := webInvite(p.Link); ok {
		p.QR = web
		p.Notes = append(p.Notes, "Ou abra no navegador: "+web)
	}
	p.Notes = append(p.Notes, notes...)
	if p.Invite != nil && p.Invite.Renew != nil {
		renew := p.Invite.Renew
		p.Invite.Renew = func(ctx context.Context) (*admintui.Panel, error) {
			next, err := renew(ctx)
			if err != nil {
				return nil, err
			}
			return webPanel(next, notes), nil
		}
	}
	return p
}

func (s *session) source() (admintui.DeviceSource, error) {
	l, cfg, err := s.devices()
	if err != nil {
		return admintui.DeviceSource{}, err
	}
	source := admintui.LinkSource(l.Server, l.Nostr, s.texts)
	pair := source.Pair
	source.Pair = func(ctx context.Context, r admintui.PairRequest) (*admintui.Panel, error) {
		p, err := pair(ctx, r)
		if err != nil {
			return nil, err
		}
		var notes []string
		if !daemonRunning(ctx, cfg) {
			notes = []string{noteStopped}
		}
		return webPanel(p, notes), nil
	}
	return source, nil
}

// --- Início -------------------------------------------------------------------

func (s *session) initAction() *admintui.Action {
	return &admintui.Action{
		ID: "init", Key: "i", Label: "Iniciar", Covers: []string{"init"},
		Form: func(context.Context, *admintui.Row) ([]admintui.Field, error) {
			cfg, err := loadState()
			if err != nil {
				return nil, err
			}
			var fields []admintui.Field
			if cfg == nil {
				fields = []admintui.Field{
					{ID: "service", Label: "Nome do primeiro serviço", Help: "Sem espaços; vira o caminho /nome.",
						Validate: func(v string, _ admintui.Values) error {
							if strings.ContainsAny(v, "/ \t") {
								return errors.New("sem barras nem espaços")
							}
							check := firstService(v, "http://127.0.0.1:1")
							if check.Validate() != nil {
								return errors.New("esse nome é reservado pelo daemon")
							}
							return nil
						}},
					{ID: "target", Label: "Endereço do serviço", Help: "Por exemplo http://127.0.0.1:8123.",
						Validate: func(v string, _ admintui.Values) error {
							check := firstService("x", v)
							if check.Validate() != nil {
								return errors.New("use um endereço como http://127.0.0.1:8123")
							}
							return nil
						}},
				}
			}
			return append(fields, admintui.TTLField(s.texts)), nil
		},
		Run: func(ctx context.Context, _ *admintui.Row, v admintui.Values) (admintui.Result, error) {
			var service *config.ServiceConfig
			if id := v.String("service"); id != "" {
				first := firstService(id, v.String("target"))
				service = &first
			}
			s.mu.Lock()
			nsec, err := initDaemon(service)
			if err == nil {
				nsecOverride = nsec
			}
			s.mu.Unlock()
			if err != nil {
				return admintui.Result{}, err
			}
			source, err := s.source()
			if err == nil {
				var p *admintui.Panel
				p, err = source.Pair(ctx, admintui.PairRequest{TTL: v.Duration("ttl")})
				if err == nil {
					return admintui.Result{Panel: p}, nil
				}
			}
			return admintui.Result{Failed: true,
				Message: "Iniciado, mas o convite falhou: " + err.Error() + ". Use Conectar em Aparelhos."}, nil
		},
	}
}

func keyPanel(kp *nostr.KeyPair) *admintui.Panel {
	return &admintui.Panel{Title: "Chave Nostr", QR: kp.Nsec, Key: kp.Nsec, Notes: []string{
		"npub: " + kp.Npub, "pública (hex): " + kp.PublicKeyHex, "privada (hex): " + kp.PrivateKeyHex,
		"Só é mostrada: não altera a chave do daemon.",
	}}
}

func deriveOrGenerate(from string) (*nostr.KeyPair, error) {
	if from == "" {
		return nostr.GenerateKeyPair()
	}
	kp, err := nostr.DeriveKeyPair(from)
	if err != nil {
		return nil, errors.New("chave privada inválida")
	}
	return kp, nil
}

var fromKeyField = admintui.Field{ID: "from", Label: "Chave privada existente", Kind: admintui.Secret, Optional: true,
	Help: "nsec ou hex. Vazio: gera uma nova."}

func (s *session) maintenance() []*admintui.Action {
	return []*admintui.Action{
		{ID: "diagnostics", Key: "d", Label: "Diagnóstico", Covers: []string{"diagnostics"},
			Run: func(ctx context.Context, _ *admintui.Row, _ admintui.Values) (admintui.Result, error) {
				report, err := diagnostics(ctx)
				if err != nil {
					return admintui.Result{}, err
				}
				return admintui.Result{Long: &admintui.LongText{Title: "Diagnóstico", Body: report}}, nil
			}},
		{ID: "keygen", Key: "n", Label: "Gerar chave", Covers: []string{"keygen"},
			Form: admintui.Fields(fromKeyField),
			Run: func(_ context.Context, _ *admintui.Row, v admintui.Values) (admintui.Result, error) {
				kp, err := deriveOrGenerate(v.String("from"))
				if err != nil {
					return admintui.Result{}, err
				}
				return admintui.Result{Panel: keyPanel(kp)}, nil
			}},
		{ID: "keyfiles", Key: "f", Label: "Chave em arquivos", Covers: []string{"keygen files"},
			Form: admintui.Fields(
				admintui.Field{ID: "dir", Label: "Pasta", Help: "Caminho completo. Grava npub e nsec; não sobrescreve.",
					Validate: func(v string, _ admintui.Values) error {
						if !filepath.IsAbs(v) {
							return errors.New("use o caminho completo")
						}
						return nil
					}},
				admintui.Field{ID: "format", Label: "Formato", Kind: admintui.One, Options: []admintui.Option{
					{Value: "yaml", Label: "yaml"}, {Value: "json", Label: "json"}}},
				fromKeyField),
			Run: func(_ context.Context, _ *admintui.Row, v admintui.Values) (admintui.Result, error) {
				opts := keygenFilesOptions{dir: localPath(v.String("dir")), format: v.String("format"), fromKey: v.String("from")}
				for _, name := range []string{"npub.", "nsec."} {
					if _, err := os.Lstat(filepath.Join(opts.dir, name+opts.format)); err == nil {
						return admintui.Result{}, fmt.Errorf("%s%s já existe nessa pasta: nada foi gravado", name, opts.format)
					}
				}
				if _, err := deriveOrGenerate(opts.fromKey); err != nil {
					return admintui.Result{}, err
				}
				if err := runKeygenFiles(opts, io.Discard, io.Discard); err != nil {
					return admintui.Result{}, err
				}
				return admintui.Result{Message: "Gravados npub e nsec em " + v.String("dir") + "."}, nil
			}},
	}
}

// --- npubs -------------------------------------------------------------------- LEGACY-NPUB

func npubSaved(done string, r npubReply, running bool) admintui.Result {
	switch {
	case r.Warning == "":
		return admintui.Result{Message: done + " O daemon recarregou."}
	case !running:
		return admintui.Result{Message: done + " Vale na próxima partida do daemon."}
	}
	return admintui.Result{Failed: true,
		Message: done + " Mas o daemon não recarregou: use systemctl reload dl-conn."}
}

func (s *session) running(ctx context.Context) bool {
	cfg, err := loadState()
	return err == nil && cfg != nil && daemonRunning(ctx, cfg)
}

func (s *session) npubsSection() *admintui.Section {
	return &admintui.Section{
		ID: "npubs", Title: "npubs (legado)", Empty: "Nenhuma npub: só aparelhos pareados.",
		Covers:  []string{"npubs list"},
		Columns: []admintui.Column{{Title: "npub autorizada no login antigo"}},
		Load: func(context.Context) ([]admintui.Row, error) {
			list, err := s.npubs.List()
			if err != nil {
				return nil, err
			}
			rows := make([]admintui.Row, len(list))
			for i, npub := range list {
				rows[i] = admintui.Row{ID: npub, Cells: []string{npub}}
			}
			return rows, nil
		},
		Detail: func(_ context.Context, row admintui.Row) (string, error) { return row.ID, nil },
		Actions: []*admintui.Action{
			{ID: "add", Key: "n", Label: "Autorizar", Covers: []string{"npubs add"},
				Form: admintui.Fields(admintui.Field{ID: "npub", Label: "npub", Help: "Só para quem ainda não pareou o aparelho.",
					Validate: func(v string, _ admintui.Values) error {
						if _, err := nostr.DecodeNpub(v); err != nil {
							return errors.New("npub inválida")
						}
						return nil
					}}),
				Run: func(ctx context.Context, _ *admintui.Row, v admintui.Values) (admintui.Result, error) {
					r, err := s.npubs.Add(v.String("npub"))
					if err != nil {
						return admintui.Result{}, err
					}
					if !r.Changed {
						return admintui.Result{Message: "Essa npub já estava na lista."}, nil
					}
					return npubSaved("npub autorizada.", r, s.running(ctx)), nil
				}},
			{ID: "remove", Key: "x", Label: "Remover", NeedsRow: true, Covers: []string{"npubs remove"},
				Confirm: func(*admintui.Row, admintui.Values) *admintui.Confirm {
					return &admintui.Confirm{Text: "Essa npub perde o acesso, e as sessões e chaves dela são encerradas."}
				},
				Run: func(ctx context.Context, row *admintui.Row, _ admintui.Values) (admintui.Result, error) {
					r, err := s.npubs.Remove(row.ID)
					if err != nil {
						return admintui.Result{}, err
					}
					if !r.Changed {
						return admintui.Result{}, errors.New("essa npub não está mais na lista")
					}
					return npubSaved("npub removida.", r, s.running(ctx)), nil
				}},
		},
	}
}

func (s *session) app() admintui.App {
	return admintui.App{
		Title: "dl_conn", Alternative: "dl_conn status", Texts: s.texts,
		Refresh: 10 * time.Second,
		Status: &admintui.Status{
			Load: func(ctx context.Context) (admintui.StatusInfo, error) {
				return daemonStatus(ctx, s.shownConfig, s.shownState)
			},
			Init: s.initAction(), Actions: s.maintenance(), Covers: []string{"status"},
		},
		Sections: []*admintui.Section{
			admintui.Devices(admintui.DevicesConfig{Texts: s.texts, Source: admintui.LazySource(s.source)}),
			s.npubsSection(),
		},
	}
}
