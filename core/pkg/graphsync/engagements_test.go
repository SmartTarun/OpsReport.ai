package graphsync

import (
	"context"
	"crypto/ed25519"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/engagements"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/gitserver"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/graph"
)

func TestEngagementsLinkCustomersToDelivery(t *testing.T) {
	ctx := context.Background()
	_, priv, _ := ed25519.GenerateKey(nil)
	signer := dsse.NewEd25519Signer(priv)
	es, err := engagements.Open(t.TempDir(), signer, dsse.NewKeyring(signer.Verifier()))
	if err != nil {
		t.Fatal(err)
	}
	e, _ := es.Create(engagements.Engagement{Name: "Payments platform", Customer: "Acme Bank", Repos: []string{"acme/payments-infra"},
		Environments: []string{"dev", "prod"}}, "tarun")
	doc, _ := es.AddDocument(e.ID, "sow.md", "sow", []byte("Budget 4000 USD"), "tarun")
	q, _ := es.AddRequirement(e.ID, engagements.Requirement{Title: "Budget under 4000 USD", Priority: "must", SourceDoc: doc.ID}, "tarun")
	q.Status = "delivered"
	es.UpdateRequirement(e.ID, q.ID, q, "tarun")
	es.SignOffRequirement(e.ID, q.ID, "cfo", "approve", "")
	d, _ := es.AddDeliverable(engagements.Deliverable{EngagementID: e.ID, Kind: "pipeline", Title: "Pipeline", Content: "version: 1", Repo: "acme/payments-infra", Sources: []string{q.ID, "sow.md"}}, "tarun")

	g, err := graph.Open(filepath.Join(t.TempDir(), "g.db"), graph.ReleaseSchema())
	if err != nil {
		t.Fatal(err)
	}
	s := &Syncer{G: g, Src: Sources{Engagements: es}}
	st, err := s.Sync(ctx)
	if err != nil || st.Applied == 0 {
		t.Fatalf("%+v %v", st, err)
	}
	sub, err := g.Lineage(ctx, graph.Ref{Type: "customer", ID: "acme-bank"}, 3, 200)
	if err != nil {
		t.Fatal(err)
	}
	have := map[string]bool{}
	for _, o := range sub.Objects {
		have[o.Ref.String()] = true
	}
	for _, want := range []string{"engagement:" + e.ID, "repository:acme/payments-infra", "environment:prod", "document:" + doc.ID,
		"requirement:" + q.ID, "deliverable:" + d.ID, "person:cfo"} {
		if !have[want] {
			t.Errorf("lineage lacks %s: %v", want, have)
		}
	}
	o, _ := g.Get(ctx, graph.Ref{Type: "requirement", ID: q.ID})
	if o.Label != "Budget under 4000 USD" || o.Props["status"] != "signed-off" {
		t.Fatalf("%+v", o)
	}
	if st, _ := s.Sync(ctx); st.Applied != 0 {
		t.Fatalf("second pass applied %d", st.Applied)
	}
	if _, err := g.Verify(ctx); err != nil {
		t.Fatal(err)
	}
}

// A repository with tags but no default branch (the module catalog is
// published that way) must not make every sync pass fail.
func TestSyncTagsOnlyRepo(t *testing.T) {
	ctx := context.Background()
	repos := &gitserver.Server{Root: t.TempDir()}
	rp, err := repos.Create(ctx, "platform", "modules", "main")
	if err != nil {
		t.Fatal(err)
	}
	sha, err := repos.Commit(ctx, gitserver.CommitRequest{Owner: "platform", Name: "modules", Branch: "release", Author: "tarun", Message: "vpc",
		Writes: map[string]string{"vpc/main.tf": "# vpc\n"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"tag", "vpc/v1.0.0", sha}, {"update-ref", "-d", "refs/heads/release"}} {
		if out, err := exec.Command("git", append([]string{"--git-dir", rp.Path}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v", out, err)
		}
	}
	g, _ := graph.Open(filepath.Join(t.TempDir(), "g.db"), graph.ReleaseSchema())
	s := &Syncer{G: g, Src: Sources{Repos: repos}}
	if _, err := s.Sync(ctx); err != nil {
		t.Fatalf("tags-only repo broke the sync: %v", err)
	}
	if o, err := g.Get(ctx, graph.Ref{Type: "repository", ID: "hosted:platform/modules"}); err != nil || o.Version == 0 {
		t.Fatalf("%+v %v", o, err)
	}
}
