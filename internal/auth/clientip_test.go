package auth

import (
	"net/http/httptest"
	"testing"
)

func TestClientIP_CloudflareHeaderTrustedOnlyWhenEnabled(t *testing.T) {
	t.Cleanup(func() { TrustCloudflareClientIP(true) })
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "127.0.0.1:50000"
	r.Header.Set("Cf-Connecting-Ip", "203.0.113.9")

	if got := ClientIP(r); got != "203.0.113.9" {
		t.Errorf("trusted: ClientIP = %q, want the Cloudflare address", got)
	}
	TrustCloudflareClientIP(false)
	if got := ClientIP(r); got != "127.0.0.1" {
		t.Errorf("untrusted: ClientIP = %q, want RemoteAddr host (header is client-controlled)", got)
	}
}
