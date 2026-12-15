package graphsync

import (
	"strings"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/engagements"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/gitserver"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/graph"
)

// repoRef is the graph identity of an engagement's repository: hosted repos
// carry the hosted prefix that releases use, GitHub repos their full name.
func (s *Syncer) repoRef(b *batch, full string) graph.Ref {
	if s.Src.Repos != nil {
		if o, n, ok := strings.Cut(full, "/"); ok {
			if _, err := s.Src.Repos.Get(b.ctx, o, n); err == nil {
				return r("repository", gitserver.SourcePrefix+full)
			}
		}
	}
	return r("repository", full)
}

func (s *Syncer) engagements(b *batch) {
	es := s.Src.Engagements
	for _, e := range es.List() {
		eng := r("engagement", e.ID)
		cust := r("customer", engagements.Slug(e.Customer))
		b.put(cust, "customer.indexed", e.CreatedAt, map[string]any{"name": e.Customer})
		links := []graph.Link{l(eng, "for_customer", cust)}
		for _, rp := range e.Repos {
			ref := s.repoRef(b, rp)
			b.merge(ref, "repository.indexed", e.CreatedAt, map[string]any{"name": rp})
			links = append(links, l(eng, "delivered_through", ref))
		}
		for _, env := range e.Environments {
			links = append(links, l(eng, "deploys_to", r("environment", env)))
		}
		for _, p := range e.Team {
			b.put(r("person", p), "person.indexed", e.CreatedAt, map[string]any{"login": p})
			links = append(links, l(eng, "staffed_by", r("person", p)))
		}
		b.put(eng, "engagement."+e.Stage, e.UpdatedAt, map[string]any{
			"name": e.Name, "customer": e.Customer, "stage": e.Stage, "goLive": e.GoLive, "summary": e.Summary,
		}, links...)
		for _, d := range es.Documents(e.ID) {
			b.put(r("document", d.ID), "document.uploaded", d.UploadedAt, map[string]any{
				"name": d.Name, "category": d.Category, "size": d.Size, "digest": d.Digest, "uploadedBy": d.UploadedBy,
			}, l(r("document", d.ID), "in_engagement", eng))
		}
		for _, q := range es.Requirements(e.ID) {
			ref := r("requirement", q.ID)
			links := []graph.Link{l(ref, "in_engagement", eng)}
			if q.SourceDoc != "" {
				links = append(links, l(ref, "from_document", r("document", q.SourceDoc)))
			}
			if q.SignOff != nil && q.SignOff.Decision == "approve" {
				links = append(links, l(ref, "signed_off_by", r("person", q.SignOff.By)))
			}
			b.put(ref, "requirement."+q.Status, q.UpdatedAt, map[string]any{
				"title": q.Title, "priority": q.Priority, "status": q.Status, "acceptance": strings.Join(q.Acceptance, "; "), "owner": q.Owner,
			}, links...)
		}
		for _, d := range es.Deliverables(e.ID) {
			ref := r("deliverable", d.ID)
			links := []graph.Link{l(ref, "in_engagement", eng)}
			for _, src := range d.Sources {
				if strings.HasPrefix(src, "req-") {
					links = append(links, l(ref, "addresses", r("requirement", src)))
				}
			}
			if d.Repo != "" {
				links = append(links, l(ref, "targets", s.repoRef(b, d.Repo)))
			}
			if d.AppliedCommit != "" {
				links = append(links, l(ref, "committed_as", r("commit", d.AppliedCommit)))
			}
			if d.SignOff != nil && d.SignOff.Decision == "approve" {
				links = append(links, l(ref, "signed_off_by", r("person", d.SignOff.By)))
			}
			at := d.CreatedAt
			if d.SignOff != nil {
				at = d.SignOff.At
			}
			b.put(ref, "deliverable."+d.Status, at, map[string]any{
				"title": d.Title, "kind": d.Kind, "status": d.Status, "digest": d.Digest, "generatedBy": d.GeneratedBy,
				"appliedBranch": d.AppliedBranch,
			}, links...)
		}
	}
}
