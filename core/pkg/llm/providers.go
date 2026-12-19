package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/awsapi"
)

const (
	chatTimeout = 3 * time.Minute
	maxTokens   = 8192
)

// ---- Ollama (local) ----

// Ollama talks to a local Ollama server (https://ollama.com), which runs
// Llama and other open-weight models on the engineer's own machine.
type Ollama struct {
	URL    string // default http://localhost:11434
	Model  string // e.g. llama3.1:8b
	Client *http.Client
}

func (o Ollama) base() string {
	if o.URL == "" {
		return "http://localhost:11434"
	}
	return strings.TrimRight(o.URL, "/")
}

// Name is the model name.
func (o Ollama) Name() string { return o.Model }

// Local reports whether Ollama runs on this machine (or beside it in the
// same compose project), so prompts never leave it.
func (o Ollama) Local() bool {
	switch strings.Split(hostOf(o.base()), ":")[0] {
	case "localhost", "127.0.0.1", "host.docker.internal", "ollama":
		return true
	}
	return false
}

// Describe says where data goes.
func (o Ollama) Describe() string {
	if o.Local() {
		return "running locally through Ollama; no data leaves this machine"
	}
	return "running through Ollama; prompts are sent to " + hostOf(o.base())
}

// ErrModelMissing means Ollama is running but the model is not pulled.
var ErrModelMissing = errors.New("llm: model is not installed in Ollama")

// Ready checks that Ollama answers and has the model.
func (o Ollama) Ready(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, o.base()+"/api/tags", nil)
	raw, err := do(httpClient(o.Client, chatTimeout), req, "Ollama at "+o.base())
	if err != nil {
		return err
	}
	var tags struct {
		Models []struct {
			Name  string `json:"name"`
			Model string `json:"model"`
		} `json:"models"`
	}
	if err := json.Unmarshal(raw, &tags); err != nil {
		return fmt.Errorf("llm: Ollama tags: %w", err)
	}
	want := o.Model
	for _, m := range tags.Models {
		for _, n := range []string{m.Name, m.Model} {
			if n == want || (!strings.Contains(want, ":") && strings.TrimSuffix(n, ":latest") == want) {
				return nil
			}
		}
	}
	return fmt.Errorf("%w: run `ollama pull %s`", ErrModelMissing, want)
}

// Test is Ready: listing local models is free.
func (o Ollama) Test(ctx context.Context) error { return o.Ready(ctx) }

// contextWindow is the window to ask Ollama for. Its default is small, and it
// drops the start of a longer prompt (the rules and the top of the file)
// without an error. Few sizes, because a change makes Ollama reload the model.
func contextWindow(msgs []ChatMessage) int {
	const reply = 4096
	n := 0
	for _, m := range msgs {
		n += len(m.Content)
	}
	for _, w := range []int{8192, 16384} {
		if n/3+reply <= w { // about 3 bytes of code per token
			return w
		}
	}
	return 32768
}

// Chat sends one non-streaming chat request.
func (o Ollama) Chat(ctx context.Context, msgs []ChatMessage) (string, error) {
	body, _ := json.Marshal(map[string]any{
		"model": o.Model, "messages": msgs, "stream": false,
		"options": map[string]any{"temperature": 0.2, "num_ctx": contextWindow(msgs)},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.base()+"/api/chat", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	raw, err := do(httpClient(o.Client, chatTimeout), req, "Ollama")
	if err != nil {
		return "", err
	}
	var out struct {
		Message ChatMessage `json:"message"`
		Error   string      `json:"error"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("llm: Ollama reply: %w", err)
	}
	if out.Error != "" {
		return "", errors.New("llm: Ollama: " + out.Error)
	}
	return strings.TrimSpace(out.Message.Content), nil
}

// ---- Anthropic (Claude) ----

// Anthropic calls the Claude Messages API with the customer's own key.
type Anthropic struct {
	BaseURL string // default https://api.anthropic.com
	APIKey  string
	Model   string // e.g. claude-opus-5-5
	Client  *http.Client
}

func (a Anthropic) base() string {
	if a.BaseURL == "" {
		return "https://api.anthropic.com"
	}
	return strings.TrimRight(a.BaseURL, "/")
}

// Name is the model name.
func (a Anthropic) Name() string { return a.Model }

// Describe says where data goes.
func (a Anthropic) Describe() string {
	return "Claude through your Anthropic account; prompts are sent to Anthropic"
}

// Ready checks the configuration only (no call).
func (a Anthropic) Ready(context.Context) error {
	if a.APIKey == "" || a.Model == "" {
		return fmt.Errorf("%w: Anthropic needs an API key and a model", ErrNotConfigured)
	}
	return nil
}

func (a Anthropic) header(req *http.Request) {
	req.Header.Set("x-api-key", a.APIKey)
	req.Header.Set("anthropic-version", "2023-06-01")
	req.Header.Set("content-type", "application/json")
}

// Test lists models, which is free.
func (a Anthropic) Test(ctx context.Context) error {
	if err := a.Ready(ctx); err != nil {
		return err
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, a.base()+"/v1/models?limit=1", nil)
	a.header(req)
	_, err := do(httpClient(a.Client, 30*time.Second), req, "Anthropic")
	return err
}

// fallbackModels accept the server-side refusal fallback ("default" mode).
var fallbackModels = map[string]bool{
	"claude-fable-5-2": true, "claude-fable-5-1": true, "claude-opus-5-5": true,
	"claude-opus-5": true, "claude-sonnet-5-5": true,
}

// Chat sends one Messages API request.
func (a Anthropic) Chat(ctx context.Context, msgs []ChatMessage) (string, error) {
	if err := a.Ready(ctx); err != nil {
		return "", err
	}
	system, rest := split(msgs)
	body := map[string]any{"model": a.Model, "max_tokens": maxTokens, "messages": rest}
	if system != "" {
		body["system"] = system
	}
	fallback := fallbackModels[a.Model]
	if fallback {
		// A request a safety classifier declines is re-served by the
		// recommended fallback model inside the same call.
		body["fallbacks"] = "default"
	}
	raw, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.base()+"/v1/messages", bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	a.header(req)
	if fallback {
		req.Header.Set("anthropic-beta", "server-side-fallback-2026-07-01")
	}
	resp, err := do(httpClient(a.Client, chatTimeout), req, "Anthropic")
	if err != nil {
		return "", err
	}
	var out struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		StopReason string `json:"stop_reason"`
	}
	if err := json.Unmarshal(resp, &out); err != nil {
		return "", fmt.Errorf("llm: Anthropic reply: %w", err)
	}
	if out.StopReason == "refusal" {
		return "", errors.New("llm: Claude declined this request")
	}
	var b strings.Builder
	for _, c := range out.Content {
		if c.Type == "text" {
			b.WriteString(c.Text)
		}
	}
	return strings.TrimSpace(b.String()), nil
}

// ---- OpenAI and OpenAI-compatible (ChatGPT models, Gemini, Mistral, vLLM...) ----

// OpenAICompatible calls a /chat/completions endpoint with a bearer key.
// It serves OpenAI, Google Gemini (OpenAI-compatible endpoint), Mistral and
// self-hosted gateways such as vLLM, LM Studio or LiteLLM.
type OpenAICompatible struct {
	Label   string // OpenAI, Gemini, Mistral, ...
	BaseURL string // e.g. https://api.openai.com/v1
	APIKey  string // optional for self-hosted endpoints
	Model   string
	Client  *http.Client
}

// Name is the model name.
func (o OpenAICompatible) Name() string { return o.Model }

// Describe says where data goes.
func (o OpenAICompatible) Describe() string {
	return fmt.Sprintf("%s through your account; prompts are sent to %s", o.label(), hostOf(o.BaseURL))
}

func (o OpenAICompatible) label() string {
	if o.Label == "" {
		return "OpenAI-compatible endpoint"
	}
	return o.Label
}

// Ready checks the configuration only (no call).
func (o OpenAICompatible) Ready(context.Context) error {
	if o.BaseURL == "" || o.Model == "" {
		return fmt.Errorf("%w: %s needs an endpoint and a model", ErrNotConfigured, o.label())
	}
	return nil
}

func (o OpenAICompatible) header(req *http.Request) {
	if o.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+o.APIKey)
	}
	req.Header.Set("Content-Type", "application/json")
}

// Test lists models, which is free.
func (o OpenAICompatible) Test(ctx context.Context) error {
	if err := o.Ready(ctx); err != nil {
		return err
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(o.BaseURL, "/")+"/models", nil)
	o.header(req)
	_, err := do(httpClient(o.Client, 30*time.Second), req, o.label())
	return err
}

// Chat sends one chat completion request.
func (o OpenAICompatible) Chat(ctx context.Context, msgs []ChatMessage) (string, error) {
	if err := o.Ready(ctx); err != nil {
		return "", err
	}
	raw, _ := json.Marshal(map[string]any{"model": o.Model, "messages": msgs})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(o.BaseURL, "/")+"/chat/completions", bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	o.header(req)
	resp, err := do(httpClient(o.Client, chatTimeout), req, o.label())
	if err != nil {
		return "", err
	}
	return parseChatCompletion(resp, o.label())
}

func parseChatCompletion(raw []byte, what string) (string, error) {
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
				Refusal string `json:"refusal"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("llm: %s reply: %w", what, err)
	}
	if len(out.Choices) == 0 {
		return "", fmt.Errorf("llm: %s returned no answer", what)
	}
	if r := out.Choices[0].Message.Refusal; r != "" && out.Choices[0].Message.Content == "" {
		return "", fmt.Errorf("llm: %s declined: %s", what, r)
	}
	return strings.TrimSpace(out.Choices[0].Message.Content), nil
}

func hostOf(u string) string {
	p, err := url.Parse(u)
	if err != nil || p.Host == "" {
		return u
	}
	return p.Host
}

// ---- Azure OpenAI ----

// AzureOpenAI calls a model deployment in the customer's Azure OpenAI
// resource, so prompts stay in their Azure tenant and region.
type AzureOpenAI struct {
	Endpoint   string // https://<resource>.openai.azure.com
	Deployment string
	APIVersion string // default 2024-10-21
	APIKey     string
	Client     *http.Client
}

func (a AzureOpenAI) version() string {
	if a.APIVersion == "" {
		return "2024-10-21"
	}
	return a.APIVersion
}

// Name is the deployment name.
func (a AzureOpenAI) Name() string { return a.Deployment }

// Describe says where data goes.
func (a AzureOpenAI) Describe() string {
	return "Azure OpenAI in your Azure tenant (" + hostOf(a.Endpoint) + ")"
}

// Ready checks the configuration only (no call).
func (a AzureOpenAI) Ready(context.Context) error {
	if a.Endpoint == "" || a.Deployment == "" || a.APIKey == "" {
		return fmt.Errorf("%w: Azure OpenAI needs an endpoint, a deployment and an API key", ErrNotConfigured)
	}
	return nil
}

// Test lists models, which is free.
func (a AzureOpenAI) Test(ctx context.Context) error {
	if err := a.Ready(ctx); err != nil {
		return err
	}
	u := strings.TrimRight(a.Endpoint, "/") + "/openai/models?api-version=" + url.QueryEscape(a.version())
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	req.Header.Set("api-key", a.APIKey)
	_, err := do(httpClient(a.Client, 30*time.Second), req, "Azure OpenAI")
	return err
}

// Chat sends one chat completion to the deployment.
func (a AzureOpenAI) Chat(ctx context.Context, msgs []ChatMessage) (string, error) {
	if err := a.Ready(ctx); err != nil {
		return "", err
	}
	u := strings.TrimRight(a.Endpoint, "/") + "/openai/deployments/" + url.PathEscape(a.Deployment) +
		"/chat/completions?api-version=" + url.QueryEscape(a.version())
	raw, _ := json.Marshal(map[string]any{"messages": msgs})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	req.Header.Set("api-key", a.APIKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := do(httpClient(a.Client, chatTimeout), req, "Azure OpenAI")
	if err != nil {
		return "", err
	}
	return parseChatCompletion(resp, "Azure OpenAI")
}

// ---- Amazon Bedrock ----

// Bedrock calls the Bedrock Converse API in the customer's AWS account,
// signed with Signature V4. It serves Claude, Llama, Mistral, Amazon Nova
// and other Bedrock models with one request shape.
type Bedrock struct {
	Region   string // e.g. us-east-1
	Model    string // model or inference profile id
	Creds    awsapi.Credentials
	Endpoint string // optional override (tests, VPC endpoints)
	Client   *http.Client
	Now      func() time.Time
}

func (b Bedrock) base(service string) string {
	if b.Endpoint != "" {
		return strings.TrimRight(b.Endpoint, "/")
	}
	return "https://" + service + "." + b.Region + ".amazonaws.com"
}

func (b Bedrock) now() time.Time {
	if b.Now != nil {
		return b.Now()
	}
	return time.Now()
}

// Name is the model id.
func (b Bedrock) Name() string { return b.Model }

// Describe says where data goes.
func (b Bedrock) Describe() string {
	return "Amazon Bedrock in your AWS account (" + b.Region + ")"
}

// Ready checks the configuration only (no call).
func (b Bedrock) Ready(context.Context) error {
	if b.Region == "" || b.Model == "" || b.Creds.AccessKeyID == "" || b.Creds.SecretAccessKey == "" {
		return fmt.Errorf("%w: Bedrock needs a region, a model and AWS access keys", ErrNotConfigured)
	}
	return nil
}

// Test lists foundation models, which is free.
func (b Bedrock) Test(ctx context.Context) error {
	if err := b.Ready(ctx); err != nil {
		return err
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, b.base("bedrock")+"/foundation-models", nil)
	awsapi.Sign(req, nil, b.Creds, b.Region, "bedrock", b.now())
	_, err := do(httpClient(b.Client, 30*time.Second), req, "Amazon Bedrock")
	return err
}

// Chat sends one Converse request.
func (b Bedrock) Chat(ctx context.Context, msgs []ChatMessage) (string, error) {
	if err := b.Ready(ctx); err != nil {
		return "", err
	}
	system, rest := split(msgs)
	type text struct {
		Text string `json:"text"`
	}
	type msg struct {
		Role    string `json:"role"`
		Content []text `json:"content"`
	}
	in := map[string]any{"inferenceConfig": map[string]any{"maxTokens": maxTokens}}
	ms := make([]msg, 0, len(rest))
	for _, m := range rest {
		ms = append(ms, msg{Role: m.Role, Content: []text{{m.Content}}})
	}
	in["messages"] = ms
	if system != "" {
		in["system"] = []text{{system}}
	}
	raw, _ := json.Marshal(in)
	u, err := url.Parse(b.base("bedrock-runtime"))
	if err != nil {
		return "", err
	}
	u.Path = "/model/" + b.Model + "/converse"
	u.RawPath = "/model/" + url.PathEscape(b.Model) + "/converse"
	u.RawPath = strings.ReplaceAll(u.RawPath, ":", "%3A")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	awsapi.Sign(req, raw, b.Creds, b.Region, "bedrock", b.now())
	resp, err := do(httpClient(b.Client, chatTimeout), req, "Amazon Bedrock")
	if err != nil {
		return "", err
	}
	var out struct {
		Output struct {
			Message struct {
				Content []text `json:"content"`
			} `json:"message"`
		} `json:"output"`
		StopReason string `json:"stopReason"`
	}
	if err := json.Unmarshal(resp, &out); err != nil {
		return "", fmt.Errorf("llm: Bedrock reply: %w", err)
	}
	if out.StopReason == "guardrail_intervened" || out.StopReason == "content_filtered" {
		return "", errors.New("llm: Bedrock declined this request (" + out.StopReason + ")")
	}
	var sb strings.Builder
	for _, c := range out.Output.Message.Content {
		sb.WriteString(c.Text)
	}
	return strings.TrimSpace(sb.String()), nil
}
