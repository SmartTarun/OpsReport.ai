package server

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/engagements"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/graph"
)

// registerGraph serves the release graph ("Explorer"): typed objects, their
// links, lineage and hash-chained history. Read-only apart from a manual
// re-sync; objects are written only by the indexer.
func (o Options) registerGraph(mux *http.ServeMux) {
	g := o.Graph
	if g == nil {
		return
	}
	a := o.Auth
	api := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, a.Require(o.guard(jsonOnly(h)))) }
	ref := func(r *http.Request) graph.Ref {
		return graph.Ref{Type: r.URL.Query().Get("type"), ID: r.URL.Query().Get("id")}
	}
	fail := func(w http.ResponseWriter, err error) {
		code := http.StatusInternalServerError
		switch {
		case errors.Is(err, graph.ErrNotFound):
			code = http.StatusNotFound
		case errors.Is(err, graph.ErrSchema), strings.Contains(err.Error(), "invalid property"):
			code = http.StatusBadRequest
		}
		writeJSON(w, code, errBody(err.Error()))
	}

	api("GET /api/graph/schema", func(w http.ResponseWriter, r *http.Request) {
		counts, err := g.Counts(r.Context())
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"schema": g.Schema(), "counts": counts})
	})
	api("GET /api/graph/objects", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		where := map[string]string{}
		for k, v := range q {
			if p, ok := strings.CutPrefix(k, "p."); ok && len(v) > 0 {
				where[p] = v[0]
			}
		}
		limit, _ := strconv.Atoi(q.Get("limit"))
		objs, err := g.List(r.Context(), graph.Query{Type: q.Get("type"), Text: q.Get("q"), Where: where, Limit: limit})
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, objs)
	})
	api("GET /api/graph/object", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		obj, err := g.Get(ctx, ref(r))
		if err != nil {
			fail(w, err)
			return
		}
		links, err := g.Links(ctx, obj.Ref)
		if err != nil {
			fail(w, err)
			return
		}
		type edge struct {
			graph.Link
			Out   bool   `json:"out"`
			Title string `json:"title"`
			Label string `json:"label"` // label of the object at the other end
		}
		titles := map[string]string{}
		for _, lt := range g.Schema().Links {
			titles[lt.From+"|"+lt.Rel] = lt.Title
		}
		edges := []edge{}
		for _, l := range links {
			out := l.From == obj.Ref
			other := l.To
			if !out {
				other = l.From
			}
			label := other.ID
			if o2, err := g.Get(ctx, other); err == nil {
				label = o2.Label
			}
			edges = append(edges, edge{Link: l, Out: out, Title: titles[l.From.Type+"|"+l.Rel], Label: label})
		}
		hist, err := g.History(ctx, obj.Ref)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"object": obj, "links": edges, "history": hist})
	})
	api("GET /api/graph/lineage", func(w http.ResponseWriter, r *http.Request) {
		depth, _ := strconv.Atoi(r.URL.Query().Get("depth"))
		// A customer account sees only the direct records of an engagement it
		// is invited to: one step out, so the walk never reaches another
		// customer's engagement through a shared person or repository.
		if who := login(r); o.Roles.Customer(who) {
			q := r.URL.Query()
			e, ok := engagements.Engagement{}, false
			if o.Engagements != nil && q.Get("type") == "engagement" {
				e, ok = o.Engagements.Get(q.Get("id"))
			}
			if !ok || !e.Invited(who) {
				writeJSON(w, http.StatusNotFound, errBody("no such engagement"))
				return
			}
			depth = 1
		}
		sub, err := g.Lineage(r.Context(), ref(r), depth, 0)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, sub)
	})
	api("GET /api/graph/events", func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.URL.Query().Get("n"))
		evs, err := g.Recent(r.Context(), n)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, evs)
	})
	api("GET /api/graph/verify", func(w http.ResponseWriter, r *http.Request) {
		n, err := g.Verify(r.Context())
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"valid": false, "events": n, "error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"valid": true, "events": n})
	})
	if o.GraphSync != nil {
		api("POST /api/graph/sync", func(w http.ResponseWriter, r *http.Request) {
			st, err := o.GraphSync.Sync(r.Context())
			if err != nil {
				writeJSON(w, http.StatusOK, map[string]any{"stats": st, "error": err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"stats": st})
		})
	}
}
