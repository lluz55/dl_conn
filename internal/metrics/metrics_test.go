package metrics

import (
	"net/http/httptest"
	"strings"
	"testing"

	"dl_conn/internal/health"
	"dl_conn/internal/nostr"
	"dl_conn/internal/tunnel"
)

func TestHandler_ExposesOperationalMetricsWithoutSensitiveData(t *testing.T) {
	sensitiveURL := "https://secret-hostname.trycloudflare.com"
	sensitiveNpub := "npub1sensitiveauthorizedvalue"
	sensitiveToken := "token-secret-value"
	sensitivePath := "/hass"

	h := NewHandler(Sources{
		TunnelStatus: func() tunnel.Status {
			return tunnel.Status{
				Running:   true,
				LatestURL: sensitiveURL,
				Starts:    2,
			}
		},
		AdvertisedURL: func() string { return sensitiveURL },
		NostrStats: func() nostr.HandlerStats {
			return nostr.HandlerStats{
				Received:          5,
				Rejected:          1,
				Answered:          3,
				PublishFailed:     1,
				LastRejection:     sensitiveNpub,
				LastAdvertisedURL: sensitiveURL + "?token=" + sensitiveToken,
			}
		},
		AuthorizedNpubs: func() int { return 2 },
		ServiceStatus: func(id string) string {
			switch id {
			case "hass":
				return health.StatusUp
			case "frigate":
				return health.StatusDown
			default:
				return health.StatusUnknown
			}
		},
		ServiceIDs: []string{"hass", "frigate", "zigbee2mqtt"},
	})

	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest("GET", "/metrics", nil))
	if rr.Code != 200 {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	body := rr.Body.String()

	for _, want := range []string{
		"go_goroutines",
		"process_start_time_seconds",
		"go_build_info",
		"dl_conn_ready 1",
		"dl_conn_tunnel_running 1",
		"dl_conn_tunnel_url_stale 0",
		"dl_conn_tunnel_starts_total 2",
		`dl_conn_nostr_requests_total{result="received"} 5`,
		`dl_conn_nostr_requests_total{result="rejected"} 1`,
		`dl_conn_nostr_requests_total{result="answered"} 3`,
		`dl_conn_nostr_requests_total{result="publish_failed"} 1`,
		"dl_conn_authorized_npubs 2",
		`dl_conn_service_health_services{status="up"} 1`,
		`dl_conn_service_health_services{status="down"} 1`,
		`dl_conn_service_health_services{status="unknown"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("metrics body missing %q\n%s", want, body)
		}
	}

	for _, forbidden := range []string{sensitiveURL, sensitiveNpub, sensitiveToken, sensitivePath} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("metrics body leaked %q\n%s", forbidden, body)
		}
	}
}

func TestCollector_ServiceStatusLabelIsLowCardinality(t *testing.T) {
	h := NewHandler(Sources{
		ServiceStatus: func(id string) string {
			if id == "custom" {
				return "flapping-" + id
			}
			return health.StatusUp
		},
		ServiceIDs: []string{"custom", "hass"},
	})

	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest("GET", "/metrics", nil))
	body := rr.Body.String()

	if strings.Contains(body, "custom") || strings.Contains(body, "flapping-custom") {
		t.Fatalf("metrics body exposed service-specific or arbitrary status labels\n%s", body)
	}
	for _, want := range []string{
		`dl_conn_service_health_services{status="up"} 1`,
		`dl_conn_service_health_services{status="unknown"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("metrics body missing %q\n%s", want, body)
		}
	}
}
