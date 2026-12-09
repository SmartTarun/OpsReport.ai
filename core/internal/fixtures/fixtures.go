// Package fixtures provides deterministic test inputs shared by core tests
// and golden-vector generation. Keys are derived from fixed labels and must
// never be used outside tests.
package fixtures

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/bundle"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
)

// D returns a deterministic "sha256:<hex>" digest for label.
func D(label string) string {
	s := sha256.Sum256([]byte(label))
	return "sha256:" + hex.EncodeToString(s[:])
}

// Signer returns a deterministic Ed25519 signer whose seed is sha256(label).
func Signer(label string) *dsse.Ed25519Signer {
	seed := sha256.Sum256([]byte(label))
	return dsse.NewEd25519Signer(ed25519.NewKeyFromSeed(seed[:]))
}

// Manifest returns the canonical test release bundle manifest.
func Manifest() bundle.Manifest {
	return bundle.Manifest{
		SchemaVersion: bundle.SchemaVersion,
		Metadata: bundle.Metadata{
			VersionID: "payments-api-2026.12.09-1",
			CommitSHA: "9fceb02d0ae598e95dc970b74767f19372d61af8",
			Author:    "release-bot@oprelease.ai",
			CreatedAt: "2026-12-09T14:00:00Z",
		},
		Artifacts: []bundle.Artifact{
			{Name: "payments-api", Reference: "registry.example.com/payments/api@" + D("api-image"), Digest: D("api-image")},
			{Name: "payments-worker", Reference: "registry.example.com/payments/worker@" + D("worker-image"), Digest: D("worker-image")},
		},
		StateBindings: []bundle.StateBinding{
			{Workspace: "prod-eu-west-1", ConfigRootHash: D("tf-config"), PlanDigest: D("tf-plan"), StateChecksum: D("tf-state-41"), StateSerial: 41},
			{Workspace: "prod-us-east-1", ConfigRootHash: D("tf-config"), PlanDigest: D("tf-plan-us"), StateChecksum: D("tf-state-us-17"), StateSerial: 17},
		},
		Policies: []bundle.PolicyRequirement{
			{ID: "cost.monthly-delta", Category: bundle.CategoryCost},
			{ID: "network.no-public-ingress", Category: bundle.CategoryNetwork},
			{ID: "security.signed-images", Category: bundle.CategorySecurity},
		},
	}
}

// AllowResult is a passing OPA result for p.
func AllowResult(p bundle.PolicyRequirement) bundle.PolicyResult {
	return bundle.PolicyResult{
		PolicyID: p.ID, Category: p.Category, PolicyDigest: D("opa-bundle-v7"),
		Query: "data.oprelease.allow", InputDigest: D("opa-input"),
		Decision: bundle.DecisionAllow, Violations: []string{}, EvaluatedAt: "2026-12-09T14:01:00Z",
	}
}

// SHA256 returns "sha256:<hex>" of b.
func SHA256(b []byte) string {
	s := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(s[:])
}
