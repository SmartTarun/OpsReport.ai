package github

import (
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
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestVerifySignature(t *testing.T) {
	secret, body := []byte("s3cret"), []byte(`{"zen":"Keep it logically awesome."}`)
	good := Sign(secret, body)
	if err := VerifySignature(secret, body, good); err != nil {
		t.Fatal(err)
	}
	for name, hdr := range map[string]string{
		"missing prefix": strings.TrimPrefix(good, "sha256="),
		"sha1":           "sha1=" + strings.TrimPrefix(good, "sha256="),
		"not hex":        "sha256=zz",
		"wrong":          Sign([]byte("other"), body),
		"empty":          "",
	} {
		if err := VerifySignature(secret, body, hdr); !errors.Is(err, ErrBadSignature) {
			t.Errorf("%s: want ErrBadSignature, got %v", name, err)
		}
	}
	if err := VerifySignature(secret, append(body, ' '), good); !errors.Is(err, ErrBadSignature) {
		t.Error("tampered body accepted")
	}
	if err := VerifySignature(nil, body, good); !errors.Is(err, ErrNoSecret) {
		t.Errorf("empty secret must be refused, got %v", err)
	}
}

func TestParsePush(t *testing.T) {
	sha := strings.Repeat("a", 40)
	e, err := ParsePush([]byte(`{"ref":"refs/heads/main","after":"` + sha + `","repository":{"full_name":"o/r","clone_url":"https://x/o/r.git","default_branch":"main"},"pusher":{"name":"tarun"},"installation":{"id":7}}`))
	if err != nil || e.Branch() != "main" || e.Installation.ID != 7 || e.Pusher.Name != "tarun" {
		t.Fatalf("%+v %v", e, err)
	}
	if (PushEvent{Ref: "refs/tags/v1"}).Branch() != "" {
		t.Fatal("tag ref treated as branch")
	}
	for name, bad := range map[string]string{
		"not json":  `{`,
		"no repo":   `{"ref":"refs/heads/main","after":"` + sha + `"}`,
		"short sha": `{"ref":"refs/heads/main","after":"abc","repository":{"full_name":"o/r","clone_url":"u"}}`,
	} {
		if _, err := ParsePush([]byte(bad)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestOAuthFlow(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login/oauth/access_token":
			_ = r.ParseForm()
			if r.Form.Get("code") != "c0de" || r.Form.Get("client_secret") != "sec" {
				io.WriteString(w, `{"error":"bad_verification_code"}`)
				return
			}
			io.WriteString(w, `{"access_token":"gho_tok","token_type":"bearer"}`)
		case "/api/user":
			if r.Header.Get("Authorization") != "Bearer gho_tok" {
				w.WriteHeader(401)
				return
			}
			io.WriteString(w, `{"login":"SmartTarun","id":46246264}`)
		}
	}))
	defer srv.Close()
	o := OAuth{ClientID: "cid", ClientSecret: "sec", BaseURL: srv.URL, APIURL: srv.URL + "/api"}
	au := o.AuthorizeURL("st", "http://app/cb")
	if !strings.HasPrefix(au, srv.URL+"/login/oauth/authorize?") || !strings.Contains(au, "state=st") || !strings.Contains(au, "client_id=cid") {
		t.Fatal(au)
	}
	ctx := context.Background()
	if _, err := o.Exchange(ctx, "wrong", "http://app/cb"); err == nil || !strings.Contains(err.Error(), "bad_verification_code") {
		t.Fatalf("want exchange error, got %v", err)
	}
	tok, err := o.Exchange(ctx, "c0de", "http://app/cb")
	if err != nil || tok != "gho_tok" {
		t.Fatal(tok, err)
	}
	u, err := o.CurrentUser(ctx, tok)
	if err != nil || u.Login != "SmartTarun" || u.ID != 46246264 {
		t.Fatal(u, err)
	}
}

func TestAppInstallationToken_JWTAndCaching(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	pemKey := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	parsed, err := ParseRSAPrivateKey(pemKey)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	now := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != "/app/installations/99/access_tokens" {
			t.Errorf("got %s %s", r.Method, r.URL.Path)
		}
		jwt := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		parts := strings.Split(jwt, ".")
		if len(parts) != 3 {
			t.Fatalf("bad jwt %q", jwt)
		}
		h := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
		sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
		if err := rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, h[:], sig); err != nil {
			t.Errorf("jwt signature: %v", err)
		}
		claims, _ := base64.RawURLEncoding.DecodeString(parts[1])
		var c struct {
			Iss string `json:"iss"`
			Iat int64  `json:"iat"`
			Exp int64  `json:"exp"`
		}
		_ = json.Unmarshal(claims, &c)
		if c.Iss != "12" || c.Exp-c.Iat > 600 {
			t.Errorf("claims %+v", c)
		}
		io.WriteString(w, `{"token":"ghs_x","expires_at":"`+now.Add(time.Hour).Format(time.RFC3339)+`"}`)
	}))
	defer srv.Close()
	a := &AppInstallation{AppID: 12, InstallationID: 99, Key: parsed, APIURL: srv.URL, Now: func() time.Time { return now }}
	for i := 0; i < 3; i++ {
		if tok, err := a.Token(context.Background()); err != nil || tok != "ghs_x" {
			t.Fatal(tok, err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("token not cached: %d calls", calls.Load())
	}
	now = now.Add(56 * time.Minute) // within 5m of expiry
	_, _ = a.Token(context.Background())
	if calls.Load() != 2 {
		t.Fatal("token not refreshed before expiry")
	}
}

func TestStatuses_Set(t *testing.T) {
	var got map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/o/r/statuses/"+strings.Repeat("b", 40) || r.Header.Get("Authorization") != "Bearer t" {
			t.Errorf("got %s %s", r.URL.Path, r.Header.Get("Authorization"))
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(201)
	}))
	defer srv.Close()
	s := Statuses{APIURL: srv.URL, Tokens: StaticToken("t")}
	if err := s.Set(context.Background(), "o/r", strings.Repeat("b", 40), StatusSuccess, strings.Repeat("d", 200), "http://ui/runs/1"); err != nil {
		t.Fatal(err)
	}
	if got["state"] != "success" || got["context"] != "oprelease" || len(got["description"]) != 140 || got["target_url"] != "http://ui/runs/1" {
		t.Fatalf("%v", got)
	}
}

func TestCheckout_ExactCommitFromLocalRemote(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	remote := t.TempDir()
	run := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@x", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@x")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run(remote, "init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(remote, "f"), []byte("v1"), 0o644)
	run(remote, "add", ".")
	run(remote, "commit", "-qm", "v1")
	first := run(remote, "rev-parse", "HEAD")
	os.WriteFile(filepath.Join(remote, "f"), []byte("v2"), 0o644)
	run(remote, "commit", "-qam", "v2")

	dir := filepath.Join(t.TempDir(), "co")
	if err := Checkout(context.Background(), "", "file://"+remote, first, dir, "tok"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "f")); string(b) != "v1" {
		t.Fatalf("checked out %q, want v1", b)
	}
	if cfg, _ := os.ReadFile(filepath.Join(dir, ".git", "config")); strings.Contains(string(cfg), "tok") {
		t.Fatal("token persisted in .git/config")
	}
	if err := Checkout(context.Background(), "", "file://"+remote, strings.Repeat("c", 40), filepath.Join(t.TempDir(), "x"), ""); err == nil {
		t.Fatal("checkout of unknown commit succeeded")
	}
}
