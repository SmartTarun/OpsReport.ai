// Package graphsync projects Ops-release.ai's systems of record (lifecycle
// releases, deployments and signed approvals; pipeline runs and bundles;
// hosted repositories, commits and pushes) into the release graph.
//
// Sync is a full, idempotent pass: running it again with nothing new writes
// no events, so it is safe at startup, after every hook and on a ticker. The
// systems of record stay authoritative; the graph is a read model for
// search, lineage and history and is never consulted for lock ownership or
// approval validity.
package graphsync

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/approval"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/engagements"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/gitserver"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/graph"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/lifecycle"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/pipeline"
)

// Sources are the systems to index; any may be nil.
type Sources struct {
	Lifecycle *lifecycle.Service
	Runs      *pipeline.Store
	Repos     *gitserver.Server
	Keys      dsse.Keyring // verifies approval signatures before they are indexed as valid
	// Engagements links customers, engagements, documents, business
	// requirements and deliverables to the repositories and environments
	// that deliver them.
	Engagements *engagements.Service
	MaxLog      int // commits per hosted repo (default 200)
}

// Syncer runs Sync passes, one at a time.
type Syncer struct {
	G   *graph.Store
	Src Sources
	mu  sync.Mutex
}

// Stats reports one pass.
type Stats struct {
	Seen    int `json:"seen"`
	Applied int `json:"applied"`
}

type batch struct {
	ctx   context.Context
	g     *graph.Store
	st    Stats
	errs  []error
	actor string
}

func (b *batch) put(ref graph.Ref, kind string, at time.Time, props map[string]any, links ...graph.Link) {
	b.apply(ref, kind, at, false, props, links...)
}

// merge overlays props, for objects that several sources describe.
func (b *batch) merge(ref graph.Ref, kind string, at time.Time, props map[string]any, links ...graph.Link) {
	b.apply(ref, kind, at, true, props, links...)
}

func (b *batch) apply(ref graph.Ref, kind string, at time.Time, merge bool, props map[string]any, links ...graph.Link) {
	b.st.Seen++
	clean := map[string]any{}
	for k, v := range props {
		switch x := v.(type) {
		case string:
			if x == "" {
				continue
			}
		case nil:
			continue
		}
		clean[k] = v
	}
	var ls []graph.Link
	for _, l := range links {
		if l.To.ID != "" {
			ls = append(ls, l)
		}
	}
	_, applied, err := b.g.Apply(b.ctx, graph.Change{Object: ref, Props: clean, Merge: merge, Links: ls, Actor: b.actor, Kind: kind, At: at})
	if err != nil {
		b.errs = append(b.errs, fmt.Errorf("%s: %w", ref, err))
	}
	if applied {
		b.st.Applied++
	}
}

func r(t, id string) graph.Ref { return graph.Ref{Type: t, ID: id} }
func l(from graph.Ref, rel string, to graph.Ref) graph.Link {
	return graph.Link{From: from, Rel: rel, To: to}
}

func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

// Sync indexes every source once.
func (s *Syncer) Sync(ctx context.Context) (Stats, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := &batch{ctx: ctx, g: s.G, actor: "graphsync"}
	if s.Src.Repos != nil {
		s.repos(b)
	}
	if s.Src.Lifecycle != nil {
		s.lifecycle(b)
	}
	if s.Src.Runs != nil {
		s.runs(b)
	}
	if s.Src.Engagements != nil {
		s.engagements(b)
	}
	return b.st, errors.Join(b.errs...)
}

func (s *Syncer) hasBranch(b *batch, rp gitserver.Repo) bool {
	bs, err := s.Src.Repos.Branches(b.ctx, rp.Owner, rp.Name)
	if err != nil {
		b.errs = append(b.errs, err)
		return false
	}
	for _, br := range bs {
		if br.Name == rp.DefaultBranch {
			return true
		}
	}
	return false
}

func (s *Syncer) repos(b *batch) {
	repos, err := s.Src.Repos.List(b.ctx)
	if err != nil {
		b.errs = append(b.errs, err)
		return
	}
	max := s.Src.MaxLog
	if max <= 0 {
		max = 200
	}
	for _, rp := range repos {
		repo := r("repository", gitserver.SourcePrefix+rp.FullName) // same identity releases use
		b.merge(repo, "repository.indexed", rp.Created, map[string]any{
			"name": rp.FullName, "source": "hosted", "defaultBranch": rp.DefaultBranch, "cloneUrl": rp.CloneURL,
		})
		if rp.Empty {
			continue
		}
		var commits []gitserver.Commit
		if s.hasBranch(b, rp) { // a tags-only repo (e.g. the module catalog) has no default-branch history
			if commits, err = s.Src.Repos.Log(b.ctx, rp.Owner, rp.Name, rp.DefaultBranch, max); err != nil {
				b.errs = append(b.errs, err)
			}
		}
		for i := len(commits) - 1; i >= 0; i-- { // oldest first
			c := commits[i]
			ref := r("commit", c.SHA)
			b.put(ref, "commit.indexed", c.Date, map[string]any{
				"sha": c.SHA, "subject": c.Subject, "author": c.Author, "repo": repo.ID,
			}, l(ref, "in_repo", repo), l(ref, "authored_by", r("person", c.Author)))
			b.put(r("person", c.Author), "person.indexed", c.Date, map[string]any{"login": c.Author})
		}
		pushes, err := s.Src.Repos.Pushes(b.ctx, rp.Owner, rp.Name, 0)
		if err != nil {
			b.errs = append(b.errs, err)
		}
		for i := len(pushes) - 1; i >= 0; i-- {
			p := pushes[i]
			ref := r("push", fmt.Sprintf("%s@%d", p.Repo, p.Time.UnixNano()))
			title := fmt.Sprintf("%s %s → %s", p.Ref, short(p.Before), short(p.After))
			links := []graph.Link{l(ref, "to_repo", repo), l(ref, "pushed_by", r("person", p.Pusher))}
			if !p.Deleted {
				links = append(links, l(ref, "pushed", r("commit", p.After)))
			}
			b.put(ref, "push.indexed", p.Time, map[string]any{
				"title": title, "ref": p.Ref, "before": p.Before, "after": p.After, "pusher": p.Pusher, "via": p.Via, "deleted": p.Deleted,
			}, links...)
			b.put(r("person", p.Pusher), "person.indexed", p.Time, map[string]any{"login": p.Pusher})
		}
	}
}

func (s *Syncer) lifecycle(b *batch) {
	cfg := s.Src.Lifecycle.Config()
	for _, e := range cfg.Environments {
		b.put(r("environment", e.Name), "environment.indexed", time.Time{}, map[string]any{
			"name": e.Name, "description": e.Description, "approvals": e.Approvals, "autoPromote": e.AutoPromote,
		})
	}
	rels := s.Src.Lifecycle.Releases()
	sort.Slice(rels, func(i, j int) bool { return rels[i].CreatedAt.Before(rels[j].CreatedAt) })
	for _, rel := range rels {
		ref := r("release", rel.ID)
		b.merge(r("repository", rel.Repo), "repository.indexed", rel.CreatedAt, map[string]any{"name": strings.TrimPrefix(rel.Repo, gitserver.SourcePrefix), "source": rel.Source})
		b.put(ref, "release."+map[bool]string{true: "pinned", false: "created"}[rel.ConfigDigest != ""], rel.CreatedAt, map[string]any{
			"title": fmt.Sprintf("%s @ %s", strings.TrimPrefix(rel.Repo, gitserver.SourcePrefix), short(rel.Commit)), "repo": rel.Repo, "commit": rel.Commit, "branch": rel.Branch,
			"source": rel.Source, "lifecycle": rel.Lifecycle, "phases": rel.Phases, "configDigest": rel.ConfigDigest, "pusher": rel.Pusher,
		}, l(ref, "of_commit", r("commit", rel.Commit)), l(ref, "of_repo", r("repository", rel.Repo)))
	}
	deps := s.Src.Lifecycle.Deployments(nil)
	sort.Slice(deps, func(i, j int) bool { return deps[i].RequestedAt.Before(deps[j].RequestedAt) })
	for _, d := range deps {
		ref := r("deployment", d.ID)
		links := []graph.Link{l(ref, "of_release", r("release", d.ReleaseID)), l(ref, "into", r("environment", d.Environment))}
		if d.RequestedBy != "" {
			links = append(links, l(ref, "requested_by", r("person", d.RequestedBy)))
			b.put(r("person", d.RequestedBy), "person.indexed", d.RequestedAt, map[string]any{"login": d.RequestedBy})
		}
		if d.RunID != "" {
			links = append(links, l(ref, "executed_by", r("run", d.RunID)))
		}
		b.put(ref, "deployment."+string(d.Status), d.UpdatedAt, map[string]any{
			"title": fmt.Sprintf("%s · %s", d.Environment, d.Status), "status": string(d.Status), "environment": d.Environment,
			"repo": d.Repo, "commit": d.Commit, "requiredApprovals": d.Required, "approvals": len(d.Approvers),
			"bundleDigest": d.BundleDigest, "reason": d.Reason,
		}, links...)
		for _, env := range d.Approvals {
			s.approval(b, ref, env)
		}
	}
}

func (s *Syncer) approval(b *batch, dep graph.Ref, env dsse.Envelope) {
	sum := sha256.Sum256([]byte(env.Payload + "|" + fmt.Sprint(env.Signatures)))
	id := "sha256:" + hex.EncodeToString(sum[:])
	st, err := approval.Open(env, s.Src.Keys)
	ref := r("approval", id)
	if err != nil {
		b.put(ref, "approval.invalid", time.Time{}, map[string]any{"title": "invalid signature", "valid": false, "error": err.Error()}, l(ref, "approves", dep))
		return
	}
	b.put(r("person", st.Approver), "person.indexed", st.At, map[string]any{"login": st.Approver})
	b.put(ref, "approval."+string(st.Decision), st.At, map[string]any{
		"title": fmt.Sprintf("%s by %s", st.Decision, st.Approver), "decision": string(st.Decision), "approver": st.Approver,
		"environment": st.Environment, "comment": st.Comment, "configDigest": st.ConfigDigest, "valid": true, "signedAt": st.At.UTC().Format(time.RFC3339),
	}, l(ref, "approves", dep), l(ref, "signed_for", r("person", st.Approver)))
}

func (s *Syncer) runs(b *batch) {
	runs := s.Src.Runs.List()
	sort.Slice(runs, func(i, j int) bool { return runs[i].CreatedAt.Before(runs[j].CreatedAt) })
	for _, run := range runs {
		ref := r("run", run.ID)
		links := []graph.Link{l(ref, "of_commit", r("commit", run.Commit))}
		var bundle graph.Ref
		if run.BundleDigest != "" {
			bundle = r("bundle", run.BundleDigest)
			links = append(links, l(ref, "sealed", bundle))
		}
		for _, a := range run.Applies {
			links = append(links, l(ref, "applied", r("workspace", a.Workspace)))
		}
		props := map[string]any{
			"title": fmt.Sprintf("%s %s · %s", run.Repo, short(run.Commit), run.Status), "status": string(run.Status), "repo": run.Repo,
			"commit": run.Commit, "branch": run.Branch, "environment": run.Environment, "reason": run.Reason, "bundleDigest": run.BundleDigest,
		}
		if run.Verification != nil {
			props["verified"] = run.Verification.Healthy
		}
		if run.Rollback != nil {
			props["rolledBack"] = true
		}
		b.put(ref, "run."+string(run.Status), run.UpdatedAt, props, links...)
		for _, a := range run.Applies {
			ws := r("workspace", a.Workspace)
			var wl []graph.Link
			if run.Environment != "" {
				wl = append(wl, l(ws, "in_env", r("environment", run.Environment)))
			}
			b.put(ws, "workspace.indexed", run.UpdatedAt, map[string]any{"name": a.Workspace, "repo": run.Repo}, wl...)
		}
		if bundle.ID != "" {
			bl := []graph.Link{l(bundle, "of_commit", r("commit", run.Commit))}
			ns := run.Repo
			if run.Environment != "" {
				ns += "/" + run.Environment
			}
			for w := range run.ConfigRoots {
				bl = append(bl, l(bundle, "binds", r("workspace", ns+"/"+w)))
			}
			sort.Slice(bl, func(i, j int) bool { return bl[i].To.ID < bl[j].To.ID })
			b.put(bundle, "bundle.sealed", run.UpdatedAt, map[string]any{
				"digest": run.BundleDigest, "repo": run.Repo, "commit": run.Commit, "configRootHashes": run.ConfigRoots,
			}, bl...)
		}
	}
}

// Run syncs now and then every interval until ctx ends. kick triggers an
// early pass (non-blocking sends are fine).
func (s *Syncer) Run(ctx context.Context, every time.Duration, kick <-chan struct{}, logf func(string, ...any)) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if _, err := s.Sync(ctx); err != nil && logf != nil {
			logf("graph sync: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-kick:
		}
	}
}
