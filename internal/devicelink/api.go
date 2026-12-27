package devicelink

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/lluz55/dl_framework_nostr/pkg/link"
	"github.com/lluz55/dl_framework_nostr/pkg/linkserver"
	"rsc.io/qr"
)

// Routes of the daemon's own page, besides the dl-link ones.
const (
	InfoPath     = "/api/link/info"
	OverviewPath = "/api/link/overview"
	QRPath       = "/api/link/qr"
	CancelPath   = "/api/link/invite/cancel"
)

// API serves the page's routes. overview describes the daemon to a paired
// device; legacy tells whether the old login is still on.
func (l *Link) API(overview func() any, legacy func() bool) map[string]http.Handler {
	signed := func(method string, h func(*http.Request) (any, error)) http.Handler {
		require := l.Server.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			out, err := h(r)
			if err != nil {
				linkserver.WriteError(w, err)
				return
			}
			writeJSON(w, out)
		}), maxSignedBody)
		return onlyMethod(method, require)
	}
	return map[string]http.Handler{
		InfoPath: onlyMethod(http.MethodGet, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, map[string]any{"legacy": legacy(), "pubkey": l.pubKey})
		})),
		OverviewPath: signed(http.MethodGet, func(*http.Request) (any, error) { return overview(), nil }),
		QRPath: signed(http.MethodPost, func(r *http.Request) (any, error) {
			var in struct {
				Content string `json:"content"`
			}
			if json.NewDecoder(r.Body).Decode(&in) != nil || len(in.Content) > link.MaxInviteParse ||
				!strings.Contains(in.Content, "pair?") {
				return nil, linkserver.ErrBadRequest
			}
			return QRRows(in.Content)
		}),
		CancelPath: signed(http.MethodPost, func(r *http.Request) (any, error) {
			var in struct {
				Code string `json:"code"`
			}
			if json.NewDecoder(r.Body).Decode(&in) != nil {
				return nil, linkserver.ErrBadRequest
			}
			code := strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(in.Code))
			if !link.IsCode(code) {
				return nil, linkserver.ErrBadRequest
			}
			return struct{}{}, l.Server.RevokeCode(link.HashSecret(code)[:16])
		}),
	}
}

// QRRows draws content as rows of modules, "1" for a dark one.
func QRRows(content string) (map[string][]string, error) {
	code, err := qr.Encode(content, qr.M)
	if err != nil {
		return nil, linkserver.ErrBadRequest
	}
	rows := make([]string, code.Size)
	for y := range rows {
		var b strings.Builder
		for x := range code.Size {
			if code.Black(x, y) {
				b.WriteByte('1')
			} else {
				b.WriteByte('0')
			}
		}
		rows[y] = b.String()
	}
	return map[string][]string{"rows": rows}, nil
}

func onlyMethod(method string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != method {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}
