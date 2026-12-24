package main

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"time"

	"dl_conn/internal/auth"
	"dl_conn/internal/config"
	"dl_conn/internal/nostr"
	"dl_conn/internal/passkey"

	"github.com/mdp/qrterminal/v3"
	"github.com/spf13/cobra"
)

// enrollmentTTL is how long a registration link works.
const enrollmentTTL = 10 * time.Minute

func newPasskeyCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "passkey",
		Short: "Manage the passkeys required after the Nostr login",
		Long: `Manage the passkeys required after the Nostr login (auth.passkey.required).

These commands write the passkey file next to the config file, so on NixOS they
need root: sudo dl_conn --config /var/lib/dl-conn/config.yaml passkey list`,
	}

	var npub, name string
	enroll := &cobra.Command{
		Use:   "enroll",
		Short: "Print a one-time link that registers a passkey for an authorized npub",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runPasskeyEnroll(npub, name, cmd.OutOrStdout())
		},
	}
	enroll.Flags().StringVar(&npub, "npub", "", "authorized npub the passkey belongs to")
	enroll.Flags().StringVar(&name, "name", "passkey", "label for the device, e.g. \"phone\"")
	_ = enroll.MarkFlagRequired("npub")

	list := &cobra.Command{
		Use:   "list",
		Short: "List registered passkeys",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runPasskeyList(cmd.OutOrStdout())
		},
	}

	revoke := &cobra.Command{
		Use:   "revoke <id>",
		Short: "Remove a passkey and end the sessions it verified",
		Long:  "Remove a passkey by its ID, or by any prefix of it that is unique, and end the sessions it verified.",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runPasskeyRevoke(args[0], cmd.OutOrStdout(), cmd.ErrOrStderr(), reloadDaemon)
		},
	}

	var recoveryNpub string
	recovery := &cobra.Command{
		Use:   "recovery",
		Short: "Replace an npub's recovery codes and print the new ones",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runPasskeyRecovery(recoveryNpub, cmd.OutOrStdout())
		},
	}
	recovery.Flags().StringVar(&recoveryNpub, "npub", "", "npub to issue codes for")
	_ = recovery.MarkFlagRequired("npub")

	cmd.AddCommand(enroll, list, revoke, recovery)
	return cmd
}

func openPasskeys() (*config.Config, *passkey.Store, error) {
	cfg, err := config.LoadWithServicesDir(configPath, servicesDirFlag)
	if err != nil {
		return nil, nil, fmt.Errorf("loading config: %w", err)
	}
	return cfg, passkey.NewStore(cfg.Auth.Passkey.PathFor(configPath)), nil
}

func runPasskeyEnroll(npub, name string, w io.Writer) error {
	cfg, st, err := openPasskeys()
	if err != nil {
		return err
	}
	if cfg.Tunnel.PublicURL == "" {
		return errors.New("passkeys need a fixed tunnel.publicURL (tunnel.mode: named or external)")
	}
	pub, err := nostr.DecodeNpub(npub)
	if err != nil {
		return fmt.Errorf("invalid npub %q: %w", npub, err)
	}
	authorized := false
	for _, n := range cfg.Nostr.AuthorizedNpubs {
		if p, err := nostr.DecodeNpub(n); err == nil && p == pub {
			authorized = true
		}
	}
	if !authorized {
		return fmt.Errorf("%s is not in nostr.authorizedNpubs", npub)
	}
	code, err := st.CreateEnrollment(pub, name, enrollmentTTL)
	if err != nil {
		return err
	}
	// The code travels in the fragment, which browsers never send, so it
	// stays out of every access log.
	link := cfg.Tunnel.PublicURL + auth.PasskeyPath + "#enroll=" + code
	qrterminal.GenerateHalfBlock(link, qrterminal.L, w)
	_, _ = fmt.Fprintf(w, "%s\n\nOpen on the device to register. Works once, for %d minutes. Anyone with this link can register a passkey for this npub.\n",
		link, int(enrollmentTTL.Minutes()))
	return nil
}

func runPasskeyList(w io.Writer) error {
	_, st, err := openPasskeys()
	if err != nil {
		return err
	}
	users, err := st.Users()
	if err != nil {
		return err
	}
	if len(users) == 0 {
		_, _ = fmt.Fprintln(w, "No passkeys registered.")
		return nil
	}
	pubs := make([]string, 0, len(users))
	for pub := range users {
		pubs = append(pubs, pub)
	}
	sort.Strings(pubs)
	for _, pub := range pubs {
		npub, err := nostr.NpubFromHex(pub)
		if err != nil {
			npub = pub
		}
		_, _ = fmt.Fprintf(w, "%s (%d recovery codes left)\n", npub, len(users[pub].Recovery))
		for _, c := range users[pub].Credentials {
			used := "never"
			if !c.LastUsedAt.IsZero() {
				used = c.LastUsedAt.Format(time.DateTime)
			}
			_, _ = fmt.Fprintf(w, "  %.12s  %q  created %s  last used %s\n",
				c.ID(), c.Name, c.CreatedAt.Format(time.DateTime), used)
		}
	}
	return nil
}

func runPasskeyRevoke(id string, w, ew io.Writer, reload func(int) (int, error)) error {
	_, st, err := openPasskeys()
	if err != nil {
		return err
	}
	c, err := st.Revoke(id)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(w, "Revoked %q (%.12s).\n", c.Name, c.ID())
	if _, err := reload(0); err != nil {
		_, _ = fmt.Fprintf(ew, "Warning: could not reload the daemon: %v\n", err)
		_, _ = fmt.Fprintln(ew, "New logins already refuse this passkey, but sessions it opened stay alive until \"systemctl reload dl-conn\".")
	}
	return nil
}

func runPasskeyRecovery(npub string, w io.Writer) error {
	_, st, err := openPasskeys()
	if err != nil {
		return err
	}
	pub, err := nostr.DecodeNpub(npub)
	if err != nil {
		return fmt.Errorf("invalid npub %q: %w", npub, err)
	}
	codes, err := st.ResetRecovery(pub)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintln(w, "New recovery codes. Each works once; the previous ones no longer work.")
	for _, c := range codes {
		_, _ = fmt.Fprintln(w, "  "+c)
	}
	return nil
}

// passkeyPolicy turns the configuration into the session policy, or nil when
// passkeys are not required.
func passkeyPolicy(cfg config.PasskeyConfig) *auth.PasskeyPolicy {
	if !cfg.Required {
		return nil
	}
	return &auth.PasskeyPolicy{
		ExemptPrefixes:    cfg.ExemptPrefixes,
		SensitivePrefixes: cfg.SensitivePrefixes,
		SensitiveIdle:     cfg.SensitiveIdle,
	}
}

// mountPasskeys serves the passkey page when the policy asks for it.
func mountPasskeys(mux *http.ServeMux, cfg *config.Config, st *passkey.Store, sessions *auth.SessionManager) error {
	if !cfg.Auth.Passkey.Required {
		return nil
	}
	h, err := passkey.NewHandler(st, sessions, cfg.Tunnel.PublicURL)
	if err != nil {
		return err
	}
	users, err := st.Users()
	if err != nil {
		return err
	}
	if len(users) == 0 {
		log.Println("WARNING: auth.passkey.required is on and no passkey is registered; run \"dl_conn passkey enroll\"")
	}
	log.Printf("Passkey required after login (exempt: %v, sensitive: %v)",
		cfg.Auth.Passkey.ExemptPrefixes, cfg.Auth.Passkey.SensitivePrefixes)
	mux.Handle(auth.PasskeyPath, h)
	return nil
}

// keepSession decides which sessions survive a reload: the npub must still be
// authorized and the passkey that verified the session still registered. An
// unreadable passkey file ends verified sessions rather than trusting them.
func keepSession(s auth.Session, authorized func(string) bool, users map[string]*passkey.User) bool {
	if !authorized(s.PubKey) {
		return false
	}
	if s.CredentialID == "" {
		return true
	}
	u := users[s.PubKey]
	if u == nil {
		return false
	}
	if s.CredentialID == passkey.RecoveryCredentialID {
		return true
	}
	for _, c := range u.Credentials {
		if c.ID() == s.CredentialID {
			return true
		}
	}
	return false
}

func init() {
	rootCmd.AddCommand(newPasskeyCmd())
}
