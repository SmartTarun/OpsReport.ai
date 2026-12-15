package github

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	DefaultBaseURL = "https://github.com"
	DefaultAPIURL  = "https://api.github.com"
)

func apiDo(ctx context.Context, hc *http.Client, method, u, auth string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("github: %s %s: HTTP %d: %.300s", method, u, resp.StatusCode, raw)
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}

// ---- OAuth web login --------------------------------------------------------

// OAuth implements the GitHub OAuth web flow (works for OAuth Apps and for a
// GitHub App's user-to-server login).
type OAuth struct {
	ClientID     string
	ClientSecret string
	BaseURL      string // default https://github.com
	APIURL       string // default https://api.github.com
	HTTP         *http.Client
}

func (o OAuth) base() string { return strings.TrimRight(or(o.BaseURL, DefaultBaseURL), "/") }
func (o OAuth) api() string  { return strings.TrimRight(or(o.APIURL, DefaultAPIURL), "/") }

// AuthorizeURL is where the browser is sent to sign in.
func (o OAuth) AuthorizeURL(state, redirectURI string) string {
	q := url.Values{"client_id": {o.ClientID}, "state": {state}, "redirect_uri": {redirectURI}, "scope": {"read:user"}}
	return o.base() + "/login/oauth/authorize?" + q.Encode()
}

// Exchange trades the callback code for a user access token.
func (o OAuth) Exchange(ctx context.Context, code, redirectURI string) (string, error) {
	form := url.Values{"client_id": {o.ClientID}, "client_secret": {o.ClientSecret}, "code": {code}, "redirect_uri": {redirectURI}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.base()+"/login/oauth/access_token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	hc := o.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var out struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out); err != nil {
		return "", fmt.Errorf("github: oauth token response: %w", err)
	}
	if out.AccessToken == "" {
		return "", fmt.Errorf("github: oauth exchange failed: %s %s", out.Error, out.Description)
	}
	return out.AccessToken, nil
}

// User is the signed-in GitHub user.
type User struct {
	Login string `json:"login"`
	ID    int64  `json:"id"`
	Name  string `json:"name"`
}

// CurrentUser returns the user that owns token.
func (o OAuth) CurrentUser(ctx context.Context, token string) (User, error) {
	var u User
	err := apiDo(ctx, o.HTTP, http.MethodGet, o.api()+"/user", "Bearer "+token, nil, &u)
	if err == nil && u.Login == "" {
		err = errors.New("github: /user returned no login")
	}
	return u, err
}

// ---- Tokens for API calls and checkout ---------------------------------------

// TokenSource yields a token for the GitHub API and git over HTTPS.
type TokenSource interface {
	Token(ctx context.Context) (string, error)
}

// StaticToken is a fixed token (PAT, or tests).
type StaticToken string

func (s StaticToken) Token(context.Context) (string, error) { return string(s), nil }

// AppInstallation mints and caches GitHub App installation tokens.
type AppInstallation struct {
	AppID          int64
	InstallationID int64
	Key            *rsa.PrivateKey
	APIURL         string
	HTTP           *http.Client
	Now            func() time.Time

	mu      sync.Mutex
	token   string
	expires time.Time
}

// ParseRSAPrivateKey reads a GitHub App private key (PKCS#1 or PKCS#8 PEM).
func ParseRSAPrivateKey(pemBytes []byte) (*rsa.PrivateKey, error) {
	blk, _ := pem.Decode(pemBytes)
	if blk == nil {
		return nil, errors.New("github: app key is not PEM")
	}
	if k, err := x509.ParsePKCS1PrivateKey(blk.Bytes); err == nil {
		return k, nil
	}
	k, err := x509.ParsePKCS8PrivateKey(blk.Bytes)
	if err != nil {
		return nil, err
	}
	rk, ok := k.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("github: app key is not RSA")
	}
	return rk, nil
}

func (a *AppInstallation) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

// JWT returns the app's RS256 JWT (valid 9 minutes, backdated 60s for clock skew).
func (a *AppInstallation) JWT() (string, error) {
	now := a.now()
	enc := base64.RawURLEncoding
	hdr := enc.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims, _ := json.Marshal(map[string]any{"iat": now.Add(-60 * time.Second).Unix(), "exp": now.Add(9 * time.Minute).Unix(), "iss": fmt.Sprint(a.AppID)})
	signing := hdr + "." + enc.EncodeToString(claims)
	h := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, a.Key, crypto.SHA256, h[:])
	if err != nil {
		return "", err
	}
	return signing + "." + enc.EncodeToString(sig), nil
}

// Token returns a cached installation token, refreshing it 5 minutes before expiry.
func (a *AppInstallation) Token(ctx context.Context) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.token != "" && a.now().Before(a.expires.Add(-5*time.Minute)) {
		return a.token, nil
	}
	jwt, err := a.JWT()
	if err != nil {
		return "", err
	}
	var out struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	u := fmt.Sprintf("%s/app/installations/%d/access_tokens", strings.TrimRight(or(a.APIURL, DefaultAPIURL), "/"), a.InstallationID)
	if err := apiDo(ctx, a.HTTP, http.MethodPost, u, "Bearer "+jwt, nil, &out); err != nil {
		return "", err
	}
	a.token, a.expires = out.Token, out.ExpiresAt
	return a.token, nil
}

// ---- Commit statuses -------------------------------------------------------

// Status is a commit status state.
type Status string

const (
	StatusPending Status = "pending"
	StatusSuccess Status = "success"
	StatusFailure Status = "failure"
	StatusError   Status = "error"
)

// Statuses posts commit statuses so the release outcome shows on the commit/PR.
type Statuses struct {
	APIURL  string
	Tokens  TokenSource
	Context string // default "oprelease"
	HTTP    *http.Client
}

// Set posts a status for sha in repo ("owner/name").
func (s Statuses) Set(ctx context.Context, repo, sha string, st Status, description, targetURL string) error {
	tok, err := s.Tokens.Token(ctx)
	if err != nil {
		return err
	}
	if len(description) > 140 {
		description = description[:137] + "..."
	}
	body := map[string]string{"state": string(st), "description": description, "context": or(s.Context, "oprelease")}
	if targetURL != "" {
		body["target_url"] = targetURL
	}
	u := strings.TrimRight(or(s.APIURL, DefaultAPIURL), "/") + "/repos/" + repo + "/statuses/" + sha
	return apiDo(ctx, s.HTTP, http.MethodPost, u, "Bearer "+tok, body, nil)
}

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
