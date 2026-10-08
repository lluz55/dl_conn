package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"dl_conn/internal/config"
	"dl_conn/internal/metrics"
)

func TestStartPrometheus_DefaultOffDoesNotBind(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	port := ln.Addr().(*net.TCPAddr).Port

	err = startPrometheus(context.Background(), config.PrometheusConfig{
		Enabled:       false,
		ListenAddress: "127.0.0.1",
		Port:          port,
	}, http.NewServeMux())
	if err != nil {
		t.Fatalf("startPrometheus disabled = %v, want nil", err)
	}
}

func TestStartPrometheus_EnabledBindsLoopbackMetrics(t *testing.T) {
	port := freeLoopbackPort(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if err := startPrometheus(ctx, config.PrometheusConfig{
		Enabled:       true,
		ListenAddress: "127.0.0.1",
		Port:          port,
	}, metrics.NewHandler(metrics.Sources{})); err != nil {
		t.Fatalf("startPrometheus enabled = %v", err)
	}

	url := fmt.Sprintf("http://127.0.0.1:%d/metrics", port)
	var resp *http.Response
	var err error
	for i := 0; i < 20; i++ {
		resp, err = http.Get(url)
		if err == nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("GET /metrics failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "dl_conn_ready") {
		t.Fatalf("metrics body missing dl_conn_ready\n%s", body)
	}
}

func TestApplyPrometheusFlagOverridesRejectsNonLoopback(t *testing.T) {
	cmd := rootCmd
	flag := cmd.Flag("prometheus-listen-address")
	if flag == nil {
		t.Fatal("prometheus-listen-address flag missing")
	}
	oldValue := prometheusListenAddress
	oldChanged := flag.Changed
	defer func() {
		prometheusListenAddress = oldValue
		flag.Changed = oldChanged
		_ = flag.Value.Set(oldValue)
	}()

	prometheusListenAddress = "0.0.0.0"
	flag.Changed = true
	cfg := &config.Config{Prometheus: config.PrometheusConfig{ListenAddress: "127.0.0.1", Port: 9102}}
	if err := applyPrometheusFlagOverrides(cmd, cfg); err == nil || !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("applyPrometheusFlagOverrides error = %v, want loopback error", err)
	}
}

func freeLoopbackPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	return ln.Addr().(*net.TCPAddr).Port
}
