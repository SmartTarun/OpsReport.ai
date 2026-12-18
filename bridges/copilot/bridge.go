// Command copilot-bridge lets an Ops-release.ai server use GitHub Copilot as
// its AI provider, with every person answering under their own GitHub
// account and Copilot licence.
//
// The open core has no vendor SDKs, so the GitHub Copilot SDK lives here, in
// a separate program. The bridge serves a small OpenAI-style API on the
// loopback interface; the server sends each question with the asking
// person's GitHub token, and the bridge runs it as one short Copilot session
// for that person: no tools, no file access, no shell.
//
//	GET  /healthz              the Copilot runtime is up
//	GET  /v1/whoami            whose token this is (checks it with GitHub; no Copilot request)
//	POST /v1/chat/completions  {model, messages} -> {choices:[{message:{content}}]}
package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"
)

// asker runs one question as the token's owner.
type asker interface {
	Ask(ctx context.Context, token, model, system, prompt string) (string, error)
	Healthy(ctx context.Context) error
}

// errAuth means Copilot did not accept the person's token or licence.
var errAuth = errors.New("GitHub Copilot did not accept this account: check that it has a Copilot licence and the token is still valid")

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// bridge is the HTTP side.
type bridge struct {
	ask       asker
	key       string // optional shared secret
	githubAPI string
	client    *http.Client
	timeout   time.Duration
}

func (b *bridge) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if err := b.ask.Healthy(r.Context()); err != nil {
			writeErr(w, http.StatusServiceUnavailable, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
	mux.HandleFunc("GET /v1/whoami", b.authed(func(w http.ResponseWriter, r *http.Request, token string) {
		login, err := githubUser(r.Context(), b.client, b.githubAPI, token)
		if err != nil {
			writeErr(w, http.StatusUnauthorized, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"githubLogin": login})
	}))
	mux.HandleFunc("POST /v1/chat/completions", b.authed(func(w http.ResponseWriter, r *http.Request, token string) {
		var in struct {
			Model    string    `json:"model"`
			Messages []message `json:"messages"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&in); err != nil {
			writeErr(w, http.StatusBadRequest, "the body must be JSON with model and messages")
			return
		}
		system, prompt := flatten(in.Messages)
		if strings.TrimSpace(prompt) == "" {
			writeErr(w, http.StatusBadRequest, "there is no question to answer")
			return
		}
		model := strings.TrimSpace(in.Model)
		if model == "" {
			model = "auto"
		}
		ctx, cancel := context.WithTimeout(r.Context(), b.timeout)
		defer cancel()
		start := time.Now()
		text, err := b.ask.Ask(ctx, token, model, system, prompt)
		switch {
		case errors.Is(err, errAuth):
			log.Printf("copilot-bridge: %s: refused the account", model)
			writeErr(w, http.StatusUnauthorized, err.Error())
			return
		case err != nil:
			log.Printf("copilot-bridge: %s: %v", model, err)
			writeErr(w, http.StatusBadGateway, "GitHub Copilot: "+err.Error())
			return
		}
		log.Printf("copilot-bridge: %s answered in %s", model, time.Since(start).Round(time.Millisecond))
		writeJSON(w, http.StatusOK, map[string]any{
			"id": fmt.Sprintf("copilot-%d", time.Now().UnixNano()), "object": "chat.completion", "model": model,
			"choices": []any{map[string]any{"index": 0, "finish_reason": "stop",
				"message": map[string]string{"role": "assistant", "content": strings.TrimSpace(text)}}},
		})
	}))
	return mux
}

// authed checks the bridge key and takes the person's GitHub token.
func (b *bridge) authed(h func(http.ResponseWriter, *http.Request, string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if b.key != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Copilot-Bridge-Key")), []byte(b.key)) != 1 {
			writeErr(w, http.StatusForbidden, "wrong or missing bridge key")
			return
		}
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || strings.TrimSpace(token) == "" {
			writeErr(w, http.StatusUnauthorized, "send the person's GitHub token as a bearer token")
			return
		}
		h(w, r, strings.TrimSpace(token))
	}
}

// flatten turns a chat into Copilot's system message and one prompt. Each
// question is a fresh session, so earlier turns are written into the prompt.
func flatten(msgs []message) (system, prompt string) {
	var sys, turns []string
	for _, m := range msgs {
		switch m.Role {
		case "system":
			sys = append(sys, m.Content)
		case "assistant":
			turns = append(turns, "Assistant: "+m.Content)
		default:
			turns = append(turns, "User: "+m.Content)
		}
	}
	system = strings.Join(sys, "\n\n")
	switch len(turns) {
	case 0:
		return system, ""
	case 1:
		return system, strings.TrimPrefix(turns[0], "User: ")
	}
	return system, "The conversation so far:\n\n" + strings.Join(turns, "\n\n") + "\n\nReply to the last user message."
}

func githubUser(ctx context.Context, c *http.Client, api, token string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(api, "/")+"/user", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := c.Do(req)
	if err != nil {
		return "", fmt.Errorf("GitHub is not reachable: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return "", fmt.Errorf("GitHub did not accept this token (%s)", resp.Status)
	}
	var u struct {
		Login string `json:"login"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&u); err != nil || u.Login == "" {
		return "", errors.New("GitHub did not say who this token belongs to")
	}
	return u.Login, nil
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]any{"error": map[string]string{"message": msg}})
}
