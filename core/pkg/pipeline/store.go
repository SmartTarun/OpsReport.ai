package pipeline

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/cost"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/monitor"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/preflight"
)

// Status is a run's lifecycle state.
type Status string

const (
	StatusQueued         Status = "queued"
	StatusRunning        Status = "running"
	StatusSucceeded      Status = "succeeded"         // applied and verified healthy; now known-good
	StatusBlocked        Status = "blocked"           // policy denied or preflight not ready; nothing applied
	StatusFailed         Status = "failed"            // error; see Reason
	StatusRolledBack     Status = "rolled_back"       // apply or verification failed; known-good restored and healthy
	StatusRollbackFailed Status = "rollback_failed"   // needs a human
	StatusIgnored        Status = "ignored"           // not a release branch, branch deletion, ...
	StatusAwaiting       Status = "awaiting_approval" // lifecycle deployment waits for signed approvals (no run yet)
)

// Terminal reports whether s is final.
func (s Status) Terminal() bool { return s != StatusQueued && s != StatusRunning }

// Step is one timestamped entry of a run's timeline (shown on the canvas).
type Step struct {
	Name   string    `json:"name"`
	Status string    `json:"status"` // ok | fail | skip | info
	At     time.Time `json:"at"`
	Detail string    `json:"detail,omitempty"`
}

// PolicySummary is the signed policy verdict, flattened for the UI.
type PolicySummary struct {
	ID         string   `json:"id"`
	Category   string   `json:"category"`
	Decision   string   `json:"decision"`
	Violations []string `json:"violations"`
}

// ApplySummary is one workspace's apply outcome.
type ApplySummary struct {
	Workspace  string   `json:"workspace"`
	Status     string   `json:"status"`
	LeaseToken uint64   `json:"leaseToken,omitempty"`
	Recovered  []string `json:"recoveredLocks,omitempty"`
	Error      string   `json:"error,omitempty"`
}

// RollbackSummary describes an autonomous rollback.
type RollbackSummary struct {
	ToCommit     string                `json:"toCommit"`
	BundleDigest string                `json:"bundleDigest,omitempty"`
	Trigger      string                `json:"trigger"` // apply_failed | verification_failed
	Applies      []ApplySummary        `json:"applies,omitempty"`
	Verification *monitor.Verification `json:"verification,omitempty"`
	Error        string                `json:"error,omitempty"`
}

// Run is one push-triggered release attempt.
type Run struct {
	ID           string                `json:"id"`
	DeliveryID   string                `json:"deliveryId"`
	Repo         string                `json:"repo"`
	CloneURL     string                `json:"cloneUrl"`
	Branch       string                `json:"branch"`
	Commit       string                `json:"commit"`
	Pusher       string                `json:"pusher"`
	Installation int64                 `json:"installationId,omitempty"`
	Source       string                `json:"source,omitempty"`       // "" (GitHub) | hosted
	Environment  string                `json:"environment,omitempty"`  // lifecycle environment; "" without lifecycles
	ReleaseID    string                `json:"releaseId,omitempty"`    // lifecycle release
	DeploymentID string                `json:"deploymentId,omitempty"` // lifecycle deployment this run executes
	Status       Status                `json:"status"`
	Reason       string                `json:"reason,omitempty"`
	CreatedAt    time.Time             `json:"createdAt"`
	UpdatedAt    time.Time             `json:"updatedAt"`
	BundleDigest string                `json:"bundleDigest,omitempty"`
	ConfigRoots  map[string]string     `json:"configRootHashes,omitempty"` // logical workspace -> config root hash
	Policies     []PolicySummary       `json:"policies,omitempty"`
	Pipeline     string                `json:"pipeline,omitempty"` // .oprelease.yml, or "" for oprelease.json
	Kind         string                `json:"kind,omitempty"`     // infra | app (pipeline kind)
	Package      *PackageSummary       `json:"package,omitempty"`  // application pipelines: the build output
	Locks        []LockEvent           `json:"locks,omitempty"`    // state and deploy lock events, in order
	Cost         *cost.Report          `json:"cost,omitempty"`
	Preflight    *preflight.Report     `json:"preflight,omitempty"`
	Applies      []ApplySummary        `json:"applies,omitempty"`
	Verification *monitor.Verification `json:"verification,omitempty"`
	Rollback     *RollbackSummary      `json:"rollback,omitempty"`
	Steps        []Step                `json:"steps"`
}

// KnownGood is the last release of a repo that applied and verified healthy.
type KnownGood struct {
	Repo            string            `json:"repo"`
	Environment     string            `json:"environment,omitempty"`
	Source          string            `json:"source,omitempty"`
	CloneURL        string            `json:"cloneUrl"`
	Commit          string            `json:"commit"`
	BundleDigest    string            `json:"bundleDigest"`
	ConfigRootHashs map[string]string `json:"configRootHashes"` // workspace -> hash
	RunID           string            `json:"runId"`
	VerifiedAt      time.Time         `json:"verifiedAt"`
}

// Store persists runs, processed webhook deliveries and known-good releases
// in one JSON file, rewritten atomically on every change.
type Store struct {
	path string
	mu   sync.Mutex
	data storeData
}

type storeData struct {
	Runs       map[string]*Run       `json:"runs"`
	Deliveries map[string]string     `json:"deliveries"` // delivery id -> run id
	KnownGood  map[string]*KnownGood `json:"knownGood"`  // repo -> release
	Seq        int64                 `json:"seq"`
}

// OpenStore loads (or creates) the store at path.
func OpenStore(path string) (*Store, error) {
	s := &Store{path: path, data: storeData{Runs: map[string]*Run{}, Deliveries: map[string]string{}, KnownGood: map[string]*KnownGood{}}}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, os.MkdirAll(filepath.Dir(path), 0o755)
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &s.data); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Store) saveLocked() error {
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

func clone(r *Run) Run {
	raw, _ := json.Marshal(r)
	var c Run
	_ = json.Unmarshal(raw, &c)
	return c
}

// Update applies fn to run id under the lock and persists.
func (s *Store) Update(id string, fn func(*Run)) (Run, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.data.Runs[id]
	if !ok {
		return Run{}, errors.New("pipeline: unknown run " + id)
	}
	fn(r)
	r.UpdatedAt = time.Now().UTC()
	return clone(r), s.saveLocked()
}

// Get returns a copy of run id.
func (s *Store) Get(id string) (Run, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.data.Runs[id]
	if !ok {
		return Run{}, false
	}
	return clone(r), true
}

// List returns runs, newest first.
func (s *Store) List() []Run {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Run, 0, len(s.data.Runs))
	for _, r := range s.data.Runs {
		out = append(out, clone(r))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out
}

// kgKey is the known-good slot of a repo in an environment.
func kgKey(repo, env string) string {
	if env == "" {
		return repo
	}
	return repo + "@" + env
}

// KnownGood returns the repo's known-good release in env ("" = no lifecycle).
func (s *Store) KnownGood(repo, env string) (KnownGood, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k, ok := s.data.KnownGood[kgKey(repo, env)]
	if !ok {
		return KnownGood{}, false
	}
	return *k, true
}

// SetKnownGood records a verified release.
func (s *Store) SetKnownGood(k KnownGood) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data.KnownGood[kgKey(k.Repo, k.Environment)] = &k
	return s.saveLocked()
}

// AllKnownGood returns every repo's known-good release.
func (s *Store) AllKnownGood() []KnownGood {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]KnownGood, 0, len(s.data.KnownGood))
	for _, k := range s.data.KnownGood {
		out = append(out, *k)
	}
	sort.Slice(out, func(i, j int) bool {
		return kgKey(out[i].Repo, out[i].Environment) < kgKey(out[j].Repo, out[j].Environment)
	})
	return out
}

// create registers a run for a delivery; a delivery seen before returns the
// existing run and created=false (GitHub redelivers on timeouts).
func (s *Store) create(r Run) (Run, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id, ok := s.data.Deliveries[r.DeliveryID]; ok && r.DeliveryID != "" {
		return clone(s.data.Runs[id]), false, nil
	}
	s.data.Seq++
	r.ID = time.Now().UTC().Format("20060102T150405Z") + "-" + leftPad(s.data.Seq)
	r.CreatedAt = time.Now().UTC()
	r.UpdatedAt = r.CreatedAt
	if r.Steps == nil {
		r.Steps = []Step{}
	}
	s.data.Runs[r.ID] = &r
	if r.DeliveryID != "" {
		s.data.Deliveries[r.DeliveryID] = r.ID
	}
	return clone(&r), true, s.saveLocked()
}

// byDelivery returns the run created for a delivery id.
func (s *Store) byDelivery(d string) (Run, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id, ok := s.data.Deliveries[d]; ok {
		return clone(s.data.Runs[id]), true
	}
	return Run{}, false
}

// unfinished returns runs that were queued or running when the process died.
func (s *Store) unfinished() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var ids []string
	for id, r := range s.data.Runs {
		if !r.Status.Terminal() {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

func leftPad(n int64) string { return fmt.Sprintf("%06d", n) }
