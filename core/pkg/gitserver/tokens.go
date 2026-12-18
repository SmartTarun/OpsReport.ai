package gitserver

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// TokenPrefix marks Ops-release.ai personal access tokens (makes leaked tokens
// greppable by secret scanners).
const TokenPrefix = "opr_"

// TokenInfo describes an issued token. The secret itself is never stored,
// only its SHA-256.
type TokenInfo struct {
	ID       string    `json:"id"`
	User     string    `json:"user"`
	Label    string    `json:"label"`
	Hash     string    `json:"hash"`
	Created  time.Time `json:"createdAt"`
	LastUsed time.Time `json:"lastUsedAt,omitzero"`
}

// Tokens is a file-backed personal access token store for Git over HTTP.
type Tokens struct {
	path string
	mu   sync.Mutex
	m    map[string]*TokenInfo // id -> info
}

// OpenTokens loads (or creates) the store at path.
func OpenTokens(path string) (*Tokens, error) {
	t := &Tokens{path: path, m: map[string]*TokenInfo{}}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return t, os.MkdirAll(filepath.Dir(path), 0o700)
	}
	if err != nil {
		return nil, err
	}
	return t, json.Unmarshal(raw, &t.m)
}

func (t *Tokens) saveLocked() error {
	raw, err := json.MarshalIndent(t.m, "", "  ")
	if err != nil {
		return err
	}
	tmp := t.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, t.path)
}

func hashToken(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// Issue creates a token for user and returns the secret (shown once).
func (t *Tokens) Issue(user, label string) (string, TokenInfo, error) {
	if user == "" {
		return "", TokenInfo{}, errors.New("gitserver: token user is required")
	}
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", TokenInfo{}, err
	}
	secret := TokenPrefix + hex.EncodeToString(b)
	id := make([]byte, 6)
	_, _ = rand.Read(id)
	info := TokenInfo{ID: hex.EncodeToString(id), User: user, Label: label, Hash: hashToken(secret), Created: time.Now().UTC()}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.m[info.ID] = &info
	return secret, info, t.saveLocked()
}

// List returns user's tokens (without hashes).
func (t *Tokens) List(user string) []TokenInfo {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := []TokenInfo{}
	for _, i := range t.m {
		if i.User == user {
			c := *i
			c.Hash = ""
			out = append(out, c)
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].Created.Before(out[b].Created) })
	return out
}

// Revoke deletes user's token id. Revoking a missing token is not an error.
func (t *Tokens) Revoke(user, id string) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if i, ok := t.m[id]; ok && i.User == user {
		delete(t.m, id)
		return t.saveLocked()
	}
	return nil
}

// Check returns the user owning secret.
func (t *Tokens) Check(secret string) (string, bool) {
	if !strings.HasPrefix(secret, TokenPrefix) {
		return "", false
	}
	h := hashToken(secret)
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, i := range t.m {
		if subtle.ConstantTimeCompare([]byte(i.Hash), []byte(h)) == 1 {
			if time.Since(i.LastUsed) > time.Minute {
				i.LastUsed = time.Now().UTC()
				_ = t.saveLocked()
			}
			return i.User, true
		}
	}
	return "", false
}

// BasicAuth authorizes Git requests with HTTP basic auth: any username (or
// the token owner's) and a personal access token as the password.
func (t *Tokens) BasicAuth(r *http.Request) (string, bool) {
	u, p, ok := r.BasicAuth()
	if !ok {
		return "", false
	}
	user, ok := t.Check(p)
	if !ok || (u != user && u != "token" && u != "x-access-token") {
		return "", false
	}
	return user, true
}
