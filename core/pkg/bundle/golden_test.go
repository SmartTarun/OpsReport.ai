package bundle_test

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/internal/fixtures"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/bundle"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/canonical"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
)

var update = flag.Bool("update", false, "rewrite golden vectors")

// Golden is the known-good vector file. Any change to canonicalization,
// digests, statement layout or signing shows up as a diff here and must be a
// deliberate schema version bump.
type Golden struct {
	ManifestCanonical  string        `json:"manifestCanonical"`
	BundleDigest       string        `json:"bundleDigest"`
	PolicyPublicKeyHex string        `json:"policyPublicKeyHex"`
	PolicyKeyID        string        `json:"policyKeyId"`
	PolicyAttestation  dsse.Envelope `json:"policyAttestation"`
	SealedBundleDigest string        `json:"sealedBundleDigest"`
}

func goldenNow(t *testing.T) Golden {
	t.Helper()
	m := fixtures.Manifest()
	s := fixtures.Signer("oprelease.ai golden policy key v1")
	canon, err := m.Canonical()
	if err != nil {
		t.Fatal(err)
	}
	dg, _ := m.Digest()
	sb := bundle.SealedBundle{Manifest: m}
	for _, p := range m.Policies {
		env, err := bundle.AttestPolicy(dg, fixtures.AllowResult(p), s)
		if err != nil {
			t.Fatal(err)
		}
		sb.PolicyAttestations = append(sb.PolicyAttestations, env)
	}
	if _, err := bundle.Verify(sb, bundle.VerifyOptions{PolicyKeys: dsse.NewKeyring(s.Verifier())}); err != nil {
		t.Fatal(err)
	}
	raw, _ := sb.Encode()
	return Golden{
		ManifestCanonical:  string(canon),
		BundleDigest:       dg,
		PolicyPublicKeyHex: s.PublicKeyHex(),
		PolicyKeyID:        s.KeyID(),
		PolicyAttestation:  sb.PolicyAttestations[0],
		SealedBundleDigest: fixtures.SHA256(raw),
	}
}

func TestGoldenVectors(t *testing.T) {
	path := filepath.Join("testdata", "golden.json")
	got := goldenNow(t)
	if *update {
		b, _ := canonical.Marshal(got)
		if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("missing golden file (run go test ./core/bundle -run Golden -update): %v", err)
	}
	var want Golden
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	gb, _ := canonical.Marshal(got)
	wb, _ := canonical.Marshal(want)
	if string(gb) != string(wb) {
		t.Fatalf("golden vectors changed.\n got: %s\nwant: %s", gb, wb)
	}
}
