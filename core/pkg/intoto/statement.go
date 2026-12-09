// Package intoto builds and parses in-toto Statement v1 documents. Statements
// are serialized canonically so the same statement always produces the same
// DSSE payload bytes.
package intoto

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/canonical"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
)

const (
	StatementType = "https://in-toto.io/Statement/v1"
	PayloadType   = "application/vnd.in-toto+json"
)

var (
	ErrStatementType = errors.New("intoto: unexpected _type")
	ErrPredicateType = errors.New("intoto: unexpected predicateType")
	ErrSubject       = errors.New("intoto: subject mismatch")
)

type Subject struct {
	Name   string            `json:"name"`
	Digest map[string]string `json:"digest"`
}

type Statement struct {
	Type          string          `json:"_type"`
	Subject       []Subject       `json:"subject"`
	PredicateType string          `json:"predicateType"`
	Predicate     json.RawMessage `json:"predicate"`
}

// SignStatement wraps predicate in a canonical in-toto statement about subject
// and signs it as a DSSE envelope.
func SignStatement(subject Subject, predicateType string, predicate any, signers ...dsse.Signer) (dsse.Envelope, error) {
	pred, err := canonical.Marshal(predicate)
	if err != nil {
		return dsse.Envelope{}, fmt.Errorf("intoto: predicate: %w", err)
	}
	payload, err := canonical.Marshal(Statement{
		Type: StatementType, Subject: []Subject{subject}, PredicateType: predicateType, Predicate: pred,
	})
	if err != nil {
		return dsse.Envelope{}, err
	}
	return dsse.Sign(PayloadType, payload, signers...)
}

// VerifyStatement authenticates env, then checks that it is a single-subject
// statement of predicateType about exactly subject. It strictly decodes the
// predicate into out.
func VerifyStatement(env dsse.Envelope, keys dsse.Keyring, threshold int, subject Subject, predicateType string, out any) ([]string, error) {
	payload, signers, err := dsse.Verify(env, PayloadType, keys, threshold)
	if err != nil {
		return nil, err
	}
	var st Statement
	if err := canonical.StrictUnmarshal(payload, &st); err != nil {
		return nil, fmt.Errorf("intoto: statement: %w", err)
	}
	if st.Type != StatementType {
		return nil, fmt.Errorf("%w: %q", ErrStatementType, st.Type)
	}
	if st.PredicateType != predicateType {
		return nil, fmt.Errorf("%w: %q", ErrPredicateType, st.PredicateType)
	}
	if len(st.Subject) != 1 || !sameSubject(st.Subject[0], subject) {
		return nil, ErrSubject
	}
	if err := canonical.StrictUnmarshal(st.Predicate, out); err != nil {
		return nil, fmt.Errorf("intoto: predicate: %w", err)
	}
	return signers, nil
}

func sameSubject(a, b Subject) bool {
	if a.Name != b.Name || len(a.Digest) != len(b.Digest) {
		return false
	}
	for k, v := range b.Digest {
		if a.Digest[k] != v {
			return false
		}
	}
	return true
}
