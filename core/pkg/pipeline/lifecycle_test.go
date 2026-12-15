package pipeline

import (
	"crypto/ed25519"
	"path/filepath"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/approval"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/bundle"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/bundlebuild"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/lifecycle"
)

func lifecycleSvc(t *testing.T, dir string, cfg lifecycle.Config) *lifecycle.Service {
	t.Helper()
	s := dsse.NewEd25519Signer(ed25519.NewKeyFromSeed(make([]byte, 32)))
	svc, err := lifecycle.Open(dir, cfg, s, dsse.NewKeyring(s.Verifier()))
	if err != nil {
		t.Fatal(err)
	}
	return svc
}

func TestLifecycle_PushCreatesReleaseAndDevRun(t *testing.T) {
	lc := lifecycleSvc(t, t.TempDir(), lifecycle.Example())
	e := newEngine(t, Config{Lifecycle: lc})
	r, created, err := e.Submit("d-1", push("main", sha1))
	if err != nil || !created || r.Status != StatusQueued || r.Environment != "dev" || r.ReleaseID == "" || r.DeploymentID == "" {
		t.Fatalf("%+v %v %v", r, created, err)
	}
	again, created, _ := e.Submit("d-2", push("main", sha1)) // same commit, new delivery
	if created || again.ID != r.ID {
		t.Fatalf("same commit released twice: %+v", again)
	}
	if len(e.queue) != 1 {
		t.Fatalf("queued %d", len(e.queue))
	}
	if r, _, _ := e.Submit("d-3", push("feature", sha1)); r.Status != StatusIgnored {
		t.Fatalf("non-release branch: %+v", r)
	}
}

func TestLifecycle_FirstPhaseWithApprovalWaitsThenRuns(t *testing.T) {
	cfg := lifecycle.Example()
	cfg.Environments[0].Approvals = 1
	lc := lifecycleSvc(t, t.TempDir(), cfg)
	e := newEngine(t, Config{Lifecycle: lc})
	r, _, err := e.Submit("d-1", push("main", sha1))
	if err != nil || r.Status != StatusAwaiting || r.ID != "" || len(e.queue) != 0 {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := lc.Decide(r.DeploymentID, "alice", approval.Approve, ""); err != nil {
		t.Fatal(err)
	}
	if len(e.queue) != 1 {
		t.Fatal("approval did not start a run")
	}
	runs := e.Store().List()
	if len(runs) != 1 || runs[0].DeploymentID != r.DeploymentID || runs[0].Pusher != "tarun" || runs[0].Environment != "dev" {
		t.Fatalf("%+v", runs)
	}
}

func TestLifecycle_RestartEnqueuesOrphanedQueuedDeployment(t *testing.T) {
	dir := t.TempDir()
	lc := lifecycleSvc(t, dir, lifecycle.Example())
	// A deployment queued while no engine was listening (crash window).
	_, dep, _, _ := lc.CreateRelease(lifecycle.ReleaseInput{Repo: "o/app", CloneURL: "x", Commit: sha1, Pusher: "tarun"})
	lc2 := lifecycleSvc(t, dir, lifecycle.Example())
	e := newEngine(t, Config{Lifecycle: lc2})
	for _, d := range lc2.Deployments(func(d lifecycle.Deployment) bool { return d.Status == lifecycle.Queued }) {
		e.enqueueDeployment(d)
		e.enqueueDeployment(d) // idempotent
	}
	if len(e.queue) != 1 {
		t.Fatalf("queued %d runs for one deployment", len(e.queue))
	}
	if r := e.Store().List()[0]; r.DeploymentID != dep.ID {
		t.Fatalf("%+v", r)
	}
}

func TestHostedPush_NoTokenNoStatusesNamespaced(t *testing.T) {
	e := newEngine(t, Config{})
	ev := push("main", sha1)
	ev.Repo.FullName, ev.Repo.CloneURL = "hosted:acme/infra", "/data/repos/acme/infra.git"
	r, _, err := e.SubmitHosted("h-1", ev)
	if err != nil || r.Source != SourceHosted || r.Status != StatusQueued {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestNamespaceAndLogicalConfigRoots(t *testing.T) {
	so := source{Repo: "o/app", Environment: "prod"}
	if so.namespace() != "o/app/prod" || (source{Repo: "o/app"}).namespace() != "o/app" {
		t.Fatal(so.namespace())
	}
	p := &prepared{ns: "o/app/prod", Result: bundlebuild.Result{Bundle: bundle.SealedBundle{Manifest: bundle.Manifest{
		StateBindings: []bundle.StateBinding{{Workspace: "o/app/prod/net", ConfigRootHash: "sha256:1"}}}}}}
	if got := p.logicalConfigRoots(); got["net"] != "sha256:1" || len(got) != 1 {
		t.Fatalf("%v", got)
	}
}

func TestKnownGood_PerEnvironment(t *testing.T) {
	s, _ := OpenStore(filepath.Join(t.TempDir(), "s.json"))
	s.SetKnownGood(KnownGood{Repo: "o/app", Environment: "dev", Commit: "d"})
	s.SetKnownGood(KnownGood{Repo: "o/app", Environment: "prod", Commit: "p"})
	if kg, _ := s.KnownGood("o/app", "prod"); kg.Commit != "p" {
		t.Fatal("prod known-good overwritten by dev")
	}
	if _, ok := s.KnownGood("o/app", ""); ok {
		t.Fatal("environment known-good leaked into the no-lifecycle slot")
	}
}
