package graph

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
)

func open(t *testing.T) (*Store, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "graph.db")
	s, err := Open(p, ReleaseSchema())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, p
}

var (
	repo   = Ref{"repository", "acme/app"}
	commit = Ref{"commit", "abc123"}
	rel    = Ref{"release", "rel-1"}
	env    = Ref{"environment", "prod"}
	dep    = Ref{"deployment", "dep-1"}
)

func seed(t *testing.T, s *Store) {
	ctx := context.Background()
	must := func(c Change) {
		if _, _, err := s.Apply(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	must(Change{Object: repo, Props: map[string]any{"name": "acme/app"}})
	must(Change{Object: commit, Props: map[string]any{"message": "fix"}, Links: []Link{{commit, "in_repo", repo}}})
	must(Change{Object: rel, Props: map[string]any{"version": "v1"}, Links: []Link{{rel, "of_commit", commit}, {rel, "of_repo", repo}}})
	must(Change{Object: dep, Props: map[string]any{"status": "queued"}, Links: []Link{{dep, "of_release", rel}, {dep, "into", env}}})
}

func TestApplyIdempotentAndVersioned(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	seed(t, s)
	_, applied, err := s.Apply(ctx, Change{Object: dep, Props: map[string]any{"status": "queued"}, Links: []Link{{dep, "into", env}}})
	if err != nil || applied {
		t.Fatalf("unchanged apply: applied=%v err=%v", applied, err)
	}
	if _, applied, _ = s.Apply(ctx, Change{Object: dep, Props: map[string]any{"status": "succeeded"}, Kind: "deployment.succeeded", Key: "k1"}); !applied {
		t.Fatal("change not applied")
	}
	if _, applied, _ = s.Apply(ctx, Change{Object: dep, Props: map[string]any{"status": "failed"}, Key: "k1"}); applied {
		t.Fatal("same key applied twice")
	}
	o, err := s.Get(ctx, dep)
	if err != nil || o.Props["status"] != "succeeded" || o.Version != 2 {
		t.Fatalf("got %+v %v", o, err)
	}
	h, _ := s.History(ctx, dep)
	if len(h) != 2 || h[1].Kind != "deployment.succeeded" {
		t.Fatalf("history %+v", h)
	}
	// environment was created as a placeholder by the link, not counted.
	if e, _ := s.Get(ctx, env); e.Version != 0 {
		t.Fatalf("placeholder version %d", e.Version)
	}
}

func TestSchemaEnforced(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	cases := []Change{
		{Object: Ref{"spaceship", "x"}},
		{Object: Ref{"commit", ""}},
		{Object: commit, Links: []Link{{commit, "deploys", env}}},
		{Object: commit, Links: []Link{{rel, "of_commit", commit}}},
	}
	for i, c := range cases {
		if _, _, err := s.Apply(ctx, c); !errors.Is(err, ErrSchema) {
			t.Errorf("case %d: err=%v", i, err)
		}
	}
	if _, err := s.List(ctx, Query{Where: map[string]string{"x') OR 1=1 --": "a"}}); err == nil {
		t.Error("property injection accepted")
	}
}

func TestQueriesAndLineage(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	seed(t, s)
	got, err := s.List(ctx, Query{Type: "deployment", Where: map[string]string{"status": "queued"}})
	if err != nil || len(got) != 1 || got[0].ID != "dep-1" {
		t.Fatalf("where: %+v %v", got, err)
	}
	if got, _ = s.List(ctx, Query{Text: "FIX"}); len(got) != 1 || got[0].Ref != commit {
		t.Fatalf("text: %+v", got)
	}
	ls, _ := s.Links(ctx, rel)
	if len(ls) != 3 || ls[0].From != rel { // 2 outgoing, then 1 incoming
		t.Fatalf("links %+v", ls)
	}
	g, err := s.Lineage(ctx, dep, 2, 0)
	if err != nil {
		t.Fatal(err)
	}
	have := map[Ref]bool{}
	for _, o := range g.Objects {
		have[o.Ref] = true
	}
	for _, r := range []Ref{dep, rel, env, commit, repo} {
		if !have[r] {
			t.Errorf("lineage missing %s", r)
		}
	}
	if g1, _ := s.Lineage(ctx, dep, 1, 0); len(g1.Objects) != 3 {
		t.Errorf("depth 1: %d objects", len(g1.Objects))
	}
	if _, err := s.Lineage(ctx, Ref{"commit", "nope"}, 2, 0); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing root: %v", err)
	}
	cs, _ := s.Counts(ctx)
	for _, c := range cs {
		if c.Type == "environment" && c.N != 0 || c.Type == "deployment" && c.N != 1 {
			t.Errorf("count %+v", c)
		}
	}
}

func TestVerifyDetectsTamperAndRebuild(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	seed(t, s)
	n, err := s.Verify(ctx)
	if err != nil || n != 4 {
		t.Fatalf("verify n=%d err=%v", n, err)
	}
	// Projections are disposable: wipe and rebuild from the chain.
	if _, err := s.db.Exec(`DELETE FROM objects; DELETE FROM links`); err != nil {
		t.Fatal(err)
	}
	if err := s.Rebuild(ctx); err != nil {
		t.Fatal(err)
	}
	if g, _ := s.Lineage(ctx, dep, 2, 0); len(g.Objects) != 5 {
		t.Fatalf("after rebuild: %d objects", len(g.Objects))
	}
	if _, err := s.db.Exec(`UPDATE events SET body = replace(body, '"queued"', '"succeeded"') WHERE seq = 4`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Verify(ctx); err == nil {
		t.Fatal("tamper not detected")
	}
	if err := s.Rebuild(ctx); err == nil {
		t.Fatal("rebuild from tampered chain")
	}
}

func TestPersistsAcrossReopen(t *testing.T) {
	s, p := open(t)
	seed(t, s)
	s.Close()
	s2, err := Open(p, ReleaseSchema())
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	ctx := context.Background()
	if _, err := s2.Verify(ctx); err != nil {
		t.Fatal(err)
	}
	if _, applied, _ := s2.Apply(ctx, Change{Object: repo, Props: map[string]any{"name": "acme/app"}}); applied {
		t.Fatal("re-applied after reopen")
	}
}

func TestConcurrentWritersKeepChainLinear(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				if _, _, err := s.Apply(ctx, Change{Object: Ref{"run", "r"}, Props: map[string]any{"i": i, "j": j}, Key: ""}); err != nil {
					t.Error(err)
				}
				_, _, _ = s.Apply(ctx, Change{Object: repo, Props: map[string]any{"name": "acme/app"}, Key: "same"})
			}
		}(i)
	}
	wg.Wait()
	if _, err := s.Verify(ctx); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM events WHERE key='same'`).Scan(&n)
	if n != 1 {
		t.Fatalf("key applied %d times", n)
	}
}
