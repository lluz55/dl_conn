package auth

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"mime"
	"net/http"
	"net/url"
)

// ticketFrom returns the session ticket of a POST to /auth, "" if there is
// none. The body stays readable for the token path.
func ticketFrom(r *http.Request) (ticket, next string) {
	const maxBody = 8 << 10
	if r.Method != http.MethodPost || r.Body == nil || r.ContentLength > maxBody {
		return "", ""
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody))
	r.Body = io.NopCloser(bytes.NewReader(body))
	if err != nil {
		return "", ""
	}
	switch mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mediaType {
	case "application/json":
		var in struct {
			Ticket string `json:"ticket"`
			Next   string `json:"next"`
		}
		if json.Unmarshal(body, &in) != nil {
			return "", ""
		}
		return in.Ticket, in.Next
	case "application/x-www-form-urlencoded":
		form, err := url.ParseQuery(string(body))
		if err != nil {
			return "", ""
		}
		return form.Get("ticket"), form.Get("next")
	}
	return "", ""
}

// redeemTicket opens the session of a paired device. A frame on the embedding
// origin gets the embed cookie instead of the main one.
func (h *AuthHandler) redeemTicket(w http.ResponseWriter, r *http.Request, ticket, next string) {
	value, device, location, ok := h.tickets.Redeem(r, ticket, SafeRedirect(next))
	if !ok {
		if !h.failures.allow(clientKey(r)) {
			AllowTooManyRequests(w)
			return
		}
		log.Printf("auth failed: remote=%s reason=invalid session ticket", h.sessions.logRequestIP(r))
		switch {
		case h.sessions.EmbedRedemption(r):
			WriteFrameAuthRequired(w, h.sessions.EmbedOrigin(), next)
		case IsFormSubmission(r):
			RedirectToLogin(w, r, next)
		default:
			http.Error(w, "invalid or expired ticket", http.StatusUnauthorized)
		}
		return
	}
	h.sessions.AddDeviceSession(r, value, device)
	if h.sessions.EmbedRedemption(r) {
		h.sessions.SetEmbedCookie(w, value)
	} else {
		h.sessions.SetDeviceCookie(w, value)
	}
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, SafeRedirect(location), http.StatusSeeOther)
}

// SetDeviceCookie writes the cookie of a paired device's session.
func (sm *SessionManager) SetDeviceCookie(w http.ResponseWriter, value string) {
	http.SetCookie(w, &http.Cookie{Name: DeviceCookieName, Value: value, Path: "/", HttpOnly: true,
		Secure: true, SameSite: http.SameSiteLaxMode, Partitioned: sm.partitioned})
}

// ClearDeviceCookie removes the cookie of a paired device's session.
func (sm *SessionManager) ClearDeviceCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: DeviceCookieName, Path: "/", HttpOnly: true, Secure: true,
		SameSite: http.SameSiteLaxMode, MaxAge: -1, Partitioned: sm.partitioned})
}
