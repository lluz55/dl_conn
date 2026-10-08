package metrics

import (
	"net/http"

	"dl_conn/internal/health"
	"dl_conn/internal/nostr"
	"dl_conn/internal/tunnel"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Sources contains the live daemon state exported as Prometheus metrics.
// Callbacks must return snapshots and must not expose secrets, URLs, npubs,
// tokens, paths, client addresses, or per-service labels.
type Sources struct {
	TunnelStatus    func() tunnel.Status
	AdvertisedURL   func() string
	NostrStats      func() nostr.HandlerStats
	AuthorizedNpubs func() int
	ServiceStatus   func(id string) string
	ServiceIDs      []string
}

// NewHandler builds an isolated Prometheus registry for dl_conn's operational
// endpoint. It includes only the standard runtime/process/build collectors and
// this daemon's low-cardinality operational collector.
func NewHandler(s Sources) http.Handler {
	registry := prometheus.NewRegistry()
	registry.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		collectors.NewBuildInfoCollector(),
		NewCollector(s),
	)
	return promhttp.HandlerFor(registry, promhttp.HandlerOpts{})
}

// NewCollector returns the dl_conn-specific operational collector.
func NewCollector(s Sources) prometheus.Collector {
	ids := make([]string, len(s.ServiceIDs))
	copy(ids, s.ServiceIDs)
	return &collector{sources: s, serviceIDs: ids}
}

type collector struct {
	sources    Sources
	serviceIDs []string
}

var (
	readyDesc = prometheus.NewDesc(
		"dl_conn_ready",
		"Whether dl_conn has a running tunnel process and a tunnel URL ready to advertise (1 = ready, 0 = not ready).",
		nil, nil,
	)
	tunnelRunningDesc = prometheus.NewDesc(
		"dl_conn_tunnel_running",
		"Whether the managed cloudflared process is currently running (1 = running, 0 = stopped).",
		nil, nil,
	)
	tunnelURLStaleDesc = prometheus.NewDesc(
		"dl_conn_tunnel_url_stale",
		"Whether cloudflared has produced a newer URL than the one dl_conn currently advertises (1 = stale, 0 = current).",
		nil, nil,
	)
	tunnelStartsDesc = prometheus.NewDesc(
		"dl_conn_tunnel_starts_total",
		"Number of cloudflared process starts observed in this dl_conn process.",
		nil, nil,
	)
	nostrRequestsDesc = prometheus.NewDesc(
		"dl_conn_nostr_requests_total",
		"Nostr discovery request outcomes observed by this dl_conn process.",
		[]string{"result"}, nil,
	)
	authorizedNpubsDesc = prometheus.NewDesc(
		"dl_conn_authorized_npubs",
		"Number of npubs currently authorized to request discovery, including the host key when present.",
		nil, nil,
	)
	serviceHealthDesc = prometheus.NewDesc(
		"dl_conn_service_health_services",
		"Number of visible configured services by last health probe status.",
		[]string{"status"}, nil,
	)
)

func (c *collector) Describe(ch chan<- *prometheus.Desc) {
	ch <- readyDesc
	ch <- tunnelRunningDesc
	ch <- tunnelURLStaleDesc
	ch <- tunnelStartsDesc
	ch <- nostrRequestsDesc
	ch <- authorizedNpubsDesc
	ch <- serviceHealthDesc
}

func (c *collector) Collect(ch chan<- prometheus.Metric) {
	var st tunnel.Status
	if c.sources.TunnelStatus != nil {
		st = c.sources.TunnelStatus()
	}
	advertised := ""
	if c.sources.AdvertisedURL != nil {
		advertised = c.sources.AdvertisedURL()
	}

	running := boolGauge(st.Running)
	stale := boolGauge(st.LatestURL != "" && advertised != "" && st.LatestURL != advertised)
	ready := boolGauge(st.Running && advertised != "")
	ch <- prometheus.MustNewConstMetric(readyDesc, prometheus.GaugeValue, ready)
	ch <- prometheus.MustNewConstMetric(tunnelRunningDesc, prometheus.GaugeValue, running)
	ch <- prometheus.MustNewConstMetric(tunnelURLStaleDesc, prometheus.GaugeValue, stale)
	ch <- prometheus.MustNewConstMetric(tunnelStartsDesc, prometheus.CounterValue, float64(st.Starts))

	var ns nostr.HandlerStats
	if c.sources.NostrStats != nil {
		ns = c.sources.NostrStats()
	}
	ch <- prometheus.MustNewConstMetric(nostrRequestsDesc, prometheus.CounterValue, float64(ns.Received), "received")
	ch <- prometheus.MustNewConstMetric(nostrRequestsDesc, prometheus.CounterValue, float64(ns.Rejected), "rejected")
	ch <- prometheus.MustNewConstMetric(nostrRequestsDesc, prometheus.CounterValue, float64(ns.Answered), "answered")
	ch <- prometheus.MustNewConstMetric(nostrRequestsDesc, prometheus.CounterValue, float64(ns.PublishFailed), "publish_failed")

	authorized := 0
	if c.sources.AuthorizedNpubs != nil {
		authorized = c.sources.AuthorizedNpubs()
	}
	ch <- prometheus.MustNewConstMetric(authorizedNpubsDesc, prometheus.GaugeValue, float64(authorized))

	counts := map[string]int{
		health.StatusUp:      0,
		health.StatusDown:    0,
		health.StatusUnknown: 0,
	}
	for _, id := range c.serviceIDs {
		status := health.StatusUnknown
		if c.sources.ServiceStatus != nil {
			status = c.sources.ServiceStatus(id)
		}
		if _, ok := counts[status]; !ok {
			status = health.StatusUnknown
		}
		counts[status]++
	}
	ch <- prometheus.MustNewConstMetric(serviceHealthDesc, prometheus.GaugeValue, float64(counts[health.StatusUp]), health.StatusUp)
	ch <- prometheus.MustNewConstMetric(serviceHealthDesc, prometheus.GaugeValue, float64(counts[health.StatusDown]), health.StatusDown)
	ch <- prometheus.MustNewConstMetric(serviceHealthDesc, prometheus.GaugeValue, float64(counts[health.StatusUnknown]), health.StatusUnknown)
}

func boolGauge(v bool) float64 {
	if v {
		return 1
	}
	return 0
}
