package main

// Editing the npub allowlist from the admin tui. LEGACY-NPUB
//
// The commands write the configuration and signal the daemon as whoever runs
// them, root under sudo. The screen drops root, so it first starts a helper
// that stays as the caller and only does this.

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"sync"

	"dl_conn/internal/config"
	"github.com/spf13/cobra"
)

// signalDaemon makes the running daemon read the allowlist again. Tests replace
// it.
var signalDaemon = reloadDaemon

// npubReply is the result of a change of the allowlist.
type npubReply struct {
	Changed bool   `json:"changed,omitempty"`
	Warning string `json:"warning,omitempty"` // saved, but the daemon did not reload
}

type npubEditor interface {
	List() ([]string, error)
	Add(npub string) (npubReply, error)
	Remove(npub string) (npubReply, error)
}

// localNpubs edits in this process.
type localNpubs struct{}

func (localNpubs) List() ([]string, error) {
	cfg, err := loadState()
	if err != nil || cfg == nil {
		return nil, err
	}
	return cfg.Nostr.AuthorizedNpubs, nil
}

func reloaded(changed bool, err error) (npubReply, error) {
	r := npubReply{Changed: changed}
	if err != nil || !changed {
		return r, err
	}
	if _, err := signalDaemon(0); err != nil {
		r.Warning = err.Error()
	}
	return r, nil
}

func (localNpubs) Add(npub string) (npubReply, error) {
	return reloaded(config.AddAuthorizedNpub(configPath, npub))
}

func (localNpubs) Remove(npub string) (npubReply, error) {
	return reloaded(config.RemoveAuthorizedNpub(configPath, npub))
}

type npubRequest struct {
	Op   string `json:"op"`
	Npub string `json:"npub,omitempty"`
}

type npubAnswer struct {
	Npubs []string  `json:"npubs,omitempty"`
	Reply npubReply `json:"reply"`
	Error string    `json:"error,omitempty"`
}

// serveNpubs answers one request at a time until in ends.
func serveNpubs(in io.Reader, out io.Writer, e npubEditor) error {
	decoder, encoder := json.NewDecoder(in), json.NewEncoder(out)
	for {
		var r npubRequest
		if err := decoder.Decode(&r); errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return err
		}
		var a npubAnswer
		var err error
		switch r.Op {
		case "list":
			a.Npubs, err = e.List()
		case "add":
			a.Reply, err = e.Add(r.Npub)
		case "remove":
			a.Reply, err = e.Remove(r.Npub)
		default:
			err = errors.New("unknown request")
		}
		if err != nil {
			a.Error = err.Error()
		}
		if err := encoder.Encode(a); err != nil {
			return err
		}
	}
}

// pipeNpubs asks serveNpubs at the other end of two pipes.
type pipeNpubs struct {
	mu  sync.Mutex
	in  *json.Encoder
	out *json.Decoder
}

func newPipeNpubs(to io.Writer, from io.Reader) *pipeNpubs {
	return &pipeNpubs{in: json.NewEncoder(to), out: json.NewDecoder(from)}
}

func (p *pipeNpubs) ask(r npubRequest) (npubAnswer, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var a npubAnswer
	err := p.in.Encode(r)
	if err == nil {
		err = p.out.Decode(&a)
	}
	if err != nil {
		return a, errors.New("o processo que edita as npubs parou")
	}
	if a.Error != "" {
		return a, errors.New(a.Error)
	}
	return a, nil
}

func (p *pipeNpubs) List() ([]string, error) {
	a, err := p.ask(npubRequest{Op: "list"})
	return a.Npubs, err
}

func (p *pipeNpubs) Add(npub string) (npubReply, error) {
	a, err := p.ask(npubRequest{Op: "add", Npub: npub})
	return a.Reply, err
}

func (p *pipeNpubs) Remove(npub string) (npubReply, error) {
	a, err := p.ask(npubRequest{Op: "remove", Npub: npub})
	return a.Reply, err
}

// startNpubsHelper runs serveNpubs in a child, with the identity of the caller.
// Call it before leaving root; stop ends the child.
func startNpubsHelper() (e npubEditor, stop func(), err error) {
	self, err := os.Executable()
	if err != nil {
		return nil, nil, err
	}
	args := []string{"npubs-helper", "--config", absPath(configPath)}
	if servicesDirFlag != "" {
		args = append(args, "--services-dir", absPath(servicesDirFlag))
	}
	cmd := exec.Command(self, args...)
	to, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, err
	}
	from, err := cmd.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, nil, err
	}
	return newPipeNpubs(to, from), func() {
		_ = to.Close()
		_ = cmd.Wait()
	}, nil
}

func newNpubsHelperCmd() *cobra.Command {
	return &cobra.Command{
		Use:    "npubs-helper",
		Short:  "Internal: edits the allowlist for the admin tui",
		Args:   cobra.NoArgs,
		Hidden: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return serveNpubs(cmd.InOrStdin(), cmd.OutOrStdout(), localNpubs{})
		},
	}
}

func newNpubsListCmd() *cobra.Command {
	return &cobra.Command{
		Use:          "list",
		Short:        "List the authorized npubs",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			list, err := localNpubs{}.List()
			if err != nil {
				return err
			}
			for _, npub := range list {
				if _, err := io.WriteString(cmd.OutOrStdout(), npub+"\n"); err != nil {
					return err
				}
			}
			return nil
		},
	}
}
