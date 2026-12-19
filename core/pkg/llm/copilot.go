package llm

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/journal"
)

// GitHub Copilot as a provider. Unlike the other providers there is no
// server-wide key: every person connects their own GitHub account and the
// model answers under their own Copilot licence. The open core stays free of
// vendor SDKs, so the GitHub Copilot SDK lives in a small separate program,
// the Copilot bridge (bridges/copilot), which serves an OpenAI-style
// /v1/chat/completions on the loopback interface. This provider sends each
// request to the bridge with the asking person's GitHub token.
//
// Who is asking travels in the request context (WithCaller). Switch looks up
// that person's token and the engagement's policy: someone who has not
// connected GitHub, and any engagement where an admin blocked Copilot, gets
// the server's local model instead, so customer documents never leave the
// network against an admin's choice.

// KindCopilot is GitHub Copilot through each person's own account.
const KindCopilot Kind = "github-copilot"

// CopilotBridgeURL is where the Copilot bridge listens by default.
const CopilotBridgeURL = "http://127.0.0.1:4319"

func init() {
	Kinds = append(Kinds, KindInfo{Kind: KindCopilot, Label: "GitHub Copilot (each person's own account)", Vendor: "GitHub",
		DataNote: "Each person connects their own GitHub account and uses their Copilot licence: there is no shared key and no new AI bill. " +
			"Prompts are sent to GitHub's models under that licence. People who have not connected GitHub, and engagements where an admin blocked Copilot, get the server's local model.",
		DefaultModel: "auto", BaseURL: CopilotBridgeURL, Recommended: true,
		Fields: []Field{with(fModel, "auto (or a model id from your Copilot plan)"),
			{Name: "baseURL", Label: "Copilot bridge URL", Placeholder: CopilotBridgeURL, Required: true},
			{Name: "apiKey", Label: "Bridge key (optional, if the bridge has COPILOT_BRIDGE_KEY)", Secret: true}}})
}

// Errors from the Copilot provider. Switch falls back to the local model on
// both when it has one.
var (
	ErrGitHubNotConnected = errors.New("llm: connect your GitHub account to use GitHub Copilot (AI settings, Your GitHub Copilot)")
	ErrCopilotBlocked     = errors.New("llm: an admin turned GitHub Copilot off for this engagement")
)

// Caller is who is asking, and about which engagement ("" for none).
type Caller struct {
	Login      string
	Engagement string
}

type callerKey struct{}
type githubTokenKey struct{}

// WithCaller records who is asking, for providers that act as that person.
func WithCaller(ctx context.Context, c Caller) context.Context {
	return context.WithValue(ctx, callerKey{}, c)
}

// CallerFrom returns the caller recorded by WithCaller.
func CallerFrom(ctx context.Context) Caller {
	c, _ := ctx.Value(callerKey{}).(Caller)
	return c
}

func withGitHubToken(ctx context.Context, tok string) context.Context {
	return context.WithValue(ctx, githubTokenKey{}, tok)
}

func githubToken(ctx context.Context) string {
	t, _ := ctx.Value(githubTokenKey{}).(string)
	return t
}

// Copilot calls the Copilot bridge as the person in the context.
type Copilot struct {
	BridgeURL string
	Model     string
	BridgeKey string // optional shared secret, if the bridge was started with one
	Client    *http.Client
}

// Name is the model name.
func (c Copilot) Name() string { return "GitHub Copilot (" + c.Model + ")" }

// Describe says where data goes.
func (c Copilot) Describe() string {
	return "GitHub Copilot under your own GitHub account; prompts are sent to GitHub's models"
}

func (c Copilot) req(ctx context.Context, method, path string, body []byte) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.BridgeURL, "/")+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if t := githubToken(ctx); t != "" {
		req.Header.Set("Authorization", "Bearer "+t)
	}
	if c.BridgeKey != "" {
		req.Header.Set("X-Copilot-Bridge-Key", c.BridgeKey)
	}
	return req, nil
}

// Ready checks that the person has connected GitHub. It makes no call.
func (c Copilot) Ready(ctx context.Context) error {
	if c.BridgeURL == "" {
		return fmt.Errorf("%w: GitHub Copilot needs the bridge URL", ErrNotConfigured)
	}
	if githubToken(ctx) == "" {
		return ErrGitHubNotConnected
	}
	return nil
}

// Test asks the bridge whether it is up and the token is accepted. It uses
// no Copilot request.
func (c Copilot) Test(ctx context.Context) error {
	if c.BridgeURL == "" {
		return fmt.Errorf("%w: GitHub Copilot needs the bridge URL", ErrNotConfigured)
	}
	path := "/healthz"
	if githubToken(ctx) != "" {
		path = "/v1/whoami"
	}
	req, err := c.req(ctx, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	_, err = do(httpClient(c.Client, 30*time.Second), req, "the Copilot bridge at "+c.BridgeURL)
	return err
}

// Chat sends one chat completion request through the bridge.
func (c Copilot) Chat(ctx context.Context, msgs []ChatMessage) (string, error) {
	if err := c.Ready(ctx); err != nil {
		return "", err
	}
	raw, _ := json.Marshal(map[string]any{"model": c.Model, "messages": msgs})
	req, err := c.req(ctx, http.MethodPost, "/v1/chat/completions", raw)
	if err != nil {
		return "", err
	}
	out, err := do(httpClient(c.Client, chatTimeout), req, "GitHub Copilot")
	if err != nil {
		return "", err
	}
	return parseChatCompletion(out, "GitHub Copilot")
}

// ---- Per-person GitHub connections and per-engagement policy ---------------

// GitHubConnection is what the API shows about a person's GitHub link: never
// the token.
type GitHubConnection struct {
	Login       string    `json:"login"`       // the person in this server
	GitHubLogin string    `json:"githubLogin"` // their GitHub account
	TokenHint   string    `json:"tokenHint,omitempty"`
	Via         string    `json:"via"` // device | token
	ConnectedAt time.Time `json:"connectedAt"`
}

type sealedConnection struct {
	GitHubConnection
	Sealed string `json:"sealed"`
}

type copilotState struct {
	Connections map[string]sealedConnection `json:"connections"`
	Blocked     map[string]string           `json:"blockedEngagements"` // engagement -> who blocked it
}

func (s *Store) copilotPath() string { return filepath.Join(filepath.Dir(s.path), "copilot.json") }

// copilotLocked loads the Copilot state on first use. s.mu must be held.
func (s *Store) copilotLocked() (*copilotState, error) {
	if s.cp != nil {
		return s.cp, nil
	}
	st := &copilotState{Connections: map[string]sealedConnection{}, Blocked: map[string]string{}}
	raw, err := os.ReadFile(s.copilotPath())
	switch {
	case err == nil:
		if err := json.Unmarshal(raw, st); err != nil {
			return nil, fmt.Errorf("llm: %s: %w", s.copilotPath(), err)
		}
		if st.Connections == nil {
			st.Connections = map[string]sealedConnection{}
		}
		if st.Blocked == nil {
			st.Blocked = map[string]string{}
		}
	case !errors.Is(err, os.ErrNotExist):
		return nil, err
	}
	s.cp = st
	return st, nil
}

func (s *Store) saveCopilotLocked() error {
	raw, err := json.MarshalIndent(s.cp, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.copilotPath() + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.copilotPath())
}

func connectionAAD(login string) []byte { return []byte("github-token:" + login) }

// ConnectGitHub stores login's GitHub token, encrypted, replacing any earlier one.
func (s *Store) ConnectGitHub(login, githubLogin, token, via string) (GitHubConnection, error) {
	login, token = strings.TrimSpace(login), strings.TrimSpace(token)
	if login == "" || token == "" {
		return GitHubConnection{}, errors.New("llm: a login and a token are required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.copilotLocked()
	if err != nil {
		return GitHubConnection{}, err
	}
	nonce := make([]byte, s.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return GitHubConnection{}, err
	}
	c := GitHubConnection{Login: login, GitHubLogin: githubLogin, Via: via, ConnectedAt: s.now().UTC()}
	if len(token) > 8 {
		c.TokenHint = token[len(token)-4:]
	}
	old, had := st.Connections[login]
	st.Connections[login] = sealedConnection{GitHubConnection: c,
		Sealed: base64.StdEncoding.EncodeToString(s.aead.Seal(nonce, nonce, []byte(token), connectionAAD(login)))}
	if err := s.saveCopilotLocked(); err != nil {
		if had {
			st.Connections[login] = old
		} else {
			delete(st.Connections, login)
		}
		return GitHubConnection{}, err
	}
	_, _ = s.audit.Append(journal.Entry{Kind: "ai.copilot.connected", Time: c.ConnectedAt,
		Detail: map[string]string{"actor": login, "githubLogin": githubLogin, "via": via}})
	return c, nil
}

// DisconnectGitHub forgets login's GitHub token.
func (s *Store) DisconnectGitHub(login string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.copilotLocked()
	if err != nil {
		return err
	}
	old, ok := st.Connections[login]
	if !ok {
		return nil
	}
	delete(st.Connections, login)
	if err := s.saveCopilotLocked(); err != nil {
		st.Connections[login] = old
		return err
	}
	_, _ = s.audit.Append(journal.Entry{Kind: "ai.copilot.disconnected", Time: s.now().UTC(),
		Detail: map[string]string{"actor": login, "githubLogin": old.GitHubLogin}})
	return nil
}

// GitHubConnectionOf returns login's connection, without the token.
func (s *Store) GitHubConnectionOf(login string) (GitHubConnection, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.copilotLocked()
	if err != nil {
		return GitHubConnection{}, false
	}
	c, ok := st.Connections[login]
	return c.GitHubConnection, ok
}

// GitHubToken decrypts login's GitHub token ("" when not connected).
func (s *Store) GitHubToken(login string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.copilotLocked()
	if err != nil {
		return "", err
	}
	c, ok := st.Connections[login]
	if !ok || login == "" {
		return "", nil
	}
	raw, err := base64.StdEncoding.DecodeString(c.Sealed)
	n := s.aead.NonceSize()
	if err != nil || len(raw) < n {
		return "", errors.New("llm: the stored GitHub token is damaged; connect GitHub again")
	}
	plain, err := s.aead.Open(nil, raw[:n], raw[n:], connectionAAD(login))
	if err != nil {
		return "", errors.New("llm: the stored GitHub token cannot be decrypted (was the secrets key changed?); connect GitHub again")
	}
	return string(plain), nil
}

// SetCopilotBlocked turns GitHub Copilot off (or back on) for one engagement.
func (s *Store) SetCopilotBlocked(engagement string, blocked bool, actor string) error {
	if strings.TrimSpace(engagement) == "" {
		return errors.New("llm: an engagement is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.copilotLocked()
	if err != nil {
		return err
	}
	old, had := st.Blocked[engagement]
	if blocked == had {
		return nil
	}
	if blocked {
		st.Blocked[engagement] = actor
	} else {
		delete(st.Blocked, engagement)
	}
	if err := s.saveCopilotLocked(); err != nil {
		if had {
			st.Blocked[engagement] = old
		} else {
			delete(st.Blocked, engagement)
		}
		return err
	}
	kind := journal.Kind("ai.copilot.allowed")
	if blocked {
		kind = "ai.copilot.blocked"
	}
	_, _ = s.audit.Append(journal.Entry{Kind: kind, Time: s.now().UTC(), Workspace: engagement,
		Detail: map[string]string{"actor": actor}})
	return nil
}

// CopilotBlocked reports whether an admin turned Copilot off for engagement.
func (s *Store) CopilotBlocked(engagement string) bool {
	if engagement == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.copilotLocked()
	if err != nil {
		return true // fail closed: keep documents local
	}
	_, ok := st.Blocked[engagement]
	return ok
}

// CopilotBlockedEngagements lists the engagements with Copilot turned off.
func (s *Store) CopilotBlockedEngagements() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.copilotLocked()
	if err != nil {
		return nil
	}
	out := make([]string, 0, len(st.Blocked))
	for e := range st.Blocked {
		out = append(out, e)
	}
	sort.Strings(out)
	return out
}
