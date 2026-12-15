package graphsync

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/approval"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/gitserver"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/graph"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/lifecycle"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/pipeline"
)

func TestSyncBuildsConnectedGraphIdempotently(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	_, priv, _ := ed25519.GenerateKey(nil)
	signer := dsse.NewEd25519Signer(priv)
	keys := dsse.NewKeyring(signer.Verifier())

	repos := &gitserver.Server{Root: filepath.Join(dir, "repos")}
	if _, err := repos.Create(ctx, "tarun", "app", "main"); err != nil {
		t.Fatal(err)
	}
	sha, err := repos.Commit(ctx, gitserver.CommitRequest{Owner: "tarun", Name: "app", Branch: "main", Author: "tarun",
		Message: "add network", Writes: map[string]string{"main.tf": "# net\n"}})
	if err != nil {
		t.Fatal(err)
	}

	lc, err := lifecycle.Open(filepath.Join(dir, "lc"), lifecycle.Example(), signer, keys)
	if err != nil {
		t.Fatal(err)
	}
	rel, dev, _, err := lc.CreateRelease(lifecycle.ReleaseInput{Repo: "hosted:tarun/app", Source: "hosted", Branch: "main", Commit: sha, Pusher: "tarun"})
	if err != nil {
		t.Fatal(err)
	}
	lc.Start(dev.ID, "run-1")
	if _, err := lc.Finish(dev.ID, lifecycle.Outcome{Succeeded: true, BundleDigest: "sha256:bun", ConfigRootHashes: map[string]string{"net": "sha256:1"}}); err != nil {
		t.Fatal(err)
	}
	qa := lc.Deployments(func(d lifecycle.Deployment) bool { return d.Environment == "qa" })[0]
	if _, err := lc.Decide(qa.ID, "alice", approval.Approve, "looks good"); err != nil {
		t.Fatal(err)
	}

	// A pipeline run for dev, as the engine would have stored it.
	runs := map[string]any{"runs": map[string]any{"run-1": pipeline.Run{ID: "run-1", Repo: "hosted:tarun/app", Commit: sha, Environment: "dev",
		ReleaseID: rel.ID, DeploymentID: dev.ID, Status: pipeline.StatusSucceeded, BundleDigest: "sha256:bun",
		ConfigRoots: map[string]string{"net": "sha256:1"}, Applies: []pipeline.ApplySummary{{Workspace: "hosted:tarun/app/dev/net", Status: "applied"}},
		CreatedAt: time.Now(), UpdatedAt: time.Now()}}}
	raw, _ := json.Marshal(runs)
	os.WriteFile(filepath.Join(dir, "runs.json"), raw, 0o600)
	store, err := pipeline.OpenStore(filepath.Join(dir, "runs.json"))
	if err != nil {
		t.Fatal(err)
	}

	g, err := graph.Open(filepath.Join(dir, "graph.db"), graph.ReleaseSchema())
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	s := &Syncer{G: g, Src: Sources{Lifecycle: lc, Runs: store, Repos: repos, Keys: keys}}
	st, err := s.Sync(ctx)
	if err != nil || st.Applied == 0 {
		t.Fatalf("sync %+v %v", st, err)
	}
	again, err := s.Sync(ctx)
	if err != nil || again.Applied != 0 {
		t.Fatalf("second sync wrote %d events (%v)", again.Applied, err)
	}

	// From the qa deployment we reach its signed approval, the release, the
	// commit, the repo and (two hops on) the bundle and workspace via dev.
	sub, err := g.Lineage(ctx, graph.Ref{Type: "release", ID: rel.ID}, 3, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"deployment:" + qa.ID: false, "commit:" + sha: false, "repository:hosted:tarun/app": false,
		"run:run-1": false, "bundle:sha256:bun": false, "environment:qa": false, "person:tarun": false}
	var approvalOK bool
	for _, o := range sub.Objects {
		want[o.Type+":"+o.ID] = true
		if o.Type == "approval" {
			approvalOK = o.Props["valid"] == true && o.Props["approver"] == "alice"
		}
	}
	for k, ok := range want {
		if !ok {
			t.Errorf("lineage missing %s", k)
		}
	}
	if !approvalOK {
		t.Error("signed approval not indexed as valid")
	}
	b, _ := g.Get(ctx, graph.Ref{Type: "bundle", ID: "sha256:bun"})
	links, _ := g.Links(ctx, b.Ref)
	var binds bool
	for _, l := range links {
		binds = binds || (l.Rel == "binds" && l.To.ID == "hosted:tarun/app/dev/net")
	}
	if !binds {
		t.Errorf("bundle does not bind its workspace: %+v", links)
	}

	// A state change becomes a new event in the object's history.
	lc.Start(qa.ID, "run-2")
	if _, err := lc.Finish(qa.ID, lifecycle.Outcome{Succeeded: false, Reason: "verify failed"}); err != nil {
		t.Fatal(err)
	}
	if st, _ := s.Sync(ctx); st.Applied == 0 {
		t.Fatal("failure not indexed")
	}
	h, _ := g.History(ctx, graph.Ref{Type: "deployment", ID: qa.ID})
	if len(h) < 2 || h[len(h)-1].Kind != "deployment.failed" {
		t.Fatalf("history kinds %+v", h)
	}
	if _, err := g.Verify(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestForgedApprovalIndexedAsInvalid(t *testing.T) {
	ctx := context.Background()
	_, priv, _ := ed25519.GenerateKey(nil)
	_, other, _ := ed25519.GenerateKey(nil)
	keys := dsse.NewKeyring(dsse.NewEd25519Signer(priv).Verifier())
	env, err := approval.Sign(approval.Statement{ReleaseID: "r", Commit: "c", Environment: "prod", Approver: "mallory", Decision: approval.Approve, At: time.Now()}, dsse.NewEd25519Signer(other))
	if err != nil {
		t.Fatal(err)
	}
	g, _ := graph.Open(filepath.Join(t.TempDir(), "g.db"), graph.ReleaseSchema())
	defer g.Close()
	s := &Syncer{G: g, Src: Sources{Keys: keys}}
	b := &batch{ctx: ctx, g: g}
	s.approval(b, graph.Ref{Type: "deployment", ID: "d"}, env)
	got, _ := g.List(ctx, graph.Query{Type: "approval"})
	if len(got) != 1 || got[0].Props["valid"] != false {
		t.Fatalf("%+v", got)
	}
}
