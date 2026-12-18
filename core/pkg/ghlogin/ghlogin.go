// Package ghlogin connects a person's GitHub account to the server, for
// features that act as that person (GitHub Copilot). It implements the OAuth
// device flow (RFC 8628) against github.com or GitHub Enterprise: the server
// shows a short code, the person enters it at github.com/login/device, and
// the server receives a user token. It needs an OAuth app or GitHub App of
// the customer's own with device flow enabled; no client secret is needed.
//
// Standard library only.
package ghlogin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Errors while waiting for the person to approve.
var (
	ErrPending  = errors.New("ghlogin: waiting for you to enter the code on GitHub")
	ErrSlowDown = errors.New("ghlogin: polling too fast")
	ErrExpired  = errors.New("ghlogin: the code expired; start again")
	ErrDenied   = errors.New("ghlogin: the request was cancelled on GitHub")
)

// Device runs the device flow for one OAuth app or GitHub App.
type Device struct {
	ClientID string
	Scope    string       // for an OAuth app, e.g. "read:user"; a GitHub App takes none
	BaseURL  string       // default https://github.com
	Client   *http.Client // default: 30 s timeout
}

// Code is what the person needs to approve the sign-in.
type Code struct {
	DeviceCode      string `json:"-"`
	UserCode        string `json:"userCode"`
	VerificationURI string `json:"verificationUri"`
	ExpiresIn       int    `json:"expiresIn"` // seconds
	Interval        int    `json:"interval"`  // seconds between polls
}

func (d Device) base() string {
	if d.BaseURL == "" {
		return "https://github.com"
	}
	return strings.TrimRight(d.BaseURL, "/")
}

func client(c *http.Client) *http.Client {
	if c != nil {
		return c
	}
	return &http.Client{Timeout: 30 * time.Second}
}

func (d Device) post(ctx context.Context, path string, form url.Values, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.base()+path, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := client(d.Client).Do(req)
	if err != nil {
		return fmt.Errorf("ghlogin: GitHub is not reachable: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("ghlogin: GitHub returned %s", resp.Status)
	}
	return json.Unmarshal(raw, out)
}

// Start asks GitHub for a code to show the person.
func (d Device) Start(ctx context.Context) (Code, error) {
	if strings.TrimSpace(d.ClientID) == "" {
		return Code{}, errors.New("ghlogin: no GitHub app is set up for sign-in (OPRELEASE_GITHUB_CLIENT_ID)")
	}
	form := url.Values{"client_id": {d.ClientID}}
	if d.Scope != "" {
		form.Set("scope", d.Scope)
	}
	var out struct {
		DeviceCode      string `json:"device_code"`
		UserCode        string `json:"user_code"`
		VerificationURI string `json:"verification_uri"`
		ExpiresIn       int    `json:"expires_in"`
		Interval        int    `json:"interval"`
		Error           string `json:"error"`
		Description     string `json:"error_description"`
	}
	if err := d.post(ctx, "/login/device/code", form, &out); err != nil {
		return Code{}, err
	}
	if out.Error != "" || out.DeviceCode == "" {
		return Code{}, fmt.Errorf("ghlogin: GitHub refused the sign-in: %s %s", out.Error, out.Description)
	}
	if out.Interval <= 0 {
		out.Interval = 5
	}
	return Code{DeviceCode: out.DeviceCode, UserCode: out.UserCode, VerificationURI: out.VerificationURI,
		ExpiresIn: out.ExpiresIn, Interval: out.Interval}, nil
}

// Poll asks once whether the person approved. It returns the token, or
// ErrPending, ErrSlowDown, ErrExpired or ErrDenied.
func (d Device) Poll(ctx context.Context, deviceCode string) (string, error) {
	var out struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	form := url.Values{"client_id": {d.ClientID}, "device_code": {deviceCode},
		"grant_type": {"urn:ietf:params:oauth:grant-type:device_code"}}
	if err := d.post(ctx, "/login/oauth/access_token", form, &out); err != nil {
		return "", err
	}
	switch out.Error {
	case "":
		if out.AccessToken == "" {
			return "", errors.New("ghlogin: GitHub returned no token")
		}
		return out.AccessToken, nil
	case "authorization_pending":
		return "", ErrPending
	case "slow_down":
		return "", ErrSlowDown
	case "expired_token":
		return "", ErrExpired
	case "access_denied":
		return "", ErrDenied
	}
	return "", fmt.Errorf("ghlogin: GitHub refused the sign-in: %s %s", out.Error, out.Description)
}

// CheckTokenType refuses tokens GitHub Copilot does not accept: classic
// personal access tokens (ghp_). User tokens from an OAuth app (gho_) or a
// GitHub App (ghu_) and fine-grained personal access tokens (github_pat_) work.
func CheckTokenType(tok string) error {
	tok = strings.TrimSpace(tok)
	switch {
	case tok == "":
		return errors.New("ghlogin: paste a token")
	case strings.HasPrefix(tok, "ghp_"):
		return errors.New("ghlogin: classic personal access tokens (ghp_) do not work with Copilot; make a fine-grained token (github_pat_) with the Copilot Requests permission")
	case strings.HasPrefix(tok, "gho_"), strings.HasPrefix(tok, "ghu_"), strings.HasPrefix(tok, "github_pat_"):
		return nil
	}
	return errors.New("ghlogin: this does not look like a GitHub user token (gho_, ghu_ or github_pat_)")
}

// User returns the GitHub login the token belongs to. apiURL defaults to
// https://api.github.com.
func User(ctx context.Context, apiURL, token string, c *http.Client) (string, error) {
	if apiURL == "" {
		apiURL = "https://api.github.com"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(apiURL, "/")+"/user", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(token))
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := client(c).Do(req)
	if err != nil {
		return "", fmt.Errorf("ghlogin: GitHub is not reachable: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return "", errors.New("ghlogin: GitHub did not accept this token")
	}
	if resp.StatusCode/100 != 2 {
		return "", fmt.Errorf("ghlogin: GitHub returned %s", resp.Status)
	}
	var u struct {
		Login string `json:"login"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&u); err != nil || u.Login == "" {
		return "", errors.New("ghlogin: GitHub did not say who this token belongs to")
	}
	return u.Login, nil
}
