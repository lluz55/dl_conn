package main

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"strconv"
	"time"

	"dl_conn/internal/config"

	"github.com/spf13/cobra"
)

func applyPrometheusFlagOverrides(cmd *cobra.Command, cfg *config.Config) error {
	if cmd.Flag("prometheus-enabled").Changed {
		cfg.Prometheus.Enabled = prometheusEnabled
	}
	if cmd.Flag("prometheus-listen-address").Changed {
		cfg.Prometheus.ListenAddress = prometheusListenAddress
	}
	if cmd.Flag("prometheus-port").Changed {
		cfg.Prometheus.Port = prometheusPort
	}
	if err := cfg.Prometheus.Validate(); err != nil {
		return fmt.Errorf("invalid Prometheus configuration: %w", err)
	}
	return nil
}

func startPrometheus(ctx context.Context, cfg config.PrometheusConfig, handler http.Handler) error {
	if !cfg.Enabled {
		return nil
	}
	addr := net.JoinHostPort(cfg.ListenAddress, strconv.Itoa(cfg.Port))
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("starting Prometheus metrics endpoint on %s: %w", addr, err)
	}

	server := &http.Server{
		Handler:      handler,
		ReadTimeout:  10 * time.Second,
		WriteTimeout: 30 * time.Second,
		IdleTimeout:  120 * time.Second,
	}
	go func() {
		<-ctx.Done()
		_ = server.Close()
	}()
	go func() {
		if err := server.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Printf("Prometheus metrics server error: %v", err)
		}
	}()
	log.Printf("Prometheus metrics endpoint on http://%s/metrics", ln.Addr().String())
	return nil
}
