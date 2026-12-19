package webauth

import (
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/github"
)

// fakeGitHub implements authorize (auto-approves as login), token and /user.
func fakeGitHub(t *testing.T, login string) *httptest.Server {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login/oauth/authorize":
			q := r.URL.Query()
			http.Redirect(w, r, q.Get("redirect_uri")+"?code=c-"+login+"&state="+url.QueryEscape(q.Get("state")), http.StatusFound)
		case "/login/oauth/access_token":
			_ = r.ParseForm()
			io.WriteString(w, `{"access_token":"tok-`+strings.TrimPrefix(r.Form.Get("code"), "c-")+`"}`)
		case "/api/user":
			io.WriteString(w, `{"login":"`+strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer tok-")+`","id":1}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func app(t *testing.T, gh *httptest.Server) (*httptest.Server, *Authenticator) {
	a := &Authenticator{OAuth: github.OAuth{ClientID: "id", ClientSecret: "s", BaseURL: gh.URL, APIURL: gh.URL + "/api"},
		AllowedLogins: []string{"SmartTarun"}, SessionKey: []byte(strings.Repeat("k", 32))}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /auth/login", a.Login)
	mux.HandleFunc("GET /auth/callback", a.Callback)
	mux.HandleFunc("POST /auth/logout", a.Logout)
	mux.Handle("GET /api/me", a.Require(http.HandlerFunc(a.Me)))
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "home") })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	a.RedirectURL = srv.URL + "/auth/callback"
	return srv, a
}

func client() *http.Client {
	jar, _ := cookiejar.New(nil)
	return &http.Client{Jar: jar}
}

func get(t *testing.T, c *http.Client, u string) (int, string) {
	resp, err := c.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestLoginFlow_AllowedUserGetsSession(t *testing.T) {
	srv, _ := app(t, fakeGitHub(t, "smarttarun")) // case-insensitive allowlist
	c := client()
	if code, _ := get(t, c, srv.URL+"/api/me"); code != 401 {
		t.Fatalf("before login: %d", code)
	}
	if code, body := get(t, c, srv.URL+"/auth/login"); code != 200 || body != "home" {
		t.Fatalf("login flow ended with %d %q", code, body)
	}
	code, body := get(t, c, srv.URL+"/api/me")
	if code != 200 || !strings.Contains(body, `"login":"smarttarun"`) {
		t.Fatalf("after login: %d %s", code, body)
	}
	resp, _ := c.Post(srv.URL+"/auth/logout", "", nil)
	resp.Body.Close()
	if code, _ := get(t, c, srv.URL+"/api/me"); code != 401 {
		t.Fatalf("after logout: %d", code)
	}
}

func TestLoginFlow_UserNotOnAllowlistIsForbidden(t *testing.T) {
	srv, _ := app(t, fakeGitHub(t, "mallory"))
	c := client()
	if code, _ := get(t, c, srv.URL+"/auth/login"); code != 403 {
		t.Fatalf("got %d", code)
	}
	if code, _ := get(t, c, srv.URL+"/api/me"); code != 401 {
		t.Fatal("forbidden user got a session")
	}
}

func TestCallback_RejectsForgedState(t *testing.T) {
	srv, _ := app(t, fakeGitHub(t, "SmartTarun"))
	code, body := get(t, client(), srv.URL+"/auth/callback?code=c-SmartTarun&state=forged")
	if code != 400 || !strings.Contains(body, "Sign-in did not work") || !strings.Contains(body, `href="/auth/login"`) {
		t.Fatalf("got %d %s", code, body)
	}
}

func TestSession_TamperExpiryAndRevocation(t *testing.T) {
	now := time.Unix(1_000_000, 0)
	a := &Authenticator{AllowedLogins: []string{"a"}, SessionKey: []byte(strings.Repeat("k", 32)), SessionTTL: time.Hour, Now: func() time.Time { return now }}
	v, err := a.Issue(Identity{Login: "a"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Parse(v); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Parse(v[:len(v)-2] + "AA"); err == nil {
		t.Fatal("tampered signature accepted")
	}
	other := &Authenticator{AllowedLogins: []string{"a"}, SessionKey: []byte(strings.Repeat("z", 32)), Now: a.Now}
	if _, err := other.Parse(v); err == nil {
		t.Fatal("session from another key accepted")
	}
	a.AllowedLogins = nil
	if _, err := a.Parse(v); err == nil {
		t.Fatal("revoked login still accepted")
	}
	a.AllowedLogins = []string{"a"}
	now = now.Add(time.Hour)
	if _, err := a.Parse(v); err == nil {
		t.Fatal("expired session accepted")
	}
	short := &Authenticator{SessionKey: []byte("short")}
	if _, err := short.Issue(Identity{Login: "a"}); err == nil {
		t.Fatal("short key accepted")
	}
}

func TestBearerToken(t *testing.T) {
	a := &Authenticator{AllowedLogins: []string{"maya", "gone"}, SessionKey: []byte(strings.Repeat("k", 32)),
		Bearer: func(tok string) (string, bool) {
			switch tok {
			case "opr_good":
				return "maya", true
			case "opr_removed":
				return "nobody", true // owner no longer allowed to sign in
			}
			return "", false
		}}
	h := a.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, _ := IdentityFrom(r.Context())
		w.Write([]byte(id.Login))
	}))
	for _, c := range []struct{ header, want string }{
		{"Bearer opr_good", "maya"}, {"Bearer opr_bad", ""}, {"Bearer opr_removed", ""}, {"Basic opr_good", ""},
	} {
		req := httptest.NewRequest("GET", "/api/x", nil)
		req.Header.Set("Authorization", c.header)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if got := map[bool]string{true: rec.Body.String(), false: ""}[rec.Code == 200]; got != c.want {
			t.Errorf("%s: %d %q", c.header, rec.Code, rec.Body.String())
		}
	}
	// Without a Bearer checker, the header is ignored and a cookie is needed.
	a.Bearer = nil
	req := httptest.NewRequest("GET", "/api/x", nil)
	req.Header.Set("Authorization", "Bearer opr_good")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no bearer support: %d", rec.Code)
	}
}

// A person given a role on the Admin page signs in with GitHub without
// being listed in the server's settings; removing the role ends it.
func TestLoginFlow_PersonWithARoleGetsIn(t *testing.T) {
	srv, a := app(t, fakeGitHub(t, "jordan"))
	known := false
	a.Known = func(l string) bool { return known && l == "jordan" }
	if code, _ := get(t, client(), srv.URL+"/auth/login"); code != 403 {
		t.Fatalf("before the role: %d", code)
	}
	known = true
	c := client()
	if code, _ := get(t, c, srv.URL+"/auth/login"); code != 200 {
		t.Fatalf("with a role: %d", code)
	}
	if code, _ := get(t, c, srv.URL+"/api/me"); code != 200 {
		t.Fatalf("session: %d", code)
	}
	known = false
	if code, _ := get(t, c, srv.URL+"/api/me"); code != 401 {
		t.Fatalf("role removed, still in: %d", code)
	}
}
