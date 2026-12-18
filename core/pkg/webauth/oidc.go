package webauth

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// OIDC is single sign-on with any OpenID Connect provider: Microsoft Entra
// ID, Okta, Google Workspace, Auth0, Keycloak, Dex, ... It uses the
// authorization code flow with PKCE, checks the ID token's signature against
// the provider's published keys (RS256/384/512, ES256/384), its issuer,
// audience, expiry and nonce. Standard library only.
//
// The login is taken from LoginClaim (preferred_username by default, then
// email) and groups from GroupsClaim; groups map to roles on the Admin page.
type OIDC struct {
	Issuer       string   // e.g. https://login.microsoftonline.com/<tenant>/v2.0
	ClientID     string   // the app registered with the provider
	ClientSecret string   // "" for a public client (PKCE only)
	RedirectURL  string   // absolute URL of /auth/oidc/callback
	Scopes       []string // default openid profile email (add "groups" where the provider needs it)
	LoginClaim   string   // default preferred_username
	GroupsClaim  string   // default groups
	// Who may sign in, besides the logins allowed by the Authenticator:
	// members of AllowedGroups, or everyone the provider lets through.
	AllowedGroups []string
	AllowAll      bool
	Client        *http.Client
	Now           func() time.Time

	mu       sync.Mutex
	meta     *oidcMeta
	keys     map[string]crypto.PublicKey
	keysAt   time.Time
	metaErr  error
	metaWhen time.Time
}

type oidcMeta struct {
	Issuer        string `json:"issuer"`
	AuthEndpoint  string `json:"authorization_endpoint"`
	TokenEndpoint string `json:"token_endpoint"`
	JWKSURI       string `json:"jwks_uri"`
	EndSession    string `json:"end_session_endpoint"`
}

const oidcCookie = "oprelease_oidc"

func (o *OIDC) now() time.Time {
	if o.Now != nil {
		return o.Now()
	}
	return time.Now()
}

func (o *OIDC) client() *http.Client {
	if o.Client != nil {
		return o.Client
	}
	return &http.Client{Timeout: 15 * time.Second}
}

func (o *OIDC) getJSON(ctx context.Context, u string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := o.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s returned %s", u, resp.Status)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(v)
}

// discover reads the provider's metadata once (retrying failures after 30 s).
func (o *OIDC) discover(ctx context.Context) (*oidcMeta, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.meta != nil {
		return o.meta, nil
	}
	if o.metaErr != nil && o.now().Sub(o.metaWhen) < 30*time.Second {
		return nil, o.metaErr
	}
	var m oidcMeta
	err := o.getJSON(ctx, strings.TrimRight(o.Issuer, "/")+"/.well-known/openid-configuration", &m)
	if err == nil && (m.AuthEndpoint == "" || m.TokenEndpoint == "" || m.JWKSURI == "") {
		err = errors.New("the provider's metadata is incomplete")
	}
	if err == nil && strings.TrimRight(m.Issuer, "/") != strings.TrimRight(o.Issuer, "/") {
		err = fmt.Errorf("the provider says its issuer is %q, not %q", m.Issuer, o.Issuer)
	}
	if err != nil {
		o.metaErr, o.metaWhen = err, o.now()
		return nil, err
	}
	o.meta = &m
	return o.meta, nil
}

// key returns the provider's signing key kid, refreshing the key set when
// the kid is new (providers rotate keys), at most once a minute.
func (o *OIDC) key(ctx context.Context, m *oidcMeta, kid string) (crypto.PublicKey, error) {
	o.mu.Lock()
	k, ok := o.keys[kid]
	fresh := o.now().Sub(o.keysAt) < time.Minute
	o.mu.Unlock()
	if ok {
		return k, nil
	}
	if fresh && o.keys != nil {
		return nil, fmt.Errorf("unknown signing key %q", kid)
	}
	var set struct {
		Keys []struct {
			Kty, Kid, Use, N, E, Crv, X, Y string
		} `json:"keys"`
	}
	if err := o.getJSON(ctx, m.JWKSURI, &set); err != nil {
		return nil, err
	}
	keys := map[string]crypto.PublicKey{}
	b64 := func(s string) *big.Int {
		b, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(s, "="))
		if err != nil {
			return nil
		}
		return new(big.Int).SetBytes(b)
	}
	for _, j := range set.Keys {
		if j.Use != "" && j.Use != "sig" {
			continue
		}
		switch j.Kty {
		case "RSA":
			n, e := b64(j.N), b64(j.E)
			if n != nil && e != nil && e.IsInt64() {
				keys[j.Kid] = &rsa.PublicKey{N: n, E: int(e.Int64())}
			}
		case "EC":
			var c elliptic.Curve
			switch j.Crv {
			case "P-256":
				c = elliptic.P256()
			case "P-384":
				c = elliptic.P384()
			}
			x, y := b64(j.X), b64(j.Y)
			if c != nil && x != nil && y != nil {
				keys[j.Kid] = &ecdsa.PublicKey{Curve: c, X: x, Y: y}
			}
		}
	}
	o.mu.Lock()
	o.keys, o.keysAt = keys, o.now()
	o.mu.Unlock()
	if k, ok := keys[kid]; ok {
		return k, nil
	}
	return nil, fmt.Errorf("unknown signing key %q", kid)
}

// verify checks an ID token and returns its claims.
func (o *OIDC) verify(ctx context.Context, m *oidcMeta, raw, nonce string) (map[string]any, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return nil, errors.New("the ID token is malformed")
	}
	hb, err1 := base64.RawURLEncoding.DecodeString(parts[0])
	pb, err2 := base64.RawURLEncoding.DecodeString(parts[1])
	sig, err3 := base64.RawURLEncoding.DecodeString(parts[2])
	if err1 != nil || err2 != nil || err3 != nil {
		return nil, errors.New("the ID token is malformed")
	}
	var hdr struct{ Alg, Kid string }
	if json.Unmarshal(hb, &hdr) != nil {
		return nil, errors.New("the ID token header is malformed")
	}
	var h crypto.Hash
	switch hdr.Alg {
	case "RS256", "ES256":
		h = crypto.SHA256
	case "RS384", "ES384":
		h = crypto.SHA384
	case "RS512":
		h = crypto.SHA512
	default:
		return nil, fmt.Errorf("the ID token uses %q, which is not accepted", hdr.Alg) // never "none" or HMAC
	}
	key, err := o.key(ctx, m, hdr.Kid)
	if err != nil {
		return nil, err
	}
	d := h.New()
	d.Write([]byte(parts[0] + "." + parts[1]))
	sum := d.Sum(nil)
	switch k := key.(type) {
	case *rsa.PublicKey:
		if !strings.HasPrefix(hdr.Alg, "RS") || rsa.VerifyPKCS1v15(k, h, sum, sig) != nil {
			return nil, errors.New("the ID token signature is not valid")
		}
	case *ecdsa.PublicKey:
		n := (k.Curve.Params().BitSize + 7) / 8
		if !strings.HasPrefix(hdr.Alg, "ES") || len(sig) != 2*n ||
			!ecdsa.Verify(k, sum, new(big.Int).SetBytes(sig[:n]), new(big.Int).SetBytes(sig[n:])) {
			return nil, errors.New("the ID token signature is not valid")
		}
	default:
		return nil, errors.New("unsupported key")
	}
	var c map[string]any
	dec := json.NewDecoder(strings.NewReader(string(pb)))
	dec.UseNumber()
	if dec.Decode(&c) != nil {
		return nil, errors.New("the ID token claims are malformed")
	}
	if iss, _ := c["iss"].(string); strings.TrimRight(iss, "/") != strings.TrimRight(m.Issuer, "/") {
		return nil, errors.New("the ID token is from another issuer")
	}
	var aud []string
	switch v := c["aud"].(type) {
	case string:
		aud = []string{v}
	case []any:
		for _, x := range v {
			if s, ok := x.(string); ok {
				aud = append(aud, s)
			}
		}
	}
	if !slices.Contains(aud, o.ClientID) {
		return nil, errors.New("the ID token is for another application")
	}
	if azp, ok := c["azp"].(string); ok && len(aud) > 1 && azp != o.ClientID {
		return nil, errors.New("the ID token was issued to another application")
	}
	num := func(k string) int64 {
		if n, ok := c[k].(json.Number); ok {
			v, _ := n.Int64()
			return v
		}
		return 0
	}
	now := o.now().Unix()
	if exp := num("exp"); exp == 0 || now > exp+60 {
		return nil, errors.New("the ID token has expired")
	}
	if nbf := num("nbf"); nbf != 0 && now+60 < nbf {
		return nil, errors.New("the ID token is not valid yet")
	}
	if n, _ := c["nonce"].(string); subtle.ConstantTimeCompare([]byte(n), []byte(nonce)) != 1 {
		return nil, errors.New("the ID token does not belong to this sign-in")
	}
	return c, nil
}

func (o *OIDC) loginFrom(c map[string]any) string {
	for _, k := range []string{o.LoginClaim, "preferred_username", "email"} {
		if k == "" {
			continue
		}
		if v, _ := c[k].(string); strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func (o *OIDC) groupsFrom(c map[string]any) []string {
	k := o.GroupsClaim
	if k == "" {
		k = "groups"
	}
	out := []string{}
	switch v := c[k].(type) {
	case []any:
		for _, x := range v {
			if s, ok := x.(string); ok && s != "" {
				out = append(out, strings.TrimPrefix(s, "/")) // Keycloak writes "/team"
			}
		}
	case string:
		for _, s := range strings.Fields(strings.ReplaceAll(v, ",", " ")) {
			out = append(out, strings.TrimPrefix(s, "/"))
		}
	}
	return out
}

// permits reports whether the provider-side membership lets someone in.
func (o *OIDC) permits(groups []string) bool {
	if o.AllowAll {
		return true
	}
	for _, g := range groups {
		if slices.Contains(o.AllowedGroups, g) {
			return true
		}
	}
	return false
}

type oidcFlow struct {
	State, Nonce, Verifier string
	Exp                    int64
}

func randomString() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// OIDCLogin starts single sign-on (GET /auth/oidc/login).
func (a *Authenticator) OIDCLogin(w http.ResponseWriter, r *http.Request) {
	o := a.OIDC
	if o == nil {
		http.NotFound(w, r)
		return
	}
	m, err := o.discover(r.Context())
	if err != nil {
		signInFailed(w, http.StatusBadGateway, "The sign-in provider could not be reached ("+err.Error()+"). Please try again in a minute.")
		return
	}
	f := oidcFlow{State: randomString(), Nonce: randomString(), Verifier: randomString(), Exp: a.now().Add(10 * time.Minute).Unix()}
	raw, _ := json.Marshal(f)
	http.SetCookie(w, a.cookie(oidcCookie, a.sign(raw), 600))
	ch := sha256.Sum256([]byte(f.Verifier))
	scopes := o.Scopes
	if len(scopes) == 0 {
		scopes = []string{"openid", "profile", "email"}
	}
	q := url.Values{"response_type": {"code"}, "client_id": {o.ClientID}, "redirect_uri": {o.RedirectURL},
		"scope": {strings.Join(scopes, " ")}, "state": {f.State}, "nonce": {f.Nonce},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(ch[:])}, "code_challenge_method": {"S256"}}
	sep := "?"
	if strings.Contains(m.AuthEndpoint, "?") {
		sep = "&"
	}
	http.Redirect(w, r, m.AuthEndpoint+sep+q.Encode(), http.StatusFound)
}

// OIDCCallback completes single sign-on (GET /auth/oidc/callback).
func (a *Authenticator) OIDCCallback(w http.ResponseWriter, r *http.Request) {
	o := a.OIDC
	if o == nil {
		http.NotFound(w, r)
		return
	}
	var f oidcFlow
	ck, err := r.Cookie(oidcCookie)
	if err == nil {
		err = a.unsign(ck.Value, &f)
	}
	got := r.URL.Query().Get("state")
	if err != nil || f.State == "" || a.now().Unix() > f.Exp || subtle.ConstantTimeCompare([]byte(f.State), []byte(got)) != 1 {
		signInFailed(w, http.StatusBadRequest, "The sign-in took too long or was started in another tab. Please try again.")
		return
	}
	http.SetCookie(w, a.cookie(oidcCookie, "", -1))
	if e := r.URL.Query().Get("error"); e != "" {
		signInFailed(w, http.StatusUnauthorized, "The sign-in provider did not sign you in ("+e+").")
		return
	}
	m, err := o.discover(r.Context())
	if err != nil {
		signInFailed(w, http.StatusBadGateway, "The sign-in provider could not be reached. Please try again in a minute.")
		return
	}
	form := url.Values{"grant_type": {"authorization_code"}, "code": {r.URL.Query().Get("code")},
		"redirect_uri": {o.RedirectURL}, "client_id": {o.ClientID}, "code_verifier": {f.Verifier}}
	req, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, m.TokenEndpoint, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if o.ClientSecret != "" {
		req.SetBasicAuth(url.QueryEscape(o.ClientID), url.QueryEscape(o.ClientSecret))
	}
	resp, err := o.client().Do(req)
	if err != nil {
		signInFailed(w, http.StatusBadGateway, "The sign-in provider could not be reached. Please try again in a minute.")
		return
	}
	defer resp.Body.Close()
	var tok struct {
		IDToken string `json:"id_token"`
		Error   string `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&tok)
	if resp.StatusCode/100 != 2 || tok.IDToken == "" {
		signInFailed(w, http.StatusUnauthorized, "The sign-in provider did not confirm the sign-in. Please try again.")
		return
	}
	claims, err := o.verify(r.Context(), m, tok.IDToken, f.Nonce)
	if err != nil {
		signInFailed(w, http.StatusUnauthorized, "The sign-in could not be verified: "+err.Error()+".")
		return
	}
	id := Identity{Login: o.loginFrom(claims), Via: "oidc", Groups: o.groupsFrom(claims)}
	id.Name, _ = claims["name"].(string)
	if id.Login == "" {
		signInFailed(w, http.StatusUnauthorized, "The sign-in provider did not say who you are (no "+o.LoginClaim+" or email claim).")
		return
	}
	if !a.allowedID(id) {
		signInFailed(w, http.StatusForbidden, "The account "+id.Login+" does not have access to this console. Ask the person who runs it to add you or your group.")
		return
	}
	a.startSession(w, r, id)
}

// unsign checks a value made by sign and decodes its JSON payload.
func (a *Authenticator) unsign(v string, out any) error {
	p, s, ok := strings.Cut(v, ".")
	if !ok {
		return ErrNoSession
	}
	payload, err1 := base64.RawURLEncoding.DecodeString(p)
	if err1 != nil || subtle.ConstantTimeCompare([]byte(a.sign(payload)), []byte(p+"."+s)) != 1 {
		return ErrNoSession
	}
	return json.Unmarshal(payload, out)
}
