package codeagent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/approval"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/journal"
)

// Errors returned by Store.
var (
	ErrNotFound = errors.New("codeagent: proposal not found")
	ErrState    = errors.New("codeagent: proposal is not in the right state")
)

// SignOff is a person's signed decision on a proposal.
type SignOff struct {
	By       string        `json:"by"`
	Decision string        `json:"decision"` // approve | reject
	Comment  string        `json:"comment,omitempty"`
	At       time.Time     `json:"at"`
	Digest   string        `json:"digest"`
	Envelope dsse.Envelope `json:"envelope"`
}

// Proposal is a set of file changes the agent suggested, waiting for a
// signed sign-off before it is committed to the review branch agent/<id>.
type Proposal struct {
	ID            string            `json:"id"`
	Repo          string            `json:"repo"`       // owner/name
	BaseRef       string            `json:"baseRef"`    // branch the change was made on
	BaseCommit    string            `json:"baseCommit"` // commit the review branch starts from
	Title         string            `json:"title"`
	Instruction   string            `json:"instruction,omitempty"`
	Files         map[string]string `json:"files"` // path -> full new content
	Deletes       []string          `json:"deletes,omitempty"`
	GeneratedBy   string            `json:"generatedBy"`
	Problems      []string          `json:"problems,omitempty"`
	Digest        string            `json:"digest"`
	Status        string            `json:"status"` // draft | signed-off | rejected | applied
	SignOff       *SignOff          `json:"signOff,omitempty"`
	AppliedBranch string            `json:"appliedBranch,omitempty"`
	AppliedCommit string            `json:"appliedCommit,omitempty"`
	CreatedBy     string            `json:"createdBy"`
	CreatedAt     time.Time         `json:"createdAt"`
}

// Digest is sha256 over the sorted file paths and contents and the deletes,
// so a signature covers exactly the change that is committed.
func Digest(files map[string]string, deletes []string) string {
	h := sha256.New()
	names := make([]string, 0, len(files))
	for p := range files {
		names = append(names, p)
	}
	sort.Strings(names)
	for _, p := range names {
		fmt.Fprintf(h, "W %d %s\n%d\n", len(p), p, len(files[p]))
		h.Write([]byte(files[p]))
		h.Write([]byte{'\n'})
	}
	ds := append([]string(nil), deletes...)
	sort.Strings(ds)
	for _, p := range ds {
		fmt.Fprintf(h, "D %d %s\n", len(p), p)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// Store keeps proposals and their audit trail.
type Store struct {
	mu     sync.Mutex
	dir    string
	signer dsse.Signer
	keys   dsse.Keyring
	audit  *journal.Journal
	d      struct {
		Seq       int                  `json:"seq"`
		Proposals map[string]*Proposal `json:"proposals"`
	}
	Now func() time.Time
}

// OpenStore opens (or creates) the proposal store in dir.
func OpenStore(dir string, signer dsse.Signer, keys dsse.Keyring) (*Store, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	s := &Store{dir: dir, signer: signer, keys: keys}
	s.d.Proposals = map[string]*Proposal{}
	var err error
	if s.audit, err = journal.Open(filepath.Join(dir, "audit.jsonl")); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(filepath.Join(dir, "proposals.json"))
	if err == nil {
		if err := json.Unmarshal(raw, &s.d); err != nil {
			return nil, err
		}
		if s.d.Proposals == nil {
			s.d.Proposals = map[string]*Proposal{}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return s, nil
}

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Store) saveLocked() error {
	raw, err := json.MarshalIndent(&s.d, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(s.dir, "proposals.json.tmp")
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(s.dir, "proposals.json"))
}

func (s *Store) record(kind, actor string, p *Proposal, d map[string]string) {
	if d == nil {
		d = map[string]string{}
	}
	d["actor"], d["proposal"], d["repo"], d["digest"] = actor, p.ID, p.Repo, p.Digest
	_, _ = s.audit.Append(journal.Entry{Kind: journal.Kind(kind), Time: s.now().UTC(), Detail: d})
}

func safePath(p string) bool {
	c := path.Clean(p)
	return p != "" && c == p && !path.IsAbs(p) && c != "." && !strings.HasPrefix(c, "../") && c != ".." && !strings.HasPrefix(c, ".git/") && c != ".git"
}

// Create stores a draft proposal.
func (s *Store) Create(p Proposal, by string) (Proposal, error) {
	if p.Repo == "" || p.BaseCommit == "" || (len(p.Files) == 0 && len(p.Deletes) == 0) {
		return p, fmt.Errorf("%w: a proposal needs a repository, a base commit and at least one change", ErrInvalid)
	}
	if strings.TrimSpace(p.Title) == "" {
		p.Title = "Changes suggested by the coding agent"
	}
	for f := range p.Files {
		if !safePath(f) {
			return p, fmt.Errorf("%w: bad path %q", ErrInvalid, f)
		}
	}
	for _, f := range p.Deletes {
		if !safePath(f) {
			return p, fmt.Errorf("%w: bad path %q", ErrInvalid, f)
		}
	}
	p.Problems = nil
	for f, c := range p.Files {
		for _, pr := range Check(f, c) {
			p.Problems = append(p.Problems, f+": "+pr)
		}
	}
	sort.Strings(p.Problems)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.d.Seq++
	p.ID = fmt.Sprintf("prop-%04d", s.d.Seq)
	p.Digest, p.Status, p.SignOff, p.CreatedBy, p.CreatedAt = Digest(p.Files, p.Deletes), "draft", nil, by, s.now().UTC()
	p.AppliedBranch, p.AppliedCommit = "", ""
	s.d.Proposals[p.ID] = &p
	if err := s.saveLocked(); err != nil {
		delete(s.d.Proposals, p.ID)
		return p, err
	}
	s.record("agent.proposal.created", by, &p, map[string]string{"generatedBy": p.GeneratedBy, "files": fmt.Sprint(len(p.Files) + len(p.Deletes))})
	return p, nil
}

// List returns a repository's proposals, newest first ("" for all).
func (s *Store) List(repo string) []Proposal {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Proposal{}
	for _, p := range s.d.Proposals {
		if repo == "" || p.Repo == repo {
			out = append(out, *p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out
}

// Get returns one proposal.
func (s *Store) Get(id string) (Proposal, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.d.Proposals[id]
	if !ok {
		return Proposal{}, ErrNotFound
	}
	return *p, nil
}

func statement(p *Proposal, by, decision, comment string, at time.Time) approval.Statement {
	return approval.Statement{ReleaseID: "agent-proposal/" + p.ID, Commit: p.Digest, Environment: "repo/" + p.Repo,
		Approver: by, Decision: approval.Decision(decision), Comment: comment, At: at}
}

// SignOff records a signed decision. A proposal with validation problems
// cannot be approved.
func (s *Store) SignOff(id, by, decision, comment string) (Proposal, error) {
	if decision != string(approval.Approve) && decision != string(approval.Reject) {
		return Proposal{}, fmt.Errorf("%w: decision must be approve or reject", ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.d.Proposals[id]
	if !ok {
		return Proposal{}, ErrNotFound
	}
	if p.Status != "draft" {
		return *p, fmt.Errorf("%w: proposal is %s", ErrState, p.Status)
	}
	if decision == "approve" && len(p.Problems) > 0 {
		return *p, fmt.Errorf("%w: fix the %d validation problem(s) before sign-off", ErrState, len(p.Problems))
	}
	at := s.now().UTC()
	env, err := approval.Sign(statement(p, by, decision, comment, at), s.signer)
	if err != nil {
		return *p, err
	}
	old := *p
	p.SignOff = &SignOff{By: by, Decision: decision, Comment: comment, At: at, Digest: p.Digest, Envelope: env}
	p.Status = map[string]string{"approve": "signed-off", "reject": "rejected"}[decision]
	if err := s.saveLocked(); err != nil {
		*p = old
		return *p, err
	}
	s.record("agent.proposal.signoff", by, p, map[string]string{"decision": decision})
	return *p, nil
}

// Verify checks a proposal's sign-off signature covers its exact content.
func (s *Store) Verify(p Proposal) error {
	if p.SignOff == nil {
		return fmt.Errorf("%w: not signed off", ErrState)
	}
	if Digest(p.Files, p.Deletes) != p.Digest || p.SignOff.Digest != p.Digest {
		return fmt.Errorf("%w: content changed after sign-off", ErrState)
	}
	st, err := approval.Open(p.SignOff.Envelope, s.keys)
	if err != nil {
		return err
	}
	if st.ReleaseID != "agent-proposal/"+p.ID || st.Environment != "repo/"+p.Repo || st.Commit != p.Digest ||
		st.Approver != p.SignOff.By || st.Decision != approval.Approve {
		return fmt.Errorf("%w: the signature covers a different change", ErrInvalid)
	}
	return nil
}

// Apply runs fn (the commit to the review branch) for a signed-off proposal
// after re-verifying the signature over the exact content, then marks it
// applied. Applying an applied proposal again is a no-op (idempotent).
func (s *Store) Apply(id, by string, fn func(Proposal) (branch, commit string, err error)) (Proposal, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.d.Proposals[id]
	if !ok {
		return Proposal{}, ErrNotFound
	}
	if p.Status == "applied" {
		return *p, nil
	}
	if p.Status != "signed-off" {
		return *p, fmt.Errorf("%w: only signed-off proposals can be committed (status is %s)", ErrState, p.Status)
	}
	if err := s.Verify(*p); err != nil {
		return *p, err
	}
	branch, commit, err := fn(*p)
	if err != nil {
		return *p, err
	}
	p.Status, p.AppliedBranch, p.AppliedCommit = "applied", branch, commit
	if err := s.saveLocked(); err != nil {
		return *p, err
	}
	s.record("agent.proposal.applied", by, p, map[string]string{"branch": branch, "commit": commit})
	return *p, nil
}

// Branch is the review branch for a proposal.
func Branch(id string) string { return "agent/" + id }
