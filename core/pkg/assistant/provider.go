// Package assistant is the FDE engagement assistant. It answers questions
// about one customer engagement from its documents, business requirements and
// the live delivery record (releases, approvals, policy and cost results),
// and drafts deliverables (a pipeline file, a go-live plan) for signed
// sign-off. It runs on a local model through Ollama, so no data leaves the
// machine and there is no per-token cost; with no model running it still
// answers from search and live facts ("offline" mode).
//
// The assistant is read-only: it never changes infrastructure, approvals or
// requirements. Anything it drafts is stored as a draft deliverable that a
// person must sign off before it can be committed to a repository.
package assistant

import (
	"bytes"
	"context"
	"encoding/json"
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
	Name() string
	// Ready reports whether the model can answer now.
	Ready(ctx context.Context) error
	Chat(ctx context.Context, msgs []ChatMessage) (string, error)
}

// Ollama talks to a local Ollama server (https://ollama.com), which runs
// Llama and other open-weight models on the FDE's own machine.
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

func (o Ollama) client() *http.Client {
	if o.Client != nil {
		return o.Client
	}
	return &http.Client{Timeout: 3 * time.Minute}
}

// Name is the model name.
func (o Ollama) Name() string { return o.Model }

// ErrModelMissing means Ollama is running but the model is not pulled.
var ErrModelMissing = errors.New("assistant: model is not installed in Ollama")

// Ready checks that Ollama answers and has the model.
func (o Ollama) Ready(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, o.base()+"/api/tags", nil)
	resp, err := o.client().Do(req)
	if err != nil {
		return fmt.Errorf("assistant: Ollama is not reachable at %s", o.base())
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("assistant: Ollama returned %s", resp.Status)
	}
	var tags struct {
		Models []struct {
			Name  string `json:"name"`
			Model string `json:"model"`
		} `json:"models"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&tags); err != nil {
		return fmt.Errorf("assistant: Ollama tags: %w", err)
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

// Chat sends one non-streaming chat request.
func (o Ollama) Chat(ctx context.Context, msgs []ChatMessage) (string, error) {
	body, _ := json.Marshal(map[string]any{
		"model": o.Model, "messages": msgs, "stream": false,
		"options": map[string]any{"temperature": 0.2},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.base()+"/api/chat", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := o.client().Do(req)
	if err != nil {
		return "", fmt.Errorf("assistant: Ollama: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("assistant: Ollama returned %s: %s", resp.Status, strings.TrimSpace(string(raw)))
	}
	var out struct {
		Message ChatMessage `json:"message"`
		Error   string      `json:"error"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", fmt.Errorf("assistant: Ollama reply: %w", err)
	}
	if out.Error != "" {
		return "", errors.New("assistant: Ollama: " + out.Error)
	}
	return strings.TrimSpace(out.Message.Content), nil
}
