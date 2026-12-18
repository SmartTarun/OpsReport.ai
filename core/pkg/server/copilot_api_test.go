package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/ghlogin"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/llm"
)

// fakeGitHub answers the device flow and /user like github.com does.
func fakeGitHub(t *testing.T) *httptest.Server {
	polls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/login/device/code":
			_ = r.ParseForm()
			if r.Form.Get("client_id") != "Iv1.test" {
				w.Write([]byte(`{"error":"unauthorized_client"}`))
				return
			}
			w.Write([]byte(`{"device_code":"dev-123","user_code":"ABCD-1234","verification_uri":"https://github.com/login/device","expires_in":900,"interval":1}`))
		case "/login/oauth/access_token":
			_ = r.ParseForm()
			if polls++; polls == 1 {
				w.Write([]byte(`{"error":"authorization_pending"}`))
				return
			}
			w.Write([]byte(`{"access_token":"ghu_from_device_flow","token_type":"bearer"}`))
		case "/user":
			switch r.Header.Get("Authorization") {
			case "Bearer github_pat_tarun_0001":
				w.Write([]byte(`{"login":"tarun-gh"}`))
			case "Bearer ghu_from_device_flow":
				w.Write([]byte(`{"login":"alice-gh"}`))
			default:
				w.WriteHeader(http.StatusUnauthorized)
			}
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestCopilotConnectAndPolicy(t *testing.T) {
	gh := fakeGitHub(t)
	var mu sync.Mutex
	var asked []string
	bridge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.Header.Get("Authorization"))
		mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": "From Copilot: the go-live is planned."}}}})
	}))
	t.Cleanup(bridge.Close)
	var sw *llm.Switch
	c := setupConsoleWith(t, func(o *Options) {
		o.Roles = Roles{Customers: []string{"bob"}, Admins: []string{"tarun"}}
		o.GitHubAPI = gh.URL
		o.GitHubDevice = &ghlogin.Device{ClientID: "Iv1.test", BaseURL: gh.URL}
		sw = &llm.Switch{Store: o.AISettings}
		o.Assistant.LLM = sw
	})
	c.model.replies = nil
	if _, err := c.ai.Put("default", llm.Config{Kind: llm.KindCopilot, BaseURL: bridge.URL}, "", "tarun"); err != nil {
		t.Fatal(err)
	}

	var st map[string]any
	if code := c.call("tarun", "GET", "/api/ai/copilot", nil, &st); code != 200 || st["selected"] != true || st["connection"] != nil || st["deviceSignIn"] != true {
		t.Fatalf("%d %v", code, st)
	}
	// Pasting a token: classic tokens are refused, a fine-grained one works.
	var e map[string]string
	if code := c.call("tarun", "POST", "/api/ai/copilot/token", map[string]string{"token": "ghp_classic"}, &e); code != 400 || !strings.Contains(e["error"], "fine-grained") {
		t.Fatalf("classic: %d %v", code, e)
	}
	if code := c.call("tarun", "POST", "/api/ai/copilot/token", map[string]string{"token": "github_pat_wrong"}, &e); code != 400 {
		t.Fatalf("rejected by GitHub: %d %v", code, e)
	}
	if code := c.call("tarun", "POST", "/api/ai/copilot/token", map[string]string{"token": "github_pat_tarun_0001"}, &st); code != 200 {
		t.Fatalf("paste: %d %v", code, st)
	}
	conn := st["connection"].(map[string]any)
	if conn["githubLogin"] != "tarun-gh" || conn["tokenHint"] != "0001" || conn["via"] != "token" {
		t.Fatalf("%v", conn)
	}
	raw, _ := json.Marshal(st)
	if strings.Contains(string(raw), "github_pat_tarun_0001") {
		t.Fatal("the token came back")
	}

	// Device sign-in for alice.
	var code0 map[string]any
	if code := c.call("alice", "POST", "/api/ai/copilot/device", map[string]string{}, &code0); code != 200 || code0["userCode"] != "ABCD-1234" || code0["DeviceCode"] != nil {
		t.Fatalf("device: %d %v", code, code0)
	}
	var p map[string]any
	c.call("alice", "POST", "/api/ai/copilot/device/poll", map[string]string{}, &p)
	if p["status"] != "pending" {
		t.Fatalf("first poll: %v", p)
	}
	time.Sleep(1100 * time.Millisecond)                                             // GitHub's polling interval
	c.call("alice", "POST", "/api/ai/copilot/device/poll", map[string]string{}, &p) // GitHub: still pending
	time.Sleep(1100 * time.Millisecond)
	c.call("alice", "POST", "/api/ai/copilot/device/poll", map[string]string{}, &p)
	if p["connection"].(map[string]any)["githubLogin"] != "alice-gh" {
		t.Fatalf("second poll: %v", p)
	}

	// The engagement assistant answers through Copilot as the asker.
	c.call("tarun", "POST", "/api/engagements/sample", map[string]string{}, nil)
	id := c.es.List()[0].ID
	var m map[string]any
	if code := c.call("tarun", "POST", "/api/engagements/"+id+"/chat", map[string]string{"question": "When is go-live?"}, &m); code != 200 {
		t.Fatalf("chat: %d %v", code, m)
	}
	mu.Lock()
	n := len(asked)
	got := strings.Join(asked, ",")
	mu.Unlock()
	if n == 0 || !strings.Contains(got, "Bearer github_pat_tarun_0001") || strings.Contains(got, "ghu_") {
		t.Fatalf("bridge saw %q (answer %v)", got, m)
	}

	// Only an admin blocks Copilot for an engagement; then nothing reaches it.
	if code := c.call("alice", "PUT", "/api/engagements/"+id+"/copilot", map[string]bool{"blocked": true}, &e); code != 403 {
		t.Fatalf("non-admin: %d", code)
	}
	if code := c.call("bob", "POST", "/api/ai/copilot/token", map[string]string{"token": "github_pat_tarun_0001"}, &e); code != 403 {
		t.Fatalf("customer connect: %d", code)
	}
	var pol map[string]any
	if code := c.call("tarun", "PUT", "/api/engagements/"+id+"/copilot", map[string]bool{"blocked": true}, &pol); code != 200 || pol["copilotBlocked"] != true {
		t.Fatalf("block: %d %v", code, pol)
	}
	if code := c.call("tarun", "PUT", "/api/engagements/nope/copilot", map[string]bool{"blocked": true}, &e); code != 404 {
		t.Fatalf("unknown engagement: %d", code)
	}
	c.call("tarun", "POST", "/api/engagements/"+id+"/chat", map[string]string{"question": "And the budget?"}, &m)
	mu.Lock()
	if len(asked) != n {
		t.Fatalf("a blocked engagement reached Copilot: %v", asked)
	}
	mu.Unlock()
	c.call("tarun", "GET", "/api/ai/copilot", nil, &st)
	if b, _ := st["blockedEngagements"].([]any); len(b) != 1 || b[0] != id {
		t.Fatalf("%v", st)
	}

	if code := c.call("tarun", "DELETE", "/api/ai/copilot", nil, &st); code != 200 || st["connection"] != nil {
		t.Fatalf("disconnect: %d %v", code, st)
	}
}
