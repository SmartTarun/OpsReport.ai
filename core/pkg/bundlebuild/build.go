package bundlebuild

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/bundle"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
)

// Builder seals a Spec into a signed bundle.
type Builder struct {
	Runner       Runner        // git and terraform; default ExecRunner
	Evaluator    Evaluator     // default OPAEvaluator{Bin: spec.OPA.Binary}
	Signers      []dsse.Signer // policy-attestation keys; at least one
	Now          func() time.Time
	GitBin       string // default "git"
	TerraformBin string // default "terraform"
	AllowDirty   bool   // permit uncommitted changes in the work tree
}

// Result is the sealed bundle plus what the caller needs to report.
type Result struct {
	Bundle  bundle.SealedBundle
	Digest  string
	Results []bundle.PolicyResult // in manifest policy order
	Denied  bool                  // at least one policy did not allow
}

func (b Builder) defaults() Builder {
	if b.Runner == nil {
		b.Runner = ExecRunner{}
	}
	if b.Now == nil {
		b.Now = time.Now
	}
	if b.GitBin == "" {
		b.GitBin = "git"
	}
	if b.TerraformBin == "" {
		b.TerraformBin = "terraform"
	}
	return b
}

// Build is deterministic for fixed inputs and clock, and has no side effects
// besides reading files and running read-only commands (git rev-parse/status,
// terraform state pull, opa eval).
func (b Builder) Build(ctx context.Context, s Spec) (Result, error) {
	b = b.defaults()
	if len(b.Signers) == 0 {
		return Result{}, fmt.Errorf("bundlebuild: no policy signing key")
	}
	if err := s.Validate(); err != nil {
		return Result{}, err
	}
	ev := b.Evaluator
	if ev == nil {
		ev = OPAEvaluator{Bin: s.OPA.Binary, Runner: b.Runner}
	}

	commit, err := b.commit(ctx, s)
	if err != nil {
		return Result{}, err
	}
	m := bundle.Manifest{
		SchemaVersion: bundle.SchemaVersion,
		Metadata: bundle.Metadata{
			VersionID: s.VersionID, CommitSHA: commit, Author: s.Author,
			CreatedAt: b.Now().UTC().Truncate(time.Second).Format(time.RFC3339),
		},
	}
	for _, a := range s.Artifacts {
		i := strings.LastIndex(a.Reference, "@")
		if i < 0 {
			return Result{}, fmt.Errorf("%w: artifact %q: reference must be pinned by digest (repo@sha256:...)", ErrInvalidSpec, a.Name)
		}
		m.Artifacts = append(m.Artifacts, bundle.Artifact{Name: a.Name, Reference: a.Reference, Digest: a.Reference[i+1:]})
	}
	plans := map[string]json.RawMessage{}
	for _, w := range s.Workspaces {
		sb, err := CaptureWorkspace(ctx, b.Runner, b.TerraformBin, w)
		if err != nil {
			return Result{}, err
		}
		m.StateBindings = append(m.StateBindings, sb)
		if w.PlanJSON != "" {
			raw, err := readJSON(w.PlanJSON)
			if err != nil {
				return Result{}, fmt.Errorf("bundlebuild: workspace %q planJson: %w", w.Name, err)
			}
			plans[w.Name] = raw
		}
	}
	for _, p := range s.Policies {
		m.Policies = append(m.Policies, bundle.PolicyRequirement{ID: p.ID, Category: p.Category})
	}
	m.Normalize()
	digest, err := m.Digest()
	if err != nil {
		return Result{}, err
	}

	policyDigest, err := DirDigest(s.OPA.Bundle, nil)
	if err != nil {
		return Result{}, fmt.Errorf("bundlebuild: opa bundle: %w", err)
	}
	input, err := json.Marshal(struct {
		BundleDigest string                     `json:"bundleDigest"`
		Manifest     bundle.Manifest            `json:"manifest"`
		Plans        map[string]json.RawMessage `json:"plans"`
	}{digest, m, plans})
	if err != nil {
		return Result{}, err
	}
	inputDigest := digestBytes(input)

	queries := map[string]string{}
	for _, p := range s.Policies {
		queries[p.ID] = p.Query
	}
	res := Result{Digest: digest, Bundle: bundle.SealedBundle{Manifest: m, PolicyAttestations: []dsse.Envelope{}}}
	for _, p := range m.Policies {
		out, err := ev.Eval(ctx, s.OPA.Bundle, queries[p.ID], input)
		if err != nil {
			// Fail closed, but keep the evidence: an evaluation error is a
			// signed deny so the ledger shows why the release is blocked.
			out = Outcome{Allowed: false, Violations: []string{"evaluation error: " + err.Error()}}
		}
		pr := bundle.PolicyResult{
			PolicyID: p.ID, Category: p.Category, PolicyDigest: policyDigest, Query: queries[p.ID],
			InputDigest: inputDigest, Decision: bundle.DecisionAllow, Violations: out.Violations,
			EvaluatedAt: b.Now().UTC().Truncate(time.Second).Format(time.RFC3339),
		}
		if pr.Violations == nil {
			pr.Violations = []string{}
		}
		if !out.Allowed {
			pr.Decision = bundle.DecisionDeny
			res.Denied = true
		}
		env, err := bundle.AttestPolicy(digest, pr, b.Signers...)
		if err != nil {
			return Result{}, err
		}
		res.Results = append(res.Results, pr)
		res.Bundle.PolicyAttestations = append(res.Bundle.PolicyAttestations, env)
	}
	return res, nil
}

func (b Builder) commit(ctx context.Context, s Spec) (string, error) {
	if s.CommitSHA != "" {
		return s.CommitSHA, nil
	}
	out, err := b.Runner.Run(ctx, s.Repo, b.GitBin, "rev-parse", "HEAD")
	if err != nil {
		return "", fmt.Errorf("bundlebuild: resolve commit: %w", err)
	}
	if !b.AllowDirty {
		st, err := b.Runner.Run(ctx, s.Repo, b.GitBin, "status", "--porcelain", "--untracked-files=no")
		if err != nil {
			return "", fmt.Errorf("bundlebuild: git status: %w", err)
		}
		if len(strings.TrimSpace(string(st))) > 0 {
			return "", fmt.Errorf("bundlebuild: work tree has uncommitted changes; commit them or pass --allow-dirty")
		}
	}
	return strings.TrimSpace(string(out)), nil
}

// CaptureWorkspace pins one workspace's Terraform inputs: the config root
// hash, the saved plan digest, and the checksum and serial of the state the
// plan was computed against. Preflight calls it again to detect drift.
func CaptureWorkspace(ctx context.Context, r Runner, tfBin string, w SpecWorkspace) (bundle.StateBinding, error) {
	sb := bundle.StateBinding{Workspace: w.Name}
	var err error
	if sb.ConfigRootHash, err = ConfigRootHash(w.Dir); err != nil {
		return sb, fmt.Errorf("bundlebuild: workspace %q config: %w", w.Name, err)
	}
	if sb.PlanDigest, err = FileDigest(w.Plan); err != nil {
		return sb, fmt.Errorf("bundlebuild: workspace %q plan: %w", w.Name, err)
	}
	var state []byte
	if w.State != "" {
		state, err = readFile(w.State)
	} else {
		state, err = r.Run(ctx, w.Dir, tfBin, "state", "pull")
	}
	if err != nil {
		return sb, fmt.Errorf("bundlebuild: workspace %q state: %w", w.Name, err)
	}
	var meta struct {
		Serial *int64 `json:"serial"`
	}
	if err := json.Unmarshal(state, &meta); err != nil || meta.Serial == nil {
		return sb, fmt.Errorf("bundlebuild: workspace %q state: not a Terraform state document (no serial)", w.Name)
	}
	sb.StateChecksum, sb.StateSerial = digestBytes(state), *meta.Serial
	return sb, nil
}
