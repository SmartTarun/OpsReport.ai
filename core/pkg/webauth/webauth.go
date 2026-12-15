// Package webauth is the open-core login for the Oprelease server: "Sign in
// with GitHub" (OAuth web flow), an allowlist of GitHub logins, and stateless
// HMAC-signed session cookies. Role-based access, SSO/SAML and multi-tenancy
// are enterprise modules and plug in behind Require.
package webauth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/github"
)

const (
	SessionCookie = "oprelease_session"
	stateCookie   = "oprelease_oauth_state"
)

// Identity is the signed-in user carried in the session.
type Identity struct {
	Login   string `json:"login"`
	ID      int64  `json:"id"`
	Expires int64  `json:"exp"` // unix seconds
}

// Authenticator wires GitHub OAuth to sessions.
type Authenticator struct {
	OAuth         github.OAuth
	RedirectURL   string   // absolute URL of /auth/callback
	AllowedLogins []string // GitHub logins allowed to sign in; empty = nobody (fail closed)
	SessionKey    []byte   // >= 32 bytes HMAC key
	SessionTTL    time.Duration
	SecureCookies bool // set Secure on cookies (true behind TLS)
	Now           func() time.Time
}

var ErrNoSession = errors.New("webauth: no valid session")

func (a *Authenticator) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

func (a *Authenticator) allowed(login string) bool {
	for _, l := range a.AllowedLogins {
		if strings.EqualFold(strings.TrimSpace(l), login) {
			return true
		}
	}
	return false
}

func (a *Authenticator) sign(payload []byte) string {
	m := hmac.New(sha256.New, a.SessionKey)
	m.Write(payload)
	return base64.RawURLEncoding.EncodeToString(payload) + "." + base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// Issue returns a signed session value for id.
func (a *Authenticator) Issue(id Identity) (string, error) {
	if len(a.SessionKey) < 32 {
		return "", errors.New("webauth: session key must be at least 32 bytes")
	}
	ttl := a.SessionTTL
	if ttl <= 0 {
		ttl = 12 * time.Hour
	}
	id.Expires = a.now().Add(ttl).Unix()
	b, _ := json.Marshal(id)
	return a.sign(b), nil
}

// Parse validates a session value.
func (a *Authenticator) Parse(v string) (Identity, error) {
	p, s, ok := strings.Cut(v, ".")
	if !ok || len(a.SessionKey) < 32 {
		return Identity{}, ErrNoSession
	}
	payload, err1 := base64.RawURLEncoding.DecodeString(p)
	sig, err2 := base64.RawURLEncoding.DecodeString(s)
	if err1 != nil || err2 != nil {
		return Identity{}, ErrNoSession
	}
	m := hmac.New(sha256.New, a.SessionKey)
	m.Write(payload)
	if !hmac.Equal(sig, m.Sum(nil)) {
		return Identity{}, ErrNoSession
	}
	var id Identity
	if json.Unmarshal(payload, &id) != nil || id.Login == "" || a.now().Unix() >= id.Expires {
		return Identity{}, ErrNoSession
	}
	// Re-check the allowlist so removing a login revokes live sessions.
	if !a.allowed(id.Login) {
		return Identity{}, ErrNoSession
	}
	return id, nil
}

// FromRequest returns the request's session identity.
func (a *Authenticator) FromRequest(r *http.Request) (Identity, error) {
	c, err := r.Cookie(SessionCookie)
	if err != nil {
		return Identity{}, ErrNoSession
	}
	return a.Parse(c.Value)
}

type ctxKey struct{}

// IdentityFrom returns the identity Require stored in ctx.
func IdentityFrom(ctx context.Context) (Identity, bool) {
	id, ok := ctx.Value(ctxKey{}).(Identity)
	return id, ok
}

// Require rejects requests without a valid session (401 JSON).
func (a *Authenticator) Require(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, err := a.FromRequest(r)
		if err != nil {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "sign in required", "login": "/auth/login"})
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, id)))
	})
}

func (a *Authenticator) cookie(name, value string, maxAge int) *http.Cookie {
	return &http.Cookie{Name: name, Value: value, Path: "/", MaxAge: maxAge, HttpOnly: true,
		Secure: a.SecureCookies, SameSite: http.SameSiteLaxMode}
}

// Login starts the OAuth flow (GET /auth/login).
func (a *Authenticator) Login(w http.ResponseWriter, r *http.Request) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		http.Error(w, "entropy", http.StatusInternalServerError)
		return
	}
	state := base64.RawURLEncoding.EncodeToString(b)
	http.SetCookie(w, a.cookie(stateCookie, state, 600))
	http.Redirect(w, r, a.OAuth.AuthorizeURL(state, a.RedirectURL), http.StatusFound)
}

// Callback completes the OAuth flow (GET /auth/callback).
func (a *Authenticator) Callback(w http.ResponseWriter, r *http.Request) {
	sc, err := r.Cookie(stateCookie)
	got := r.URL.Query().Get("state")
	if err != nil || got == "" || subtle.ConstantTimeCompare([]byte(sc.Value), []byte(got)) != 1 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid oauth state"})
		return
	}
	http.SetCookie(w, a.cookie(stateCookie, "", -1))
	tok, err := a.OAuth.Exchange(r.Context(), r.URL.Query().Get("code"), a.RedirectURL)
	if err != nil {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "github sign-in failed"})
		return
	}
	u, err := a.OAuth.CurrentUser(r.Context(), tok)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "could not read github user"})
		return
	}
	if !a.allowed(u.Login) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "github user " + u.Login + " is not allowed"})
		return
	}
	v, err := a.Issue(Identity{Login: u.Login, ID: u.ID})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	ttl := a.SessionTTL
	if ttl <= 0 {
		ttl = 12 * time.Hour
	}
	http.SetCookie(w, a.cookie(SessionCookie, v, int(ttl.Seconds())))
	http.Redirect(w, r, "/", http.StatusFound)
}

// Logout clears the session (POST /auth/logout).
func (a *Authenticator) Logout(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, a.cookie(SessionCookie, "", -1))
	w.WriteHeader(http.StatusNoContent)
}

// Me returns the signed-in identity (GET /api/me, behind Require).
func (a *Authenticator) Me(w http.ResponseWriter, r *http.Request) {
	id, _ := IdentityFrom(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{"login": id.Login, "id": id.ID})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
