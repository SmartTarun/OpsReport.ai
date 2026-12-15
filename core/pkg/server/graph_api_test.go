package server

import (
	"net/url"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/github"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/graph"
)

func TestGraphAPI_ExplorerReadsConnectedObjects(t *testing.T) {
	c := setupConsole(t)
	if code, _ := post(t, c.srv.URL, "push", "d1", mainPush, github.Sign(secret, mainPush)); code != 202 {
		t.Fatalf("push %d", code)
	}
	var sync struct {
		Stats struct{ Applied int }
		Error string
	}
	if code := c.call("tarun", "POST", "/api/graph/sync", map[string]string{}, &sync); code != 200 || sync.Stats.Applied == 0 || sync.Error != "" {
		t.Fatalf("sync %d %+v", code, sync)
	}
	var sch struct {
		Counts []graph.Count
	}
	c.call("tarun", "GET", "/api/graph/schema", nil, &sch)
	n := map[string]int{}
	for _, x := range sch.Counts {
		n[x.Type] = x.N
	}
	if n["release"] != 1 || n["deployment"] != 1 || n["environment"] != 3 {
		t.Fatalf("counts %+v", n)
	}
	var rels []graph.Object
	c.call("tarun", "GET", "/api/graph/objects?type=release&q=o%2Fapp", nil, &rels)
	if len(rels) != 1 {
		t.Fatalf("search %+v", rels)
	}
	var detail struct {
		Object graph.Object
		Links  []struct {
			Out          bool
			Title, Label string
			Rel          string
		}
		History []graph.Event
	}
	q := url.Values{"type": {"repository"}, "id": {"o/app"}}.Encode()
	if code := c.call("tarun", "GET", "/api/graph/object?"+q, nil, &detail); code != 200 || len(detail.Links) == 0 || len(detail.History) == 0 {
		t.Fatalf("detail %d %+v", code, detail)
	}
	var sub graph.Subgraph
	q = url.Values{"type": {"release"}, "id": {rels[0].ID}, "depth": {"2"}}.Encode()
	if c.call("tarun", "GET", "/api/graph/lineage?"+q, nil, &sub); len(sub.Objects) < 4 {
		t.Fatalf("lineage %+v", sub)
	}
	var v struct {
		Valid  bool
		Events int
	}
	if c.call("tarun", "GET", "/api/graph/verify", nil, &v); !v.Valid || v.Events == 0 {
		t.Fatalf("verify %+v", v)
	}
	if code := c.call("tarun", "GET", "/api/graph/object?type=commit&id=nope", nil, nil); code != 404 {
		t.Fatalf("missing: %d", code)
	}
	if code := c.call("tarun", "GET", "/api/graph/objects?p.x%27)--=1", nil, nil); code != 400 {
		t.Fatalf("bad prop: %d", code)
	}
	if code := c.call("", "GET", "/api/graph/schema", nil, nil); code != 401 {
		t.Fatalf("anonymous: %d", code)
	}
}
