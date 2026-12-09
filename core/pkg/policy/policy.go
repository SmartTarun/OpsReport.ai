// Package policy is the public extension point for promotion gates.
// Open-core ships OPA-backed gates; enterprise modules (RBAC, tenancy)
// plug in by implementing Gate. Nothing in core knows enterprise exists.
package policy

import (
	"context"
	"errors"
	"fmt"
)

// Subject is who is asking to act, and on what.
type Subject struct {
	Principal string   // authenticated identity, e.g. "alice@acme.io"
	Groups    []string // identity-provider groups
	Tenant    string
	Action    string // e.g. "promote", "rollback"
	Target    string // e.g. "prod/network"
}

// Decision is a gate's verdict. Reason is always set so it can be attested.
type Decision struct {
	Gate    string
	Allowed bool
	Reason  string
}

// Gate evaluates one Subject. Implementations must be side-effect free so
// gates can be re-evaluated idempotently during retries and rollbacks.
type Gate interface {
	Name() string
	Evaluate(ctx context.Context, s Subject) (Decision, error)
}

// ErrDenied wraps every denial returned by Chain.Evaluate.
var ErrDenied = errors.New("policy: denied")

// Chain evaluates gates in order; all must allow. An evaluation error is a
// denial (fail closed).
type Chain []Gate

func (c Chain) Evaluate(ctx context.Context, s Subject) ([]Decision, error) {
	out := make([]Decision, 0, len(c))
	for _, g := range c {
		d, err := g.Evaluate(ctx, s)
		if err != nil {
			out = append(out, Decision{Gate: g.Name(), Allowed: false, Reason: "error: " + err.Error()})
			return out, fmt.Errorf("%w: gate %s errored: %v", ErrDenied, g.Name(), err)
		}
		d.Gate = g.Name()
		out = append(out, d)
		if !d.Allowed {
			return out, fmt.Errorf("%w: gate %s: %s", ErrDenied, g.Name(), d.Reason)
		}
	}
	return out, nil
}
