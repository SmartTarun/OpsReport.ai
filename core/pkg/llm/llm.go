// Package llm is the pluggable language-model layer used by the engagement
// assistant and the coding agent. A workspace picks one provider: a local
// model through Ollama (the default: no data leaves the machine and there is
// no per-token cost), or the customer's own account with Anthropic (Claude),
// OpenAI (ChatGPT models), Azure OpenAI, Google Gemini, Amazon Bedrock,
// Mistral or any OpenAI-compatible endpoint (vLLM, LM Studio, LiteLLM, ...).
//
// All providers are plain HTTP clients built on the standard library, so the
// open core has no vendor SDK dependencies. API keys are kept encrypted at
// rest by Store and are never returned by the API.
package llm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// ChatMessage is one message sent to a model.
type ChatMessage struct {
	Role    string `json:"role"` // system | user | assistant
	Content string `json:"content"`
}

// Provider is a chat model.
type Provider interface {
	// Name is the model name shown to people.
	Name() string
	// Ready reports whether the provider is configured and can answer now.
	// It never makes a billable call.
	Ready(ctx context.Context) error
	Chat(ctx context.Context, msgs []ChatMessage) (string, error)
}

// Tester is implemented by providers that can check credentials with a
// free call (listing models), so "Test connection" costs nothing.
type Tester interface {
	Test(ctx context.Context) error
}

// Describer is implemented by providers that know where data goes, for the
// status line shown next to every answer.
type Describer interface {
	Describe() string
}

// ErrNotConfigured means the provider is missing a key, model or endpoint.
var ErrNotConfigured = errors.New("llm: provider is not configured")

// split separates the system prompt from the conversation, for APIs that take
// it as a separate field (Anthropic, Bedrock).
func split(msgs []ChatMessage) (system string, rest []ChatMessage) {
	var sys []string
	for _, m := range msgs {
		if m.Role == "system" {
			sys = append(sys, m.Content)
			continue
		}
		rest = append(rest, m)
	}
	return strings.Join(sys, "\n\n"), rest
}

func httpClient(c *http.Client, d time.Duration) *http.Client {
	if c != nil {
		return c
	}
	return &http.Client{Timeout: d}
}

// do sends req and returns the body of a 2xx response. Error bodies are
// shortened and never include request headers, so keys cannot leak.
func do(c *http.Client, req *http.Request, what string) ([]byte, error) {
	resp, err := c.Do(req)
	if err != nil {
		return nil, fmt.Errorf("llm: %s is not reachable: %w", what, redactURL(err))
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode/100 != 2 {
		msg := strings.TrimSpace(string(raw))
		if len(msg) > 300 {
			msg = msg[:300] + "..."
		}
		switch resp.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			return nil, fmt.Errorf("llm: %s rejected the credentials (%s)", what, resp.Status)
		}
		return nil, fmt.Errorf("llm: %s returned %s: %s", what, resp.Status, msg)
	}
	return raw, nil
}

// redactURL drops query strings (Gemini-style ?key=) from transport errors.
func redactURL(err error) error {
	s := err.Error()
	if i := strings.Index(s, "?"); i >= 0 {
		if j := strings.IndexAny(s[i:], "\": "); j > 0 {
			s = s[:i] + s[i+j:]
		} else {
			s = s[:i]
		}
	}
	return errors.New(s)
}
