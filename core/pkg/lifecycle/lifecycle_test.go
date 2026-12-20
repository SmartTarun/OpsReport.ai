package lifecycle

import (
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/approval"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
)

func open(t *testing.T, dir string, cfg Config) *Service {
	t.Helper()
	seed := make([]byte, ed25519.SeedSize) // deterministic key: reopen must verify old approvals
	s := dsse.NewEd25519Signer(ed25519.NewKeyFromSeed(seed))
	svc, err := Open(dir, cfg, s, dsse.NewKeyring(s.Verifier()))
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

var in = ReleaseInput{Repo: "o/app", CloneURL: "https://x/o/app.git", Branch: "main", Commit: strings.Repeat("a", 40), Pusher: "tarun"}

var cfgA = map[string]string{"o/app/dev/net": "sha256:1"}

func succeed(t *testing.T, s *Service, d Deployment, hashes map[string]string) Deployment {
	t.Helper()
	if _, err := s.Start(d.ID, "run-"+d.ID); err != nil {
		t.Fatal(err)
	}
	out, err := s.Finish(d.ID, Outcome{Succeeded: true, BundleDigest: "sha256:b-" + d.Environment, ConfigRootHashes: hashes})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestConfig_Validate(t *testing.T) {
	if err := Example().Validate(); err != nil {
		t.Fatal(err)
	}
	bad := []func(*Config){
		func(c *Config) { c.Environments[0].Name = "Dev Env" },
		func(c *Config) { c.Environments = append(c.Environments, c.Environments[0]) },
		func(c *Config) { c.Lifecycles[0].Phases = append(c.Lifecycles[0].Phases, "staging") },
		func(c *Config) { c.Lifecycles[0].Phases = []string{"dev", "dev"} },
		func(c *Config) { c.Default = "nope" },
		func(c *Config) { c.Environments[1].Approvals = -1 },
		func(c *Config) { c.Environments[1].Approvals, c.Environments[1].Approvers = 2, []string{"only-one"} },
		func(c *Config) { c.Repos = map[string]string{"o/app": "nope"} },
	}
	for i, mut := range bad {
		c := Example()
		mut(&c)
		if err := c.Validate(); !errors.Is(err, ErrInvalidConfig) {
			t.Errorf("case %d accepted: %v", i, err)
		}
	}
}

func TestLoadConfig_StrictAndValidated(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "lc.json")
	raw, _ := json.Marshal(Example())
	os.WriteFile(p, raw, 0o600)
	if _, err := LoadConfig(p); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(p, []byte(`{"environments":[],"lifecycles":[],"default":"x","bogus":1}`), 0o600)
	if _, err := LoadConfig(p); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("err = %v", err)
	}
}

func TestCreateRelease_QueuesFirstPhaseAndIsIdempotent(t *testing.T) {
	s := open(t, t.TempDir(), Example())
	var fired []Deployment
	s.OnQueued(func(d Deployment) { fired = append(fired, d) })
	r, d, created, err := s.CreateRelease(in)
	if err != nil || !created || d.Environment != "dev" || d.Status != Queued || r.Lifecycle != "standard" {
		t.Fatalf("%+v %+v %v %v", r, d, created, err)
	}
	r2, d2, created, err := s.CreateRelease(in)
	if err != nil || created || r2.ID != r.ID || d2.ID != d.ID {
		t.Fatalf("redelivered push created a second release: %+v %+v", r2, d2)
	}
	if len(fired) != 1 {
		t.Fatalf("queued hook fired %d times", len(fired))
	}
}

func TestPromote_EnforcesOrderAndApprovals(t *testing.T) {
	s := open(t, t.TempDir(), Example())
	r, dev, _, _ := s.CreateRelease(in)
	if _, _, err := s.Promote(r.ID, "prod", "tarun"); !errors.Is(err, ErrNotInOrder) {
		t.Fatalf("skipped qa: %v", err)
	}
	if _, _, err := s.Promote(r.ID, "staging", "tarun"); !errors.Is(err, ErrUnknownEnv) {
		t.Fatalf("err = %v", err)
	}
	succeed(t, s, dev, cfgA)
	rel, _ := s.Release(r.ID)
	if rel.ConfigDigest == "" {
		t.Fatal("first success did not pin the configuration")
	}

	// qa is AutoPromote: Finish(dev) already requested it, awaiting 1 approval.
	qa, created, err := s.Promote(r.ID, "qa", "tarun")
	if err != nil || created || qa.Status != AwaitingApproval || qa.Required != 1 || qa.RequestedBy != "oprelease" {
		t.Fatalf("%+v %v %v", qa, created, err)
	}
	if _, err := s.Decide(qa.ID, "tarun", approval.Approve, ""); !errors.Is(err, ErrSelfApproval) {
		t.Fatalf("pusher approved own change: %v", err)
	}
	var fired []Deployment
	s.OnQueued(func(d Deployment) { fired = append(fired, d) })
	qa, err = s.Decide(qa.ID, "alice", approval.Approve, "looks good")
	if err != nil || qa.Status != Queued || len(qa.Approvals) != 1 || len(fired) != 1 {
		t.Fatalf("%+v %v fired=%d", qa, err, len(fired))
	}
	if _, err := s.CheckApprovals(qa.ID); err != nil {
		t.Fatal(err)
	}
	succeed(t, s, qa, cfgA)

	prod, created, err := s.Promote(r.ID, "prod", "bob")
	if err != nil || !created || prod.Status != AwaitingApproval || prod.Required != 2 {
		t.Fatalf("%+v %v", prod, err)
	}
	if _, err := s.Decide(prod.ID, "bob", approval.Approve, ""); !errors.Is(err, ErrSelfApproval) {
		t.Fatalf("requester approved own promotion: %v", err)
	}
	prod, _ = s.Decide(prod.ID, "alice", approval.Approve, "")
	again, _ := s.Decide(prod.ID, "alice", approval.Approve, "")
	if prod.Status != AwaitingApproval || len(again.Approvals) != 1 {
		t.Fatalf("one approver met a two-person rule: %+v", again)
	}
	prod, _ = s.Decide(prod.ID, "carol", approval.Approve, "")
	if prod.Status != Queued {
		t.Fatalf("%+v", prod)
	}
}

func TestDecide_RejectionStopsAndRetryIsAllowed(t *testing.T) {
	s := open(t, t.TempDir(), Example())
	r, dev, _, _ := s.CreateRelease(in)
	succeed(t, s, dev, cfgA)
	qa, _, _ := s.Promote(r.ID, "qa", "x")
	qa, err := s.Decide(qa.ID, "alice", approval.Reject, "tests red")
	if err != nil || qa.Status != Rejected {
		t.Fatalf("%+v %v", qa, err)
	}
	if _, err := s.Decide(qa.ID, "bob", approval.Approve, ""); !errors.Is(err, ErrNotAwaiting) {
		t.Fatalf("approved a rejected deployment: %v", err)
	}
	retry, created, err := s.Promote(r.ID, "qa", "bob")
	if err != nil || !created || retry.ID == qa.ID || retry.Status != AwaitingApproval {
		t.Fatalf("%+v %v %v", retry, created, err)
	}
}

func TestFinish_RefusesDifferentConfigurationDownstream(t *testing.T) {
	cfg := Example()
	cfg.Environments[1].Approvals = 0
	s := open(t, t.TempDir(), cfg)
	_, dev, _, _ := s.CreateRelease(in)
	succeed(t, s, dev, cfgA)
	qa := s.Deployments(func(d Deployment) bool { return d.Environment == "qa" })[0]
	if qa.Status != Queued {
		t.Fatalf("auto-promote with 0 approvals should queue: %+v", qa)
	}
	s.Start(qa.ID, "r2")
	got, err := s.Finish(qa.ID, Outcome{Succeeded: true, ConfigRootHashes: map[string]string{"o/app/dev/net": "sha256:CHANGED"}})
	if !errors.Is(err, ErrConfigChanged) || got.Status != Failed {
		t.Fatalf("%+v %v", got, err)
	}
	// Finish is idempotent once terminal.
	if again, err := s.Finish(qa.ID, Outcome{Succeeded: true, ConfigRootHashes: cfgA}); err != nil || again.Status != Failed {
		t.Fatalf("%+v %v", again, err)
	}
}

func TestFailedDeploymentDoesNotUnlockNextPhase(t *testing.T) {
	s := open(t, t.TempDir(), Example())
	r, dev, _, _ := s.CreateRelease(in)
	s.Start(dev.ID, "r1")
	s.Finish(dev.ID, Outcome{Succeeded: false, Reason: "apply failed"})
	if _, _, err := s.Promote(r.ID, "qa", "x"); !errors.Is(err, ErrNotInOrder) {
		t.Fatalf("promoted a failed release: %v", err)
	}
}

func TestPersistence_ReopenVerifiesApprovalsAndAudit(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, Example())
	r, dev, _, _ := s.CreateRelease(in)
	succeed(t, s, dev, cfgA)
	qa, _, _ := s.Promote(r.ID, "qa", "x")
	s.Decide(qa.ID, "alice", approval.Approve, "")

	s2 := open(t, dir, Example())
	if _, err := s2.CheckApprovals(qa.ID); err != nil {
		t.Fatalf("approvals did not survive restart: %v", err)
	}
	if err := s2.VerifyAudit(); err != nil {
		t.Fatal(err)
	}
	entries, _ := s2.Audit()
	kinds := []string{}
	for _, e := range entries {
		kinds = append(kinds, string(e.Kind))
	}
	want := "release.created deployment.requested deployment.succeeded deployment.requested approval.approve"
	if strings.Join(kinds, " ") != want {
		t.Fatalf("audit = %v", kinds)
	}
}

func TestTamperedStateCannotDeploy(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir, Example())
	r, dev, _, _ := s.CreateRelease(in)
	succeed(t, s, dev, cfgA)
	qa, _, _ := s.Promote(r.ID, "qa", "x")
	s.Decide(qa.ID, "alice", approval.Approve, "")

	// Someone edits the state file to retarget the approval at prod.
	p := filepath.Join(dir, "lifecycle.json")
	raw, _ := os.ReadFile(p)
	var d data
	json.Unmarshal(raw, &d)
	d.Deployments[qa.ID].Environment = "prod"
	d.Deployments[qa.ID].Required = 2
	d.Deployments[qa.ID].Approvals = append(d.Deployments[qa.ID].Approvals, d.Deployments[qa.ID].Approvals[0])
	raw, _ = json.Marshal(d)
	os.WriteFile(p, raw, 0o600)
	s2 := open(t, dir, Example())
	if _, err := s2.CheckApprovals(qa.ID); err == nil {
		t.Fatal("retargeted approval passed verification")
	}

	// And an edited audit journal is detected.
	ap := filepath.Join(dir, "audit.jsonl")
	a, _ := os.ReadFile(ap)
	os.WriteFile(ap, []byte(strings.Replace(string(a), `"alice"`, `"mallory"`, 1)), 0o600)
	if err := s2.VerifyAudit(); err == nil {
		t.Fatal("tampered audit journal verified")
	}
}

func TestInbox(t *testing.T) {
	s := open(t, t.TempDir(), Example())
	_, dev, _, _ := s.CreateRelease(in)
	succeed(t, s, dev, cfgA)
	items := s.Inbox("tarun")
	if len(items) != 1 || items[0].CanDecide {
		t.Fatalf("pusher can decide own change: %+v", items)
	}
	if items := s.Inbox("alice"); len(items) != 1 || !items[0].CanDecide {
		t.Fatalf("%+v", items)
	}
	ov := s.Overview()
	if len(ov) != 1 || ov[0].Envs[0].Current == nil || ov[0].Envs[1].Latest.Status != AwaitingApproval || ov[0].Envs[2].Latest != nil {
		t.Fatalf("%+v", ov)
	}
}

func TestConcurrentDecisions(t *testing.T) {
	cfg := Example()
	cfg.Environments[1].Approvals = 3
	s := open(t, t.TempDir(), cfg)
	r, dev, _, _ := s.CreateRelease(in)
	succeed(t, s, dev, cfgA)
	qa, _, _ := s.Promote(r.ID, "qa", "x")
	queued := 0
	var mu sync.Mutex
	s.OnQueued(func(Deployment) { mu.Lock(); queued++; mu.Unlock() })
	var wg sync.WaitGroup
	for _, u := range []string{"a", "b", "c", "d", "e", "a", "b"} {
		wg.Add(1)
		go func(u string) { defer wg.Done(); s.Decide(qa.ID, u, approval.Approve, "") }(u)
	}
	wg.Wait()
	got, _ := s.Deployment(qa.ID)
	if got.Status != Queued || queued != 1 || len(got.Approvers) < 3 {
		t.Fatalf("%+v queued=%d", got, queued)
	}
}

func TestExampleFileIsValid(t *testing.T) {
	if _, err := LoadConfig("../../../examples/lifecycle/lifecycle.json"); err != nil {
		t.Fatal(err)
	}
}

// An environment with named approvers accepts decisions only from them;
// everyone else sees the deployment read-only in their inbox.
func TestDecide_OnlyNamedApprovers(t *testing.T) {
	cfg := Example()
	cfg.Environments[1].Approvers = []string{"qa-lead", "release-manager"}
	s := open(t, t.TempDir(), cfg)
	r, dev, _, _ := s.CreateRelease(in)
	succeed(t, s, dev, cfgA)
	qa, _, _ := s.Promote(r.ID, "qa", "x")
	if _, err := s.Decide(qa.ID, "acme-sponsor", approval.Approve, ""); !errors.Is(err, ErrNotApprover) {
		t.Fatalf("outsider approved: %v", err)
	}
	for _, it := range s.Inbox("acme-sponsor") {
		if it.Deployment.ID == qa.ID && (it.CanDecide || it.Why == "") {
			t.Fatalf("outsider offered a decision: %+v", it)
		}
	}
	for _, it := range s.Inbox("qa-lead") {
		if it.Deployment.ID == qa.ID && !it.CanDecide {
			t.Fatalf("named approver not offered a decision: %+v", it)
		}
	}
	if qa, err := s.Decide(qa.ID, "qa-lead", approval.Approve, ""); err != nil || qa.Status != Queued {
		t.Fatalf("%+v %v", qa, err)
	}
	bad := Example()
	bad.Environments[2].Approvers = []string{"bad name"}
	if err := bad.Validate(); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("bad approver accepted: %v", err)
	}
}

// Releases count 1, 2, 3 on their own; deployments do not use up numbers.
func TestIDs_CountPerKind(t *testing.T) {
	s := open(t, t.TempDir(), Example())
	r1, d1, _, err := s.CreateRelease(in)
	if err != nil {
		t.Fatal(err)
	}
	in2 := in
	in2.Commit = strings.Repeat("b", 40)
	r2, _, _, err := s.CreateRelease(in2)
	if err != nil {
		t.Fatal(err)
	}
	if r1.ID != "rel-000001" || r2.ID != "rel-000002" || d1.ID != "dep-000001" {
		t.Fatalf("ids %s %s %s", r1.ID, r2.ID, d1.ID)
	}
}

func TestRollback(t *testing.T) {
	s := open(t, t.TempDir(), Example())
	if _, err := s.PlanRollback("o/app", "dev", ""); !errors.Is(err, ErrNoRollback) {
		t.Fatalf("empty: %v", err)
	}
	if _, err := s.PlanRollback("o/app", "nope", ""); !errors.Is(err, ErrUnknownEnv) {
		t.Fatalf("unknown env: %v", err)
	}
	r1, d1, _, _ := s.CreateRelease(in)
	if _, err := s.PlanRollback("o/app", "dev", ""); !errors.Is(err, ErrInProgress) {
		t.Fatalf("while queued: %v", err)
	}
	succeed(t, s, d1, cfgA)
	if _, err := s.PlanRollback("o/app", "dev", ""); !errors.Is(err, ErrNoRollback) {
		t.Fatalf("one release: %v", err)
	}
	in2 := in
	in2.Commit = strings.Repeat("b", 40)
	r2, d2, _, _ := s.CreateRelease(in2)
	succeed(t, s, d2, cfgA)

	p, err := s.PlanRollback("o/app", "dev", "")
	if err != nil || p.From.ReleaseID != r2.ID || p.To.ReleaseID != r1.ID {
		t.Fatalf("plan %+v %v", p, err)
	}
	if _, err := s.PlanRollback("o/app", "dev", "rel-999999"); !errors.Is(err, ErrNoRollback) {
		t.Fatalf("unknown target: %v", err)
	}
	var fired []Deployment
	s.OnQueued(func(d Deployment) { fired = append(fired, d) })
	d, p, err := s.Rollback("o/app", "dev", r1.ID, "maya")
	if err != nil || d.ReleaseID != r1.ID || d.Commit != in.Commit || d.Status != Queued || len(fired) != 1 || p.From.ID != d2.ID {
		t.Fatalf("rollback %+v %+v %v fired=%d", d, p, err, len(fired))
	}
	// A second rollback waits for the first to finish.
	if _, _, err := s.Rollback("o/app", "dev", "", "maya"); !errors.Is(err, ErrInProgress) {
		t.Fatalf("second rollback: %v", err)
	}
	succeed(t, s, d, cfgA)
	if p, _ := s.PlanRollback("o/app", "dev", ""); p.From.ID != d.ID || p.To.ReleaseID != r2.ID {
		t.Fatalf("after rollback the live one is the rollback: %+v", p)
	}
}

// An environment that drifted (resources deleted, account reset) gets the
// live release again through the same gates.
func TestRedeployRunsTheLiveReleaseAgain(t *testing.T) {
	s := open(t, t.TempDir(), Example())
	r, dev, _, _ := s.CreateRelease(in)
	if _, _, err := s.Redeploy(r.ID, "qa", "tarun"); !errors.Is(err, ErrNotLive) {
		t.Fatalf("redeploy where it never ran: %v", err)
	}
	succeed(t, s, dev, cfgA)
	again, created, err := s.Redeploy(r.ID, "dev", "tarun")
	if err != nil || !created || again.ID == dev.ID || again.Status == Succeeded {
		t.Fatalf("%+v %v %v", again, created, err)
	}
	same, created, _ := s.Redeploy(r.ID, "dev", "tarun")
	if created || same.ID != again.ID {
		t.Fatalf("not idempotent: %s vs %s", same.ID, again.ID)
	}
	if _, _, err := s.Redeploy(r.ID, "staging", "tarun"); !errors.Is(err, ErrUnknownEnv) {
		t.Fatalf("%v", err)
	}
}
