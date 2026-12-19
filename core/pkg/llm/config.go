package llm

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/awsapi"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/journal"
)

// Kind identifies a provider.
type Kind string

// Provider kinds.
const (
	KindOllama    Kind = "ollama"
	KindAnthropic Kind = "anthropic"
	KindOpenAI    Kind = "openai"
	KindAzure     Kind = "azure-openai"
	KindGemini    Kind = "gemini"
	KindBedrock   Kind = "bedrock"
	KindMistral   Kind = "mistral"
	KindCompat    Kind = "openai-compatible"
)

// Field is one setting a provider needs, for the settings form.
type Field struct {
	Name        string `json:"name"` // model | baseURL | region | accessKeyID | apiVersion | apiKey
	Label       string `json:"label"`
	Placeholder string `json:"placeholder,omitempty"`
	Required    bool   `json:"required"`
	Secret      bool   `json:"secret,omitempty"`
}

// KindInfo describes a provider for the picker.
type KindInfo struct {
	Kind         Kind    `json:"kind"`
	Label        string  `json:"label"`
	Vendor       string  `json:"vendor"`
	Local        bool    `json:"local"` // no data leaves the customer's machine or network
	DataNote     string  `json:"dataNote"`
	DefaultModel string  `json:"defaultModel,omitempty"`
	BaseURL      string  `json:"baseURL,omitempty"`
	Fields       []Field `json:"fields"`
	// Recommended marks the provider the picker suggests first.
	Recommended bool `json:"recommended,omitempty"`
}

var (
	fModel   = Field{Name: "model", Label: "Model", Required: true}
	fKey     = Field{Name: "apiKey", Label: "API key", Required: true, Secret: true}
	fBaseURL = Field{Name: "baseURL", Label: "Endpoint URL", Required: true}
)

func with(f Field, ph string) Field { f.Placeholder = ph; return f }

// Kinds is the provider catalog, in the order the picker shows it.
var Kinds = []KindInfo{
	{Kind: KindOllama, Label: "Local model (Ollama)", Vendor: "Meta Llama and other open models", Local: true,
		DataNote: "Runs on your machine. No data leaves it and there is no per-token cost.", DefaultModel: "llama3.1:8b",
		BaseURL: "http://localhost:11434",
		Fields:  []Field{with(fModel, "llama3.1:8b"), with(fBaseURL, "http://localhost:11434")}},
	{Kind: KindAnthropic, Label: "Claude (Anthropic)", Vendor: "Anthropic",
		DataNote: "Prompts are sent to Anthropic under your account's terms.", DefaultModel: "claude-opus-5-5",
		BaseURL: "https://api.anthropic.com",
		Fields:  []Field{with(fModel, "claude-opus-5-5"), fKey}},
	{Kind: KindOpenAI, Label: "ChatGPT models (OpenAI)", Vendor: "OpenAI",
		DataNote: "Prompts are sent to OpenAI under your account's terms.", BaseURL: "https://api.openai.com/v1",
		Fields: []Field{with(fModel, "a model id from your OpenAI account"), fKey}},
	{Kind: KindAzure, Label: "Azure OpenAI", Vendor: "Microsoft Azure",
		DataNote: "Prompts stay in your Azure tenant and region.",
		Fields: []Field{with(fBaseURL, "https://<resource>.openai.azure.com"),
			{Name: "model", Label: "Deployment name", Required: true},
			{Name: "apiVersion", Label: "API version", Placeholder: "2024-10-21"}, fKey}},
	{Kind: KindGemini, Label: "Gemini (Google)", Vendor: "Google",
		DataNote: "Prompts are sent to Google under your account's terms.",
		BaseURL:  "https://generativelanguage.googleapis.com/v1beta/openai",
		Fields:   []Field{with(fModel, "a Gemini model id"), fKey}},
	{Kind: KindBedrock, Label: "Amazon Bedrock", Vendor: "AWS",
		DataNote: "Prompts stay in your AWS account and region.",
		Fields: []Field{{Name: "region", Label: "Region", Placeholder: "us-east-1", Required: true},
			with(fModel, "model or inference profile id"),
			{Name: "accessKeyID", Label: "Access key ID", Required: true},
			{Name: "apiKey", Label: "Secret access key", Required: true, Secret: true}}},
	{Kind: KindMistral, Label: "Mistral", Vendor: "Mistral AI",
		DataNote: "Prompts are sent to Mistral under your account's terms.", BaseURL: "https://api.mistral.ai/v1",
		Fields: []Field{with(fModel, "a Mistral model id"), fKey}},
	{Kind: KindCompat, Label: "OpenAI-compatible endpoint", Vendor: "vLLM, LM Studio, LiteLLM, ...",
		DataNote: "Prompts go to the endpoint you set. Self-hosted endpoints keep data on your network.",
		Fields: []Field{with(fBaseURL, "http://gpu-box:8000/v1"), fModel,
			{Name: "apiKey", Label: "API key (optional)", Secret: true}}},
}

// Info returns the catalog entry for k.
func Info(k Kind) (KindInfo, bool) {
	for _, i := range Kinds {
		if i.Kind == k {
			return i, true
		}
	}
	return KindInfo{}, false
}

// Config is a provider choice without its secret.
type Config struct {
	Kind        Kind   `json:"kind"`
	Model       string `json:"model,omitempty"`
	BaseURL     string `json:"baseURL,omitempty"`
	Region      string `json:"region,omitempty"`
	AccessKeyID string `json:"accessKeyID,omitempty"`
	APIVersion  string `json:"apiVersion,omitempty"`
}

// Validate checks the config against the catalog. hasKey says whether a
// secret is (or will be) stored.
func (c Config) Validate(hasKey bool) error {
	info, ok := Info(c.Kind)
	if !ok {
		return fmt.Errorf("llm: unknown provider %q", c.Kind)
	}
	val := map[string]string{"model": c.Model, "baseURL": c.withDefaults().BaseURL, "region": c.Region,
		"accessKeyID": c.AccessKeyID, "apiVersion": c.APIVersion}
	for _, f := range info.Fields {
		if !f.Required {
			continue
		}
		if f.Secret {
			if !hasKey {
				return fmt.Errorf("llm: %s needs %s", info.Label, strings.ToLower(f.Label))
			}
			continue
		}
		if strings.TrimSpace(val[f.Name]) == "" && !(f.Name == "model" && info.DefaultModel != "") {
			return fmt.Errorf("llm: %s needs %s", info.Label, strings.ToLower(f.Label))
		}
	}
	if b := c.withDefaults().BaseURL; b != "" {
		u, err := url.Parse(b)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("llm: endpoint must be an http(s) URL")
		}
		if u.User != nil {
			return fmt.Errorf("llm: put credentials in the key field, not the URL")
		}
	}
	return nil
}

func (c Config) withDefaults() Config {
	info, _ := Info(c.Kind)
	if c.BaseURL == "" {
		c.BaseURL = info.BaseURL
	}
	if c.Model == "" {
		c.Model = info.DefaultModel
	}
	return c
}

// Build makes the provider for c with its secret. client may be nil.
func Build(c Config, secret string, client *http.Client) (Provider, error) {
	if err := c.Validate(secret != ""); err != nil {
		return nil, err
	}
	c = c.withDefaults()
	switch c.Kind {
	case KindOllama:
		return Ollama{URL: c.BaseURL, Model: c.Model, Client: client}, nil
	case KindAnthropic:
		return Anthropic{BaseURL: c.BaseURL, APIKey: secret, Model: c.Model, Client: client}, nil
	case KindAzure:
		return AzureOpenAI{Endpoint: c.BaseURL, Deployment: c.Model, APIVersion: c.APIVersion, APIKey: secret, Client: client}, nil
	case KindBedrock:
		return Bedrock{Region: c.Region, Model: c.Model, Endpoint: c.BaseURL, Client: client,
			Creds: awsapi.Credentials{AccessKeyID: c.AccessKeyID, SecretAccessKey: secret}}, nil
	case KindCopilot:
		return Copilot{BridgeURL: c.BaseURL, Model: c.Model, BridgeKey: secret, Client: client}, nil
	case KindOpenAI, KindGemini, KindMistral, KindCompat:
		info, _ := Info(c.Kind)
		return OpenAICompatible{Label: info.Label, BaseURL: c.BaseURL, APIKey: secret, Model: c.Model, Client: client}, nil
	}
	return nil, fmt.Errorf("llm: unknown provider %q", c.Kind)
}

// Setting is what the API shows about a scope's provider: never the key.
type Setting struct {
	Scope     string    `json:"scope"`
	Config    Config    `json:"config"`
	KeySet    bool      `json:"keySet"`
	KeyHint   string    `json:"keyHint,omitempty"` // last 4 characters
	UpdatedBy string    `json:"updatedBy,omitempty"`
	UpdatedAt time.Time `json:"updatedAt,omitempty"`
}

type stored struct {
	Setting
	Sealed string `json:"sealed,omitempty"` // base64(nonce|AES-GCM ciphertext) of the key
}

// Store keeps provider settings per scope (a workspace; "default" for the
// whole server), with keys encrypted at rest with AES-256-GCM. Every change
// is recorded in a hash-chained audit journal (without the key).
type Store struct {
	mu    sync.Mutex
	path  string
	aead  cipher.AEAD
	audit *journal.Journal
	d     map[string]stored
	cp    *copilotState // GitHub connections and Copilot policy, loaded on first use
	Now   func() time.Time
}

// OpenStore opens (or creates) the store in dir. key is the 32-byte
// encryption key; when nil, a random key is created in dir/secrets.key with
// mode 0600 (set OPRELEASE_SECRETS_KEY to keep it outside the data folder).
func OpenStore(dir string, key []byte) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if key == nil {
		kp := filepath.Join(dir, "secrets.key")
		raw, err := os.ReadFile(kp)
		switch {
		case err == nil:
			key, err = base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
			if err != nil {
				return nil, fmt.Errorf("llm: %s: %w", kp, err)
			}
		case errors.Is(err, os.ErrNotExist):
			key = make([]byte, 32)
			if _, err := rand.Read(key); err != nil {
				return nil, err
			}
			if err := os.WriteFile(kp, []byte(base64.StdEncoding.EncodeToString(key)), 0o600); err != nil {
				return nil, err
			}
		default:
			return nil, err
		}
	}
	if len(key) != 32 {
		return nil, errors.New("llm: the secrets key must be 32 bytes")
	}
	blk, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(blk)
	if err != nil {
		return nil, err
	}
	s := &Store{path: filepath.Join(dir, "providers.json"), aead: aead, d: map[string]stored{}}
	if s.audit, err = journal.Open(filepath.Join(dir, "audit.jsonl")); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(s.path)
	if err == nil {
		if err := json.Unmarshal(raw, &s.d); err != nil {
			return nil, fmt.Errorf("llm: %s: %w", s.path, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return s, nil
}

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Get returns a scope's setting. ok is false when the scope has none.
func (s *Store) Get(scope string) (Setting, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.d[scope]
	return st.Setting, ok
}

// List returns every scope's setting.
func (s *Store) List() []Setting {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Setting, 0, len(s.d))
	for _, st := range s.d {
		out = append(out, st.Setting)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Scope < out[j].Scope })
	return out
}

// KeepKey, as the key in Put, keeps the stored key.
const KeepKey = "\x00keep"

// sameEndpoint reports whether a key stored for old may be used with c. A key
// never follows a change of endpoint: whoever can edit the settings could
// otherwise send it to a server of their own.
func sameEndpoint(old, c Config) bool {
	return old.Kind == c.Kind && strings.TrimRight(old.withDefaults().BaseURL, "/") == strings.TrimRight(c.withDefaults().BaseURL, "/")
}

// Preview builds the provider for settings that are not saved yet, to test a
// connection. key works like in Put.
func (s *Store) Preview(scope string, c Config, key string, client *http.Client) (Provider, error) {
	if key != KeepKey {
		return Build(c, strings.TrimSpace(key), client)
	}
	s.mu.Lock()
	st, ok := s.d[scope]
	s.mu.Unlock()
	if !ok || !sameEndpoint(st.Config, c) {
		return Build(c, "", client)
	}
	secret, err := s.unseal(scope, st)
	if err != nil {
		return nil, err
	}
	return Build(c, secret, client)
}

// Put saves a scope's provider. key is the new secret, "" for none, or
// KeepKey to keep the stored one (only for the same provider and endpoint).
func (s *Store) Put(scope string, c Config, key, actor string) (Setting, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, had := s.d[scope]
	sealed, hint := "", ""
	switch {
	case key == KeepKey:
		if had && sameEndpoint(old.Config, c) {
			sealed, hint = old.Sealed, old.KeyHint
		}
	case key != "":
		key = strings.TrimSpace(key)
		nonce := make([]byte, s.aead.NonceSize())
		if _, err := rand.Read(nonce); err != nil {
			return Setting{}, err
		}
		sealed = base64.StdEncoding.EncodeToString(s.aead.Seal(nonce, nonce, []byte(key), []byte(scope)))
		if len(key) > 8 {
			hint = key[len(key)-4:]
		}
	}
	if err := c.Validate(sealed != ""); err != nil {
		return Setting{}, err
	}
	st := stored{Setting: Setting{Scope: scope, Config: c, KeySet: sealed != "", KeyHint: hint,
		UpdatedBy: actor, UpdatedAt: s.now().UTC()}, Sealed: sealed}
	s.d[scope] = st
	if err := s.saveLocked(); err != nil {
		if had {
			s.d[scope] = old
		} else {
			delete(s.d, scope)
		}
		return Setting{}, err
	}
	_, _ = s.audit.Append(journal.Entry{Kind: "ai.provider.set", Time: st.UpdatedAt, Workspace: scope,
		Detail: map[string]string{"actor": actor, "kind": string(c.Kind), "model": c.Model, "keySet": fmt.Sprint(st.KeySet)}})
	return st.Setting, nil
}

// Delete removes a scope's setting (the server falls back to its default).
func (s *Store) Delete(scope, actor string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, ok := s.d[scope]
	if !ok {
		return nil
	}
	delete(s.d, scope)
	if err := s.saveLocked(); err != nil {
		s.d[scope] = old
		return err
	}
	_, _ = s.audit.Append(journal.Entry{Kind: "ai.provider.reset", Time: s.now().UTC(), Workspace: scope,
		Detail: map[string]string{"actor": actor}})
	return nil
}

// Provider builds the provider stored for scope.
func (s *Store) Provider(scope string, client *http.Client) (Provider, Setting, error) {
	s.mu.Lock()
	st, ok := s.d[scope]
	s.mu.Unlock()
	if !ok {
		return nil, Setting{}, ErrNotConfigured
	}
	secret, err := s.unseal(scope, st)
	if err != nil {
		return nil, st.Setting, err
	}
	p, err := Build(st.Config, secret, client)
	return p, st.Setting, err
}

// unseal decrypts a stored key ("" when none is stored).
func (s *Store) unseal(scope string, st stored) (string, error) {
	if st.Sealed == "" {
		return "", nil
	}
	raw, err := base64.StdEncoding.DecodeString(st.Sealed)
	n := s.aead.NonceSize()
	if err != nil || len(raw) < n {
		return "", errors.New("llm: stored key is damaged; enter it again")
	}
	plain, err := s.aead.Open(nil, raw[:n], raw[n:], []byte(scope))
	if err != nil {
		return "", errors.New("llm: stored key cannot be decrypted (was the secrets key changed?); enter it again")
	}
	return string(plain), nil
}

func (s *Store) saveLocked() error {
	raw, err := json.MarshalIndent(s.d, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}
