package bundle

import (
	"errors"
	"fmt"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/canonical"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/intoto"
)

const PolicyResultPredicateType = "https://oprelease.ai/attestation/policy-result/v1"

const (
	DecisionAllow = "allow"
	DecisionDeny  = "deny"
)

var (
	ErrPolicyMissing    = errors.New("bundle: required policy has no valid attestation")
	ErrPolicyDenied     = errors.New("bundle: policy did not allow the release")
	ErrUnexpectedPolicy = errors.New("bundle: attestation for a policy the manifest does not require")
	ErrDuplicatePolicy  = errors.New("bundle: more than one attestation for a policy")
	ErrPolicyCategory   = errors.New("bundle: attestation category does not match manifest")
	ErrInvalidResult    = errors.New("bundle: invalid policy result")
)

// PolicyResult is the signed outcome of one OPA evaluation against the bundle.
type PolicyResult struct {
	PolicyID     string   `json:"policyId"`
	Category     string   `json:"category"`
	PolicyDigest string   `json:"policyDigest"` // digest of the OPA bundle evaluated
	Query        string   `json:"query"`
	InputDigest  string   `json:"inputDigest"` // digest of the exact OPA input document
	Decision     string   `json:"decision"`
	Violations   []string `json:"violations"`
	EvaluatedAt  string   `json:"evaluatedAt"`
}

func (r PolicyResult) validate() error {
	if r.PolicyID == "" || r.Query == "" || r.EvaluatedAt == "" {
		return fmt.Errorf("%w: policyId, query and evaluatedAt required", ErrInvalidResult)
	}
	if !digestRe.MatchString(r.PolicyDigest) || !digestRe.MatchString(r.InputDigest) {
		return fmt.Errorf("%w: policyDigest and inputDigest must be sha256:<hex>", ErrInvalidResult)
	}
	if r.Violations == nil {
		return fmt.Errorf("%w: violations must be a list", ErrInvalidResult)
	}
	switch {
	case r.Decision == DecisionAllow && len(r.Violations) == 0:
	case r.Decision == DecisionDeny:
	default:
		return fmt.Errorf("%w: decision %q with %d violations", ErrInvalidResult, r.Decision, len(r.Violations))
	}
	return nil
}

// AttestPolicy signs result as an in-toto statement about the bundle digest.
func AttestPolicy(bundleDigest string, result PolicyResult, signers ...dsse.Signer) (dsse.Envelope, error) {
	if result.Violations == nil {
		result.Violations = []string{}
	}
	if err := result.validate(); err != nil {
		return dsse.Envelope{}, err
	}
	return intoto.SignStatement(SubjectFor(bundleDigest), PolicyResultPredicateType, result, signers...)
}

// SealedBundle is the release bundle as distributed: the manifest plus the
// signed policy attestations bound to its digest.
type SealedBundle struct {
	Manifest           Manifest        `json:"manifest"`
	PolicyAttestations []dsse.Envelope `json:"policyAttestations"`
}

// Encode returns the canonical serialization of the sealed bundle.
func (s SealedBundle) Encode() ([]byte, error) {
	if err := s.Manifest.Validate(); err != nil {
		return nil, err
	}
	return canonical.Marshal(s)
}

// Decode strictly parses a sealed bundle (no duplicate keys, no unknown
// fields). It does not verify signatures; call Verify for that.
func Decode(raw []byte) (SealedBundle, error) {
	var s SealedBundle
	if err := canonical.StrictUnmarshal(raw, &s); err != nil {
		return SealedBundle{}, fmt.Errorf("bundle: decode: %w", err)
	}
	return s, nil
}

type VerifyOptions struct {
	PolicyKeys dsse.Keyring // trusted policy-engine signing keys
	Threshold  int          // distinct trusted signatures required per attestation (default 1)
}

type Report struct {
	BundleDigest string
	Results      map[string]PolicyResult // by policy id
	Signers      map[string][]string     // policy id -> key ids
}

// Verify proves the sealed bundle is intact and fully approved: the manifest
// is valid, and every required policy has exactly one attestation, signed by
// trusted keys, bound to this bundle digest, whose decision is allow.
func Verify(s SealedBundle, opts VerifyOptions) (Report, error) {
	digest, err := s.Manifest.Digest()
	if err != nil {
		return Report{}, err
	}
	required := map[string]PolicyRequirement{}
	for _, p := range s.Manifest.Policies {
		required[p.ID] = p
	}
	rep := Report{BundleDigest: digest, Results: map[string]PolicyResult{}, Signers: map[string][]string{}}
	subject := SubjectFor(digest)
	for i, env := range s.PolicyAttestations {
		var res PolicyResult
		signers, err := intoto.VerifyStatement(env, opts.PolicyKeys, opts.Threshold, subject, PolicyResultPredicateType, &res)
		if err != nil {
			return Report{}, fmt.Errorf("bundle: attestation %d: %w", i, err)
		}
		if err := res.validate(); err != nil {
			return Report{}, fmt.Errorf("bundle: attestation %d: %w", i, err)
		}
		req, ok := required[res.PolicyID]
		if !ok {
			return Report{}, fmt.Errorf("%w: %q", ErrUnexpectedPolicy, res.PolicyID)
		}
		if res.Category != req.Category {
			return Report{}, fmt.Errorf("%w: %q is %q, manifest says %q", ErrPolicyCategory, res.PolicyID, res.Category, req.Category)
		}
		if _, dup := rep.Results[res.PolicyID]; dup {
			return Report{}, fmt.Errorf("%w: %q", ErrDuplicatePolicy, res.PolicyID)
		}
		rep.Results[res.PolicyID] = res
		rep.Signers[res.PolicyID] = signers
	}
	for _, p := range s.Manifest.Policies {
		res, ok := rep.Results[p.ID]
		if !ok {
			return Report{}, fmt.Errorf("%w: %q", ErrPolicyMissing, p.ID)
		}
		if res.Decision != DecisionAllow {
			return Report{}, fmt.Errorf("%w: %q: %v", ErrPolicyDenied, p.ID, res.Violations)
		}
	}
	return rep, nil
}
