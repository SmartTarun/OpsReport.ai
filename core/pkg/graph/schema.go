// Package graph is Ops-release.ai's release graph: one connected, typed model of
// everything the platform knows (repositories, commits, pushes, releases,
// environments, deployments, approvals, runs, bundles, workspaces), with
// the links between them and the full history of every change.
//
// The design borrows the "ontology" idea from operational data platforms:
// a schema of object types and the link types allowed between them, a
// single place to query, and lineage you can walk from any object (which
// approval let this bundle into prod, which push it came from, what else
// that commit touched). It is our own, deliberately small model.
//
// Guarantees:
//   - every change is an append-only event in a SHA-256 hash chain, so the
//     history of any object is tamper-evident (Verify);
//   - Apply is idempotent: re-applying identical props and links records
//     nothing, and an idempotency key is applied at most once;
//   - changes are validated against the Schema (unknown types or links that
//     the schema does not allow are rejected);
//   - objects and links are projections of the events and can be rebuilt.
//
// The graph is an index and audit view over the engine's own records; it is
// never consulted for lock ownership or approval validity, which stay with
// the lease store and the signed envelopes.
package graph

import (
	"errors"
	"fmt"
	"regexp"
)

// Ref identifies an object.
type Ref struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

func (r Ref) String() string { return r.Type + ":" + r.ID }

// Link is a directed, typed edge.
type Link struct {
	From Ref    `json:"from"`
	Rel  string `json:"rel"`
	To   Ref    `json:"to"`
}

// LinkType declares that objects of From may link to objects of To via Rel.
type LinkType struct {
	From  string `json:"from"`
	Rel   string `json:"rel"`
	To    string `json:"to"`
	Title string `json:"title"` // human phrase, e.g. "was deployed into"
}

// ObjectType declares a kind of object.
type ObjectType struct {
	Name    string `json:"name"`
	Title   string `json:"title"`   // display name
	Primary string `json:"primary"` // prop used as the display label
}

// Schema is the set of object and link types.
type Schema struct {
	Objects []ObjectType `json:"objects"`
	Links   []LinkType   `json:"links"`
}

var (
	ErrSchema   = errors.New("graph: change does not fit the schema")
	ErrNotFound = errors.New("graph: nothing with that id is in the release map yet")
)

var typeRE = regexp.MustCompile(`^[a-z][a-z_]{0,31}$`)

// Validate checks names and references.
func (s Schema) Validate() error {
	types := map[string]bool{}
	for _, o := range s.Objects {
		if !typeRE.MatchString(o.Name) || types[o.Name] {
			return fmt.Errorf("%w: object type %q", ErrSchema, o.Name)
		}
		types[o.Name] = true
	}
	for _, l := range s.Links {
		if !types[l.From] || !types[l.To] || !typeRE.MatchString(l.Rel) {
			return fmt.Errorf("%w: link %s -%s-> %s", ErrSchema, l.From, l.Rel, l.To)
		}
	}
	return nil
}

// Object returns the named object type.
func (s Schema) Object(name string) (ObjectType, bool) {
	for _, o := range s.Objects {
		if o.Name == name {
			return o, true
		}
	}
	return ObjectType{}, false
}

func (s Schema) allows(l Link) bool {
	for _, t := range s.Links {
		if t.From == l.From.Type && t.Rel == l.Rel && t.To == l.To.Type {
			return true
		}
	}
	return false
}

// Release is Ops-release.ai's schema.
func ReleaseSchema() Schema {
	return Schema{
		Objects: []ObjectType{
			{Name: "repository", Title: "Repository", Primary: "name"},
			{Name: "commit", Title: "Commit", Primary: "subject"},
			{Name: "push", Title: "Push", Primary: "title"},
			{Name: "release", Title: "Release", Primary: "title"},
			{Name: "environment", Title: "Environment", Primary: "name"},
			{Name: "deployment", Title: "Deployment", Primary: "title"},
			{Name: "approval", Title: "Approval", Primary: "title"},
			{Name: "run", Title: "Run", Primary: "title"},
			{Name: "bundle", Title: "Release bundle", Primary: "digest"},
			{Name: "workspace", Title: "Terraform workspace", Primary: "name"},
			{Name: "person", Title: "Person", Primary: "login"},
			{Name: "customer", Title: "Customer", Primary: "name"},
			{Name: "engagement", Title: "Engagement", Primary: "name"},
			{Name: "document", Title: "Document", Primary: "name"},
			{Name: "requirement", Title: "Business requirement", Primary: "title"},
			{Name: "deliverable", Title: "Deliverable", Primary: "title"},
		},
		Links: []LinkType{
			{"commit", "in_repo", "repository", "is in"},
			{"commit", "authored_by", "person", "was authored by"},
			{"push", "to_repo", "repository", "updated"},
			{"push", "pushed", "commit", "pushed"},
			{"push", "pushed_by", "person", "was pushed by"},
			{"release", "of_commit", "commit", "releases"},
			{"release", "of_repo", "repository", "is a release of"},
			{"deployment", "of_release", "release", "deploys"},
			{"deployment", "into", "environment", "goes into"},
			{"deployment", "requested_by", "person", "was requested by"},
			{"deployment", "executed_by", "run", "was executed by"},
			{"approval", "approves", "deployment", "decides on"},
			{"approval", "signed_for", "person", "was signed for"},
			{"run", "of_commit", "commit", "ran"},
			{"run", "sealed", "bundle", "sealed"},
			{"run", "applied", "workspace", "applied"},
			{"bundle", "binds", "workspace", "pins the state of"},
			{"bundle", "of_commit", "commit", "was built from"},
			{"workspace", "in_env", "environment", "belongs to"},
			{"engagement", "for_customer", "customer", "is delivered for"},
			{"engagement", "delivered_through", "repository", "is delivered through"},
			{"engagement", "deploys_to", "environment", "deploys to"},
			{"engagement", "staffed_by", "person", "is staffed by"},
			{"document", "in_engagement", "engagement", "belongs to"},
			{"requirement", "in_engagement", "engagement", "is a requirement of"},
			{"requirement", "from_document", "document", "comes from"},
			{"requirement", "signed_off_by", "person", "was signed off by"},
			{"deliverable", "in_engagement", "engagement", "was drafted for"},
			{"deliverable", "addresses", "requirement", "addresses"},
			{"deliverable", "targets", "repository", "targets"},
			{"deliverable", "committed_as", "commit", "was committed as"},
			{"deliverable", "signed_off_by", "person", "was signed off by"},
		},
	}
}

func regexpMust(s string) *regexp.Regexp { return regexp.MustCompile(s) }
