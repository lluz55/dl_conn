package config

import (
	"strings"
	"testing"
)

// TestListenAddr: empty keeps the all-interfaces bind, an IP restricts it.
func TestListenAddr(t *testing.T) {
	cases := map[string]string{
		"":          ":9099",
		"127.0.0.1": "127.0.0.1:9099",
		"::1":       "[::1]:9099",
	}
	for addr, want := range cases {
		c := &Config{Tunnel: TunnelConfig{ListenPort: 9099, ListenAddress: addr}}
		if got := c.ListenAddr(); got != want {
			t.Errorf("ListenAddr(%q) = %q, want %q", addr, got, want)
		}
	}
}

// TestListenAddressValidation: a hostname is refused (it would resolve at
// bind time, and "localhost" may pick ::1 while the fronts dial 127.0.0.1).
func TestListenAddressValidation(t *testing.T) {
	bad := &Config{Tunnel: TunnelConfig{ListenPort: 9099, ListenAddress: "localhost"}}
	if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), "listenAddress") {
		t.Fatalf("Validate(localhost) = %v, want a listenAddress error", err)
	}
	good := &Config{Tunnel: TunnelConfig{ListenPort: 9099, ListenAddress: "127.0.0.1"}}
	if err := good.Validate(); err != nil && strings.Contains(err.Error(), "listenAddress") {
		t.Fatalf("Validate(127.0.0.1) rejected the address: %v", err)
	}
}
