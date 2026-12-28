package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"dl_conn/internal/config"
	"dl_conn/internal/nostr"
	"dl_conn/internal/testrelay"

	"github.com/lluz55/dl_framework_nostr/pkg/admintui"
	"github.com/spf13/cobra"
)

// isolate points the command line at an empty directory, a local relay and a
// daemon that is not there, and never signals a real one.
func isolate(t *testing.T) (dir string) {
	t.Helper()
	dir = t.TempDir()
	oldConfig, oldState, oldServices, oldNsec, oldOverride := configPath, stateDirFlag, servicesDirFlag, nsecFile, nsecOverride
	oldURL, oldSignal, oldRelays := daemonURL, signalDaemon, testRelays
	configPath, stateDirFlag, servicesDirFlag, nsecFile, nsecOverride = filepath.Join(dir, "config.yaml"), "", "", "", ""
	daemonURL = func(*config.Config, int) string { return "http://127.0.0.1:1" }
	signalDaemon = func(int) (int, error) { return 0, errors.New("no daemon in tests") }
	testRelays = []string{testrelay.Start(t)}
	t.Setenv("STATE_DIRECTORY", "")
	t.Cleanup(func() {
		configPath, stateDirFlag, servicesDirFlag, nsecFile, nsecOverride = oldConfig, oldState, oldServices, oldNsec, oldOverride
		daemonURL, signalDaemon, testRelays = oldURL, oldSignal, oldRelays
	})
	return dir
}

func testSession(t *testing.T) *session {
	t.Helper()
	s, err := newSession()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.wait)
	return s
}

func statusAction(t *testing.T, app admintui.App, id string) *admintui.Action {
	t.Helper()
	for _, a := range app.Status.Actions {
		if a.ID == id {
			return a
		}
	}
	t.Fatal("no action", id)
	return nil
}

func section(t *testing.T, app admintui.App, id string) *admintui.Section {
	t.Helper()
	for _, s := range app.Sections {
		if s.ID == id {
			return s
		}
	}
	t.Fatal("no section", id)
	return nil
}

func sectionAction(t *testing.T, app admintui.App, sectionID, id string) *admintui.Action {
	t.Helper()
	for _, a := range section(t, app, sectionID).Actions {
		if a.ID == id {
			return a
		}
	}
	t.Fatal("no action", id)
	return nil
}

func rowsOf(t *testing.T, app admintui.App, id string) []admintui.Row {
	t.Helper()
	rows, err := section(t, app, id).Load(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func commandNames(c *cobra.Command, prefix string) (out []string) {
	for _, sub := range c.Commands() {
		name := strings.TrimSpace(prefix + " " + sub.Name())
		switch {
		case sub.Name() == "help" || sub.Name() == "completion":
		case name == "devices": // one command of cobra, five of linkcli
			for _, verb := range []string{"list", "rename", "revoke", "approve", "reject"} {
				out = append(out, "devices "+verb)
			}
		default:
			if sub.Runnable() {
				out = append(out, name)
			}
			out = append(out, commandNames(sub, name)...)
		}
	}
	return out
}

func TestEveryCommandIsOnTheScreen(t *testing.T) {
	isolate(t)
	app := testSession(t).app()
	if p := admintui.Parity(commandNames(rootCmd, ""), app, []admintui.Exception{
		{Command: "admin tui", Reason: "é a própria tela"},
		{Command: "npubs-helper", Reason: "uso interno da própria tela"},
	}); len(p) != 0 {
		t.Fatal(strings.Join(p, "\n"))
	}
}

func TestFirstUseAndNeverOverwrite(t *testing.T) {
	dir := isolate(t)
	app := testSession(t).app()
	ctx := context.Background()
	info, err := app.Status.Load(ctx)
	if err != nil || info.Initialised {
		t.Fatal(info, err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatal("looking created files", entries)
	}
	fields, err := app.Status.Init.Form(ctx, nil)
	if err != nil || len(fields) != 3 {
		t.Fatal(fields, err)
	}
	res, err := app.Status.Init.Run(ctx, nil, admintui.Values{
		"service": {"casa"}, "target": {"http://127.0.0.1:8123"}, "ttl": {"10m"}})
	if err != nil || res.Panel == nil || res.Panel.Code == "" {
		t.Fatal(res, err)
	}
	if !slices.Contains(res.Panel.Notes, noteStopped) {
		t.Fatal(res.Panel.Notes)
	}
	key, err := os.ReadFile(filepath.Join(dir, "nsec"))
	if err != nil {
		t.Fatal(err)
	}
	stat, err := os.Stat(filepath.Join(dir, "nsec"))
	if err != nil || stat.Mode().Perm() != 0o600 {
		t.Fatal(stat.Mode(), err)
	}
	// The daemon reads what was written.
	cfg, err := config.Load(configPath)
	if err != nil || cfg.Services[0].Prefix != "/casa" || cfg.Tunnel.ListenAddress != "127.0.0.1" {
		t.Fatal(cfg, err)
	}
	if got, err := cfg.GetNsec(); err != nil || got != strings.TrimSpace(string(key)) {
		t.Fatal("the config does not name the key", err)
	}
	if info, err = testSession(t).app().Status.Load(ctx); err != nil || !info.Initialised {
		t.Fatal(info, err)
	}
	// A second run changes nothing, on the screen or on the command line.
	written, _ := os.ReadFile(configPath)
	first := firstService("outro", "http://127.0.0.1:1")
	if _, err := initDaemon(&first); !errors.Is(err, errInitialised) {
		t.Fatal(err)
	}
	// Without the key, the config stays and the key is made where it names.
	if err := os.Remove(filepath.Join(dir, "nsec")); err != nil {
		t.Fatal(err)
	}
	nsecOverride = ""
	if _, err := initDaemon(nil); err != nil {
		t.Fatal(err)
	}
	if now, _ := os.ReadFile(configPath); string(now) != string(written) {
		t.Fatal("the config changed")
	}
}

func TestInitKeepsAConfigWithoutKey(t *testing.T) {
	dir := isolate(t)
	data := "# meu config\nservices:\n  - id: a\n    prefix: /a\n    target: http://127.0.0.1:1\n"
	if err := os.WriteFile(configPath, []byte(data), 0o640); err != nil {
		t.Fatal(err)
	}
	// A key file that is not a key is left alone.
	if err := os.WriteFile(filepath.Join(dir, "nsec"), []byte("outra coisa"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := initDaemon(nil); err == nil {
		t.Fatal("took a broken key")
	}
	if now, _ := os.ReadFile(configPath); string(now) != data {
		t.Fatal("the config changed")
	}
	if err := os.Remove(filepath.Join(dir, "nsec")); err != nil {
		t.Fatal(err)
	}
	nsec, err := initDaemon(nil)
	if err != nil {
		t.Fatal(err)
	}
	now, _ := os.ReadFile(configPath)
	cfg, err := config.Load(configPath)
	if got, _ := cfg.GetNsec(); err != nil || got != nsec || !strings.Contains(string(now), "# meu config") {
		t.Fatal(string(now), err)
	}
}

func initialised(t *testing.T) string {
	t.Helper()
	dir := isolate(t)
	first := firstService("casa", "http://127.0.0.1:8123")
	if _, err := initDaemon(&first); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestDevicesAreSharedWithTheCommands(t *testing.T) {
	initialised(t)
	app := testSession(t).app()
	ctx := context.Background()
	res, err := sectionAction(t, app, "devices", "pair").Run(ctx, nil, admintui.Values{"name": {"celular"}, "ttl": {"10m"}})
	if err != nil || res.Panel == nil || res.Panel.Invite == nil {
		t.Fatal(res, err)
	}
	again, err := res.Panel.Invite.Renew(ctx)
	if err != nil || again.Code == res.Panel.Code {
		t.Fatal(again, err)
	}
	if err := again.Invite.Cancel(ctx); err != nil {
		t.Fatal(err)
	}
	if rows := rowsOf(t, app, "devices"); len(rows) != 0 {
		t.Fatal(rows)
	}
	var out strings.Builder
	if err := runLinkCommand([]string{"devices", "list"}, &out); err != nil {
		t.Fatal(err)
	}
}

func TestNpubsOnTheScreen(t *testing.T) {
	initialised(t)
	app := testSession(t).app()
	ctx := context.Background()
	npub, _ := testNpub(t)
	res, err := sectionAction(t, app, "npubs", "add").Run(ctx, nil, admintui.Values{"npub": {npub}})
	if err != nil || res.Failed || !strings.Contains(res.Message, "próxima partida") {
		t.Fatal(res, err)
	}
	rows := rowsOf(t, app, "npubs")
	if len(rows) != 1 || rows[0].ID != npub {
		t.Fatal(rows)
	}
	remove := sectionAction(t, app, "npubs", "remove")
	if remove.Confirm(&rows[0], nil) == nil {
		t.Fatal("removing asks nothing")
	}
	// A running daemon that was not reloaded is a problem to show.
	health := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer health.Close()
	daemonURL = func(*config.Config, int) string { return health.URL }
	res, err = remove.Run(ctx, &rows[0], nil)
	if err != nil || !res.Failed {
		t.Fatal(res, err)
	}
	if rows := rowsOf(t, app, "npubs"); len(rows) != 0 {
		t.Fatal(rows)
	}
}

func TestNpubsThroughTheHelper(t *testing.T) {
	initialised(t)
	toRead, toWrite := io.Pipe()
	fromRead, fromWrite := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- serveNpubs(toRead, fromWrite, localNpubs{}) }()
	editor := newPipeNpubs(toWrite, fromRead)
	npub, _ := testNpub(t)
	if r, err := editor.Add(npub); err != nil || !r.Changed || r.Warning == "" {
		t.Fatal(r, err)
	}
	if list, err := editor.List(); err != nil || len(list) != 1 {
		t.Fatal(list, err)
	}
	if _, err := editor.Add("npub1nada"); err == nil {
		t.Fatal("accepted a broken npub")
	}
	if r, err := editor.Remove(npub); err != nil || !r.Changed {
		t.Fatal(r, err)
	}
	_ = toWrite.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// Two edits at once must both stay.
func TestConcurrentNpubEdits(t *testing.T) {
	initialised(t)
	done := make(chan error)
	const n = 8
	for range n {
		npub, _ := testNpub(t)
		go func() {
			_, err := config.AddAuthorizedNpub(configPath, npub)
			done <- err
		}()
	}
	for range n {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	list, err := localNpubs{}.List()
	if err != nil || len(list) != n {
		t.Fatal(len(list), err)
	}
}

func TestMaintenance(t *testing.T) {
	dir := initialised(t)
	app := testSession(t).app()
	ctx := context.Background()
	res, err := statusAction(t, app, "keygen").Run(ctx, nil, admintui.Values{})
	if err != nil || res.Panel == nil || !strings.HasPrefix(res.Panel.Key, "nsec1") {
		t.Fatal(err)
	}
	if _, err := statusAction(t, app, "keygen").Run(ctx, nil, admintui.Values{"from": {"segredo-errado"}}); err == nil ||
		strings.Contains(err.Error(), "segredo-errado") {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "chaves")
	files := statusAction(t, app, "keyfiles")
	values := admintui.Values{"dir": {out}, "format": {"yaml"}}
	if _, err := files.Run(ctx, nil, values); err != nil {
		t.Fatal(err)
	}
	first, _ := os.ReadFile(filepath.Join(out, "nsec.yaml"))
	if _, err := files.Run(ctx, nil, values); err == nil {
		t.Fatal("overwrote a key file")
	}
	if now, _ := os.ReadFile(filepath.Join(out, "nsec.yaml")); string(now) != string(first) {
		t.Fatal("the key file changed")
	}
	if _, err := statusAction(t, app, "diagnostics").Run(ctx, nil, nil); err == nil {
		t.Fatal("diagnostics without a daemon")
	}
	report := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"tunnel":{}}`)
	}))
	defer report.Close()
	daemonURL = func(*config.Config, int) string { return report.URL }
	res, err = statusAction(t, app, "diagnostics").Run(ctx, nil, nil)
	if err != nil || res.Long == nil || !strings.Contains(res.Long.Body, "tunnel") {
		t.Fatal(err)
	}
}

func TestStatusNeverShowsTheKey(t *testing.T) {
	dir := initialised(t)
	nsec, _ := os.ReadFile(filepath.Join(dir, "nsec"))
	cmd := newStatusCmd()
	var out strings.Builder
	cmd.SetOut(&out)
	cmd.SetArgs(nil)
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	pair, err := nostr.DeriveKeyPair(strings.TrimSpace(string(nsec)))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{pair.Npub, "Daemon: parado", "Serviços: 1", "Aparelhos: 0"} {
		if !strings.Contains(out.String(), want) {
			t.Fatal(out.String())
		}
	}
	if strings.Contains(out.String(), pair.Nsec) || strings.Contains(out.String(), pair.PrivateKeyHex) {
		t.Fatal("the key was printed")
	}
}
