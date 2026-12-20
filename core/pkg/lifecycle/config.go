// Package lifecycle models environments (Dev, QA, Prod, ...), lifecycles
// (the ordered phases a release must pass through) and deployments of one
// immutable release into each environment.
//
// A release is a commit of a repository. Its configuration is pinned by the
// config root hash of every Terraform workspace the first time it deploys
// successfully; every later environment must prove the identical
// configuration before it applies, so what reaches Prod is byte-for-byte the
// configuration that was verified in the environments before it. Promotion
// is gated by signed approvals (package approval) and every state change is
// written to a hash-chained audit journal.
package lifecycle

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
)

// Environment is a deployment target with its own Terraform state and
// approval rule.
type Environment struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// Approvals is how many distinct people must approve before a release
	// deploys here (0 = automatic).
	Approvals int `json:"approvals"`
	// AllowSelfApproval lets the pusher or requester count as an approver.
	// Off by default (four-eyes).
	AllowSelfApproval bool `json:"allowSelfApproval,omitempty"`
	// AutoPromote queues this environment automatically when the previous
	// phase succeeds (approvals still apply).
	AutoPromote bool `json:"autoPromote,omitempty"`
	// Approvers, when set, are the only people (logins) whose approval
	// counts here. Empty: anyone signed in except the pusher and requester.
	Approvers []string `json:"approvers,omitempty"`
}

// MayApprove reports whether login is allowed to decide deployments here.
func (e Environment) MayApprove(login string) bool {
	return len(e.Approvers) == 0 || slices.Contains(e.Approvers, login)
}

// Lifecycle is an ordered list of environment names.
type Lifecycle struct {
	Name   string   `json:"name"`
	Phases []string `json:"phases"`
}

// Config is the server's environment and lifecycle catalogue.
type Config struct {
	Environments []Environment     `json:"environments"`
	Lifecycles   []Lifecycle       `json:"lifecycles"`
	Default      string            `json:"default"`         // lifecycle used by repos not listed in Repos
	Repos        map[string]string `json:"repos,omitempty"` // repo full name -> lifecycle
}

var ErrInvalidConfig = errors.New("lifecycle: invalid config")

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// LoadConfig strictly parses and validates a config file.
func LoadConfig(path string) (Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var c Config
	if err := dec.Decode(&c); err != nil {
		return Config{}, fmt.Errorf("%w: %s: %v", ErrInvalidConfig, path, err)
	}
	return c, c.Validate()
}

// Validate checks names, references and ordering.
func (c Config) Validate() error {
	bad := func(f string, a ...any) error { return fmt.Errorf("%w: "+f, append([]any{ErrInvalidConfig}, a...)...) }
	envs := map[string]bool{}
	for _, e := range c.Environments {
		if !nameRE.MatchString(e.Name) {
			return bad("environment name %q must match %s", e.Name, nameRE)
		}
		if envs[e.Name] {
			return bad("duplicate environment %q", e.Name)
		}
		if e.Approvals < 0 || e.Approvals > 10 {
			return bad("environment %q: approvals must be 0..10", e.Name)
		}
		for _, a := range e.Approvers {
			if !loginRE.MatchString(a) {
				return bad("environment %q: approver %q is not a valid login", e.Name, a)
			}
		}
		// A list shorter than the count can never be satisfied: every
		// deployment there would wait for approval forever.
		if n := len(e.Approvers); n > 0 && n < e.Approvals {
			return bad("environment %q needs %d approvals but only %d person(s) may approve (%s): add approvers or lower the count", e.Name, e.Approvals, n, strings.Join(e.Approvers, ", "))
		}
		envs[e.Name] = true
	}
	lcs := map[string]bool{}
	for _, l := range c.Lifecycles {
		if !nameRE.MatchString(l.Name) {
			return bad("lifecycle name %q must match %s", l.Name, nameRE)
		}
		if lcs[l.Name] {
			return bad("duplicate lifecycle %q", l.Name)
		}
		if len(l.Phases) == 0 {
			return bad("lifecycle %q has no phases", l.Name)
		}
		seen := map[string]bool{}
		for _, p := range l.Phases {
			if !envs[p] {
				return bad("lifecycle %q: unknown environment %q", l.Name, p)
			}
			if seen[p] {
				return bad("lifecycle %q: environment %q appears twice", l.Name, p)
			}
			seen[p] = true
		}
		lcs[l.Name] = true
	}
	if !lcs[c.Default] {
		return bad("default lifecycle %q is not defined", c.Default)
	}
	for repo, l := range c.Repos {
		if !lcs[l] {
			return bad("repo %q: unknown lifecycle %q", repo, l)
		}
	}
	return nil
}

// Environment returns the named environment.
func (c Config) Environment(name string) (Environment, bool) {
	for _, e := range c.Environments {
		if e.Name == name {
			return e, true
		}
	}
	return Environment{}, false
}

// LifecycleFor returns the lifecycle a repo's releases follow.
func (c Config) LifecycleFor(repo string) Lifecycle {
	name := c.Default
	if n, ok := c.Repos[repo]; ok {
		name = n
	}
	for _, l := range c.Lifecycles {
		if l.Name == name {
			return l
		}
	}
	return Lifecycle{}
}

// Index returns env's position in l, or -1.
func (l Lifecycle) Index(env string) int {
	for i, p := range l.Phases {
		if p == env {
			return i
		}
	}
	return -1
}

var loginRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}$`)

// Example is a three-stage catalogue: dev deploys on push, qa needs one
// approval, prod needs two.
func Example() Config {
	return Config{
		Environments: []Environment{
			{Name: "dev", Description: "Every push to a release branch", Approvals: 0},
			{Name: "qa", Description: "Integration testing", Approvals: 1, AutoPromote: true},
			{Name: "prod", Description: "Customer facing", Approvals: 2},
		},
		Lifecycles: []Lifecycle{{Name: "standard", Phases: []string{"dev", "qa", "prod"}}},
		Default:    "standard",
	}
}
