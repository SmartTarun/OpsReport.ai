package bundle

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/intoto"
)

func d(label string) string {
	s := sha256.Sum256([]byte(label))
	return "sha256:" + hex.EncodeToString(s[:])
}

func signer(label string) *dsse.Ed25519Signer {
	seed := sha256.Sum256([]byte(label))
	return dsse.NewEd25519Signer(ed25519.NewKeyFromSeed(seed[:]))
}

func fixtureManifest() Manifest {
	return Manifest{
		SchemaVersion: SchemaVersion,
		Metadata: Metadata{
			VersionID: "payments-api-2026.12.09-1",
			CommitSHA: "9fceb02d0ae598e95dc970b74767f19372d61af8",
			Author:    "release-bot@oprelease.ai",
			CreatedAt: "2026-12-09T14:00:00Z",
		},
		Artifacts: []Artifact{
			{Name: "payments-api", Reference: "registry.example.com/payments/api@" + d("api-image"), Digest: d("api-image")},
			{Name: "payments-worker", Reference: "registry.example.com/payments/worker@" + d("worker-image"), Digest: d("worker-image")},
		},
		StateBindings: []StateBinding{{
			Workspace: "prod-eu-west-1", ConfigRootHash: d("tf-config"), PlanDigest: d("tf-plan"),
			StateChecksum: d("tf-state-41"), StateSerial: 41,
		}},
		Policies: []PolicyRequirement{
			{ID: "cost.monthly-delta", Category: CategoryCost},
			{ID: "network.no-public-ingress", Category: CategoryNetwork},
			{ID: "security.signed-images", Category: CategorySecurity},
		},
	}
}

func allowResult(p PolicyRequirement) PolicyResult {
	return PolicyResult{
		PolicyID: p.ID, Category: p.Category, PolicyDigest: d("opa-bundle-v7"),
		Query: "data.oprelease." + strings.ReplaceAll(p.ID, ".", "_") + ".allow", InputDigest: d("opa-input"),
		Decision: DecisionAllow, Violations: []string{}, EvaluatedAt: "2026-12-09T14:01:00Z",
	}
}

func sealFixture(t *testing.T, m Manifest, s dsse.Signer) SealedBundle {
	t.Helper()
	dg, err := m.Digest()
	if err != nil {
		t.Fatal(err)
	}
	sb := SealedBundle{Manifest: m}
	for _, p := range m.Policies {
		env, err := AttestPolicy(dg, allowResult(p), s)
		if err != nil {
			t.Fatal(err)
		}
		sb.PolicyAttestations = append(sb.PolicyAttestations, env)
	}
	return sb
}

func opts(s *dsse.Ed25519Signer) VerifyOptions {
	return VerifyOptions{PolicyKeys: dsse.NewKeyring(s.Verifier()), Threshold: 1}
}

// --- schema -----------------------------------------------------------------

func TestManifest_Valid(t *testing.T) {
	if err := fixtureManifest().Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestManifest_ValidationRules(t *testing.T) {
	cases := map[string]func(m *Manifest){
		"wrong schema":         func(m *Manifest) { m.SchemaVersion = "v0" },
		"short commit":         func(m *Manifest) { m.Metadata.CommitSHA = "9fceb02" },
		"non-UTC timestamp":    func(m *Manifest) { m.Metadata.CreatedAt = "2026-12-09T15:00:00+01:00" },
		"fractional timestamp": func(m *Manifest) { m.Metadata.CreatedAt = "2026-12-09T14:00:00.5Z" },
		"missing author":       func(m *Manifest) { m.Metadata.Author = "" },
		"tag-only reference":   func(m *Manifest) { m.Artifacts[0].Reference = "registry.example.com/payments/api:latest" },
		"reference digest differs": func(m *Manifest) {
			m.Artifacts[0].Reference = "registry.example.com/payments/api@" + d("other")
		},
		"uppercase digest":        func(m *Manifest) { m.Artifacts[0].Digest = strings.ToUpper(m.Artifacts[0].Digest) },
		"unsorted artifacts":      func(m *Manifest) { m.Artifacts[0], m.Artifacts[1] = m.Artifacts[1], m.Artifacts[0] },
		"duplicate artifact":      func(m *Manifest) { m.Artifacts[1] = m.Artifacts[0] },
		"no state binding":        func(m *Manifest) { m.StateBindings = nil },
		"bad state checksum":      func(m *Manifest) { m.StateBindings[0].StateChecksum = "md5:abc" },
		"missing config hash":     func(m *Manifest) { m.StateBindings[0].ConfigRootHash = "" },
		"unknown policy category": func(m *Manifest) { m.Policies[0].Category = "vibes" },
		"no cost policy":          func(m *Manifest) { m.Policies = m.Policies[1:] },
		"duplicate policy":        func(m *Manifest) { m.Policies[1].ID = m.Policies[0].ID },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			m := fixtureManifest()
			mutate(&m)
			if err := m.Validate(); !errors.Is(err, ErrInvalidManifest) {
				t.Fatalf("expected ErrInvalidManifest, got %v", err)
			}
		})
	}
}

func TestManifest_NormalizeIsIdempotentAndDigestStable(t *testing.T) {
	m := fixtureManifest()
	want, _ := m.Digest()
	m.Artifacts[0], m.Artifacts[1] = m.Artifacts[1], m.Artifacts[0]
	m.Policies[0], m.Policies[2] = m.Policies[2], m.Policies[0]
	m.Normalize()
	m.Normalize()
	got, err := m.Digest()
	if err != nil || got != want {
		t.Fatalf("digest changed after normalize: %v %s %s", err, got, want)
	}
}

func TestManifest_EveryFieldIsCoveredByDigest(t *testing.T) {
	base, _ := fixtureManifest().Digest()
	mutations := map[string]func(m *Manifest){
		"versionId":     func(m *Manifest) { m.Metadata.VersionID += "x" },
		"commitSha":     func(m *Manifest) { m.Metadata.CommitSHA = strings.Repeat("a", 40) },
		"author":        func(m *Manifest) { m.Metadata.Author += "x" },
		"createdAt":     func(m *Manifest) { m.Metadata.CreatedAt = "2026-12-09T14:00:01Z" },
		"artifact name": func(m *Manifest) { m.Artifacts[0].Name = "payments-ap" },
		"artifact ref":  func(m *Manifest) { m.Artifacts[0].Reference = "evil.example.com/api@" + m.Artifacts[0].Digest },
		"artifact digest": func(m *Manifest) {
			m.Artifacts[0].Digest = d("evil")
			m.Artifacts[0].Reference = "registry.example.com/payments/api@" + d("evil")
		},
		"workspace":      func(m *Manifest) { m.StateBindings[0].Workspace = "prod-us-east-1" },
		"configRootHash": func(m *Manifest) { m.StateBindings[0].ConfigRootHash = d("x") },
		"planDigest":     func(m *Manifest) { m.StateBindings[0].PlanDigest = d("x") },
		"stateChecksum":  func(m *Manifest) { m.StateBindings[0].StateChecksum = d("x") },
		"stateSerial":    func(m *Manifest) { m.StateBindings[0].StateSerial = 42 },
		"policy id":      func(m *Manifest) { m.Policies[0].ID = "cost.monthly-deltb" },
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			m := fixtureManifest()
			mutate(&m)
			got, err := m.Digest()
			if err != nil {
				t.Fatal(err)
			}
			if got == base {
				t.Fatal("mutation did not change the bundle digest")
			}
		})
	}
}

// --- attestation & verification --------------------------------------------

func TestVerify_HappyPath(t *testing.T) {
	s := signer("policy-engine")
	sb := sealFixture(t, fixtureManifest(), s)
	rep, err := Verify(sb, opts(s))
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Results) != 3 || rep.Signers["security.signed-images"][0] != s.KeyID() {
		t.Fatalf("unexpected report: %+v", rep)
	}
}

func TestVerify_EncodeDecodeRoundTrip(t *testing.T) {
	s := signer("policy-engine")
	raw, err := sealFixture(t, fixtureManifest(), s).Encode()
	if err != nil {
		t.Fatal(err)
	}
	sb, err := Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(sb, opts(s)); err != nil {
		t.Fatal(err)
	}
	again, _ := sb.Encode()
	if string(again) != string(raw) {
		t.Fatal("re-encoding a decoded bundle must be byte-identical")
	}
}

func TestVerify_TamperedManifestBreaksAllAttestations(t *testing.T) {
	s := signer("policy-engine")
	sb := sealFixture(t, fixtureManifest(), s)
	// Swap the image for an attacker image after policy approval.
	sb.Manifest.Artifacts[0].Digest = d("evil")
	sb.Manifest.Artifacts[0].Reference = "registry.example.com/payments/api@" + d("evil")
	if _, err := Verify(sb, opts(s)); !errors.Is(err, intoto.ErrSubject) {
		t.Fatalf("expected subject mismatch, got %v", err)
	}
}

func TestVerify_TamperedStateBinding(t *testing.T) {
	s := signer("policy-engine")
	sb := sealFixture(t, fixtureManifest(), s)
	sb.Manifest.StateBindings[0].StateChecksum = d("drifted-state")
	if _, err := Verify(sb, opts(s)); !errors.Is(err, intoto.ErrSubject) {
		t.Fatalf("got %v", err)
	}
}

func TestVerify_RawByteTamperOnEncodedBundle(t *testing.T) {
	s := signer("policy-engine")
	raw, _ := sealFixture(t, fixtureManifest(), s).Encode()
	edits := map[string]func(string) string{
		"author":        func(r string) string { return strings.Replace(r, "release-bot@", "mallory@", 1) },
		"duplicate key": func(r string) string { return strings.Replace(r, `{"author":`, `{"author":"x","author":`, 1) },
		"unknown field": func(r string) string { return strings.Replace(r, `{"author":`, `{"approvedBy":"ceo","author":`, 1) },
		"serial number": func(r string) string { return strings.Replace(r, `"stateSerial":41`, `"stateSerial":40`, 1) },
	}
	for name, edit := range edits {
		t.Run(name, func(t *testing.T) {
			mut := edit(string(raw))
			if mut == string(raw) {
				t.Fatal("edit did not apply")
			}
			sb, err := Decode([]byte(mut))
			if err == nil {
				_, err = Verify(sb, opts(s))
			}
			if err == nil {
				t.Fatal("tampered bundle verified")
			}
		})
	}
}

func TestVerify_PolicyFailures(t *testing.T) {
	s := signer("policy-engine")
	m := fixtureManifest()
	dg, _ := m.Digest()

	t.Run("missing attestation", func(t *testing.T) {
		sb := sealFixture(t, m, s)
		sb.PolicyAttestations = sb.PolicyAttestations[1:]
		if _, err := Verify(sb, opts(s)); !errors.Is(err, ErrPolicyMissing) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("deny decision", func(t *testing.T) {
		sb := sealFixture(t, m, s)
		r := allowResult(m.Policies[0])
		r.Decision, r.Violations = DecisionDeny, []string{"monthly delta $4,200 exceeds $1,000"}
		sb.PolicyAttestations[0], _ = AttestPolicy(dg, r, s)
		if _, err := Verify(sb, opts(s)); !errors.Is(err, ErrPolicyDenied) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("allow with violations is not a valid result", func(t *testing.T) {
		r := allowResult(m.Policies[0])
		r.Violations = []string{"x"}
		if _, err := AttestPolicy(dg, r, s); !errors.Is(err, ErrInvalidResult) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("duplicate attestation", func(t *testing.T) {
		sb := sealFixture(t, m, s)
		sb.PolicyAttestations = append(sb.PolicyAttestations, sb.PolicyAttestations[0])
		if _, err := Verify(sb, opts(s)); !errors.Is(err, ErrDuplicatePolicy) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("unexpected policy", func(t *testing.T) {
		sb := sealFixture(t, m, s)
		extra, _ := AttestPolicy(dg, allowResult(PolicyRequirement{ID: "security.other", Category: CategorySecurity}), s)
		sb.PolicyAttestations = append(sb.PolicyAttestations, extra)
		if _, err := Verify(sb, opts(s)); !errors.Is(err, ErrUnexpectedPolicy) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("category mismatch", func(t *testing.T) {
		sb := sealFixture(t, m, s)
		r := allowResult(m.Policies[0])
		r.Category = CategorySecurity
		sb.PolicyAttestations[0], _ = AttestPolicy(dg, r, s)
		if _, err := Verify(sb, opts(s)); !errors.Is(err, ErrPolicyCategory) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("attestation replayed from another bundle", func(t *testing.T) {
		other := fixtureManifest()
		other.Metadata.VersionID = "payments-api-2026.12.08-3"
		foreign := sealFixture(t, other, s)
		sb := sealFixture(t, m, s)
		sb.PolicyAttestations[0] = foreign.PolicyAttestations[0]
		if _, err := Verify(sb, opts(s)); !errors.Is(err, intoto.ErrSubject) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("untrusted signer", func(t *testing.T) {
		sb := sealFixture(t, m, signer("attacker"))
		if _, err := Verify(sb, opts(s)); !errors.Is(err, dsse.ErrThresholdNotMet) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("signed payload edited", func(t *testing.T) {
		sb := sealFixture(t, m, s)
		raw, _ := base64.StdEncoding.DecodeString(sb.PolicyAttestations[0].Payload)
		edited := strings.Replace(string(raw), `"decision":"allow"`, `"decision":"allow" `, 1)
		sb.PolicyAttestations[0].Payload = base64.StdEncoding.EncodeToString([]byte(edited))
		if _, err := Verify(sb, opts(s)); !errors.Is(err, dsse.ErrThresholdNotMet) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("two-person threshold", func(t *testing.T) {
		a, b := signer("engine-a"), signer("engine-b")
		o := VerifyOptions{PolicyKeys: dsse.NewKeyring(a.Verifier(), b.Verifier()), Threshold: 2}
		if _, err := Verify(sealFixture(t, m, a), o); !errors.Is(err, dsse.ErrThresholdNotMet) {
			t.Fatalf("single signature passed a 2-of-2 policy: %v", err)
		}
	})
}
