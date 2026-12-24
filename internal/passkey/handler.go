package passkey

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"dl_conn/internal/auth"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
)

const (
	// ceremonyTTL is how long a challenge can be answered.
	ceremonyTTL = 5 * time.Minute
	maxBody     = 64 << 10
	// RecoveryCredentialID marks a session verified with a recovery code.
	RecoveryCredentialID = "recovery"
)

// Handler serves the passkey page and its API under auth.PasskeyPath.
type Handler struct {
	store    *Store
	sessions *auth.SessionManager
	wa       *webauthn.WebAuthn

	mu sync.Mutex
	// pending holds the open ceremonies: logins by session ID,
	// registrations by enrollment code digest.
	pending map[string]pendingCeremony
}

type pendingCeremony struct {
	data    webauthn.SessionData
	expires time.Time
}

// NewHandler builds the handler for the daemon published at publicURL. The
// passkeys are bound to that hostname.
func NewHandler(store *Store, sessions *auth.SessionManager, publicURL string) (*Handler, error) {
	u, err := url.Parse(publicURL)
	if err != nil || u.Hostname() == "" {
		return nil, fmt.Errorf("invalid public URL for passkeys: %q", publicURL)
	}
	cfg := &webauthn.Config{
		RPID:          u.Hostname(),
		RPDisplayName: "dl_conn",
		RPOrigins:     []string{publicURL},
		AuthenticatorSelection: protocol.AuthenticatorSelection{
			ResidentKey:      protocol.ResidentKeyRequirementPreferred,
			UserVerification: protocol.VerificationRequired,
		},
		AttestationPreference: protocol.PreferNoAttestation,
	}
	if origin := sessions.EmbedOrigin(); origin != "" {
		// The launcher frames services, so the check may run in its frame.
		cfg.RPAllowCrossOrigin = true
		cfg.RPTopOrigins = []string{origin}
	}
	wa, err := webauthn.New(cfg)
	if err != nil {
		return nil, fmt.Errorf("configuring WebAuthn: %w", err)
	}
	return &Handler{store: store, sessions: sessions, wa: wa, pending: map[string]pendingCeremony{}}, nil
}

// waUser adapts a stored user to the WebAuthn library.
type waUser struct {
	pubKey string
	User
}

func (u waUser) WebAuthnID() []byte {
	id, _ := hex.DecodeString(u.pubKey)
	return id
}
func (u waUser) WebAuthnName() string        { return "dl_conn " + auth.TokenPrefix(u.pubKey) }
func (u waUser) WebAuthnDisplayName() string { return u.WebAuthnName() }
func (u waUser) WebAuthnCredentials() []webauthn.Credential {
	out := make([]webauthn.Credential, len(u.Credentials))
	for i, c := range u.Credentials {
		out[i] = c.Data
	}
	return out
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	action := strings.TrimPrefix(r.URL.Path, auth.PasskeyPath)
	if action == "" {
		h.page(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		fail(w, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	// A JSON body forces a CORS preflight, which is never granted here, so
	// another origin cannot drive these endpoints from a browser.
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
		fail(w, http.StatusUnsupportedMediaType, "json_required")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	switch action {
	case "login/begin":
		h.withSession(w, r, h.loginBegin)
	case "login/finish":
		h.withSession(w, r, h.loginFinish)
	case "recover":
		h.withSession(w, r, h.recover)
	case "register/begin":
		h.registerBegin(w, r)
	case "register/finish":
		h.registerFinish(w, r)
	default:
		fail(w, http.StatusNotFound, "not_found")
	}
}

// withSession runs next for a caller already past the Nostr login.
func (h *Handler) withSession(w http.ResponseWriter, r *http.Request, next func(http.ResponseWriter, *http.Request, auth.Session)) {
	s, ok := h.sessions.Current(r)
	if !ok {
		fail(w, http.StatusUnauthorized, "no_session")
		return
	}
	next(w, r, s)
}

func (h *Handler) loginBegin(w http.ResponseWriter, _ *http.Request, s auth.Session) {
	u, err := h.store.User(s.PubKey)
	if err != nil {
		internalError(w, err)
		return
	}
	if len(u.Credentials) == 0 {
		fail(w, http.StatusConflict, "no_passkey")
		return
	}
	options, sd, err := h.wa.BeginLogin(waUser{s.PubKey, u}, webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		internalError(w, err)
		return
	}
	h.put(s.ID, sd)
	reply(w, options)
}

func (h *Handler) loginFinish(w http.ResponseWriter, r *http.Request, s auth.Session) {
	sd, ok := h.take(s.ID)
	if !ok {
		fail(w, http.StatusBadRequest, "expired")
		return
	}
	u, err := h.store.User(s.PubKey)
	if err != nil {
		internalError(w, err)
		return
	}
	parsed, err := protocol.ParseCredentialRequestResponseBody(r.Body)
	if err != nil {
		h.rejected(w, r, s, err)
		return
	}
	cred, err := h.wa.ValidateLogin(waUser{s.PubKey, u}, sd, parsed)
	if err == nil && cred.Authenticator.CloneWarning {
		err = errors.New("signature counter went backwards (cloned authenticator?)")
	}
	if err != nil {
		h.rejected(w, r, s, err)
		return
	}
	// Before the session is raised, so a passkey revoked meanwhile fails.
	if err := h.store.RecordUse(s.PubKey, *cred); err != nil {
		h.rejected(w, r, s, err)
		return
	}
	h.verified(w, r, s, Credential{Data: *cred}.ID())
}

func (h *Handler) recover(w http.ResponseWriter, r *http.Request, s auth.Session) {
	var body struct {
		Code string `json:"code"`
	}
	if json.NewDecoder(r.Body).Decode(&body) != nil {
		fail(w, http.StatusBadRequest, "bad_request")
		return
	}
	ok, err := h.store.UseRecovery(s.PubKey, body.Code)
	if err != nil {
		internalError(w, err)
		return
	}
	if !ok {
		h.rejected(w, r, s, errors.New("wrong recovery code"))
		return
	}
	log.Printf("passkey: recovery code used: pubkey=%s", auth.TokenPrefix(s.PubKey))
	h.verified(w, r, s, RecoveryCredentialID)
}

// verified raises the session and answers the page.
func (h *Handler) verified(w http.ResponseWriter, r *http.Request, s auth.Session, credentialID string) {
	if !h.sessions.MarkVerified(w, r, s.ID, credentialID) {
		fail(w, http.StatusUnauthorized, "no_session")
		return
	}
	log.Printf("passkey: verified: pubkey=%s remote=%s", auth.TokenPrefix(s.PubKey), h.sessions.IPForLog(r))
	reply(w, map[string]bool{"ok": true})
}

func (h *Handler) rejected(w http.ResponseWriter, r *http.Request, s auth.Session, err error) {
	log.Printf("passkey: rejected: pubkey=%s remote=%s reason=%q",
		auth.TokenPrefix(s.PubKey), h.sessions.IPForLog(r), err.Error())
	fail(w, http.StatusForbidden, "rejected")
}

// registerBegin needs no session: the enrollment code, issued by the CLI on
// the host, is the authorization. Registering grants no access by itself;
// using the passkey still takes that user's Nostr login.
func (h *Handler) registerBegin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Code string `json:"code"`
	}
	if json.NewDecoder(r.Body).Decode(&body) != nil {
		fail(w, http.StatusBadRequest, "bad_request")
		return
	}
	e, u, ok := h.enrollment(w, body.Code)
	if !ok {
		return
	}
	options, sd, err := h.wa.BeginRegistration(u,
		webauthn.WithExclusions(webauthn.Credentials(u.WebAuthnCredentials()).CredentialDescriptors()))
	if err != nil {
		internalError(w, err)
		return
	}
	h.put(e.Hash, sd)
	reply(w, options)
}

func (h *Handler) registerFinish(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Code       string          `json:"code"`
		Credential json.RawMessage `json:"credential"`
	}
	if json.NewDecoder(r.Body).Decode(&body) != nil {
		fail(w, http.StatusBadRequest, "bad_request")
		return
	}
	e, u, ok := h.enrollment(w, body.Code)
	if !ok {
		return
	}
	sd, ok := h.take(e.Hash)
	if !ok {
		fail(w, http.StatusBadRequest, "expired")
		return
	}
	parsed, err := protocol.ParseCredentialCreationResponseBytes(body.Credential)
	var cred *webauthn.Credential
	if err == nil {
		cred, err = h.wa.CreateCredential(u, sd, parsed)
	}
	var codes []string
	if err == nil {
		codes, err = h.store.CompleteEnrollment(body.Code, *cred)
	}
	if err != nil {
		log.Printf("passkey: registration rejected: pubkey=%s reason=%q", auth.TokenPrefix(e.PubKey), err.Error())
		fail(w, http.StatusForbidden, "rejected")
		return
	}
	log.Printf("passkey: registered: pubkey=%s name=%q", auth.TokenPrefix(e.PubKey), e.Name)
	reply(w, map[string]any{"ok": true, "recoveryCodes": codes})
}

func (h *Handler) enrollment(w http.ResponseWriter, code string) (Enrollment, waUser, bool) {
	e, err := h.store.Enrollment(code)
	if errors.Is(err, ErrInvalidCode) {
		fail(w, http.StatusForbidden, "invalid_code")
		return e, waUser{}, false
	}
	var u User
	if err == nil {
		u, err = h.store.User(e.PubKey)
	}
	if err != nil {
		internalError(w, err)
		return e, waUser{}, false
	}
	return e, waUser{e.PubKey, u}, true
}

func (h *Handler) put(key string, sd *webauthn.SessionData) {
	now := time.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	for k, p := range h.pending {
		if now.After(p.expires) {
			delete(h.pending, k)
		}
	}
	h.pending[key] = pendingCeremony{data: *sd, expires: now.Add(ceremonyTTL)}
}

// take returns and removes a ceremony: a challenge is answered at most once.
func (h *Handler) take(key string) (webauthn.SessionData, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	p, ok := h.pending[key]
	delete(h.pending, key)
	return p.data, ok && time.Now().Before(p.expires)
}

// page serves the document; web/js/passkey.js does the rest.
func (h *Handler) page(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	embed := h.sessions.EmbedOrigin()
	ancestors := "frame-ancestors 'none'"
	if embed != "" {
		ancestors = auth.FrameAncestors(embed)
	}
	hd := w.Header()
	hd.Set("Content-Type", "text/html; charset=utf-8")
	hd.Set("Cache-Control", "no-store")
	hd.Set("Referrer-Policy", "no-referrer")
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; "+
		"font-src 'self'; img-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'none'; "+ancestors)
	_, _ = fmt.Fprintf(w, `<!doctype html>
<html lang="pt-BR">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="dl-conn-embed-origin" content="%s">
<title>dl_conn</title>
<link rel="stylesheet" href="/style.css">
<script type="module" src="/js/passkey.js"></script>
</head>
<body><main id="passkey" class="passkey-page"></main></body>
</html>
`, html.EscapeString(embed))
}

func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code})
}

func internalError(w http.ResponseWriter, err error) {
	log.Printf("passkey: %v", err)
	fail(w, http.StatusInternalServerError, "internal")
}
