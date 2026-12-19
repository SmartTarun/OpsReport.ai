package agents

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
)

func echo(name string) Skill {
	return Skill{Name: name, Run: func(_ context.Context, c Call) (any, error) {
		var in map[string]any
		c.Decode(&in)
		return map[string]any{"skill": c.Skill, "from": c.From, "actor": c.Actor, "scope": c.Scope, "in": in}, nil
	}}
}

func TestRegisterValidates(t *testing.T) {
	r := NewRegistry()
	if err := r.Register(Card{Name: "a", Skills: []Skill{echo("b.x")}}); !errors.Is(err, ErrInput) {
		t.Fatal("skill must be prefixed with its agent")
	}
	if err := r.Register(Card{Name: "a", Skills: []Skill{{Name: "a.x"}}}); !errors.Is(err, ErrInput) {
		t.Fatal("skill needs Run")
	}
	if err := r.Register(Card{Name: "a", Skills: []Skill{echo("a.x")}}); err != nil {
		t.Fatal(err)
	}
	if err := r.Register(Card{Name: "a", Skills: []Skill{echo("a.x")}}); !errors.Is(err, ErrInput) {
		t.Fatal("duplicate skill")
	}
	if cs := r.Cards(); len(cs) != 1 || cs[0].Skills[0].Agent != "a" {
		t.Fatalf("cards: %+v", cs)
	}
}

func TestHandoffKeepsActorScopeAndTrace(t *testing.T) {
	r := NewRegistry()
	r.Register(Card{Name: "qe", Skills: []Skill{{Name: "qe.readiness", Run: func(ctx context.Context, c Call) (any, error) {
		out, err := c.Handoff(ctx, "cloud.scan", "needs infra", map[string]any{"plans": 1})
		return json.RawMessage(out), err
	}}}})
	r.Register(Card{Name: "cloud", Skills: []Skill{echo("cloud.scan")}})
	var seen []Hop
	var mu sync.Mutex
	r.Observe = func(_ Call, h Hop) { mu.Lock(); seen = append(seen, h); mu.Unlock() }
	res, err := r.Invoke(context.Background(), "qe.readiness", "acme", "maya", nil)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	json.Unmarshal(res.Output, &out)
	if out["from"] != "qe" || out["actor"] != "maya" || out["scope"] != "acme" {
		t.Fatalf("hand-off lost context: %v", out)
	}
	if len(res.Trace) != 1 || res.Trace[0].From != "person:maya" || len(seen) != 2 || seen[0].Skill != "cloud.scan" || seen[0].From != "qe" {
		t.Fatalf("trace %+v seen %+v", res.Trace, seen)
	}
}

func TestLoopsAndDepthAreStopped(t *testing.T) {
	r := NewRegistry()
	r.Register(Card{Name: "a", Skills: []Skill{{Name: "a.ping", Run: func(ctx context.Context, c Call) (any, error) {
		_, err := c.Handoff(ctx, "b.pong", "", nil)
		return nil, err
	}}}})
	r.Register(Card{Name: "b", Skills: []Skill{{Name: "b.pong", Run: func(ctx context.Context, c Call) (any, error) {
		_, err := c.Handoff(ctx, "a.ping", "", nil)
		return nil, err
	}}}})
	if _, err := r.Invoke(context.Background(), "a.ping", "s", "x", nil); !errors.Is(err, ErrLoop) {
		t.Fatalf("want loop error, got %v", err)
	}
	// a chain of distinct agents deeper than MaxDepth
	r2 := NewRegistry()
	for i := 0; i < MaxDepth+2; i++ {
		i := i
		name := string(rune('a' + i))
		next := string(rune('a'+i+1)) + ".go"
		r2.Register(Card{Name: name, Skills: []Skill{{Name: name + ".go", Run: func(ctx context.Context, c Call) (any, error) {
			_, err := c.Handoff(ctx, next, "", nil)
			return nil, err
		}}}})
	}
	if _, err := r2.Invoke(context.Background(), "a.go", "s", "x", nil); !errors.Is(err, ErrDepth) {
		t.Fatalf("want depth error, got %v", err)
	}
	if _, err := r2.Invoke(context.Background(), "nope.x", "s", "x", nil); !errors.Is(err, ErrNoSkill) {
		t.Fatal("unknown skill")
	}
}

func TestChunk(t *testing.T) {
	text := strings.Repeat("Sentence one is here. ", 100)
	cs := Chunk(text, 300)
	if len(cs) < 5 {
		t.Fatalf("got %d chunks", len(cs))
	}
	for _, c := range cs {
		if len(c) > 400 {
			t.Fatalf("chunk too long: %d", len(c))
		}
	}
}

func TestSearchIsScopedAndRanked(t *testing.T) {
	ctx := context.Background()
	x := &Index{}
	x.Add(ctx, "acme", "brd.md", "The storefront must keep customer data in the UK.\n\nCard payments must meet PCI DSS.")
	x.Add(ctx, "acme", "sow.md", "The supplier will deliver a pipeline and train two staff.")
	x.Add(ctx, "globex", "secret.md", "Globex payments run on mainframes. PCI DSS applies.")
	hits, _ := x.Search(ctx, "acme", "PCI payments", 5)
	if len(hits) == 0 || hits[0].Doc != "brd.md" || hits[0].Label != "S1" {
		t.Fatalf("got %+v", hits)
	}
	for _, h := range hits {
		if h.Scope != "acme" {
			t.Fatal("search crossed scopes")
		}
	}
	// replacing a document drops its old passages
	x.Add(ctx, "acme", "brd.md", "Nothing about cards any more.")
	hits, _ = x.Search(ctx, "acme", "PCI", 5)
	if len(hits) != 0 {
		t.Fatalf("stale passages: %+v", hits)
	}
	x.Remove("acme", "sow.md")
	if hits, _ := x.Search(ctx, "acme", "pipeline", 5); len(hits) != 0 {
		t.Fatal("removed document still found")
	}
	if _, err := x.Add(ctx, "", "d", "t"); !errors.Is(err, ErrInput) {
		t.Fatal("scope required")
	}
}

// fakeEmbedder maps words to fixed dimensions so "money" is close to "budget".
type fakeEmbedder struct{}

func (fakeEmbedder) Embed(_ context.Context, ts []string) ([][]float64, error) {
	out := make([][]float64, len(ts))
	for i, t := range ts {
		v := make([]float64, 3)
		l := strings.ToLower(t)
		if strings.Contains(l, "budget") || strings.Contains(l, "money") || strings.Contains(l, "£") {
			v[0] = 1
		}
		if strings.Contains(l, "uptime") || strings.Contains(l, "availability") {
			v[1] = 1
		}
		v[2] = 0.1
		out[i] = v
	}
	return out, nil
}

func TestHybridSearchFindsMeaningWithoutSharedWords(t *testing.T) {
	ctx := context.Background()
	x := &Index{Embedder: fakeEmbedder{}}
	x.Add(ctx, "acme", "brd.md", "Hosting budget is £4,000 per month.")
	x.Add(ctx, "acme", "nfr.md", "Availability of 99.9% per month.")
	hits, _ := x.Search(ctx, "acme", "how much money can we spend", 1)
	if len(hits) != 1 || hits[0].Doc != "brd.md" {
		t.Fatalf("got %+v", hits)
	}
	if !strings.Contains(Context(hits), "[S1] brd.md") {
		t.Fatal("context needs citation labels")
	}
}
