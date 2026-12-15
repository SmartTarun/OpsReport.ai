package graphsync

import (
	"context"
	"crypto/ed25519"
	"path/filepath"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/engagements"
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
