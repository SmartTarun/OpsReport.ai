package bundle

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/canonical"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/intoto"
)

const SchemaVersion = "oprelease.ai/release-bundle/v1"

var ErrInvalidManifest = errors.New("bundle: invalid manifest")

// Policy categories every bundle must cover (pre-flight security, network
// and cost compliance).
const (
	CategorySecurity = "security"
	CategoryNetwork  = "network"
	CategoryCost     = "cost"
)

var requiredCategories = []string{CategoryCost, CategoryNetwork, CategorySecurity}

var (
	digestRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	commitRe = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
)

// Metadata identifies the release.
type Metadata struct {
	VersionID string `json:"versionId"`
	CommitSHA string `json:"commitSha"`
	Author    string `json:"author"`
	CreatedAt string `json:"createdAt"` // RFC 3339, UTC, second precision
}

// Artifact is an immutable OCI reference pinned by digest. Tag-only
// references are rejected.
type Artifact struct {
	Name      string `json:"name"`
	Reference string `json:"reference"` // e.g. registry.example.com/app@sha256:<hex>
	Digest    string `json:"digest"`
}

// StateBinding pins the Terraform inputs the release was planned against.
// StateChecksum/StateSerial describe the state the plan was computed from;
// post-apply state is recorded in execution records, not here.
type StateBinding struct {
	Workspace      string `json:"workspace"`
	ConfigRootHash string `json:"configRootHash"`
	PlanDigest     string `json:"planDigest"`
	StateChecksum  string `json:"stateChecksum"`
	StateSerial    int64  `json:"stateSerial"`
}

// PolicyRequirement names an OPA policy that must have a signed allow
// attestation for the bundle to verify.
type PolicyRequirement struct {
	ID       string `json:"id"`
	Category string `json:"category"`
}

type Manifest struct {
	SchemaVersion string              `json:"schemaVersion"`
	Metadata      Metadata            `json:"metadata"`
	Artifacts     []Artifact          `json:"artifacts"`
	StateBindings []StateBinding      `json:"stateBindings"`
	Policies      []PolicyRequirement `json:"policies"`
}

// Normalize sorts list fields into their canonical order. It is idempotent.
func (m *Manifest) Normalize() {
	sort.Slice(m.Artifacts, func(i, j int) bool { return m.Artifacts[i].Name < m.Artifacts[j].Name })
	sort.Slice(m.StateBindings, func(i, j int) bool { return m.StateBindings[i].Workspace < m.StateBindings[j].Workspace })
	sort.Slice(m.Policies, func(i, j int) bool { return m.Policies[i].ID < m.Policies[j].ID })
}

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidManifest, fmt.Sprintf(format, a...))
}

// Validate enforces the schema. Lists must already be in canonical order and
// free of duplicates so that one release has exactly one valid encoding.
func (m Manifest) Validate() error {
	if m.SchemaVersion != SchemaVersion {
		return invalid("schemaVersion %q", m.SchemaVersion)
	}
	md := m.Metadata
	if md.VersionID == "" || md.Author == "" {
		return invalid("metadata.versionId and metadata.author are required")
	}
	if !commitRe.MatchString(md.CommitSHA) {
		return invalid("metadata.commitSha must be a full lowercase hex SHA")
	}
	ts, err := time.Parse(time.RFC3339, md.CreatedAt)
	if err != nil || ts.Location() != time.UTC || ts.Format(time.RFC3339) != md.CreatedAt {
		return invalid("metadata.createdAt must be RFC 3339 UTC with a Z suffix")
	}

	// Artifacts may be empty: an infrastructure-only release pins its
	// Terraform inputs (state bindings) and no container images.
	for i, a := range m.Artifacts {
		if a.Name == "" || !digestRe.MatchString(a.Digest) {
			return invalid("artifact %d: name and sha256 digest required", i)
		}
		if !strings.HasSuffix(a.Reference, "@"+a.Digest) || len(a.Reference) == len(a.Digest)+1 {
			return invalid("artifact %q: reference must be repository@%s", a.Name, a.Digest)
		}
		if i > 0 && m.Artifacts[i-1].Name >= a.Name {
			return invalid("artifacts must be sorted by name and unique")
		}
	}

	if len(m.StateBindings) == 0 {
		return invalid("at least one state binding is required")
	}
	for i, s := range m.StateBindings {
		if s.Workspace == "" {
			return invalid("stateBinding %d: workspace required", i)
		}
		for name, d := range map[string]string{"configRootHash": s.ConfigRootHash, "planDigest": s.PlanDigest, "stateChecksum": s.StateChecksum} {
			if !digestRe.MatchString(d) {
				return invalid("stateBinding %q: %s must be sha256:<hex>", s.Workspace, name)
			}
		}
		if s.StateSerial < 0 {
			return invalid("stateBinding %q: negative stateSerial", s.Workspace)
		}
		if i > 0 && m.StateBindings[i-1].Workspace >= s.Workspace {
			return invalid("stateBindings must be sorted by workspace and unique")
		}
	}

	seen := map[string]bool{}
	for i, p := range m.Policies {
		if p.ID == "" {
			return invalid("policy %d: id required", i)
		}
		switch p.Category {
		case CategorySecurity, CategoryNetwork, CategoryCost:
		default:
			return invalid("policy %q: unknown category %q", p.ID, p.Category)
		}
		if i > 0 && m.Policies[i-1].ID >= p.ID {
			return invalid("policies must be sorted by id and unique")
		}
		seen[p.Category] = true
	}
	for _, c := range requiredCategories {
		if !seen[c] {
			return invalid("no %s policy: security, network and cost are all required", c)
		}
	}
	return nil
}

// Canonical returns the RFC 8785 bytes the digest is computed over.
func (m Manifest) Canonical() ([]byte, error) {
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return canonical.Marshal(m)
}

// Digest returns the bundle's content address, "sha256:<hex>".
func (m Manifest) Digest() (string, error) {
	b, err := m.Canonical()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// SubjectFor is the in-toto subject that every attestation about the bundle
// with this digest must carry.
func SubjectFor(digest string) intoto.Subject {
	return intoto.Subject{Name: "oprelease.ai/release-bundle", Digest: map[string]string{"sha256": strings.TrimPrefix(digest, "sha256:")}}
}
