package server

import (
	"crypto/ed25519"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/awsapi"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/github"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/monitor"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/pipeline"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/webauth"
)

var secret = []byte("whsec")

func setup(t *testing.T) (*httptest.Server, *webauth.Authenticator) {
	_, priv, _ := ed25519.GenerateKey(nil)
	s := dsse.NewEd25519Signer(priv)
	eng, err := pipeline.New(pipeline.Config{DataDir: t.TempDir(), Signer: s, Trust: dsse.NewKeyring(s.Verifier()),
		AWS: &awsapi.Client{Endpoint: "http://127.0.0.1:1"}, Backend: pipeline.Backend{Bucket: "b", LockTable: "l"}})
	if err != nil {
		t.Fatal(err)
	}
	a := &webauth.Authenticator{AllowedLogins: []string{"tarun"}, SessionKey: []byte(strings.Repeat("k", 32))}
	srv := httptest.NewServer(Handler(Options{Auth: a, WebhookSecret: secret, Engine: eng, Monitor: &monitor.Monitor{}}))
	t.Cleanup(srv.Close)
	return srv, a
}

func post(t *testing.T, url, event, delivery string, body []byte, sig string) (int, map[string]any) {
	req, _ := http.NewRequest(http.MethodPost, url+"/webhooks/github", strings.NewReader(string(body)))
	req.Header.Set("X-GitHub-Event", event)
	req.Header.Set("X-GitHub-Delivery", delivery)
	req.Header.Set("X-Hub-Signature-256", sig)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

var pushBody = []byte(`{"ref":"refs/heads/feature","after":"` + strings.Repeat("a", 40) +
	`","repository":{"full_name":"o/app","clone_url":"https://x/o/app.git","default_branch":"main"},"pusher":{"name":"tarun"}}`)

func TestWebhook_SignatureRequired(t *testing.T) {
	srv, _ := setup(t)
	if code, _ := post(t, srv.URL, "push", "d1", pushBody, "sha256=00"); code != 401 {
		t.Fatalf("bad signature: %d", code)
	}
	if code, _ := post(t, srv.URL, "push", "d1", pushBody, ""); code != 401 {
		t.Fatalf("no signature: %d", code)
	}
}

func TestWebhook_PingPushAndRedelivery(t *testing.T) {
	srv, _ := setup(t)
	if code, _ := post(t, srv.URL, "ping", "p", []byte(`{}`), github.Sign(secret, []byte(`{}`))); code != 200 {
		t.Fatalf("ping %d", code)
	}
	if code, _ := post(t, srv.URL, "issues", "i", []byte(`{}`), github.Sign(secret, []byte(`{}`))); code != 204 {
		t.Fatalf("other event %d", code)
	}
	code, out := post(t, srv.URL, "push", "d1", pushBody, github.Sign(secret, pushBody))
	if code != 202 || out["status"] != "ignored" { // feature branch: recorded, not released
		t.Fatalf("push %d %v", code, out)
	}
	code, again := post(t, srv.URL, "push", "d1", pushBody, github.Sign(secret, pushBody))
	if code != 200 || again["duplicate"] != true || again["runId"] != out["runId"] {
		t.Fatalf("redelivery %d %v", code, again)
	}
	bad := []byte(`{"ref":"refs/heads/main"}`)
	if code, _ := post(t, srv.URL, "push", "d2", bad, github.Sign(secret, bad)); code != 400 {
		t.Fatalf("malformed push %d", code)
	}
}

func TestAPI_RequiresSession(t *testing.T) {
	srv, a := setup(t)
	for _, p := range []string{"/api/runs", "/api/health", "/api/me", "/api/runs/x"} {
		resp, _ := http.Get(srv.URL + p)
		resp.Body.Close()
		if resp.StatusCode != 401 {
			t.Errorf("%s without session: %d", p, resp.StatusCode)
		}
	}
	v, _ := a.Issue(webauth.Identity{Login: "tarun"})
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/runs", nil)
	req.AddCookie(&http.Cookie{Name: webauth.SessionCookie, Value: v})
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("with session: %v %v", resp.StatusCode, err)
	}
	resp.Body.Close()
}

func TestPublicEndpoints(t *testing.T) {
	srv, _ := setup(t)
	for p, want := range map[string]string{"/healthz": "ok", "/": "Sign in with GitHub"} {
		resp, err := http.Get(srv.URL + p)
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("%s: %v", p, err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if !strings.Contains(string(b), want) {
			t.Errorf("%s: %q", p, b)
		}
		if resp.Header.Get("X-Frame-Options") != "DENY" {
			t.Errorf("%s: missing security headers", p)
		}
	}
}

// /metrics names customer repositories: it needs a sign-in, or the scrape token.
func TestMetricsNeedSignInOrToken(t *testing.T) {
	_, priv, _ := ed25519.GenerateKey(nil)
	s := dsse.NewEd25519Signer(priv)
	eng, err := pipeline.New(pipeline.Config{DataDir: t.TempDir(), Signer: s, Trust: dsse.NewKeyring(s.Verifier()),
		AWS: &awsapi.Client{Endpoint: "http://127.0.0.1:1"}, Backend: pipeline.Backend{Bucket: "b", LockTable: "l"}})
	if err != nil {
		t.Fatal(err)
	}
	a := &webauth.Authenticator{AllowedLogins: []string{"tarun"}, SessionKey: []byte(strings.Repeat("k", 32))}
	srv := httptest.NewServer(Handler(Options{Auth: a, WebhookSecret: secret, Engine: eng, Monitor: &monitor.Monitor{}, MetricsToken: "scrape-me"}))
	defer srv.Close()
	get := func(auth string) int {
		req, _ := http.NewRequest("GET", srv.URL+"/metrics", nil)
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	if c := get(""); c != 401 {
		t.Errorf("anonymous /metrics: %d", c)
	}
	if c := get("Bearer wrong"); c != 401 {
		t.Errorf("wrong token: %d", c)
	}
	if c := get("Bearer scrape-me"); c != 200 {
		t.Errorf("scrape token: %d", c)
	}
}
