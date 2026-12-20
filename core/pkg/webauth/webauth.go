// Package webauth is the open-core login for the Ops-release.ai server:
// single sign-on with any OpenID Connect provider (oidc.go), "Sign in with
// GitHub" (OAuth web flow, also used by the local demo login), an allowlist,
// and stateless HMAC-signed session cookies. Roles are package rbac; SAML and
// isolation between organisations are enterprise modules.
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
	"html/template"
	"net/http"
	"net/url"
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
	Login   string   `json:"login"`
	ID      int64    `json:"id,omitempty"`
	Name    string   `json:"name,omitempty"`
	Via     string   `json:"via,omitempty"`    // github | oidc | token
	Groups  []string `json:"groups,omitempty"` // from the identity provider (OIDC)
	Expires int64    `json:"exp"`              // unix seconds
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
	// Bearer checks a personal access token sent as "Authorization: Bearer
	// <token>" (the command-line tool) and returns its owner; nil = cookies
	// only. The owner must still be an allowed login.
	Bearer func(token string) (login string, ok bool)
	// OIDC, when set, is single sign-on with the customer's identity
	// provider. GitHub sign-in stays available when OAuth is configured.
	OIDC *OIDC
	// Known, when set, also lets in a login the server knows (one with a
	// role assigned on the Admin page) without listing it in AllowedLogins,
	// whatever way it signs in.
	Known func(login string) bool
}

var ErrNoSession = errors.New("webauth: no valid session")

func (a *Authenticator) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

// allowedID reports whether a session's identity may use the console.
func (a *Authenticator) allowedID(id Identity) bool {
	if a.allowed(id.Login) {
		return true
	}
	// A login an admin gave a role on the Admin page is let in: that is how
	// a new person joins without a server setting or a restart.
	if a.Known != nil && a.Known(id.Login) {
		return true
	}
	return id.Via == "oidc" && a.OIDC != nil && a.OIDC.permits(id.Groups)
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
	if !a.allowedID(id) {
		return Identity{}, ErrNoSession
	}
	return id, nil
}

// FromRequest returns the request's session identity.
func (a *Authenticator) FromRequest(r *http.Request) (Identity, error) {
	if h := r.Header.Get("Authorization"); a.Bearer != nil && h != "" {
		tok, ok := strings.CutPrefix(h, "Bearer ")
		if !ok {
			return Identity{}, ErrNoSession
		}
		login, ok := a.Bearer(strings.TrimSpace(tok))
		if !ok || !(a.allowed(login) || (a.Known != nil && a.Known(login))) {
			return Identity{}, ErrNoSession
		}
		return Identity{Login: login, Via: "token", Expires: a.now().Add(time.Minute).Unix()}, nil
	}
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

// Login starts sign-in (GET /auth/login): single sign-on when it is set up,
// GitHub otherwise. ?with=github picks GitHub (or the local demo login).
func (a *Authenticator) Login(w http.ResponseWriter, r *http.Request) {
	if a.OIDC != nil && r.URL.Query().Get("with") != "github" {
		a.OIDCLogin(w, r)
		return
	}
	a.githubLogin(w, r)
}

// GitHubEnabled reports whether "Sign in with GitHub" is set up.
func (a *Authenticator) GitHubEnabled() bool { return a.OAuth.ClientID != "" }

func (a *Authenticator) githubLogin(w http.ResponseWriter, r *http.Request) {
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
		signInFailed(w, http.StatusBadRequest, "The sign-in took too long or was started in another tab. Please try again.")
		return
	}
	http.SetCookie(w, a.cookie(stateCookie, "", -1))
	tok, err := a.OAuth.Exchange(r.Context(), r.URL.Query().Get("code"), a.RedirectURL)
	if err != nil {
		signInFailed(w, http.StatusUnauthorized, "GitHub did not confirm the sign-in. Please try again.")
		return
	}
	u, err := a.OAuth.CurrentUser(r.Context(), tok)
	if err != nil {
		signInFailed(w, http.StatusBadGateway, "GitHub could not be reached to read your account. Please try again in a minute.")
		return
	}
	if !a.allowedID(Identity{Login: u.Login, Via: "github"}) {
		signInFailed(w, http.StatusForbidden, "The account "+u.Login+" does not have access to this console. Ask an admin to give you a role on the Admin page, or sign in with another account.")
		return
	}
	a.startSession(w, r, Identity{Login: u.Login, ID: u.ID, Via: "github"})
}

func (a *Authenticator) startSession(w http.ResponseWriter, r *http.Request, id Identity) {
	v, err := a.Issue(id)
	if err != nil {
		signInFailed(w, http.StatusInternalServerError, "The console could not start your session. Please try again.")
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
	// Another site must not sign people out: browsers send Origin on a POST.
	if o := r.Header.Get("Origin"); o != "" {
		if u, err := url.Parse(o); err != nil || u.Host != r.Host {
			http.Error(w, "sign out from this site only", http.StatusForbidden)
			return
		}
	}
	http.SetCookie(w, a.cookie(SessionCookie, "", -1))
	w.WriteHeader(http.StatusNoContent)
}

// Me returns the signed-in identity (GET /api/me, behind Require).
func (a *Authenticator) Me(w http.ResponseWriter, r *http.Request) {
	id, _ := IdentityFrom(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{"login": id.Login, "id": id.ID, "name": id.Name, "via": id.Via, "groups": id.Groups})
}

// signInFailed shows a person why sign-in did not work, as a page with a
// way back, not a JSON error.
func signInFailed(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	_ = signInFailedPage.Execute(w, msg)
}

var signInFailedPage = template.Must(template.New("f").Parse(`<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Sign-in did not work · Ops-release.ai</title>
<style>body{font:16px/1.5 system-ui,sans-serif;background:#0f1419;color:#e6e6e6;display:grid;place-items:center;min-height:100vh;margin:0}
main{max-width:30rem;padding:2rem;background:#171d24;border-radius:12px}h1{font-size:1.3rem;margin:0 0 .5rem}a{color:#7cc4ff;margin-right:1rem}</style></head>
<body><main><h1>Sign-in did not work</h1><p>{{.}}</p><p><a href="/auth/login">Try again</a><a href="/">Start page</a></p></main></body></html>
`))

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
