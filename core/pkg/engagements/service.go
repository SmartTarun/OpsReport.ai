// Package engagements is the Forward Deployed Engineer workspace: one
// engagement per customer project, holding the customer's documents (SOWs,
// specs, meeting notes), business requirements with acceptance criteria and
// sign-off, deliverables drafted by the assistant, and the engagement chat.
//
// Every state change is recorded in a hash-chained audit journal, and every
// sign-off is a DSSE-signed statement bound to the exact content signed, so
// an engagement can export its compliance evidence.
package engagements

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/approval"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/journal"
)

var (
	ErrNotFound = errors.New("engagements: not found")
	ErrInvalid  = errors.New("engagements: invalid")
	ErrState    = errors.New("engagements: not allowed in the current state")
	// ErrSelfSignOff: four-eyes. The delivery team cannot sign off its own
	// requirements, and nobody signs off a deliverable they asked for.
	ErrSelfSignOff = errors.New("engagements: sign-off must come from someone else")
)

// Stages of an engagement, in business terms.
var Stages = []string{"discovery", "build", "go-live", "hypercare", "closed"}

// Engagement is one customer project.
type Engagement struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Customer     string   `json:"customer"`
	Summary      string   `json:"summary,omitempty"`
	Stage        string   `json:"stage"`
	GoLive       string   `json:"goLive,omitempty"` // YYYY-MM-DD
	Repos        []string `json:"repos"`            // repositories delivering it (owner/name)
	Environments []string `json:"environments"`     // e.g. dev, qa, prod
	Team         []string `json:"team"`
	// Sponsors are the customer accounts invited to this engagement. A
	// customer account sees only the engagements that list it (and the
	// sample, which holds made-up data).
	Sponsors []string `json:"sponsors"`
	Sample   bool     `json:"sample,omitempty"` // a filled-in example to explore; can be deleted
	Brand    *Brand   `json:"brand,omitempty"`  // the customer's look, for client decks
	// Handover is what the hand-over deck tells the customer: hypercare and
	// who owns each system on their side. Empty fields stay as prompts.
	Handover *Handover `json:"handover,omitempty"`
	// SignOffRequestedAt is when the team last asked the customer to sign off
	// delivered scope.
	SignOffRequestedAt *time.Time `json:"signOffRequestedAt,omitempty"`
	// ScopeSignOff is the customer's signed decision on the whole scope.
	ScopeSignOff *SignOff  `json:"scopeSignOff,omitempty"`
	CreatedBy    string    `json:"createdBy"`
	CreatedAt    time.Time `json:"createdAt"`
	UpdatedAt    time.Time `json:"updatedAt"`
}

// Handover is the after-go-live arrangement agreed with the customer.
type Handover struct {
	Hypercare string   `json:"hypercare,omitempty"` // e.g. "4 weeks, weekdays 8-18, #harbourline-support"
	Owners    []string `json:"owners,omitempty"`    // e.g. "Lease engine: Finance systems (Pat Lee)"
}

// Document is an uploaded customer or project document.
type Document struct {
	ID           string    `json:"id"`
	EngagementID string    `json:"engagementId"`
	Name         string    `json:"name"`
	Category     string    `json:"category"` // sow | requirements | contract | architecture | meeting-notes | runbook | other
	Size         int       `json:"size"`
	Digest       string    `json:"digest"`
	Chars        int       `json:"chars"`
	UploadedBy   string    `json:"uploadedBy"`
	UploadedAt   time.Time `json:"uploadedAt"`
}

// SignOff is a verified, signed business decision.
type SignOff struct {
	By       string        `json:"by"`
	Decision string        `json:"decision"` // approve | reject
	Comment  string        `json:"comment,omitempty"`
	At       time.Time     `json:"at"`
	Digest   string        `json:"digest"` // what was signed
	Envelope dsse.Envelope `json:"envelope"`
}

// Requirement is a business requirement.
type Requirement struct {
	ID           string   `json:"id"`
	EngagementID string   `json:"engagementId"`
	Title        string   `json:"title"`
	Detail       string   `json:"detail,omitempty"`
	Priority     string   `json:"priority"` // must | should | could
	Status       string   `json:"status"`   // proposed | agreed | in-progress | delivered | signed-off
	Acceptance   []string `json:"acceptance"`
	Owner        string   `json:"owner,omitempty"`
	SourceDoc    string   `json:"sourceDoc,omitempty"`
	// Delivery links the requirement to what delivered it: a release, a
	// repository, a test or a document. The server adds each link's live
	// status when it lists requirements.
	Delivery  []DeliveryLink `json:"delivery,omitempty"`
	SignOff   *SignOff       `json:"signOff,omitempty"`
	CreatedBy string         `json:"createdBy"`
	CreatedAt time.Time      `json:"createdAt"`
	UpdatedAt time.Time      `json:"updatedAt"`
}

// Deliverable is work the assistant drafted for sign-off.
type Deliverable struct {
	ID           string   `json:"id"`
	EngagementID string   `json:"engagementId"`
	Kind         string   `json:"kind"` // pipeline | golive-plan
	Title        string   `json:"title"`
	Content      string   `json:"content"`
	Digest       string   `json:"digest"`
	Repo         string   `json:"repo,omitempty"` // pipeline: target repository
	Path         string   `json:"path,omitempty"`
	Problems     []string `json:"problems,omitempty"` // validation problems; must be empty to sign off
	Status       string   `json:"status"`             // draft | signed-off | rejected | applied | merged
	GeneratedBy  string   `json:"generatedBy"`        // model name, or "rules"
	Sources      []string `json:"sources,omitempty"`  // requirement and document ids used
	// Checks say which facts the draft took from the documents, and which
	// it could not find there (lines starting "Not in the documents").
	Checks        []string  `json:"checks,omitempty"`
	RequestedBy   string    `json:"requestedBy"`
	CreatedAt     time.Time `json:"createdAt"`
	SignOff       *SignOff  `json:"signOff,omitempty"`
	AppliedBranch string    `json:"appliedBranch,omitempty"`
	AppliedCommit string    `json:"appliedCommit,omitempty"`
	MergedCommit  string    `json:"mergedCommit,omitempty"` // on the default branch
	MergedBy      string    `json:"mergedBy,omitempty"`
}

// Message is one chat turn.
type Message struct {
	ID          string    `json:"id"`
	At          time.Time `json:"at"`
	Role        string    `json:"role"` // user | assistant
	Author      string    `json:"author"`
	Text        string    `json:"text"`
	Sources     []Hit     `json:"sources,omitempty"`
	Mode        string    `json:"mode,omitempty"` // model name, or "offline"
	Deliverable string    `json:"deliverable,omitempty"`
}

type data struct {
	Engagements  map[string]*Engagement    `json:"engagements"`
	Documents    map[string][]*Document    `json:"documents"`
	Requirements map[string][]*Requirement `json:"requirements"`
	Deliverables map[string][]*Deliverable `json:"deliverables"`
	Decks        map[string][]*DeckRecord  `json:"decks,omitempty"`
	Seq          int64                     `json:"seq"`            // before per-kind counters
	Seqs         map[string]int64          `json:"seqs,omitempty"` // next number by kind (req, doc, ...)
}

// Service stores engagements under a directory.
type Service struct {
	dir    string
	mu     sync.Mutex
	d      data
	audit  *journal.Journal
	signer dsse.Signer
	keys   dsse.Keyring
	now    func() time.Time

	// CustomerSignOff, when set, says who may give the customer's sign-off
	// on a business requirement (e.g. the customer sponsors). Nil: anyone
	// outside the engagement team.
	CustomerSignOff func(login string) bool
	// RepoKnown, when set, says whether a repository (owner/name) exists.
	// A repository newly added to an engagement must be known, so that work
	// applied to it later does not fail. Repositories already listed stay.
	RepoKnown func(full string) bool
}

// Open loads (or creates) the store.
func Open(dir string, signer dsse.Signer, keys dsse.Keyring) (*Service, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	s := &Service{dir: dir, signer: signer, keys: keys, now: time.Now,
		d: data{Engagements: map[string]*Engagement{}, Documents: map[string][]*Document{}, Requirements: map[string][]*Requirement{}, Deliverables: map[string][]*Deliverable{}}}
	raw, err := os.ReadFile(filepath.Join(dir, "engagements.json"))
	switch {
	case err == nil:
		if err := json.Unmarshal(raw, &s.d); err != nil {
			return nil, fmt.Errorf("engagements: %w", err)
		}
	case !errors.Is(err, os.ErrNotExist):
		return nil, err
	}
	if s.audit, err = journal.Open(filepath.Join(dir, "audit.jsonl")); err != nil {
		return nil, err
	}
	return s, nil
}

// SetClock replaces the clock (tests, demos).
func (s *Service) SetClock(f func() time.Time) { s.now = f }

func (s *Service) saveLocked() error {
	raw, err := json.MarshalIndent(s.d, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(s.dir, "engagements.json.tmp")
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(s.dir, "engagements.json"))
}

func (s *Service) record(kind, actor, eng string, d map[string]string) {
	if d == nil {
		d = map[string]string{}
	}
	d["actor"], d["engagement"] = actor, eng
	_, _ = s.audit.Append(journal.Entry{Kind: journal.Kind(kind), Time: s.now().UTC(), Detail: d})
}

// nextLocked returns the next id of a kind: req-0001, req-0002, ... Each
// kind counts on its own, so requirement numbers do not skip when a document
// or message is added in between. A store written before per-kind counters
// continues after its old shared counter, so no id is ever reused.
func (s *Service) nextLocked(prefix string) string {
	if s.d.Seqs == nil {
		s.d.Seqs = map[string]int64{}
	}
	n, ok := s.d.Seqs[prefix]
	if !ok {
		n = s.d.Seq
	}
	n++
	s.d.Seqs[prefix] = n
	return fmt.Sprintf("%s-%04d", prefix, n)
}

func digest(b []byte) string {
	h := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(h[:])
}

var (
	slugRE  = regexp.MustCompile(`[^a-z0-9]+`)
	idRE    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,47}$`)
	dateRE  = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	repoRE  = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	envRE   = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
	loginRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}$`)
)

// Slug turns a name into an id.
func Slug(name string) string {
	s := strings.Trim(slugRE.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if len(s) > 40 {
		s = strings.Trim(s[:40], "-")
	}
	return s
}

func (e *Engagement) validate() error {
	bad := func(m string) error { return fmt.Errorf("%w: %s", ErrInvalid, m) }
	switch {
	case strings.TrimSpace(e.Name) == "" || len(e.Name) > 120:
		return bad("engagement name is required (up to 120 characters)")
	case strings.TrimSpace(e.Customer) == "" || len(e.Customer) > 120:
		return bad("customer is required")
	case !slices.Contains(Stages, e.Stage):
		return bad("stage must be one of " + strings.Join(Stages, ", "))
	case e.GoLive != "" && !dateRE.MatchString(e.GoLive):
		return bad("go-live date must be YYYY-MM-DD")
	case len(e.Summary) > 4000:
		return bad("summary is too long")
	}
	if e.GoLive != "" {
		if _, err := time.Parse("2006-01-02", e.GoLive); err != nil {
			return bad("go-live date is not a valid date")
		}
	}
	for _, r := range e.Repos {
		if !repoRE.MatchString(r) {
			return bad("repository " + r + " must be owner/name")
		}
	}
	for _, v := range e.Environments {
		if !envRE.MatchString(v) {
			return bad("environment " + v + " is not a valid name")
		}
	}
	for _, m := range e.Team {
		if !loginRE.MatchString(m) {
			return bad("team member " + m + " is not a valid login")
		}
	}
	for _, m := range e.Sponsors {
		if !loginRE.MatchString(m) {
			return bad("customer sponsor " + m + " is not a valid login")
		}
		if slices.Contains(e.Team, m) {
			return bad(m + " is on the delivery team, so they cannot also be the customer's sponsor")
		}
	}
	if h := e.Handover; h != nil {
		if len(h.Hypercare) > 500 || len(h.Owners) > 20 {
			return bad("hand-over details are too long")
		}
		for _, o := range h.Owners {
			if len(o) > 200 {
				return bad("a system owner line is too long (200 characters)")
			}
		}
	}
	return nil
}

// Invited reports whether the customer account login may see this
// engagement: it is one of its sponsors, or this is the sample.
func (e Engagement) Invited(login string) bool {
	return e.Sample || slices.Contains(e.Sponsors, login)
}

// Create adds an engagement; by joins its team.
func (s *Service) Create(e Engagement, by string) (Engagement, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e.Stage == "" {
		e.Stage = "discovery"
	}
	// Set by their own calls (SetBrand, SetLogo, RequestSignOff), never here.
	e.Brand, e.SignOffRequestedAt, e.ScopeSignOff = nil, nil, nil
	if e.ID == "" {
		e.ID = Slug(e.Customer + " " + e.Name)
	}
	if !idRE.MatchString(e.ID) {
		return e, fmt.Errorf("%w: engagement id %q", ErrInvalid, e.ID)
	}
	if _, dup := s.d.Engagements[e.ID]; dup {
		return e, fmt.Errorf("%w: an engagement with id %s already exists", ErrInvalid, e.ID)
	}
	if !slices.Contains(e.Team, by) {
		e.Team = append([]string{by}, e.Team...)
	}
	e.Repos, e.Environments, e.Sponsors = nonNil(e.Repos), nonNil(e.Environments), nonNil(e.Sponsors)
	if err := e.validate(); err != nil {
		return e, err
	}
	if err := s.checkRepos(nil, e.Repos); err != nil {
		return e, err
	}
	e.CreatedBy, e.CreatedAt, e.UpdatedAt = by, s.now().UTC(), s.now().UTC()
	s.d.Engagements[e.ID] = &e
	if err := s.saveLocked(); err != nil {
		return e, err
	}
	s.record("engagement.created", by, e.ID, map[string]string{"customer": e.Customer, "name": e.Name})
	return e, nil
}

// checkRepos refuses repositories added since had that RepoKnown does not know.
func (s *Service) checkRepos(had, next []string) error {
	if s.RepoKnown == nil {
		return nil
	}
	for _, r := range next {
		if !slices.Contains(had, r) && !s.RepoKnown(r) {
			return fmt.Errorf("%w: repository %s does not exist: create it under Repositories first", ErrInvalid, r)
		}
	}
	return nil
}

func nonNil(v []string) []string {
	if v == nil {
		return []string{}
	}
	return v
}

// Update replaces the editable fields of an engagement.
func (s *Service) Update(id string, in Engagement, by string) (Engagement, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.d.Engagements[id]
	if !ok {
		return Engagement{}, ErrNotFound
	}
	next := *e
	next.Name, next.Customer, next.Summary, next.Stage, next.GoLive = in.Name, in.Customer, in.Summary, in.Stage, in.GoLive
	next.Repos, next.Environments, next.Team = nonNil(in.Repos), nonNil(in.Environments), nonNil(in.Team)
	if in.Sponsors != nil { // a client that does not send sponsors keeps them
		next.Sponsors = in.Sponsors
	}
	next.Sponsors = nonNil(next.Sponsors)
	if in.Handover != nil { // a client that does not send hand-over details keeps them
		h := Handover{Hypercare: strings.TrimSpace(in.Handover.Hypercare), Owners: cleanList(in.Handover.Owners)}
		next.Handover = &h
		if h.Hypercare == "" && len(h.Owners) == 0 {
			next.Handover = nil
		}
	}
	if err := next.validate(); err != nil {
		return *e, err
	}
	if err := s.checkRepos(e.Repos, next.Repos); err != nil {
		return *e, err
	}
	next.UpdatedAt = s.now().UTC()
	changed := e.Stage != next.Stage
	sponsorsChanged := !slices.Equal(nonNil(e.Sponsors), next.Sponsors)
	*e = next
	if err := s.saveLocked(); err != nil {
		return *e, err
	}
	d := map[string]string{"stage": e.Stage}
	switch {
	case changed:
		s.record("engagement.stage_changed", by, id, d)
	case !sponsorsChanged:
		s.record("engagement.updated", by, id, d)
	}
	if sponsorsChanged {
		s.record("engagement.sponsors_changed", by, id, map[string]string{"sponsors": strings.Join(e.Sponsors, ",")})
	}
	return *e, nil
}

// Get returns an engagement.
func (s *Service) Get(id string) (Engagement, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.d.Engagements[id]
	if !ok {
		return Engagement{}, false
	}
	return *e, true
}

// List returns engagements, go-live soonest first, closed last.
func (s *Service) List() []Engagement {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Engagement{}
	for _, e := range s.d.Engagements {
		out = append(out, *e)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if (a.Stage == "closed") != (b.Stage == "closed") {
			return b.Stage == "closed"
		}
		if a.GoLive != b.GoLive {
			return a.GoLive != "" && (b.GoLive == "" || a.GoLive < b.GoLive)
		}
		return a.Name < b.Name
	})
	return out
}

// ---------- documents ----------

var categories = []string{"sow", "requirements", "contract", "architecture", "meeting-notes", "runbook", "other"}

func (s *Service) docDir(eid string) string { return filepath.Join(s.dir, eid, "docs") }

// AddDocument stores a document and its extracted text.
func (s *Service) AddDocument(eid, name, category string, raw []byte, by string) (Document, error) {
	name = filepath.Base(strings.TrimSpace(name))
	if category == "" {
		category = "other"
	}
	switch {
	case name == "" || name == "." || len(name) > 200:
		return Document{}, fmt.Errorf("%w: document name", ErrInvalid)
	case len(raw) > MaxDocBytes:
		return Document{}, fmt.Errorf("%w: documents are limited to %d MB", ErrInvalid, MaxDocBytes>>20)
	case !slices.Contains(categories, category):
		return Document{}, fmt.Errorf("%w: category must be one of %s", ErrInvalid, strings.Join(categories, ", "))
	}
	text, err := ExtractText(name, raw)
	if err != nil {
		return Document{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.d.Engagements[eid]; !ok {
		return Document{}, ErrNotFound
	}
	d := &Document{ID: s.nextLocked("doc"), EngagementID: eid, Name: name, Category: category, Size: len(raw), Digest: digest(raw),
		Chars: len(text), UploadedBy: by, UploadedAt: s.now().UTC()}
	if err := os.MkdirAll(s.docDir(eid), 0o755); err != nil {
		return Document{}, err
	}
	if err := os.WriteFile(filepath.Join(s.docDir(eid), d.ID+".bin"), raw, 0o600); err != nil {
		return Document{}, err
	}
	if err := os.WriteFile(filepath.Join(s.docDir(eid), d.ID+".txt"), []byte(text), 0o600); err != nil {
		return Document{}, err
	}
	s.d.Documents[eid] = append(s.d.Documents[eid], d)
	if err := s.saveLocked(); err != nil {
		return Document{}, err
	}
	s.record("document.uploaded", by, eid, map[string]string{"document": d.ID, "name": name, "digest": d.Digest})
	return *d, nil
}

// Documents lists an engagement's documents, newest first.
func (s *Service) Documents(eid string) []Document {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Document{}
	for i := len(s.d.Documents[eid]) - 1; i >= 0; i-- {
		out = append(out, *s.d.Documents[eid][i])
	}
	return out
}

// DocumentText returns a document and its text.
func (s *Service) DocumentText(eid, id string) (Document, string, error) {
	s.mu.Lock()
	var doc *Document
	for _, d := range s.d.Documents[eid] {
		if d.ID == id {
			doc = d
		}
	}
	s.mu.Unlock()
	if doc == nil {
		return Document{}, "", ErrNotFound
	}
	raw, err := os.ReadFile(filepath.Join(s.docDir(eid), id+".txt"))
	return *doc, string(raw), err
}

// DocumentFile returns a document's original bytes.
func (s *Service) DocumentFile(eid, id string) (Document, []byte, error) {
	d, _, err := s.DocumentText(eid, id)
	if err != nil {
		return d, nil, err
	}
	raw, err := os.ReadFile(filepath.Join(s.docDir(eid), id+".bin"))
	return d, raw, err
}

// ---------- requirements ----------

// DeliveryLink is one piece of proof that a requirement was delivered.
type DeliveryLink struct {
	Kind string `json:"kind"` // release | repo | test | document | url
	Ref  string `json:"ref"`  // rel-000013, owner/name, a test name, a document name, https://...
	Note string `json:"note,omitempty"`
	// Status is filled in on read (for example "live in prod"); it is not stored.
	Status string `json:"status,omitempty"`
	// Live is true when the release or repository runs in the last environment.
	Live bool `json:"live,omitempty"`
}

// DeliveryKinds are the kinds of delivery link.
var DeliveryKinds = []string{"release", "repo", "test", "document", "url"}

func cleanLinks(in []DeliveryLink) ([]DeliveryLink, error) {
	out := []DeliveryLink{}
	for _, l := range in {
		l.Kind, l.Ref, l.Note = strings.TrimSpace(l.Kind), strings.TrimSpace(l.Ref), strings.TrimSpace(l.Note)
		l.Status, l.Live = "", false
		if l.Ref == "" {
			continue
		}
		switch {
		case !slices.Contains(DeliveryKinds, l.Kind):
			return nil, fmt.Errorf("%w: delivery link kind must be one of %s", ErrInvalid, strings.Join(DeliveryKinds, ", "))
		case len(l.Ref) > 300 || len(l.Note) > 500:
			return nil, fmt.Errorf("%w: delivery link too long", ErrInvalid)
		case l.Kind == "url" && !strings.HasPrefix(l.Ref, "https://") && !strings.HasPrefix(l.Ref, "http://"):
			return nil, fmt.Errorf("%w: a url link must start with https://", ErrInvalid)
		}
		out = append(out, l)
	}
	if len(out) > 20 {
		return nil, fmt.Errorf("%w: at most 20 delivery links", ErrInvalid)
	}
	return out, nil
}

var (
	priorities = []string{"must", "should", "could"}
	reqStatus  = []string{"proposed", "agreed", "in-progress", "delivered", "signed-off"}
)

func (r *Requirement) validate() error {
	bad := func(m string) error { return fmt.Errorf("%w: %s", ErrInvalid, m) }
	switch {
	case strings.TrimSpace(r.Title) == "" || len(r.Title) > 200:
		return bad("requirement title is required (up to 200 characters)")
	case len(r.Detail) > 8000:
		return bad("requirement detail is too long")
	case !slices.Contains(priorities, r.Priority):
		return bad("priority must be must, should or could")
	case !slices.Contains(reqStatus, r.Status):
		return bad("status must be one of " + strings.Join(reqStatus, ", "))
	case len(r.Acceptance) > 30:
		return bad("too many acceptance criteria")
	}
	return nil
}

// AddRequirement records a business requirement.
func (s *Service) AddRequirement(eid string, r Requirement, by string) (Requirement, error) {
	if r.Priority == "" {
		r.Priority = "should"
	}
	if r.Status == "" || r.Status == "signed-off" {
		r.Status = "proposed"
	}
	r.Acceptance = cleanList(r.Acceptance)
	links, err := cleanLinks(r.Delivery)
	if err != nil {
		return r, err
	}
	r.Delivery = links
	if err := r.validate(); err != nil {
		return r, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.d.Engagements[eid]; !ok {
		return r, ErrNotFound
	}
	r.ID, r.EngagementID, r.CreatedBy = s.nextLocked("req"), eid, by
	r.CreatedAt, r.UpdatedAt, r.SignOff = s.now().UTC(), s.now().UTC(), nil
	s.d.Requirements[eid] = append(s.d.Requirements[eid], &r)
	if err := s.saveLocked(); err != nil {
		return r, err
	}
	s.record("requirement.added", by, eid, map[string]string{"requirement": r.ID, "title": r.Title, "priority": r.Priority})
	return r, nil
}

func cleanList(in []string) []string {
	out := []string{}
	for _, v := range in {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func (s *Service) reqLocked(eid, id string) (*Requirement, error) {
	for _, r := range s.d.Requirements[eid] {
		if r.ID == id {
			return r, nil
		}
	}
	return nil, ErrNotFound
}

// UpdateRequirement edits a requirement. Editing a signed-off requirement
// voids its sign-off (the signature covered the old wording).
func (s *Service) UpdateRequirement(eid, id string, in Requirement, by string) (Requirement, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.reqLocked(eid, id)
	if err != nil {
		return Requirement{}, err
	}
	next := *r
	next.Title, next.Detail, next.Priority, next.Owner = in.Title, in.Detail, in.Priority, in.Owner
	next.Acceptance = cleanList(in.Acceptance)
	links, err := cleanLinks(in.Delivery)
	if err != nil {
		return *r, err
	}
	next.Delivery = links
	if in.Status != "" && in.Status != "signed-off" {
		next.Status = in.Status
	}
	if err := next.validate(); err != nil {
		return *r, err
	}
	voided := r.SignOff != nil && reqDigest(next) != r.SignOff.Digest
	if voided {
		next.SignOff, next.Status = nil, "delivered"
	}
	// Delivering again after a rejection asks for a fresh decision; the
	// rejection itself stays in the audit trail.
	redelivered := !voided && r.SignOff != nil && r.SignOff.Decision == string(approval.Reject) && next.Status == "delivered" && r.Status != "delivered"
	if redelivered {
		next.SignOff = nil
	}
	next.UpdatedAt = s.now().UTC()
	*r = next
	if err := s.saveLocked(); err != nil {
		return *r, err
	}
	d := map[string]string{"requirement": id, "status": r.Status}
	if voided {
		d["signOff"] = "voided: wording changed"
	}
	if redelivered {
		d["signOff"] = "cleared: delivered again after a rejection"
	}
	s.record("requirement.updated", by, eid, d)
	return *r, nil
}

// Requirements lists an engagement's requirements: must first.
func (s *Service) Requirements(eid string) []Requirement {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Requirement{}
	for _, r := range s.d.Requirements[eid] {
		out = append(out, *r)
	}
	sort.SliceStable(out, func(i, j int) bool {
		return slices.Index(priorities, out[i].Priority) < slices.Index(priorities, out[j].Priority)
	})
	return out
}

func reqDigest(r Requirement) string {
	raw, _ := json.Marshal(struct {
		Title, Detail string
		Acceptance    []string
	}{r.Title, r.Detail, r.Acceptance})
	return digest(raw)
}

func (s *Service) sign(kind, id, eid, contentDigest, by, decision, comment string) (*SignOff, error) {
	if decision != string(approval.Approve) && decision != string(approval.Reject) {
		return nil, fmt.Errorf("%w: decision must be approve or reject", ErrInvalid)
	}
	at := s.now().UTC()
	env, err := approval.Sign(approval.Statement{ReleaseID: kind + "/" + id, Commit: contentDigest, Environment: "engagement/" + eid,
		Approver: by, Decision: approval.Decision(decision), Comment: comment, At: at}, s.signer)
	if err != nil {
		return nil, err
	}
	return &SignOff{By: by, Decision: decision, Comment: comment, At: at, Digest: contentDigest, Envelope: env}, nil
}

// VerifySignOff checks a sign-off's signature and that it covers digest.
func (s *Service) VerifySignOff(so *SignOff, kind, id, eid, contentDigest string) error {
	if so == nil {
		return ErrNotFound
	}
	st, err := approval.Open(so.Envelope, s.keys)
	if err != nil {
		return err
	}
	if st.ReleaseID != kind+"/"+id || st.Environment != "engagement/"+eid || st.Commit != contentDigest || st.Approver != so.By {
		return fmt.Errorf("%w: the signature covers different content", ErrInvalid)
	}
	return nil
}

// SignOffRequirement records the business sign-off of a delivered
// requirement (or its rejection, which sends it back to in-progress).
func (s *Service) SignOffRequirement(eid, id, by, decision, comment string) (Requirement, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.reqLocked(eid, id)
	if err != nil {
		return Requirement{}, err
	}
	if r.Status != "delivered" && r.Status != "signed-off" {
		return *r, fmt.Errorf("%w: a requirement is signed off once it is delivered (status is %s). To agree the scope before the work starts, use the scope sign-off", ErrState, r.Status)
	}
	if e := s.d.Engagements[eid]; by == r.CreatedBy || (e != nil && slices.Contains(e.Team, by)) {
		return *r, fmt.Errorf("%w: %s is on the delivery team; the customer signs off requirements", ErrSelfSignOff, by)
	}
	if s.CustomerSignOff != nil && !s.CustomerSignOff(by) {
		return *r, fmt.Errorf("%w: only the customer's sponsors can sign off requirements", ErrSelfSignOff)
	}
	if e := s.d.Engagements[eid]; s.CustomerSignOff != nil && (e == nil || !e.Invited(by)) {
		return *r, fmt.Errorf("%w: %s is not a sponsor of this engagement; the delivery team invites the customer's sponsors on the overview", ErrSelfSignOff, by)
	}
	so, err := s.sign("requirement", id, eid, reqDigest(*r), by, decision, comment)
	if err != nil {
		return *r, err
	}
	r.SignOff, r.UpdatedAt = so, s.now().UTC()
	r.Status = map[string]string{"approve": "signed-off", "reject": "in-progress"}[decision]
	if err := s.saveLocked(); err != nil {
		return *r, err
	}
	s.record("requirement.signoff", by, eid, map[string]string{"requirement": id, "decision": decision, "digest": so.Digest})
	return *r, nil
}

// ---------- deliverables ----------

// AddDeliverable stores a drafted deliverable (status draft).
func (s *Service) AddDeliverable(d Deliverable, by string) (Deliverable, error) {
	if d.Kind != "pipeline" && d.Kind != "golive-plan" {
		return d, fmt.Errorf("%w: deliverable kind", ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.d.Engagements[d.EngagementID]; !ok {
		return d, ErrNotFound
	}
	d.ID, d.Status, d.RequestedBy, d.CreatedAt = s.nextLocked("dlv"), "draft", by, s.now().UTC()
	d.Digest, d.SignOff = digest([]byte(d.Content)), nil
	s.d.Deliverables[d.EngagementID] = append(s.d.Deliverables[d.EngagementID], &d)
	if err := s.saveLocked(); err != nil {
		return d, err
	}
	s.record("deliverable.drafted", by, d.EngagementID, map[string]string{"deliverable": d.ID, "kind": d.Kind, "generatedBy": d.GeneratedBy, "digest": d.Digest})
	return d, nil
}

func (s *Service) dlvLocked(eid, id string) (*Deliverable, error) {
	for _, d := range s.d.Deliverables[eid] {
		if d.ID == id {
			return d, nil
		}
	}
	return nil, ErrNotFound
}

// Deliverables lists an engagement's deliverables, newest first.
func (s *Service) Deliverables(eid string) []Deliverable {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Deliverable{}
	for i := len(s.d.Deliverables[eid]) - 1; i >= 0; i-- {
		out = append(out, *s.d.Deliverables[eid][i])
	}
	return out
}

// Deliverable returns one deliverable.
func (s *Service) Deliverable(eid, id string) (Deliverable, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, err := s.dlvLocked(eid, id)
	if err != nil {
		return Deliverable{}, err
	}
	return *d, nil
}

// SignOffDeliverable records a signed decision on a draft. A draft with
// validation problems cannot be approved.
func (s *Service) SignOffDeliverable(eid, id, by, decision, comment string) (Deliverable, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, err := s.dlvLocked(eid, id)
	if err != nil {
		return Deliverable{}, err
	}
	if d.Status != "draft" {
		return *d, fmt.Errorf("%w: deliverable is %s", ErrState, d.Status)
	}
	if by == d.RequestedBy {
		return *d, fmt.Errorf("%w: %s asked for this draft; another person signs it off", ErrSelfSignOff, by)
	}
	if decision == "approve" && len(d.Problems) > 0 {
		return *d, fmt.Errorf("%w: fix the %d validation problem(s) before sign-off", ErrState, len(d.Problems))
	}
	so, err := s.sign("deliverable", id, eid, d.Digest, by, decision, comment)
	if err != nil {
		return *d, err
	}
	d.SignOff = so
	d.Status = map[string]string{"approve": "signed-off", "reject": "rejected"}[decision]
	if err := s.saveLocked(); err != nil {
		return *d, err
	}
	s.record("deliverable.signoff", by, eid, map[string]string{"deliverable": id, "decision": decision, "digest": d.Digest})
	return *d, nil
}

// Apply runs fn (e.g. a commit to a branch) for a signed-off deliverable
// after re-verifying the signature over the exact content, then marks it
// applied. fn returns the branch and commit it wrote.
func (s *Service) Apply(eid, id, by string, fn func(Deliverable) (branch, commit string, err error)) (Deliverable, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, err := s.dlvLocked(eid, id)
	if err != nil {
		return Deliverable{}, err
	}
	if d.Status != "signed-off" {
		return *d, fmt.Errorf("%w: only signed-off deliverables can be applied (status is %s)", ErrState, d.Status)
	}
	if digest([]byte(d.Content)) != d.Digest {
		return *d, fmt.Errorf("%w: content changed after sign-off", ErrState)
	}
	if err := s.VerifySignOff(d.SignOff, "deliverable", id, eid, d.Digest); err != nil {
		return *d, err
	}
	branch, commit, err := fn(*d)
	if err != nil {
		return *d, err
	}
	d.Status, d.AppliedBranch, d.AppliedCommit = "applied", branch, commit
	if err := s.saveLocked(); err != nil {
		return *d, err
	}
	s.record("deliverable.applied", by, eid, map[string]string{"deliverable": id, "branch": branch, "commit": commit})
	return *d, nil
}

// Merge puts an applied deliverable on the repository's default branch, so
// that it becomes a release. The signed content is checked once more first.
func (s *Service) Merge(eid, id, by string, fn func(Deliverable) (commit string, err error)) (Deliverable, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, err := s.dlvLocked(eid, id)
	if err != nil {
		return Deliverable{}, err
	}
	if d.Status != "applied" {
		return *d, fmt.Errorf("%w: commit the signed-off draft for review first (status is %s)", ErrState, d.Status)
	}
	if digest([]byte(d.Content)) != d.Digest {
		return *d, fmt.Errorf("%w: content changed after sign-off", ErrState)
	}
	if err := s.VerifySignOff(d.SignOff, "deliverable", id, eid, d.Digest); err != nil {
		return *d, err
	}
	commit, err := fn(*d)
	if err != nil {
		return *d, err
	}
	d.Status, d.MergedCommit, d.MergedBy = "merged", commit, by
	if err := s.saveLocked(); err != nil {
		return *d, err
	}
	s.record("deliverable.merged", by, eid, map[string]string{"deliverable": id, "from": d.AppliedBranch, "commit": commit})
	return *d, nil
}

// ---------- search, chat, audit ----------

// Chunks returns every searchable chunk of an engagement.
func (s *Service) Chunks(eid string) []Chunk {
	var out []Chunk
	for _, d := range s.Documents(eid) {
		_, text, err := s.DocumentText(eid, d.ID)
		if err != nil {
			continue
		}
		for i, c := range chunkText(text) {
			out = append(out, Chunk{Kind: "document", Ref: d.ID, Title: d.Name, N: i + 1, Text: c})
		}
	}
	for _, r := range s.Requirements(eid) {
		text := r.Detail
		if len(r.Acceptance) > 0 {
			text += "\nAcceptance: " + strings.Join(r.Acceptance, "; ")
		}
		out = append(out, Chunk{Kind: "requirement", Ref: r.ID, Title: r.Title + " (" + r.Priority + ", " + r.Status + ")", N: 1, Text: text})
	}
	return out
}

// Search ranks an engagement's documents and requirements for a query.
func (s *Service) Search(eid, query string, k int) []Hit {
	if k <= 0 {
		k = 8
	}
	return rank(s.Chunks(eid), query, k)
}

func (s *Service) chatPath(eid string) string { return filepath.Join(s.dir, eid, "chat.jsonl") }

// AppendMessage adds a chat turn.
func (s *Service) AppendMessage(eid string, m Message) (Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.d.Engagements[eid]; !ok {
		return m, ErrNotFound
	}
	m.ID, m.At = s.nextLocked("msg"), s.now().UTC()
	if err := s.saveLocked(); err != nil {
		return m, err
	}
	raw, _ := json.Marshal(m)
	if err := os.MkdirAll(filepath.Dir(s.chatPath(eid)), 0o755); err != nil {
		return m, err
	}
	f, err := os.OpenFile(s.chatPath(eid), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return m, err
	}
	defer f.Close()
	_, err = f.Write(append(raw, '\n'))
	return m, err
}

// Messages returns the last n chat turns, oldest first.
func (s *Service) Messages(eid string, n int) []Message {
	raw, err := os.ReadFile(s.chatPath(eid))
	out := []Message{}
	if err != nil {
		return out
	}
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var m Message
		if json.Unmarshal([]byte(line), &m) == nil {
			out = append(out, m)
		}
	}
	if n > 0 && len(out) > n {
		out = out[len(out)-n:]
	}
	return out
}

// Audit returns the audit entries of one engagement ("" = all).
func (s *Service) Audit(eid string) ([]journal.Entry, error) {
	all, err := journal.ReadAll(s.audit.Path())
	if err != nil || eid == "" {
		return all, err
	}
	out := []journal.Entry{}
	for _, e := range all {
		if e.Detail["engagement"] == eid {
			out = append(out, e)
		}
	}
	return out, nil
}

// VerifyAudit checks the whole hash chain.
func (s *Service) VerifyAudit() error { return journal.Verify(s.audit.Path()) }

// MarkDelivered moves every agreed or in-progress requirement that links
// releaseID to delivered: the release that delivers it reached its last
// environment. The customer still signs off; this only records the fact.
func (s *Service) MarkDelivered(releaseID, detail string) []Requirement {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Requirement
	type rec struct{ eid, rid string }
	var recs []rec
	for eid, rs := range s.d.Requirements {
		for _, r := range rs {
			if r.Status != "agreed" && r.Status != "in-progress" {
				continue
			}
			for _, l := range r.Delivery {
				if l.Kind == "release" && l.Ref == releaseID {
					r.Status, r.UpdatedAt = "delivered", s.now().UTC()
					out = append(out, *r)
					recs = append(recs, rec{eid, r.ID})
					break
				}
			}
		}
	}
	if len(out) == 0 {
		return out
	}
	if err := s.saveLocked(); err != nil {
		return nil
	}
	for _, x := range recs {
		s.record("requirement.updated", "oprelease", x.eid, map[string]string{"requirement": x.rid, "status": "delivered",
			"release": releaseID, "why": detail})
	}
	return out
}
