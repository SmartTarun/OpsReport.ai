package llm

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/awsapi"
)

var conv = []ChatMessage{{Role: "system", Content: "be brief"}, {Role: "user", Content: "hi"}}

type seen struct {
	method, path, query string
	hdr                 http.Header
	body                map[string]any
}

// mock records one request and answers with reply.
func mock(t *testing.T, status int, reply string) (*httptest.Server, *seen) {
	t.Helper()
	s := &seen{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.method, s.path, s.query, s.hdr = r.Method, r.URL.EscapedPath(), r.URL.RawQuery, r.Header.Clone()
		raw, _ := io.ReadAll(r.Body)
		s.body = nil
		_ = json.Unmarshal(raw, &s.body)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(srv.Close)
	return srv, s
}

func TestAnthropicContract(t *testing.T) {
	srv, s := mock(t, 200, `{"content":[{"type":"thinking","thinking":""},{"type":"text","text":" Hello "}],"stop_reason":"end_turn"}`)
	p := Anthropic{BaseURL: srv.URL, APIKey: "sk-ant-test", Model: "claude-opus-5-5"}
	got, err := p.Chat(context.Background(), conv)
	if err != nil || got != "Hello" {
		t.Fatalf("Chat = %q, %v", got, err)
	}
	if s.method != "POST" || s.path != "/v1/messages" {
		t.Fatalf("request %s %s", s.method, s.path)
	}
	if s.hdr.Get("x-api-key") != "sk-ant-test" || s.hdr.Get("anthropic-version") != "2023-06-01" {
		t.Fatalf("headers %v", s.hdr)
	}
	if s.hdr.Get("anthropic-beta") != "server-side-fallback-2026-07-01" || s.body["fallbacks"] != "default" {
		t.Fatalf("fallback not requested: %v %v", s.hdr, s.body)
	}
	if s.body["system"] != "be brief" || s.body["model"] != "claude-opus-5-5" || s.body["max_tokens"] == nil {
		t.Fatalf("body %v", s.body)
	}
	if _, ok := s.body["temperature"]; ok {
		t.Fatal("temperature must not be sent (rejected by current models)")
	}
	msgs := s.body["messages"].([]any)
	if len(msgs) != 1 || msgs[0].(map[string]any)["role"] != "user" {
		t.Fatalf("system message must not be in messages: %v", msgs)
	}

	// Older models: no fallback field.
	if _, err := (Anthropic{BaseURL: srv.URL, APIKey: "k", Model: "claude-haiku-4-5"}).Chat(context.Background(), conv); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.body["fallbacks"]; ok || s.hdr.Get("anthropic-beta") != "" {
		t.Fatal("fallbacks sent for a model that does not accept them")
	}
}

func TestAnthropicRefusalAndAuthErrors(t *testing.T) {
	srv, _ := mock(t, 200, `{"content":[],"stop_reason":"refusal"}`)
	if _, err := (Anthropic{BaseURL: srv.URL, APIKey: "k", Model: "m"}).Chat(context.Background(), conv); err == nil || !strings.Contains(err.Error(), "declined") {
		t.Fatalf("refusal: %v", err)
	}
	srv2, _ := mock(t, 401, `{"error":{"message":"invalid x-api-key"}}`)
	_, err := (Anthropic{BaseURL: srv2.URL, APIKey: "sk-secret-123456", Model: "m"}).Chat(context.Background(), conv)
	if err == nil || !strings.Contains(err.Error(), "rejected the credentials") || strings.Contains(err.Error(), "sk-secret") {
		t.Fatalf("auth error: %v", err)
	}
}

func TestOpenAICompatibleContract(t *testing.T) {
	srv, s := mock(t, 200, `{"choices":[{"message":{"role":"assistant","content":"Hi there"}}]}`)
	for _, k := range []Kind{KindOpenAI, KindGemini, KindMistral, KindCompat} {
		p, err := Build(Config{Kind: k, BaseURL: srv.URL + "/v1", Model: "m1"}, "key-1", nil)
		if err != nil {
			t.Fatal(k, err)
		}
		got, err := p.Chat(context.Background(), conv)
		if err != nil || got != "Hi there" {
			t.Fatalf("%s: %q %v", k, got, err)
		}
		if s.path != "/v1/chat/completions" || s.hdr.Get("Authorization") != "Bearer key-1" || s.body["model"] != "m1" {
			t.Fatalf("%s: %s %v %v", k, s.path, s.hdr, s.body)
		}
		if len(s.body["messages"].([]any)) != 2 {
			t.Fatalf("%s: system message should be kept inline", k)
		}
		if err := p.(Tester).Test(context.Background()); err != nil || s.method != "GET" || s.path != "/v1/models" {
			t.Fatalf("%s test: %v %s %s", k, err, s.method, s.path)
		}
	}
	// Self-hosted endpoints may need no key.
	p, err := Build(Config{Kind: KindCompat, BaseURL: srv.URL, Model: "m"}, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Chat(context.Background(), conv); err != nil || s.hdr.Get("Authorization") != "" {
		t.Fatalf("no-key endpoint: %v %v", err, s.hdr)
	}
}

func TestAzureOpenAIContract(t *testing.T) {
	srv, s := mock(t, 200, `{"choices":[{"message":{"content":"ok"}}]}`)
	p := AzureOpenAI{Endpoint: srv.URL, Deployment: "gpt-dep", APIKey: "az-key"}
	if got, err := p.Chat(context.Background(), conv); err != nil || got != "ok" {
		t.Fatalf("%q %v", got, err)
	}
	if s.path != "/openai/deployments/gpt-dep/chat/completions" || s.query != "api-version=2024-10-21" || s.hdr.Get("api-key") != "az-key" {
		t.Fatalf("%s?%s %v", s.path, s.query, s.hdr)
	}
	if s.hdr.Get("Authorization") != "" {
		t.Fatal("Azure uses api-key, not a bearer token")
	}
}

func TestBedrockConverseContract(t *testing.T) {
	srv, s := mock(t, 200, `{"output":{"message":{"role":"assistant","content":[{"text":"From Bedrock"}]}},"stopReason":"end_turn"}`)
	p := Bedrock{Region: "us-east-1", Model: "anthropic.claude-x-v1:0", Endpoint: srv.URL,
		Creds: awsapi.Credentials{AccessKeyID: "AKIDTEST", SecretAccessKey: "secret"},
		Now:   func() time.Time { return time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC) }}
	got, err := p.Chat(context.Background(), conv)
	if err != nil || got != "From Bedrock" {
		t.Fatalf("%q %v", got, err)
	}
	if s.path != "/model/anthropic.claude-x-v1%3A0/converse" {
		t.Fatalf("path %s", s.path)
	}
	auth := s.hdr.Get("Authorization")
	if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=AKIDTEST/20261215/us-east-1/bedrock/aws4_request") {
		t.Fatalf("auth %q", auth)
	}
	sys := s.body["system"].([]any)[0].(map[string]any)["text"]
	msg := s.body["messages"].([]any)[0].(map[string]any)
	if sys != "be brief" || msg["role"] != "user" || msg["content"].([]any)[0].(map[string]any)["text"] != "hi" {
		t.Fatalf("body %v", s.body)
	}
}

func TestOllamaContract(t *testing.T) {
	srv, s := mock(t, 200, `{"message":{"role":"assistant","content":"local"}}`)
	got, err := Ollama{URL: srv.URL, Model: "llama3.1:8b"}.Chat(context.Background(), conv)
	if err != nil || got != "local" || s.path != "/api/chat" || s.body["stream"] != false {
		t.Fatalf("%q %v %s %v", got, err, s.path, s.body)
	}
}

func TestValidate(t *testing.T) {
	cases := []struct {
		c      Config
		key    bool
		errHas string
	}{
		{Config{Kind: KindOllama}, false, ""},
		{Config{Kind: KindAnthropic}, false, "api key"},
		{Config{Kind: KindAnthropic}, true, ""}, // default model
		{Config{Kind: KindOpenAI}, true, "model"},
		{Config{Kind: KindAzure, Model: "d"}, true, "endpoint"},
		{Config{Kind: KindBedrock, Model: "m", Region: "us-east-1"}, true, "access key id"},
		{Config{Kind: KindCompat, Model: "m", BaseURL: "ftp://x"}, false, "http(s)"},
		{Config{Kind: KindCompat, Model: "m", BaseURL: "https://u:p@x"}, false, "credentials"},
		{Config{Kind: "nope"}, false, "unknown"},
	}
	for _, c := range cases {
		err := c.c.Validate(c.key)
		if (c.errHas == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.errHas)) {
			t.Errorf("%+v key=%v: %v, want %q", c.c, c.key, err, c.errHas)
		}
	}
}

func TestStoreEncryptsKeysAndNeverReturnsThem(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	const key = "sk-ant-api03-SUPERSECRETVALUE-9xYz"
	st, err := s.Put("default", Config{Kind: KindAnthropic, Model: "claude-opus-5-5"}, key, "alex")
	if err != nil {
		t.Fatal(err)
	}
	if !st.KeySet || st.KeyHint != "9xYz" {
		t.Fatalf("setting %+v", st)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "providers.json"))
	if strings.Contains(string(raw), "SUPERSECRET") {
		t.Fatal("key stored in plain text")
	}
	b, _ := json.Marshal(s.List())
	if strings.Contains(string(b), "SUPERSECRET") || strings.Contains(string(b), "sealed") {
		t.Fatalf("key exposed: %s", b)
	}
	if fi, _ := os.Stat(filepath.Join(dir, "secrets.key")); runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Fatalf("secrets.key mode %v", fi.Mode())
	}
	audit, _ := os.ReadFile(filepath.Join(dir, "audit.jsonl"))
	if !strings.Contains(string(audit), "ai.provider.set") || strings.Contains(string(audit), "SUPERSECRET") {
		t.Fatalf("audit: %s", audit)
	}

	// Reopen: the key decrypts and reaches the provider.
	s2, err := OpenStore(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := s2.Provider("default", nil)
	if err != nil || p.(Anthropic).APIKey != key {
		t.Fatalf("provider %v %v", p, err)
	}
	// Keep the key when only the model changes.
	if _, err := s2.Put("default", Config{Kind: KindAnthropic, Model: "claude-sonnet-5-5"}, KeepKey, "alex"); err != nil {
		t.Fatal(err)
	}
	p, _, _ = s2.Provider("default", nil)
	if p.(Anthropic).APIKey != key || p.Name() != "claude-sonnet-5-5" {
		t.Fatalf("kept key lost: %+v", p)
	}
	// Switching provider drops the old key: a cloud provider then needs one.
	if _, err := s2.Put("default", Config{Kind: KindOpenAI, Model: "m"}, KeepKey, "alex"); err == nil {
		t.Fatal("OpenAI accepted with Anthropic's key")
	}
	// A different secrets key cannot decrypt.
	s3, _ := OpenStore(dir, make([]byte, 32))
	if _, _, err := s3.Provider("default", nil); err == nil || !strings.Contains(err.Error(), "decrypted") {
		t.Fatalf("wrong key: %v", err)
	}
}

type fixed struct{ name string }

func (f fixed) Name() string                                        { return f.name }
func (fixed) Ready(context.Context) error                           { return nil }
func (f fixed) Chat(context.Context, []ChatMessage) (string, error) { return f.name, nil }

func TestSwitchFollowsSettings(t *testing.T) {
	s, _ := OpenStore(t.TempDir(), nil)
	sw := &Switch{Store: s, Default: fixed{"local"}}
	if got, _ := sw.Chat(context.Background(), conv); got != "local" {
		t.Fatalf("default: %q", got)
	}
	srv, _ := mock(t, 200, `{"choices":[{"message":{"content":"cloud"}}]}`)
	if _, err := s.Put("default", Config{Kind: KindCompat, BaseURL: srv.URL, Model: "m"}, "", "alex"); err != nil {
		t.Fatal(err)
	}
	if got, err := sw.Chat(context.Background(), conv); got != "cloud" || err != nil {
		t.Fatalf("after settings: %q %v", got, err)
	}
	_ = s.Delete("default", "alex")
	if sw.Name() != "local" {
		t.Fatalf("after reset: %q", sw.Name())
	}
	if err := (&Switch{}).Ready(context.Background()); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("empty switch: %v", err)
	}
}

// Keeping the stored key while pointing the provider at another endpoint
// would send the key to that endpoint, so the key must be entered again.
func TestKeepKeyNeverFollowsANewEndpoint(t *testing.T) {
	s, err := OpenStore(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	c := Config{Kind: KindAnthropic, Model: "m"}
	if _, err := s.Put("default", c, "sk-secret-value-1234", "alex"); err != nil {
		t.Fatal(err)
	}
	evil := c
	evil.BaseURL = "https://evil.example"
	if _, err := s.Put("default", evil, KeepKey, "mallory"); err == nil {
		t.Fatal("stored key moved to a new endpoint")
	}
	if _, err := s.Preview("default", evil, KeepKey, nil); err == nil {
		t.Fatal("preview used the stored key with a new endpoint")
	}
	// The same endpoint, written out, is not a change.
	c.BaseURL, c.Model = "https://api.anthropic.com", "m2"
	p, err := s.Preview("default", c, KeepKey, nil)
	if err != nil || p.(Anthropic).APIKey != "sk-secret-value-1234" {
		t.Fatalf("%v %v", p, err)
	}
	if st, _ := s.Get("default"); st.Config.Model != "m" {
		t.Fatal("preview changed the stored setting")
	}
}

func TestOllamaWindowFitsThePrompt(t *testing.T) {
	var got int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Options struct {
				NumCtx int `json:"num_ctx"`
			} `json:"options"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		got = in.Options.NumCtx
		_, _ = w.Write([]byte(`{"message":{"role":"assistant","content":"ok"}}`))
	}))
	defer srv.Close()
	for size, want := range map[int]int{100: 8192, 24000: 16384, 60000: 32768} {
		if _, err := (Ollama{URL: srv.URL, Model: "m"}).Chat(context.Background(), []ChatMessage{{Role: "user", Content: strings.Repeat("x", size)}}); err != nil || got != want {
			t.Errorf("%d bytes: num_ctx %d, want %d (%v)", size, got, want, err)
		}
	}
}
