package webauth

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// fakeIdP is a minimal OpenID provider: discovery, JWKS, authorize (which
// signs in a fixed user) and token, with PKCE checked.
type fakeIdP struct {
	srv                   *httptest.Server
	rsa                   *rsa.PrivateKey
	ec                    *ecdsa.PrivateKey
	alg                   string
	claims                map[string]any
	codes                 map[string][2]string // code -> nonce, challenge
	tamper, wrongAud, old bool
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func newIdP(t *testing.T) *fakeIdP {
	f := &fakeIdP{alg: "RS256", codes: map[string][2]string{}}
	f.rsa, _ = rsa.GenerateKey(rand.Reader, 2048)
	f.ec, _ = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	mux := http.NewServeMux()
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]string{"issuer": f.srv.URL, "authorization_endpoint": f.srv.URL + "/auth",
			"token_endpoint": f.srv.URL + "/token", "jwks_uri": f.srv.URL + "/jwks"})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		e := big.NewInt(int64(f.rsa.E)).Bytes()
		json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{
			{"kty": "RSA", "kid": "r1", "use": "sig", "n": b64(f.rsa.N.Bytes()), "e": b64(e)},
			{"kty": "EC", "kid": "e1", "crv": "P-256", "x": b64(f.ec.X.FillBytes(make([]byte, 32))), "y": b64(f.ec.Y.FillBytes(make([]byte, 32)))},
		}})
	})
	mux.HandleFunc("/auth", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("code_challenge_method") != "S256" || q.Get("client_id") != "console" {
			http.Error(w, "bad request", 400)
			return
		}
		code := "c" + q.Get("state")[:8]
		f.codes[code] = [2]string{q.Get("nonce"), q.Get("code_challenge")}
		http.Redirect(w, r, q.Get("redirect_uri")+"?code="+code+"&state="+url.QueryEscape(q.Get("state")), http.StatusFound)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		id, sec, _ := r.BasicAuth()
		c, ok := f.codes[r.Form.Get("code")]
		sum := sha256.Sum256([]byte(r.Form.Get("code_verifier")))
		if !ok || id != "console" || sec != "s3cret" || b64(sum[:]) != c[1] {
			w.WriteHeader(400)
			json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant"})
			return
		}
		delete(f.codes, r.Form.Get("code"))
		json.NewEncoder(w).Encode(map[string]string{"id_token": f.token(c[0]), "access_token": "x", "token_type": "Bearer"})
	})
	return f
}

func (f *fakeIdP) token(nonce string) string {
	aud := "console"
	if f.wrongAud {
		aud = "someone-else"
	}
	exp := time.Now().Add(5 * time.Minute)
	if f.old {
		exp = time.Now().Add(-10 * time.Minute)
	}
	c := map[string]any{"iss": f.srv.URL, "aud": aud, "exp": exp.Unix(), "iat": time.Now().Unix(), "nonce": nonce, "sub": "u-1"}
	for k, v := range f.claims {
		c[k] = v
	}
	kid := "r1"
	if f.alg == "ES256" {
		kid = "e1"
	}
	h, _ := json.Marshal(map[string]string{"alg": f.alg, "kid": kid, "typ": "JWT"})
	p, _ := json.Marshal(c)
	in := b64(h) + "." + b64(p)
	sum := sha256.Sum256([]byte(in))
	var sig []byte
	if f.alg == "ES256" {
		r, s, _ := ecdsa.Sign(rand.Reader, f.ec, sum[:])
		sig = append(r.FillBytes(make([]byte, 32)), s.FillBytes(make([]byte, 32))...)
	} else {
		sig, _ = rsa.SignPKCS1v15(rand.Reader, f.rsa, crypto.SHA256, sum[:])
	}
	if f.tamper {
		sig[0] ^= 1
	}
	return in + "." + b64(sig)
}

func TestOIDCSignIn(t *testing.T) {
	idp := newIdP(t)
	a := &Authenticator{AllowedLogins: []string{"lee@example.com"}, SessionKey: []byte(strings.Repeat("k", 32))}
	mux := http.NewServeMux()
	app := httptest.NewServer(mux)
	defer app.Close()
	a.OIDC = &OIDC{Issuer: idp.srv.URL, ClientID: "console", ClientSecret: "s3cret", RedirectURL: app.URL + "/auth/oidc/callback",
		AllowedGroups: []string{"fde"}}
	mux.HandleFunc("GET /auth/login", a.Login)
	mux.HandleFunc("GET /auth/oidc/callback", a.OIDCCallback)
	mux.Handle("GET /api/me", a.Require(http.HandlerFunc(a.Me)))
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("home")) })

	signIn := func() (int, map[string]any) {
		jar, _ := cookiejar.New(nil)
		cl := &http.Client{Jar: jar}
		res, err := cl.Get(app.URL + "/auth/login")
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 200 {
			return res.StatusCode, nil
		}
		res, err = cl.Get(app.URL + "/api/me")
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var me map[string]any
		json.NewDecoder(res.Body).Decode(&me)
		return res.StatusCode, me
	}

	idp.claims = map[string]any{"preferred_username": "maya", "name": "Maya Patel", "groups": []string{"/fde", "/payments"}}
	code, me := signIn()
	if code != 200 || me["login"] != "maya" || me["via"] != "oidc" || me["name"] != "Maya Patel" {
		t.Fatalf("sign-in: %d %v", code, me)
	}
	if g, _ := me["groups"].([]any); len(g) != 2 || g[0] != "fde" {
		t.Fatalf("groups: %v", me["groups"])
	}
	// Allowed by login rather than group; email when there is no username.
	idp.claims = map[string]any{"email": "lee@example.com"}
	if code, me = signIn(); code != 200 || me["login"] != "lee@example.com" {
		t.Fatalf("email login: %d %v", code, me)
	}
	idp.alg = "ES256"
	idp.claims = map[string]any{"preferred_username": "ec-user", "groups": []string{"fde"}}
	if code, _ = signIn(); code != 200 {
		t.Fatalf("ES256: %d", code)
	}
	idp.alg = "RS256"
	// Refusals.
	idp.claims = map[string]any{"preferred_username": "outsider", "groups": []string{"sales"}}
	if code, _ = signIn(); code != http.StatusForbidden {
		t.Fatalf("outsider: %d", code)
	}
	idp.claims = map[string]any{"preferred_username": "maya", "groups": []string{"fde"}}
	for name, set := range map[string]*bool{"bad signature": &idp.tamper, "wrong audience": &idp.wrongAud, "expired": &idp.old} {
		*set = true
		if code, _ = signIn(); code != http.StatusUnauthorized {
			t.Fatalf("%s: %d", name, code)
		}
		*set = false
	}
	// A callback with a forged state is refused.
	res, _ := http.Get(app.URL + "/auth/oidc/callback?code=x&state=forged")
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("forged state: %d", res.StatusCode)
	}
	// GitHub stays available.
	cl := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	a.OAuth.ClientID, a.OAuth.BaseURL = "gh", "https://github.example"
	res, _ = cl.Get(app.URL + "/auth/login?with=github")
	if loc := res.Header.Get("Location"); !strings.HasPrefix(loc, "https://github.example") {
		t.Fatalf("github: %s", loc)
	}
	res, _ = cl.Get(app.URL + "/auth/login")
	if loc := res.Header.Get("Location"); !strings.HasPrefix(loc, idp.srv.URL+"/auth?") {
		t.Fatalf("sso default: %s", loc)
	}
}

func TestOIDCRejectsAlgNone(t *testing.T) {
	idp := newIdP(t)
	o := &OIDC{Issuer: idp.srv.URL, ClientID: "console"}
	m, err := o.discover(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	h := b64([]byte(`{"alg":"none"}`))
	p := b64([]byte(`{"iss":"` + idp.srv.URL + `","aud":"console","exp":9999999999,"nonce":"n"}`))
	if _, err := o.verify(t.Context(), m, h+"."+p+".", "n"); err == nil {
		t.Fatal("alg none accepted")
	}
	h = b64([]byte(`{"alg":"HS256","kid":"r1"}`))
	if _, err := o.verify(t.Context(), m, h+"."+p+".AAAA", "n"); err == nil {
		t.Fatal("HS256 accepted")
	}
}
