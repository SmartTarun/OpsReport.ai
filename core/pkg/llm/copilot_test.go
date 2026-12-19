package llm

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeBridge stands in for the Copilot bridge and records who asked.
func fakeBridge(t *testing.T) (*httptest.Server, *[]string) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		seen = append(seen, r.Method+" "+r.URL.Path+" "+tok)
		switch r.URL.Path {
		case "/healthz":
			w.Write([]byte(`{"ok":true}`))
		case "/v1/whoami":
			w.Write([]byte(`{"githubLogin":"x"}`))
		case "/v1/chat/completions":
			var in struct {
				Model    string        `json:"model"`
				Messages []ChatMessage `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": "copilot:" + in.Model + ":" + tok}}}})
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &seen
}

func TestCopilotAnswersAsEachPerson(t *testing.T) {
	dir := t.TempDir()
	s, _ := OpenStore(dir, nil)
	bridge, seen := fakeBridge(t)
	if _, err := s.Put("default", Config{Kind: KindCopilot, BaseURL: bridge.URL}, "", "admin"); err != nil {
		t.Fatal(err)
	}
	sw := &Switch{Store: s, Default: fixed{"local"}}
	maya := WithCaller(context.Background(), Caller{Login: "maya", Engagement: "northbank"})

	// Not connected yet: the local model answers, and says why.
	if got, _ := sw.Chat(maya, conv); got != "local" {
		t.Fatalf("not connected: %q", got)
	}
	if d := sw.DescribeFor(maya); !strings.Contains(d, "not connected GitHub") {
		t.Fatalf("describe: %q", d)
	}
	if _, err := s.ConnectGitHub("maya", "maya-gh", "gho_maya_token_1234", "token"); err != nil {
		t.Fatal(err)
	}
	if got, err := sw.Chat(maya, conv); got != "copilot:auto:gho_maya_token_1234" || err != nil {
		t.Fatalf("connected: %q %v", got, err)
	}
	if n := sw.NameFor(maya); n != "GitHub Copilot (auto)" {
		t.Fatalf("name: %q", n)
	}
	// Someone else still gets the local model; their token is never maya's.
	sam := WithCaller(context.Background(), Caller{Login: "sam"})
	if got, _ := sw.Chat(sam, conv); got != "local" {
		t.Fatalf("sam: %q", got)
	}
	// An admin blocks Copilot for the engagement: its documents stay local.
	if err := s.SetCopilotBlocked("northbank", true, "admin"); err != nil {
		t.Fatal(err)
	}
	if got, _ := sw.Chat(maya, conv); got != "local" {
		t.Fatalf("blocked: %q", got)
	}
	if d := sw.DescribeFor(maya); !strings.Contains(d, "admin turned GitHub Copilot off") {
		t.Fatalf("blocked describe: %q", d)
	}
	other := WithCaller(context.Background(), Caller{Login: "maya", Engagement: "greenleaf"})
	if got, _ := sw.Chat(other, conv); !strings.HasPrefix(got, "copilot:") {
		t.Fatalf("other engagement: %q", got)
	}
	// Without a local model, the reason is the error.
	bare := &Switch{Store: s}
	if _, err := bare.Chat(maya, conv); !errors.Is(err, ErrCopilotBlocked) {
		t.Fatalf("no fallback: %v", err)
	}
	if _, err := bare.Chat(sam, conv); !errors.Is(err, ErrGitHubNotConnected) {
		t.Fatalf("no fallback, not connected: %v", err)
	}

	// The token is encrypted at rest and survives a restart.
	raw, _ := os.ReadFile(filepath.Join(dir, "copilot.json"))
	if strings.Contains(string(raw), "gho_maya_token_1234") || !strings.Contains(string(raw), "maya-gh") {
		t.Fatalf("stored: %s", raw)
	}
	s2, _ := OpenStore(dir, nil)
	if tok, _ := s2.GitHubToken("maya"); tok != "gho_maya_token_1234" {
		t.Fatalf("reopened: %q", tok)
	}
	if !s2.CopilotBlocked("northbank") || s2.CopilotBlocked("greenleaf") {
		t.Fatal("policy did not survive a restart")
	}
	if c, _ := s2.GitHubConnectionOf("maya"); c.TokenHint != "1234" || c.GitHubLogin != "maya-gh" {
		t.Fatalf("%+v", c)
	}
	_ = s2.DisconnectGitHub("maya")
	if tok, _ := s2.GitHubToken("maya"); tok != "" {
		t.Fatal("still connected")
	}

	// Test connection uses no Copilot request.
	p, _, _ := s.Provider("default", nil)
	if err := p.(Tester).Test(withGitHubToken(context.Background(), "gho_x")); err != nil {
		t.Fatal(err)
	}
	for _, line := range *seen {
		if strings.HasPrefix(line, "POST") && strings.Contains(line, "sam") {
			t.Fatalf("sam reached Copilot: %v", *seen)
		}
	}
	if last := (*seen)[len(*seen)-1]; last != "GET /v1/whoami gho_x" {
		t.Fatalf("test: %v", *seen)
	}
}

func TestCopilotInCatalog(t *testing.T) {
	info, ok := Info(KindCopilot)
	if !ok || info.Local || info.DefaultModel != "auto" || info.BaseURL != CopilotBridgeURL {
		t.Fatalf("%+v", info)
	}
	if err := (Config{Kind: KindCopilot}).Validate(false); err != nil {
		t.Fatalf("no key needed: %v", err)
	}
}

// Copilot as the server default (nothing saved in settings), with the local
// model standing in for people without GitHub and when the bridge is down.
func TestCopilotAsDefaultWithLocalFallback(t *testing.T) {
	s, _ := OpenStore(t.TempDir(), nil)
	bridge, _ := fakeBridge(t)
	sw := &Switch{Store: s, Default: Copilot{BridgeURL: bridge.URL, Model: "auto"}, Fallback: fixed{"local"}}
	maya := WithCaller(context.Background(), Caller{Login: "maya"})
	if got, _ := sw.Chat(maya, conv); got != "local" {
		t.Fatalf("not connected: %q", got)
	}
	s.ConnectGitHub("maya", "maya-gh", "gho_maya_token_1234", "token")
	if got, err := sw.Chat(maya, conv); got != "copilot:auto:gho_maya_token_1234" || err != nil {
		t.Fatalf("connected: %q %v", got, err)
	}
	bridge.Close()
	if got, err := sw.Chat(maya, conv); got != "local" || err != nil {
		t.Fatalf("bridge down: %q %v", got, err)
	}
	// without a fallback the error comes through
	bare := &Switch{Store: s, Default: Copilot{BridgeURL: bridge.URL, Model: "auto"}}
	if _, err := bare.Chat(WithCaller(context.Background(), Caller{Login: "nobody"}), conv); !errors.Is(err, ErrGitHubNotConnected) {
		t.Fatalf("got %v", err)
	}
}
