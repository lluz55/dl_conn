package main

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"dl_conn/internal/testrelay"

	gonostr "github.com/nbd-wtf/go-nostr"
	"github.com/nbd-wtf/go-nostr/nip19"
)

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port
}

// The real daemon on loopback, its command line, a local relay and the page's
// JavaScript client.
func TestEndToEnd(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	dir := t.TempDir()
	binary := filepath.Join(dir, "dl_conn")
	if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "<!doctype html><title>backend</title><p id=ok>proxied:"+r.URL.Path+
			" cookie="+r.Header.Get("Cookie")+" signed="+r.Header.Get("X-Nostr-Auth"))
	}))
	defer backend.Close()

	nsec, err := nip19.EncodePrivateKey(gonostr.GeneratePrivateKey())
	if err != nil {
		t.Fatal(err)
	}
	relay := testrelay.Start(t)
	port := freePort(t)
	base := "http://127.0.0.1:" + strconv.Itoa(port)
	config := filepath.Join(dir, "config.yaml")
	data := "nostr:\n  relays: [\"" + relay + "\"]\n" +
		"tunnel:\n  mode: external\n  publicURL: https://localhost:1\n  listenAddress: 127.0.0.1\n" +
		"  listenPort: " + strconv.Itoa(port) + "\n" +
		"telemetry:\n  enabled: false\n" +
		"link:\n  stateDir: " + dir + "\n  urls: [\"" + base + "\"]\n  typedCodeRelays: [\"" + relay + "\"]\n" +
		"services:\n  - id: app\n    name: App\n    prefix: /app\n    target: " + backend.URL + "\n    stripPrefix: true\n"
	if err := os.WriteFile(config, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	keyFile := filepath.Join(dir, "nsec")
	if err := os.WriteFile(keyFile, []byte(nsec), 0o600); err != nil {
		t.Fatal(err)
	}
	flags := []string{"--config", config, "--nsec-file", keyFile}
	env := append(os.Environ(), "STATE_DIRECTORY=", "DL_CONN_WEB_DIR="+filepath.Join("..", "..", "web"))

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	daemon := exec.CommandContext(ctx, binary, flags...)
	daemon.Env = env
	logs, err := os.Create(filepath.Join(dir, "daemon.log"))
	if err != nil {
		t.Fatal(err)
	}
	daemon.Stdout, daemon.Stderr = logs, logs
	if err := daemon.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = daemon.Process.Kill()
		_ = daemon.Wait()
		if t.Failed() {
			out, _ := os.ReadFile(logs.Name())
			t.Logf("daemon log:\n%s", out)
		}
	}()
	for start := time.Now(); ; time.Sleep(50 * time.Millisecond) {
		if res, err := http.Get(base + "/_healthz"); err == nil {
			_ = res.Body.Close()
			break
		}
		if time.Since(start) > 20*time.Second {
			t.Fatal("daemon did not listen")
		}
	}

	script := exec.CommandContext(ctx, node, filepath.Join("..", "..", "web", "tests", "e2e", "daemon_e2e.mjs"),
		base, relay)
	stdin, err := script.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := script.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	script.Stderr = &stderr
	if err := script.Start(); err != nil {
		t.Fatal(err)
	}
	// The script asks for what only the command line can do, one line each.
	lines := bufio.NewScanner(stdout)
	lines.Buffer(make([]byte, 1<<20), 1<<20)
	for lines.Scan() {
		line := lines.Text()
		t.Log(line)
		command, ok := strings.CutPrefix(line, "cli ")
		if !ok {
			continue
		}
		run := exec.CommandContext(ctx, binary, append(strings.Fields(command), flags...)...)
		run.Env = env
		out, err := run.CombinedOutput()
		if err != nil {
			t.Fatalf("cli %s: %v\n%s", command, err, out)
		}
		_, _ = io.WriteString(stdin, strings.ReplaceAll(string(out), "\n", "\\n")+"\n")
	}
	if err := script.Wait(); err != nil {
		t.Fatalf("script: %v\n%s", err, stderr.String())
	}
}
