// Package github is Ops-release.ai's GitHub integration: webhook verification and
// push-event parsing, OAuth web login, GitHub App installation tokens, commit
// statuses and token-authenticated checkout. Open core, standard library only.
// BaseURL/APIURL are configurable for GitHub Enterprise Server and for tests.
package github

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

var (
	ErrBadSignature = errors.New("github: webhook signature mismatch")
	ErrNoSecret     = errors.New("github: webhook secret is not configured")
)

// VerifySignature checks X-Hub-Signature-256 ("sha256=<hex>") over the raw
// request body in constant time. An empty secret is refused: unsigned
// webhooks would let anyone trigger an infrastructure apply.
func VerifySignature(secret []byte, body []byte, header string) error {
	if len(secret) == 0 {
		return ErrNoSecret
	}
	hexSig, ok := strings.CutPrefix(header, "sha256=")
	if !ok {
		return ErrBadSignature
	}
	got, err := hex.DecodeString(hexSig)
	if err != nil {
		return ErrBadSignature
	}
	m := hmac.New(sha256.New, secret)
	m.Write(body)
	if !hmac.Equal(got, m.Sum(nil)) {
		return ErrBadSignature
	}
	return nil
}

// Sign returns the X-Hub-Signature-256 header value for body (used by tests
// and by local webhook replay tooling).
func Sign(secret, body []byte) string {
	m := hmac.New(sha256.New, secret)
	m.Write(body)
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

// PushEvent is the subset of the "push" webhook payload Ops-release.ai uses.
type PushEvent struct {
	Ref     string `json:"ref"`
	Before  string `json:"before"`
	After   string `json:"after"`
	Deleted bool   `json:"deleted"`
	Repo    struct {
		FullName      string `json:"full_name"`
		CloneURL      string `json:"clone_url"`
		DefaultBranch string `json:"default_branch"`
	} `json:"repository"`
	Pusher struct {
		Name string `json:"name"`
	} `json:"pusher"`
	HeadCommit *struct {
		ID      string `json:"id"`
		Message string `json:"message"`
	} `json:"head_commit"`
	Installation *struct {
		ID int64 `json:"id"`
	} `json:"installation"`
}

// Branch returns the branch name for refs/heads/<name>, or "" for tags.
func (e PushEvent) Branch() string {
	b, ok := strings.CutPrefix(e.Ref, "refs/heads/")
	if !ok {
		return ""
	}
	return b
}

// ParsePush decodes and sanity-checks a push payload.
func ParsePush(body []byte) (PushEvent, error) {
	var e PushEvent
	if err := json.Unmarshal(body, &e); err != nil {
		return e, fmt.Errorf("github: push payload: %w", err)
	}
	if e.Repo.FullName == "" || e.Repo.CloneURL == "" || e.Ref == "" {
		return e, errors.New("github: push payload: repository.full_name, repository.clone_url and ref are required")
	}
	if !e.Deleted && !isSHA(e.After) {
		return e, fmt.Errorf("github: push payload: after %q is not a commit sha", e.After)
	}
	return e, nil
}

func isSHA(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !strings.ContainsRune("0123456789abcdef", c) {
			return false
		}
	}
	return true
}
