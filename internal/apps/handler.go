package apps

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
)

// SessionValidator is the slice of auth.SessionManager the handler needs.
type SessionValidator interface {
	ValidateSession(r *http.Request) bool
}

// TokenValidator is the slice of auth.TokenManager the handler needs.
type TokenValidator interface {
	Validate(token string) bool
}

// Handler serves /api/apps:
//
//	GET  /api/apps                         list releases (JSON)
//	PUT  /api/apps/<app>/<version>[?notes] upload the raw APK body
//	GET  /api/apps/<app>/<version>.apk     download
//
// Every route needs a browser session or "Authorization: Bearer <token>",
// the token being one the daemon issued over Nostr.
type Handler struct {
	store    *Store
	sessions SessionValidator
	tokens   TokenValidator
}

// NewHandler wires a store to its credential checks.
func NewHandler(store *Store, sessions SessionValidator, tokens TokenValidator) *Handler {
	return &Handler{store: store, sessions: sessions, tokens: tokens}
}

func (h *Handler) authorized(r *http.Request) bool {
	if h.sessions != nil && h.sessions.ValidateSession(r) {
		return true
	}
	a := r.Header.Get("Authorization")
	if len(a) > 7 && strings.EqualFold(a[:7], "bearer ") && h.tokens != nil {
		return h.tokens.Validate(strings.TrimSpace(a[7:]))
	}
	return false
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if !h.authorized(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	rest := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/apps"), "/")
	parts := strings.Split(rest, "/")

	switch {
	case rest == "" && r.Method == http.MethodGet:
		h.list(w)
	case len(parts) == 2 && r.Method == http.MethodPut:
		h.upload(w, r, parts[0], parts[1])
	case len(parts) == 2 && strings.HasSuffix(parts[1], ".apk") &&
		(r.Method == http.MethodGet || r.Method == http.MethodHead):
		h.download(w, r, parts[0], strings.TrimSuffix(parts[1], ".apk"))
	default:
		http.Error(w, "not found", http.StatusNotFound)
	}
}

func (h *Handler) list(w http.ResponseWriter) {
	rels, err := h.store.List()
	if err != nil {
		http.Error(w, "listing failed", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, rels)
}

func (h *Handler) upload(w http.ResponseWriter, r *http.Request, app, version string) {
	notes := r.URL.Query().Get("notes")
	if len(notes) > 2000 {
		notes = notes[:2000]
	}
	r.Body = http.MaxBytesReader(w, r.Body, h.store.maxSize+1)
	rel, err := h.store.Put(app, version, notes, r.Body)
	var mbe *http.MaxBytesError
	switch {
	case err == nil:
		log.Printf("apps: stored %s %s (%d bytes, sha256 %s)", rel.App, rel.Version, rel.Size, rel.SHA256)
		writeJSON(w, http.StatusCreated, rel)
	case errors.Is(err, ErrTooLarge) || errors.As(err, &mbe):
		http.Error(w, ErrTooLarge.Error(), http.StatusRequestEntityTooLarge)
	case errors.Is(err, ErrInvalidID), errors.Is(err, ErrNotAPK):
		http.Error(w, err.Error(), http.StatusBadRequest)
	default:
		log.Printf("apps: upload %s %s failed: %v", app, version, err)
		http.Error(w, "upload failed", http.StatusInternalServerError)
	}
}

func (h *Handler) download(w http.ResponseWriter, r *http.Request, app, version string) {
	p, err := h.store.Path(app, version)
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/vnd.android.package-archive")
	w.Header().Set("Content-Disposition", `attachment; filename="`+app+"-"+version+`.apk"`)
	http.ServeFile(w, r, p)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
