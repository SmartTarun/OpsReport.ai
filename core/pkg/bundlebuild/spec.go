// Package bundlebuild turns a release spec into a sealed, signed Release
// Bundle (FDE step 1): it pins the git commit, OCI artifact digests and the
// Terraform inputs of every workspace, evaluates the OPA policies against them
// and signs each result as an attestation bound to the bundle digest.
//
// It is open core. External tools (git, opa, terraform) are reached only
// through the Runner and Evaluator interfaces so tests and enterprise
// deployments can substitute them.
package bundlebuild

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

var ErrInvalidSpec = errors.New("bundlebuild: invalid spec")

// Spec is the release spec (oprelease.json) checked in next to the code.
// Relative paths are resolved against the spec file's directory.
type Spec struct {
	VersionID  string          `json:"versionId"`
	Author     string          `json:"author"`
	Repo       string          `json:"repo,omitempty"`      // git work tree, default: spec dir
	CommitSHA  string          `json:"commitSha,omitempty"` // override; default: git rev-parse HEAD
	Artifacts  []SpecArtifact  `json:"artifacts"`
	Workspaces []SpecWorkspace `json:"workspaces"`
	OPA        SpecOPA         `json:"opa"`
	Policies   []SpecPolicy    `json:"policies"`
}

type SpecArtifact struct {
	Name      string `json:"name"`
	Reference string `json:"reference"` // repository@sha256:<hex>
}

type SpecWorkspace struct {
	Name     string `json:"name"`
	Dir      string `json:"dir"`                // Terraform root module
	Plan     string `json:"plan"`               // saved plan (terraform plan -out)
	PlanJSON string `json:"planJson,omitempty"` // terraform show -json <plan>, passed to OPA
	State    string `json:"state,omitempty"`    // state snapshot file; default: terraform state pull
}

type SpecOPA struct {
	Bundle string `json:"bundle"`           // directory of .rego/.json policy files
	Binary string `json:"binary,omitempty"` // default "opa"
}

type SpecPolicy struct {
	ID       string `json:"id"`
	Category string `json:"category"` // security | network | cost
	Query    string `json:"query"`    // e.g. data.oprelease.network.deny
}

// LoadSpec strictly parses a spec file and resolves its relative paths.
func LoadSpec(path string) (Spec, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Spec{}, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var s Spec
	if err := dec.Decode(&s); err != nil {
		return Spec{}, fmt.Errorf("%w: %s: %v", ErrInvalidSpec, path, err)
	}
	base, err := filepath.Abs(filepath.Dir(path))
	if err != nil {
		return Spec{}, err
	}
	abs := func(p string) string {
		if p == "" || filepath.IsAbs(p) {
			return p
		}
		return filepath.Join(base, filepath.FromSlash(p))
	}
	if s.Repo == "" {
		s.Repo = base
	}
	s.Repo = abs(s.Repo)
	s.OPA.Bundle = abs(s.OPA.Bundle)
	for i := range s.Workspaces {
		w := &s.Workspaces[i]
		w.Dir, w.Plan, w.PlanJSON, w.State = abs(w.Dir), abs(w.Plan), abs(w.PlanJSON), abs(w.State)
	}
	return s, s.Validate()
}

// Validate checks what the spec itself must provide. Schema rules on the
// resulting manifest (digest formats, policy categories) are enforced by
// bundle.Manifest.Validate.
func (s Spec) Validate() error {
	bad := func(f string, a ...any) error { return fmt.Errorf("%w: %s", ErrInvalidSpec, fmt.Sprintf(f, a...)) }
	if s.VersionID == "" || s.Author == "" {
		return bad("versionId and author are required")
	}
	if len(s.Workspaces) == 0 {
		return bad("at least one workspace is required")
	}
	for i, w := range s.Workspaces {
		if w.Name == "" || w.Dir == "" || w.Plan == "" {
			return bad("workspace %d: name, dir and plan are required", i)
		}
	}
	if s.OPA.Bundle == "" {
		return bad("opa.bundle is required")
	}
	for i, p := range s.Policies {
		if p.ID == "" || p.Category == "" || p.Query == "" {
			return bad("policy %d: id, category and query are required", i)
		}
	}
	return nil
}

// Workspace returns the spec entry for name.
func (s Spec) Workspace(name string) (SpecWorkspace, bool) {
	for _, w := range s.Workspaces {
		if w.Name == name {
			return w, true
		}
	}
	return SpecWorkspace{}, false
}
