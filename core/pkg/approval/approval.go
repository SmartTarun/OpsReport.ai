// Package approval implements signed, immutable deployment approvals.
//
// An approval is an in-toto style statement ("approver X approves release R,
// commit C with configuration digest D, for environment E") wrapped in a DSSE
// envelope. Approvals are bound to exactly one release configuration and one
// environment: a different commit, a changed configuration or another
// environment never inherits them. Compliance is therefore a property of the
// stored envelopes themselves, re-checkable offline with the trust keyring,
// with no external ticketing system involved.
package approval

import (
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/canonical"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
)

const (
	// PayloadType is the DSSE payload type of approval statements.
	PayloadType = "application/vnd.oprelease.approval+json"
	// StatementType identifies the statement schema.
	StatementType = "https://oprelease.ai/approval/v1"
)

// Decision is an approver's verdict.
type Decision string

const (
	Approve Decision = "approve"
	Reject  Decision = "reject"
)

// ErrInvalid reports an incomplete or malformed statement.
var ErrInvalid = errors.New("approval: invalid statement")

// Statement is what an approver signs (or what the server attests on behalf
// of an authenticated approver).
type Statement struct {
	Type         string    `json:"_type"`
	ReleaseID    string    `json:"releaseId"`
	Commit       string    `json:"commit"`
	ConfigDigest string    `json:"configDigest,omitempty"` // empty only before the release's first deployment
	Environment  string    `json:"environment"`
	Approver     string    `json:"approver"`
	Decision     Decision  `json:"decision"`
	Comment      string    `json:"comment,omitempty"`
	At           time.Time `json:"at"`
}

func (s Statement) validate() error {
	switch {
	case s.Type != StatementType:
		return fmt.Errorf("%w: _type %q", ErrInvalid, s.Type)
	case s.ReleaseID == "" || s.Commit == "" || s.Environment == "" || s.Approver == "":
		return fmt.Errorf("%w: releaseId, commit, environment and approver are required", ErrInvalid)
	case s.Decision != Approve && s.Decision != Reject:
		return fmt.Errorf("%w: decision %q", ErrInvalid, s.Decision)
	case s.At.IsZero():
		return fmt.Errorf("%w: at is required", ErrInvalid)
	}
	return nil
}

// Sign canonicalises (RFC 8785) and signs st.
func Sign(st Statement, signers ...dsse.Signer) (dsse.Envelope, error) {
	st.Type = StatementType
	st.At = st.At.UTC()
	if err := st.validate(); err != nil {
		return dsse.Envelope{}, err
	}
	raw, err := canonical.Marshal(st)
	if err != nil {
		return dsse.Envelope{}, err
	}
	return dsse.Sign(PayloadType, raw, signers...)
}

// Open verifies env against keys and returns the authenticated statement.
func Open(env dsse.Envelope, keys dsse.Keyring) (Statement, error) {
	payload, _, err := dsse.Verify(env, PayloadType, keys, 1)
	if err != nil {
		return Statement{}, err
	}
	var st Statement
	if err := canonical.StrictUnmarshal(payload, &st); err != nil {
		return Statement{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	return st, st.validate()
}

// Requirement is what a deployment needs before it may run.
type Requirement struct {
	ReleaseID    string
	Commit       string
	ConfigDigest string
	Environment  string
	Required     int      // distinct approvers needed
	Forbidden    []string // identities whose approvals do not count (four-eyes)
}

// Result is the outcome of evaluating a set of envelopes.
type Result struct {
	Approved  bool     `json:"approved"`
	Rejected  bool     `json:"rejected"`
	Approvers []string `json:"approvers"`
	Rejecters []string `json:"rejecters,omitempty"`
	Invalid   []string `json:"invalid,omitempty"` // why envelopes were not counted
}

// Evaluate re-verifies every envelope and decides. Envelopes that fail
// verification, are bound to anything else than req, or come from a
// forbidden identity are reported in Invalid and never counted. A single
// valid rejection rejects the deployment.
func Evaluate(envs []dsse.Envelope, keys dsse.Keyring, req Requirement) Result {
	res := Result{Approvers: []string{}}
	for i, env := range envs {
		st, err := Open(env, keys)
		if err != nil {
			res.Invalid = append(res.Invalid, fmt.Sprintf("#%d: %v", i, err))
			continue
		}
		if st.ReleaseID != req.ReleaseID || st.Commit != req.Commit || st.Environment != req.Environment ||
			st.ConfigDigest != req.ConfigDigest {
			res.Invalid = append(res.Invalid, fmt.Sprintf("#%d: %s's approval is bound to another release or environment", i, st.Approver))
			continue
		}
		if slices.Contains(req.Forbidden, st.Approver) {
			res.Invalid = append(res.Invalid, fmt.Sprintf("#%d: %s may not approve their own change", i, st.Approver))
			continue
		}
		switch st.Decision {
		case Approve:
			if !slices.Contains(res.Approvers, st.Approver) {
				res.Approvers = append(res.Approvers, st.Approver)
			}
		case Reject:
			if !slices.Contains(res.Rejecters, st.Approver) {
				res.Rejecters = append(res.Rejecters, st.Approver)
			}
		}
	}
	res.Rejected = len(res.Rejecters) > 0
	res.Approved = !res.Rejected && len(res.Approvers) >= req.Required
	return res
}
