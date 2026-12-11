package tunnel

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestArgs_QuickTunnel(t *testing.T) {
	m := NewManager("cloudflared", 9099)
	want := []string{"tunnel", "--url", "http://127.0.0.1:9099", "--no-autoupdate"}
	if got := m.args(); !reflect.DeepEqual(got, want) {
		t.Errorf("args = %q, want %q", got, want)
	}
}

func TestArgs_NamedTunnel(t *testing.T) {
	m := NewManager("cloudflared", 9099).WithNamedTunnel("https://dl.example.com", "/run/credentials/dl-conn.service/cf")
	want := []string{"tunnel", "--no-autoupdate", "run", "--token-file", "/run/credentials/dl-conn.service/cf"}
	if got := m.args(); !reflect.DeepEqual(got, want) {
		t.Errorf("args = %q, want %q", got, want)
	}
}

// A named tunnel publishes its fixed URL as soon as the connector starts, and a
// trycloudflare hostname in cloudflared's output must not replace it.
func TestNamedTunnel_PublishesFixedURL(t *testing.T) {
	fake := filepath.Join(t.TempDir(), "cloudflared")
	script := "#!/bin/sh\necho 'INF https://stray-name.trycloudflare.com' >&2\nexec sleep 30\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	rec := &incarnationRecorder{}
	m := NewManager(fake, 9099).WithNamedTunnel("https://dl.example.com", "/dev/null").WithRecorder(rec)
	// Cancelling the context kills the fake connector; Shutdown is not used
	// because it and watchRestart both Wait on the same process.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := m.Start(ctx); err != nil {
		t.Fatal(err)
	}

	select {
	case got := <-m.URL():
		if got != "https://dl.example.com" {
			t.Fatalf("published %q, want the fixed URL", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("fixed URL was not published")
	}
	// Give the scanner time to read the stray line, then make sure nothing
	// else was published.
	time.Sleep(300 * time.Millisecond)
	select {
	case got := <-m.URL():
		t.Fatalf("unexpected second URL %q", got)
	default:
	}
	if s := m.Status(); s.URL != "https://dl.example.com" || s.LatestURL != "https://dl.example.com" {
		t.Errorf("status = %+v", s)
	}
	if got := rec.recorded(); !reflect.DeepEqual(got, []string{"https://dl.example.com"}) {
		t.Errorf("recorded %q, want one incarnation of the fixed URL", got)
	}
}

// An external front runs no process: Start must not exec the binary at all
// and must publish the fixed URL exactly once.
func TestExternalURL_PublishesWithoutProcess(t *testing.T) {
	m := NewManager("/nonexistent/cloudflared", 9099).WithExternalURL("https://n100.tail1234.ts.net")
	if err := m.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	select {
	case got := <-m.URL():
		if got != "https://n100.tail1234.ts.net" {
			t.Fatalf("published %q", got)
		}
	default:
		t.Fatal("URL not published")
	}
	if s := m.Status(); !s.Running || s.PID != 0 || s.URL != "https://n100.tail1234.ts.net" {
		t.Errorf("status = %+v", s)
	}
	if err := m.Shutdown(context.Background()); err != nil {
		t.Errorf("Shutdown: %v", err)
	}
}
