package lifecycle

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/approval"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/canonical"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/journal"
)

// Status is a deployment's state.
type Status string

const (
	AwaitingApproval Status = "awaiting_approval"
	Queued           Status = "queued"
	Running          Status = "running"
	Succeeded        Status = "succeeded"
	Failed           Status = "failed"
	Rejected         Status = "rejected"
)

// Active reports whether a deployment still holds its environment slot for
// its release (a retry is only allowed once it is not active).
func (s Status) Active() bool {
	return s == AwaitingApproval || s == Queued || s == Running || s == Succeeded
}

// Release is one commit of a repository moving through a lifecycle.
type Release struct {
	ID        string    `json:"id"`
	Repo      string    `json:"repo"`
	CloneURL  string    `json:"cloneUrl"`
	Source    string    `json:"source"` // github | hosted
	Branch    string    `json:"branch"`
	Commit    string    `json:"commit"`
	Pusher    string    `json:"pusher"`
	Lifecycle string    `json:"lifecycle"`
	Phases    []string  `json:"phases"`
	CreatedAt time.Time `json:"createdAt"`
	// ConfigRootHashes pins the configuration (logical workspace -> config
	// root hash) at the first successful deployment.
	ConfigRootHashes map[string]string `json:"configRootHashes,omitempty"`
	ConfigDigest     string            `json:"configDigest,omitempty"`
}

// Deployment is a release going into one environment.
type Deployment struct {
	ID           string          `json:"id"`
	ReleaseID    string          `json:"releaseId"`
	Repo         string          `json:"repo"`
	Commit       string          `json:"commit"`
	Environment  string          `json:"environment"`
	Status       Status          `json:"status"`
	Required     int             `json:"requiredApprovals"`
	RequestedBy  string          `json:"requestedBy"`
	RequestedAt  time.Time       `json:"requestedAt"`
	UpdatedAt    time.Time       `json:"updatedAt"`
	Approvals    []dsse.Envelope `json:"approvals"`
	Approvers    []string        `json:"approvers"`
	Rejecters    []string        `json:"rejecters,omitempty"`
	RunID        string          `json:"runId,omitempty"`
	BundleDigest string          `json:"bundleDigest,omitempty"`
	Reason       string          `json:"reason,omitempty"`
}

var (
	ErrNotFound      = errors.New("lifecycle: not found")
	ErrNotInOrder    = errors.New("lifecycle: previous environment has not succeeded")
	ErrUnknownEnv    = errors.New("lifecycle: environment is not in the release's lifecycle")
	ErrNotAwaiting   = errors.New("lifecycle: deployment is not awaiting approval")
	ErrSelfApproval  = errors.New("lifecycle: you may not approve your own change")
	ErrNotApprover   = errors.New("lifecycle: you are not an approver for this environment")
	ErrConfigChanged = errors.New("lifecycle: configuration differs from the release's pinned configuration")
	ErrBadTransition = errors.New("lifecycle: invalid state transition")
	ErrNoRollback    = errors.New("lifecycle: no earlier good release to roll back to")
	ErrInProgress    = errors.New("lifecycle: a deployment is already in progress in this environment")
)

// Service owns releases and deployments. It is safe for concurrent use.
type Service struct {
	cfg    Config
	signer dsse.Signer
	keys   dsse.Keyring
	audit  *journal.Journal
	path   string
	now    func() time.Time

	mu         sync.Mutex
	data       data
	onQueued   []func(Deployment)
	onFinished []func(Deployment)
}

type data struct {
	Releases    map[string]*Release    `json:"releases"`
	Deployments map[string]*Deployment `json:"deployments"`
	ByCommit    map[string]string      `json:"byCommit"`       // repo@commit -> release id
	Seq         int64                  `json:"seq"`            // before per-kind counters
	Seqs        map[string]int64       `json:"seqs,omitempty"` // next number by kind (rel, dep)
}

// Open loads (or creates) the service state under dir. signer attests
// approvals on behalf of authenticated users; keys verifies them.
func Open(dir string, cfg Config, signer dsse.Signer, keys dsse.Keyring) (*Service, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if signer == nil || keys == nil {
		return nil, errors.New("lifecycle: signer and keys are required")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	j, err := journal.Open(filepath.Join(dir, "audit.jsonl"))
	if err != nil {
		return nil, err
	}
	s := &Service{cfg: cfg, signer: signer, keys: keys, audit: j, path: filepath.Join(dir, "lifecycle.json"), now: time.Now,
		data: data{Releases: map[string]*Release{}, Deployments: map[string]*Deployment{}, ByCommit: map[string]string{}}}
	raw, err := os.ReadFile(s.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(raw, &s.data); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// Config returns the catalogue.
func (s *Service) Config() Config { return s.cfg }

// SetClock overrides time (tests).
func (s *Service) SetClock(f func() time.Time) { s.now = f }

// OnQueued registers fn, called (outside the service lock) every time a
// deployment becomes Queued. The engine uses it to start a run.
func (s *Service) OnQueued(fn func(Deployment)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onQueued = append(s.onQueued, fn)
}

// OnFinished registers fn, called (outside the service lock) when a
// deployment succeeds or fails. Engagements use it to mark requirements
// delivered when the release that delivers them reaches its last environment.
func (s *Service) OnFinished(fn func(Deployment)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onFinished = append(s.onFinished, fn)
}

func (s *Service) fire(ds ...Deployment) {
	s.mu.Lock()
	hs := slices.Clone(s.onQueued)
	s.mu.Unlock()
	for _, d := range ds {
		if d.Status != Queued {
			continue
		}
		for _, h := range hs {
			h(d)
		}
	}
}

func (s *Service) saveLocked() error {
	raw, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func (s *Service) record(kind, actor string, d map[string]string) error {
	if d == nil {
		d = map[string]string{}
	}
	d["actor"] = actor
	_, err := s.audit.Append(journal.Entry{Kind: journal.Kind(kind), Time: s.now().UTC(), Detail: d})
	return err
}

func (s *Service) nextID(prefix string) string {
	// Each kind counts on its own (rel-000001, rel-000002, ...). A store
	// written before per-kind counters continues after its old shared
	// counter, so no id is reused.
	if s.data.Seqs == nil {
		s.data.Seqs = map[string]int64{}
	}
	n, ok := s.data.Seqs[prefix]
	if !ok {
		n = s.data.Seq
	}
	n++
	s.data.Seqs[prefix] = n
	return fmt.Sprintf("%s-%06d", prefix, n)
}

func cloneDep(d *Deployment) Deployment {
	c := *d
	c.Approvals = slices.Clone(d.Approvals)
	c.Approvers = slices.Clone(d.Approvers)
	c.Rejecters = slices.Clone(d.Rejecters)
	return c
}

func cloneRel(r *Release) Release {
	c := *r
	c.Phases = slices.Clone(r.Phases)
	if r.ConfigRootHashes != nil {
		c.ConfigRootHashes = map[string]string{}
		for k, v := range r.ConfigRootHashes {
			c.ConfigRootHashes[k] = v
		}
	}
	return c
}

// ConfigDigest is the sha256 of the canonical JSON of workspace -> hash.
func ConfigDigest(hashes map[string]string) string {
	raw, _ := canonical.Marshal(hashes)
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// ReleaseInput describes a pushed commit.
type ReleaseInput struct {
	Repo, CloneURL, Source, Branch, Commit, Pusher string
}

// CreateRelease records a release for repo@commit and requests its first
// phase. It is idempotent: the same commit returns the existing release and
// created=false.
func (s *Service) CreateRelease(in ReleaseInput) (Release, Deployment, bool, error) {
	if in.Repo == "" || in.Commit == "" {
		return Release{}, Deployment{}, false, errors.New("lifecycle: repo and commit are required")
	}
	s.mu.Lock()
	key := in.Repo + "@" + in.Commit
	if id, ok := s.data.ByCommit[key]; ok {
		r := cloneRel(s.data.Releases[id])
		d, _ := s.activeLocked(id, r.Phases[0])
		s.mu.Unlock()
		return r, d, false, nil
	}
	l := s.cfg.LifecycleFor(in.Repo)
	r := &Release{ID: s.nextID("rel"), Repo: in.Repo, CloneURL: in.CloneURL, Source: in.Source, Branch: in.Branch,
		Commit: in.Commit, Pusher: in.Pusher, Lifecycle: l.Name, Phases: slices.Clone(l.Phases), CreatedAt: s.now().UTC()}
	if r.Source == "" {
		r.Source = "github"
	}
	s.data.Releases[r.ID] = r
	s.data.ByCommit[key] = r.ID
	d := s.newDeploymentLocked(r, l.Phases[0], in.Pusher)
	if err := s.saveLocked(); err != nil {
		s.mu.Unlock()
		return Release{}, Deployment{}, false, err
	}
	rel, dep := cloneRel(r), cloneDep(d)
	s.mu.Unlock()
	_ = s.record("release.created", in.Pusher, map[string]string{"release": rel.ID, "repo": rel.Repo, "commit": rel.Commit, "lifecycle": rel.Lifecycle})
	s.recordDeployment(dep, in.Pusher)
	s.fire(dep)
	return rel, dep, true, nil
}

func (s *Service) newDeploymentLocked(r *Release, env, by string) *Deployment {
	e, _ := s.cfg.Environment(env)
	now := s.now().UTC()
	d := &Deployment{ID: s.nextID("dep"), ReleaseID: r.ID, Repo: r.Repo, Commit: r.Commit, Environment: env,
		Required: e.Approvals, RequestedBy: by, RequestedAt: now, UpdatedAt: now, Approvals: []dsse.Envelope{}, Approvers: []string{}}
	d.Status = Queued
	if e.Approvals > 0 {
		d.Status = AwaitingApproval
	}
	s.data.Deployments[d.ID] = d
	return d
}

func (s *Service) recordDeployment(d Deployment, actor string) {
	_ = s.record("deployment.requested", actor, map[string]string{"deployment": d.ID, "release": d.ReleaseID,
		"environment": d.Environment, "status": string(d.Status), "required": fmt.Sprint(d.Required)})
}

// activeLocked returns the release's active deployment into env.
func (s *Service) activeLocked(relID, env string) (Deployment, bool) {
	var best *Deployment
	for _, d := range s.data.Deployments {
		if d.ReleaseID == relID && d.Environment == env && d.Status.Active() {
			if best == nil || d.ID > best.ID {
				best = d
			}
		}
	}
	if best == nil {
		return Deployment{}, false
	}
	return cloneDep(best), true
}

// Promote requests a deployment of release into env. The previous phase
// must have succeeded for this exact release. Idempotent: an active
// deployment of the same release into env is returned with created=false.
// A failed or rejected deployment may be retried by promoting again.
func (s *Service) Promote(releaseID, env, by string) (Deployment, bool, error) {
	s.mu.Lock()
	r, ok := s.data.Releases[releaseID]
	if !ok {
		s.mu.Unlock()
		return Deployment{}, false, ErrNotFound
	}
	idx := slices.Index(r.Phases, env)
	if idx < 0 {
		s.mu.Unlock()
		return Deployment{}, false, fmt.Errorf("%w: %s not in %v", ErrUnknownEnv, env, r.Phases)
	}
	if d, ok := s.activeLocked(releaseID, env); ok {
		s.mu.Unlock()
		return d, false, nil
	}
	if idx > 0 {
		prev, ok := s.activeLocked(releaseID, r.Phases[idx-1])
		if !ok || prev.Status != Succeeded {
			s.mu.Unlock()
			return Deployment{}, false, fmt.Errorf("%w: %s must succeed before %s", ErrNotInOrder, r.Phases[idx-1], env)
		}
	}
	d := s.newDeploymentLocked(r, env, by)
	if err := s.saveLocked(); err != nil {
		s.mu.Unlock()
		return Deployment{}, false, err
	}
	dep := cloneDep(d)
	s.mu.Unlock()
	s.recordDeployment(dep, by)
	s.fire(dep)
	return dep, true, nil
}

// ErrNotLive is returned when a release asked to redeploy is not the one
// live in that environment (that is a rollback or a promotion instead).
var ErrNotLive = errors.New("lifecycle: this release is not the one live in that environment")

// Redeploy runs the release that is live in env again, for when the
// environment drifted from it (resources deleted by hand, an account reset).
// It is a new deployment through the same gates and approvals as the first.
// Idempotent: a redeploy already waiting or running is returned with
// created=false.
func (s *Service) Redeploy(releaseID, env, by string) (Deployment, bool, error) {
	s.mu.Lock()
	r, ok := s.data.Releases[releaseID]
	if !ok {
		s.mu.Unlock()
		return Deployment{}, false, ErrNotFound
	}
	if !slices.Contains(r.Phases, env) {
		s.mu.Unlock()
		return Deployment{}, false, fmt.Errorf("%w: %s not in %v", ErrUnknownEnv, env, r.Phases)
	}
	var live *Deployment
	for _, d := range s.data.Deployments {
		if d.Repo == r.Repo && d.Environment == env && d.Status.Active() && (live == nil || d.ID > live.ID) {
			live = d
		}
	}
	switch {
	case live == nil || live.ReleaseID != releaseID:
		s.mu.Unlock()
		return Deployment{}, false, ErrNotLive
	case live.Status != Succeeded:
		d := cloneDep(live)
		s.mu.Unlock()
		return d, false, nil
	}
	d := s.newDeploymentLocked(r, env, by)
	if err := s.saveLocked(); err != nil {
		s.mu.Unlock()
		return Deployment{}, false, err
	}
	dep := cloneDep(d)
	s.mu.Unlock()
	s.recordDeployment(dep, by)
	s.fire(dep)
	return dep, true, nil
}

// RollbackPlan is what a rollback would do: from the release live in an
// environment back to an earlier release that succeeded there.
type RollbackPlan struct {
	Repo        string     `json:"repo"`
	Environment string     `json:"environment"`
	From        Deployment `json:"from"` // live now
	To          Deployment `json:"to"`   // the earlier good deployment
}

// PlanRollback picks the release to roll repo's env back to: to, when given
// (it must have succeeded in env before), else the newest release other
// than the live one that succeeded in env. It changes nothing.
func (s *Service) PlanRollback(repo, env, to string) (RollbackPlan, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.planRollbackLocked(repo, env, to)
}

func (s *Service) planRollbackLocked(repo, env, to string) (RollbackPlan, error) {
	if _, ok := s.cfg.Environment(env); !ok {
		return RollbackPlan{}, fmt.Errorf("%w: %s", ErrUnknownEnv, env)
	}
	var good []*Deployment
	for _, d := range s.data.Deployments {
		if d.Repo != repo || d.Environment != env {
			continue
		}
		switch d.Status {
		case Succeeded:
			good = append(good, d)
		case AwaitingApproval, Queued, Running:
			return RollbackPlan{}, fmt.Errorf("%w: %s is %s", ErrInProgress, d.ID, d.Status)
		}
	}
	slices.SortFunc(good, func(a, b *Deployment) int { return strings.Compare(b.ID, a.ID) })
	if len(good) == 0 {
		return RollbackPlan{}, fmt.Errorf("%w: nothing has succeeded in %s for %s", ErrNoRollback, env, repo)
	}
	p := RollbackPlan{Repo: repo, Environment: env, From: cloneDep(good[0])}
	for _, d := range good[1:] {
		if d.ReleaseID != p.From.ReleaseID && (to == "" || d.ReleaseID == to) {
			p.To = cloneDep(d)
			return p, nil
		}
	}
	if to != "" {
		return RollbackPlan{}, fmt.Errorf("%w: %s has not succeeded in %s before", ErrNoRollback, to, env)
	}
	return RollbackPlan{}, fmt.Errorf("%w: only %s has succeeded in %s", ErrNoRollback, p.From.ReleaseID, env)
}

// Rollback deploys the planned earlier release into env again. It is a new
// deployment, so the environment's approvals apply as for any promotion,
// and the pipeline re-checks the policy and cost gates before applying.
func (s *Service) Rollback(repo, env, to, by string) (Deployment, RollbackPlan, error) {
	s.mu.Lock()
	p, err := s.planRollbackLocked(repo, env, to)
	if err != nil {
		s.mu.Unlock()
		return Deployment{}, p, err
	}
	d := s.newDeploymentLocked(s.data.Releases[p.To.ReleaseID], env, by)
	if err := s.saveLocked(); err != nil {
		s.mu.Unlock()
		return Deployment{}, p, err
	}
	dep := cloneDep(d)
	s.mu.Unlock()
	_ = s.record("deployment.rollback", by, map[string]string{"deployment": dep.ID, "environment": env, "repo": repo,
		"from": p.From.ReleaseID, "to": p.To.ReleaseID})
	s.recordDeployment(dep, by)
	s.fire(dep)
	return dep, p, nil
}

func (s *Service) requirementLocked(d *Deployment) approval.Requirement {
	r := s.data.Releases[d.ReleaseID]
	e, _ := s.cfg.Environment(d.Environment)
	req := approval.Requirement{ReleaseID: r.ID, Commit: r.Commit, ConfigDigest: r.ConfigDigest, Environment: d.Environment, Required: d.Required}
	if !e.AllowSelfApproval {
		for _, who := range []string{r.Pusher, d.RequestedBy} {
			if who != "" && !slices.Contains(req.Forbidden, who) {
				req.Forbidden = append(req.Forbidden, who)
			}
		}
	}
	return req
}

// Decide records approver's signed decision on a deployment awaiting
// approval. When enough distinct approvers have approved, it is queued; a
// single rejection rejects it. Deciding twice is idempotent (the first
// decision stands and no second signature is stored).
func (s *Service) Decide(depID, approver string, decision approval.Decision, comment string) (Deployment, error) {
	if approver == "" {
		return Deployment{}, errors.New("lifecycle: approver is required")
	}
	s.mu.Lock()
	d, ok := s.data.Deployments[depID]
	if !ok {
		s.mu.Unlock()
		return Deployment{}, ErrNotFound
	}
	if slices.Contains(d.Approvers, approver) || slices.Contains(d.Rejecters, approver) {
		dep := cloneDep(d)
		s.mu.Unlock()
		return dep, nil
	}
	if d.Status != AwaitingApproval {
		s.mu.Unlock()
		return Deployment{}, fmt.Errorf("%w (status %s)", ErrNotAwaiting, d.Status)
	}
	req := s.requirementLocked(d)
	if e, _ := s.cfg.Environment(d.Environment); !e.MayApprove(approver) {
		s.mu.Unlock()
		return Deployment{}, fmt.Errorf("%w: %s accepts approvals from %s", ErrNotApprover, d.Environment, strings.Join(e.Approvers, ", "))
	}
	if slices.Contains(req.Forbidden, approver) {
		s.mu.Unlock()
		return Deployment{}, ErrSelfApproval
	}
	env, err := approval.Sign(approval.Statement{ReleaseID: req.ReleaseID, Commit: req.Commit, ConfigDigest: req.ConfigDigest,
		Environment: req.Environment, Approver: approver, Decision: decision, Comment: comment, At: s.now()}, s.signer)
	if err != nil {
		s.mu.Unlock()
		return Deployment{}, err
	}
	d.Approvals = append(d.Approvals, env)
	res := approval.Evaluate(d.Approvals, s.keys, req)
	d.Approvers, d.Rejecters = res.Approvers, res.Rejecters
	switch {
	case res.Rejected:
		d.Status, d.Reason = Rejected, "rejected by "+strings.Join(res.Rejecters, ", ")
	case res.Approved:
		d.Status, d.Reason = Queued, ""
	}
	d.UpdatedAt = s.now().UTC()
	if err := s.saveLocked(); err != nil {
		s.mu.Unlock()
		return Deployment{}, err
	}
	dep := cloneDep(d)
	s.mu.Unlock()
	_ = s.record("approval."+string(decision), approver, map[string]string{"deployment": dep.ID, "release": dep.ReleaseID,
		"environment": dep.Environment, "status": string(dep.Status), "comment": comment, "envelopeSha256": envDigest(env)})
	s.fire(dep)
	return dep, nil
}

func envDigest(e dsse.Envelope) string {
	raw, _ := json.Marshal(e)
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// CheckApprovals re-verifies a deployment's stored envelopes. The engine
// calls it right before applying, so a tampered state file cannot deploy.
func (s *Service) CheckApprovals(depID string) (approval.Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.data.Deployments[depID]
	if !ok {
		return approval.Result{}, ErrNotFound
	}
	res := approval.Evaluate(d.Approvals, s.keys, s.requirementLocked(d))
	if !res.Approved {
		return res, fmt.Errorf("lifecycle: %s needs %d valid approvals, has %d %v", d.Environment, d.Required, len(res.Approvers), res.Invalid)
	}
	return res, nil
}

// Start marks a queued deployment as running under runID. Idempotent for
// the same run (a resumed run after restart).
func (s *Service) Start(depID, runID string) (Deployment, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.data.Deployments[depID]
	if !ok {
		return Deployment{}, ErrNotFound
	}
	if d.Status == Running && d.RunID == runID {
		return cloneDep(d), nil
	}
	if d.Status != Queued {
		return Deployment{}, fmt.Errorf("%w: start from %s", ErrBadTransition, d.Status)
	}
	d.Status, d.RunID, d.UpdatedAt = Running, runID, s.now().UTC()
	return cloneDep(d), s.saveLocked()
}

// Outcome is a finished deployment run.
type Outcome struct {
	Succeeded        bool
	BundleDigest     string
	ConfigRootHashes map[string]string // logical workspace -> config root hash
	Reason           string
}

// ExpectedConfig returns the release's pinned configuration (nil before its
// first successful deployment).
func (s *Service) ExpectedConfig(releaseID string) map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.data.Releases[releaseID]; ok {
		return cloneRel(r).ConfigRootHashes
	}
	return nil
}

// Finish records a deployment's outcome. The first success pins the
// release configuration; a later success with a different configuration is
// refused and recorded as failed. Finishing an already finished deployment
// is a no-op. When the next phase is AutoPromote it is requested.
func (s *Service) Finish(depID string, o Outcome) (Deployment, error) {
	s.mu.Lock()
	d, ok := s.data.Deployments[depID]
	if !ok {
		s.mu.Unlock()
		return Deployment{}, ErrNotFound
	}
	if d.Status == Succeeded || d.Status == Failed {
		dep := cloneDep(d)
		s.mu.Unlock()
		return dep, nil
	}
	if d.Status != Running && d.Status != Queued {
		s.mu.Unlock()
		return Deployment{}, fmt.Errorf("%w: finish from %s", ErrBadTransition, d.Status)
	}
	r := s.data.Releases[d.ReleaseID]
	var err error
	d.BundleDigest, d.UpdatedAt = o.BundleDigest, s.now().UTC()
	switch {
	case !o.Succeeded:
		d.Status, d.Reason = Failed, o.Reason
	case r.ConfigRootHashes == nil:
		r.ConfigRootHashes = o.ConfigRootHashes
		r.ConfigDigest = ConfigDigest(o.ConfigRootHashes)
		d.Status, d.Reason = Succeeded, ""
	case ConfigDigest(o.ConfigRootHashes) != r.ConfigDigest:
		d.Status, d.Reason = Failed, ErrConfigChanged.Error()
		err = ErrConfigChanged
	default:
		d.Status, d.Reason = Succeeded, ""
	}
	var next *Deployment
	if d.Status == Succeeded {
		if i := slices.Index(r.Phases, d.Environment); i >= 0 && i+1 < len(r.Phases) {
			ne := r.Phases[i+1]
			if e, _ := s.cfg.Environment(ne); e.AutoPromote {
				if _, active := s.activeLocked(r.ID, ne); !active {
					next = s.newDeploymentLocked(r, ne, "oprelease")
				}
			}
		}
	}
	if serr := s.saveLocked(); serr != nil {
		s.mu.Unlock()
		return Deployment{}, serr
	}
	dep := cloneDep(d)
	var nd Deployment
	if next != nil {
		nd = cloneDep(next)
	}
	cfg := r.ConfigDigest
	done := slices.Clone(s.onFinished)
	s.mu.Unlock()
	defer func() {
		for _, h := range done {
			h(dep)
		}
	}()
	_ = s.record("deployment."+string(dep.Status), "oprelease", map[string]string{"deployment": dep.ID, "release": dep.ReleaseID,
		"environment": dep.Environment, "run": dep.RunID, "bundle": dep.BundleDigest, "configDigest": cfg, "reason": dep.Reason})
	if next != nil {
		s.recordDeployment(nd, "oprelease")
		s.fire(nd)
	}
	return dep, err
}

// Release returns a release.
func (s *Service) Release(id string) (Release, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.data.Releases[id]
	if !ok {
		return Release{}, false
	}
	return cloneRel(r), true
}

// Deployment returns a deployment.
func (s *Service) Deployment(id string) (Deployment, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.data.Deployments[id]
	if !ok {
		return Deployment{}, false
	}
	return cloneDep(d), true
}

// Releases returns all releases, newest first.
func (s *Service) Releases() []Release {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Release, 0, len(s.data.Releases))
	for _, r := range s.data.Releases {
		out = append(out, cloneRel(r))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out
}

// Deployments returns deployments matching filter (nil = all), newest first.
func (s *Service) Deployments(filter func(Deployment) bool) []Deployment {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []Deployment{}
	for _, d := range s.data.Deployments {
		c := cloneDep(d)
		if filter == nil || filter(c) {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out
}

// InboxItem is a deployment the user can decide on.
type InboxItem struct {
	Deployment Deployment `json:"deployment"`
	Release    Release    `json:"release"`
	CanDecide  bool       `json:"canDecide"`
	Why        string     `json:"why,omitempty"` // why the user cannot decide
}

// Inbox lists deployments awaiting approval, with whether user may decide.
func (s *Service) Inbox(user string) []InboxItem {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []InboxItem{}
	for _, d := range s.data.Deployments {
		if d.Status != AwaitingApproval {
			continue
		}
		it := InboxItem{Deployment: cloneDep(d), Release: cloneRel(s.data.Releases[d.ReleaseID]), CanDecide: true}
		switch {
		case slices.Contains(s.requirementLocked(d).Forbidden, user):
			it.CanDecide, it.Why = false, "you pushed or requested this change"
		case slices.Contains(d.Approvers, user):
			it.CanDecide, it.Why = false, "you already approved"
		default:
			if e, _ := s.cfg.Environment(d.Environment); !e.MayApprove(user) {
				it.CanDecide, it.Why = false, "only "+strings.Join(e.Approvers, ", ")+" can approve "+d.Environment
			}
		}
		out = append(out, it)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Deployment.ID < out[j].Deployment.ID })
	return out
}

// NextStep is where a release goes next and what it is waiting for.
type NextStep struct {
	Environment string `json:"environment,omitempty"`
	// Waiting is one of: promotion (someone must promote it), approval,
	// deploying, failed (the last attempt failed or was rejected), done
	// (it reached the last environment).
	Waiting string `json:"waiting"`
	Detail  string `json:"detail"`
}

// Next reports a release's next step.
func (s *Service) Next(releaseID string) (NextStep, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.data.Releases[releaseID]
	if !ok {
		return NextStep{}, ErrNotFound
	}
	return s.nextLocked(r), nil
}

func (s *Service) nextLocked(r *Release) NextStep {
	latest := map[string]*Deployment{}
	for _, d := range s.data.Deployments {
		if d.ReleaseID == r.ID && (latest[d.Environment] == nil || d.ID > latest[d.Environment].ID) {
			latest[d.Environment] = d
		}
	}
	for i, env := range r.Phases {
		d := latest[env]
		switch {
		case d == nil && i == 0:
			return NextStep{Environment: env, Waiting: "deploying", Detail: "waiting to start in " + env}
		case d == nil:
			if e, _ := s.cfg.Environment(env); e.AutoPromote {
				return NextStep{Environment: env, Waiting: "deploying", Detail: "starting in " + env}
			}
			return NextStep{Environment: env, Waiting: "promotion", Detail: "succeeded in " + r.Phases[i-1] + "; waiting for someone to promote it to " + env}
		case d.Status == AwaitingApproval:
			return NextStep{Environment: env, Waiting: "approval", Detail: fmt.Sprintf("%d of %d approvals for %s", len(d.Approvers), d.Required, env)}
		case d.Status == Queued || d.Status == Running:
			return NextStep{Environment: env, Waiting: "deploying", Detail: "deploying to " + env}
		case d.Status == Failed || d.Status == Rejected:
			return NextStep{Environment: env, Waiting: "failed", Detail: env + " " + string(d.Status) + ": " + d.Reason}
		}
	}
	return NextStep{Waiting: "done", Detail: "live in " + r.Phases[len(r.Phases)-1]}
}

// Promotion is a release waiting for someone to promote it.
type Promotion struct {
	Release Release  `json:"release"`
	Next    NextStep `json:"next"`
}

// Promotions lists, per repository, the newest release that is waiting for
// a person to promote it.
func (s *Service) Promotions() []Promotion {
	s.mu.Lock()
	defer s.mu.Unlock()
	newest := map[string]*Release{}
	for _, r := range s.data.Releases {
		n := s.nextLocked(r)
		if n.Waiting != "promotion" || s.supersededLocked(r, n.Environment) {
			continue
		}
		if o := newest[r.Repo]; o == nil || r.ID > o.ID {
			newest[r.Repo] = r
		}
	}
	out := []Promotion{}
	for _, r := range newest {
		out = append(out, Promotion{Release: cloneRel(r), Next: s.nextLocked(r)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Release.ID < out[j].Release.ID })
	return out
}

// supersededLocked reports whether a newer release of the same repository
// is already in env (or on its way): promoting the older one would go back.
func (s *Service) supersededLocked(r *Release, env string) bool {
	for _, d := range s.data.Deployments {
		if d.Repo == r.Repo && d.Environment == env && d.ReleaseID > r.ID && d.Status.Active() {
			return true
		}
	}
	return false
}

// EnvState is what is live in one environment of a repo.
type EnvState struct {
	Environment string      `json:"environment"`
	Current     *Deployment `json:"current,omitempty"` // last succeeded
	Latest      *Deployment `json:"latest,omitempty"`  // most recent of any status
}

// RepoOverview is a repo's environments in lifecycle order.
type RepoOverview struct {
	Repo      string     `json:"repo"`
	Lifecycle string     `json:"lifecycle"`
	Envs      []EnvState `json:"environments"`
}

// Overview summarises every repo that has releases.
func (s *Service) Overview() []RepoOverview {
	s.mu.Lock()
	defer s.mu.Unlock()
	repos := map[string]*RepoOverview{}
	for _, r := range s.data.Releases {
		if _, ok := repos[r.Repo]; ok {
			continue
		}
		l := s.cfg.LifecycleFor(r.Repo)
		ro := &RepoOverview{Repo: r.Repo, Lifecycle: l.Name}
		for _, p := range l.Phases {
			ro.Envs = append(ro.Envs, EnvState{Environment: p})
		}
		repos[r.Repo] = ro
	}
	for _, d := range s.data.Deployments {
		ro := repos[d.Repo]
		for i := range ro.Envs {
			es := &ro.Envs[i]
			if es.Environment != d.Environment {
				continue
			}
			c := cloneDep(d)
			if es.Latest == nil || d.ID > es.Latest.ID {
				es.Latest = &c
			}
			if d.Status == Succeeded && (es.Current == nil || d.ID > es.Current.ID) {
				cc := c
				es.Current = &cc
			}
		}
	}
	out := make([]RepoOverview, 0, len(repos))
	for _, ro := range repos {
		out = append(out, *ro)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Repo < out[j].Repo })
	return out
}

// Audit returns the audit journal entries, oldest first.
func (s *Service) Audit() ([]journal.Entry, error) { return journal.ReadAll(s.audit.Path()) }

// VerifyAudit checks the audit hash chain.
func (s *Service) VerifyAudit() error { return journal.Verify(s.audit.Path()) }

// AuditPath is the audit journal file.
func (s *Service) AuditPath() string { return s.audit.Path() }
