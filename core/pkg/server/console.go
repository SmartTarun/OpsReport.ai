package server

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/approval"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/github"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/gitserver"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/journal"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/lifecycle"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/pipeline"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/rbac"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/webauth"
)

//go:embed console
var consoleFS embed.FS

// PushToPipeline turns pushes to hosted repositories into release runs,
// exactly like GitHub push webhooks. Assign it to gitserver.Server.OnPush.
func PushToPipeline(eng *pipeline.Engine, repos *gitserver.Server) func(gitserver.Push) {
	return func(p gitserver.Push) {
		owner, name, _ := strings.Cut(p.Repo, "/")
		repo, err := repos.Get(context.Background(), owner, name)
		if err != nil {
			return
		}
		var ev github.PushEvent
		ev.Ref, ev.Before, ev.After, ev.Deleted = p.Ref, p.Before, p.After, p.Deleted
		ev.Repo.FullName, ev.Repo.CloneURL, ev.Repo.DefaultBranch = gitserver.SourcePrefix+p.Repo, repo.Path, repo.DefaultBranch
		ev.Pusher.Name = p.Pusher
		_, _, _ = eng.SubmitHosted("hosted/"+p.Repo+"/"+p.Ref+"/"+p.After, ev)
	}
}

// registerConsole adds the environments, approvals, releases, repos, tokens
// and audit APIs and the console UI.
func (o Options) registerConsole(mux *http.ServeMux) {
	a := o.Auth
	api := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, a.Require(o.guard(jsonOnly(h)))) }

	sub, _ := fs.Sub(consoleFS, "console")
	static := http.FileServer(http.FS(sub))
	mux.Handle("GET /console/", http.StripPrefix("/console/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "" {
			r.URL.Path = "/"
		}
		static.ServeHTTP(w, r)
	})))

	// People: display names, and for the delivery team the customer accounts
	// it can invite as an engagement's sponsors.
	api("GET /api/people", func(w http.ResponseWriter, r *http.Request) {
		names := o.Roles.AllNames()
		if names == nil {
			names = map[string]string{}
		}
		out := map[string]any{"names": names, "customers": []string{}}
		if !o.Roles.Customer(login(r)) && (o.Roles.Customers != nil || o.Roles.RBAC != nil) {
			cs := append([]string{}, o.Roles.Customers...)
			if o.Roles.RBAC != nil {
				for _, b := range o.Roles.RBAC.Bindings() {
					if b.Role == rbac.Customer && !strings.HasPrefix(b.Subject, rbac.GroupPrefix) && !slices.Contains(cs, b.Subject) {
						cs = append(cs, b.Subject)
					}
				}
			}
			out["customers"] = cs
		}
		writeJSON(w, http.StatusOK, out)
	})
	api("GET /api/features", func(w http.ResponseWriter, r *http.Request) {
		who := login(r)
		writeJSON(w, http.StatusOK, map[string]bool{"customer": o.Roles.Customer(who), "admin": o.Roles.Admin(who), "lifecycles": o.Lifecycle != nil, "repos": o.Repos != nil, "graph": o.Graph != nil, "modules": o.Modules != nil,
			"engagements": o.Engagements != nil, "assistant": o.Assistant != nil,
			"agent": o.Agent != nil && o.Repos != nil, "aiSettings": o.AISettings != nil, "customerAccounts": len(o.Roles.Customers) > 0,
			"rbac": o.Roles.RBAC != nil, "orgAdmin": o.Roles.RBAC != nil && o.Roles.RBAC.OrgAdmin(who),
			"teamAdmin": o.Roles.RBAC != nil && len(o.Roles.RBAC.AdminOfTeams(who)) > 0,
			"promote":   o.Roles.CanSomewhere(who, rbac.Promote), "approve": o.Roles.CanSomewhere(who, rbac.Approve),
			"writeCode": o.Roles.CanSomewhere(who, rbac.WriteCode), "editEngagements": o.Roles.CanSomewhere(who, rbac.EditEngagement),
			"connections": o.Connections != nil && !o.Roles.Customer(who) && o.Roles.CanSomewhere(who, rbac.QueryData),
			"manageData":  o.Connections != nil && !o.Roles.Customer(who) && o.Roles.CanSomewhere(who, rbac.ManageData)})
	})

	if lc := o.Lifecycle; lc != nil {
		api("GET /api/environments", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, http.StatusOK, lc.Config()) })
		api("GET /api/overview", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, http.StatusOK, lc.Overview()) })
		api("GET /api/releases", func(w http.ResponseWriter, r *http.Request) { writeRedacted(w, http.StatusOK, lc.Releases()) })
		api("GET /api/releases/{id}", func(w http.ResponseWriter, r *http.Request) {
			rel, ok := lc.Release(r.PathValue("id"))
			if !ok {
				writeJSON(w, http.StatusNotFound, errBody("no such release"))
				return
			}
			deps := lc.Deployments(func(d lifecycle.Deployment) bool { return d.ReleaseID == rel.ID })
			next, _ := lc.Next(rel.ID)
			writeRedacted(w, http.StatusOK, map[string]any{"release": rel, "deployments": deps, "next": next})
		})
		// Releases waiting for a person to promote them, newest per repository.
		api("GET /api/promotions", func(w http.ResponseWriter, r *http.Request) { writeRedacted(w, http.StatusOK, lc.Promotions()) })
		api("POST /api/releases/{id}/promote", func(w http.ResponseWriter, r *http.Request) {
			var in struct {
				Environment string `json:"environment"`
			}
			if !decode(w, r, &in) {
				return
			}
			d, created, err := lc.Promote(r.PathValue("id"), in.Environment, login(r))
			if err != nil {
				writeJSON(w, lifecycleCode(err), errBody(err.Error()))
				return
			}
			writeJSON(w, map[bool]int{true: http.StatusCreated, false: http.StatusOK}[created], d)
		})
		// Run the live release again where the environment drifted from it.
		api("POST /api/releases/{id}/redeploy", func(w http.ResponseWriter, r *http.Request) {
			var in struct {
				Environment string `json:"environment"`
			}
			if !decode(w, r, &in) {
				return
			}
			d, created, err := lc.Redeploy(r.PathValue("id"), in.Environment, login(r))
			if err != nil {
				writeJSON(w, lifecycleCode(err), errBody(err.Error()))
				return
			}
			writeJSON(w, map[bool]int{true: http.StatusCreated, false: http.StatusOK}[created], d)
		})
		// Roll an environment back to an earlier release that succeeded there.
		// dryRun returns the plan only. A rollback is a new deployment: the
		// environment's approvals and the pipeline's gates apply.
		api("POST /api/environments/{env}/rollback", func(w http.ResponseWriter, r *http.Request) {
			var in struct {
				Repo   string `json:"repo"`
				To     string `json:"to"`
				DryRun bool   `json:"dryRun"`
			}
			if !decode(w, r, &in) {
				return
			}
			if in.Repo == "" {
				writeJSON(w, http.StatusBadRequest, errBody("repo is required"))
				return
			}
			if in.DryRun {
				p, err := lc.PlanRollback(in.Repo, r.PathValue("env"), in.To)
				if err != nil {
					writeJSON(w, lifecycleCode(err), errBody(err.Error()))
					return
				}
				writeRedacted(w, http.StatusOK, map[string]any{"plan": p})
				return
			}
			d, p, err := lc.Rollback(in.Repo, r.PathValue("env"), in.To, login(r))
			if err != nil {
				writeJSON(w, lifecycleCode(err), errBody(err.Error()))
				return
			}
			writeRedacted(w, http.StatusCreated, map[string]any{"plan": p, "deployment": d})
		})
		api("GET /api/approvals", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, http.StatusOK, o.inbox(login(r))) })
		api("POST /api/deployments/{id}/decision", func(w http.ResponseWriter, r *http.Request) {
			var in struct {
				Decision approval.Decision `json:"decision"`
				Comment  string            `json:"comment"`
			}
			if !decode(w, r, &in) {
				return
			}
			if len(in.Comment) > 2000 || !utf8.ValidString(in.Comment) {
				writeJSON(w, http.StatusBadRequest, errBody("comment must be valid text up to 2000 bytes"))
				return
			}
			d, err := lc.Decide(r.PathValue("id"), login(r), in.Decision, in.Comment)
			if err != nil {
				writeJSON(w, lifecycleCode(err), errBody(err.Error()))
				return
			}
			writeJSON(w, http.StatusOK, d)
		})
		api("GET /api/deployments/{id}/approvals", func(w http.ResponseWriter, r *http.Request) {
			d, ok := lc.Deployment(r.PathValue("id"))
			if !ok {
				writeJSON(w, http.StatusNotFound, errBody("no such deployment"))
				return
			}
			res, err := lc.CheckApprovals(d.ID)
			// valid: enough approvals to deploy; signaturesValid: every stored
			// envelope verifies and is bound to this deployment.
			out := map[string]any{"envelopes": d.Approvals, "result": res, "valid": err == nil, "signaturesValid": len(res.Invalid) == 0}
			if err != nil {
				out["error"] = err.Error()
			}
			writeJSON(w, http.StatusOK, out)
		})
		api("GET /api/audit", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, http.StatusOK, o.auditView(login(r)))
		})
	}

	if rp := o.Repos; rp != nil {
		api("GET /api/repos", func(w http.ResponseWriter, r *http.Request) {
			l, err := rp.List(r.Context())
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, errBody(err.Error()))
				return
			}
			writeJSON(w, http.StatusOK, l)
		})
		api("POST /api/repos", func(w http.ResponseWriter, r *http.Request) {
			var in struct{ Owner, Name, DefaultBranch string }
			if !decode(w, r, &in) {
				return
			}
			// Community: repositories live under the creator's own namespace.
			// Organisation namespaces and per-repo permissions are Enterprise RBAC.
			if in.Owner == "" {
				in.Owner = login(r)
			}
			if in.Owner != login(r) {
				writeJSON(w, http.StatusForbidden, errBody("you can only create repositories under "+login(r)))
				return
			}
			repo, err := rp.Create(r.Context(), in.Owner, in.Name, in.DefaultBranch)
			if err != nil {
				writeJSON(w, gitCode(err), errBody(err.Error()))
				return
			}
			writeJSON(w, http.StatusCreated, repo)
		})
		api("GET /api/repos/{owner}/{name}", func(w http.ResponseWriter, r *http.Request) {
			o, n := r.PathValue("owner"), r.PathValue("name")
			repo, err := rp.Get(r.Context(), o, n)
			if err != nil {
				writeJSON(w, gitCode(err), errBody(err.Error()))
				return
			}
			ref := r.URL.Query().Get("ref")
			if ref == "" {
				ref = repo.DefaultBranch
			}
			br, _ := rp.Branches(r.Context(), o, n)
			commits, _ := rp.Log(r.Context(), o, n, ref, 20)
			writeJSON(w, http.StatusOK, map[string]any{"repo": repo, "ref": ref, "branches": br, "commits": commits})
		})
		api("GET /api/repos/{owner}/{name}/tree", func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			es, err := rp.Tree(r.Context(), r.PathValue("owner"), r.PathValue("name"), q.Get("ref"), q.Get("path"))
			if err != nil {
				writeJSON(w, gitCode(err), errBody(err.Error()))
				return
			}
			writeJSON(w, http.StatusOK, es)
		})
		api("GET /api/repos/{owner}/{name}/files", func(w http.ResponseWriter, r *http.Request) {
			fs, err := rp.TreeAll(r.Context(), r.PathValue("owner"), r.PathValue("name"), r.URL.Query().Get("ref"))
			if err != nil {
				writeJSON(w, gitCode(err), errBody(err.Error()))
				return
			}
			writeJSON(w, http.StatusOK, fs)
		})
		api("GET /api/repos/{owner}/{name}/commits", func(w http.ResponseWriter, r *http.Request) {
			n, _ := strconv.Atoi(r.URL.Query().Get("n"))
			cs, err := rp.Log(r.Context(), r.PathValue("owner"), r.PathValue("name"), r.URL.Query().Get("ref"), n)
			if err != nil {
				writeJSON(w, gitCode(err), errBody(err.Error()))
				return
			}
			writeJSON(w, http.StatusOK, cs)
		})
		api("GET /api/repos/{owner}/{name}/commits/{sha}", func(w http.ResponseWriter, r *http.Request) {
			d, err := rp.Show(r.Context(), r.PathValue("owner"), r.PathValue("name"), r.PathValue("sha"))
			if err != nil {
				writeJSON(w, gitCode(err), errBody(err.Error()))
				return
			}
			writeJSON(w, http.StatusOK, d)
		})
		// Web editor commit. The branch moves only if it is still at
		// "parent" (409 otherwise), and the commit starts a release exactly
		// like a push.
		api("POST /api/repos/{owner}/{name}/commits", func(w http.ResponseWriter, r *http.Request) {
			var in struct {
				Branch  string            `json:"branch"`
				Parent  string            `json:"parent"`
				Message string            `json:"message"`
				Writes  map[string]string `json:"writes"`
				Deletes []string          `json:"deletes"`
			}
			if !decodeN(w, r, &in, gitserver.MaxEditBytes+(1<<20)) {
				return
			}
			sha, err := rp.Commit(r.Context(), gitserver.CommitRequest{Owner: r.PathValue("owner"), Name: r.PathValue("name"),
				Branch: in.Branch, Parent: in.Parent, Author: login(r), Message: in.Message, Writes: in.Writes, Deletes: in.Deletes})
			if err != nil {
				writeJSON(w, gitCode(err), errBody(err.Error()))
				return
			}
			writeJSON(w, http.StatusCreated, map[string]string{"sha": sha})
		})
		// New branch from a branch or a commit. Only creates: an existing
		// branch is never moved (409), and an empty repository needs a first
		// commit (409).
		api("POST /api/repos/{owner}/{name}/branches", func(w http.ResponseWriter, r *http.Request) {
			var in struct {
				Name string `json:"name"`
				From string `json:"from"`
			}
			if !decode(w, r, &in) {
				return
			}
			b, err := rp.CreateBranch(r.Context(), r.PathValue("owner"), r.PathValue("name"), strings.TrimSpace(in.Name), strings.TrimSpace(in.From), login(r))
			if err != nil {
				writeJSON(w, gitCode(err), errBody(err.Error()))
				return
			}
			writeJSON(w, http.StatusCreated, b)
		})
		api("GET /api/repos/{owner}/{name}/pushes", func(w http.ResponseWriter, r *http.Request) {
			ps, err := rp.Pushes(r.Context(), r.PathValue("owner"), r.PathValue("name"), 100)
			if err != nil {
				writeJSON(w, gitCode(err), errBody(err.Error()))
				return
			}
			writeJSON(w, http.StatusOK, ps)
		})
		api("GET /api/repos/{owner}/{name}/tags", func(w http.ResponseWriter, r *http.Request) {
			ts, err := rp.Tags(r.Context(), r.PathValue("owner"), r.PathValue("name"))
			if err != nil {
				writeJSON(w, gitCode(err), errBody(err.Error()))
				return
			}
			writeJSON(w, http.StatusOK, ts)
		})
		api("GET /api/repos/{owner}/{name}/blob", func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			b, err := rp.Blob(r.Context(), r.PathValue("owner"), r.PathValue("name"), q.Get("ref"), q.Get("path"))
			if err != nil {
				writeJSON(w, gitCode(err), errBody(err.Error()))
				return
			}
			out := map[string]any{"path": q.Get("path"), "size": len(b), "binary": !utf8.Valid(b)}
			if utf8.Valid(b) {
				out["content"] = string(b)
			}
			writeJSON(w, http.StatusOK, out)
		})
	}

	if tk := o.Tokens; tk != nil {
		api("GET /api/tokens", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, http.StatusOK, tk.List(login(r))) })
		api("POST /api/tokens", func(w http.ResponseWriter, r *http.Request) {
			var in struct{ Label string }
			if !decode(w, r, &in) {
				return
			}
			if len(in.Label) > 100 {
				writeJSON(w, http.StatusBadRequest, errBody("label too long"))
				return
			}
			secret, info, err := tk.Issue(login(r), in.Label)
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, errBody(err.Error()))
				return
			}
			info.Hash = ""
			writeJSON(w, http.StatusCreated, map[string]any{"token": secret, "info": info})
		})
		api("DELETE /api/tokens/{id}", func(w http.ResponseWriter, r *http.Request) {
			if err := tk.Revoke(login(r), r.PathValue("id")); err != nil {
				writeJSON(w, http.StatusInternalServerError, errBody(err.Error()))
				return
			}
			w.WriteHeader(http.StatusNoContent)
		})
		if o.Repos != nil {
			if h, err := o.Repos.Handler(tk.BasicAuth, o.GitBackend); err == nil {
				mux.Handle("/git/", h)
			} else {
				mux.HandleFunc("/git/", func(w http.ResponseWriter, r *http.Request) {
					writeJSON(w, http.StatusServiceUnavailable, errBody(err.Error()))
				})
			}
		}
	}
}

// jsonOnly makes state-changing API calls require a JSON body. Browsers
// cannot send that cross-site without a CORS preflight (which this server
// never grants), so it closes CSRF together with SameSite=Lax cookies.
func jsonOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost || r.Method == http.MethodPut || r.Method == http.MethodDelete {
			if r.Method != http.MethodDelete || r.ContentLength > 0 {
				mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
				if mt != "application/json" {
					writeJSON(w, http.StatusUnsupportedMediaType, errBody("Content-Type must be application/json"))
					return
				}
			}
			if r.Header.Get("X-Requested-With") != "oprelease" {
				writeJSON(w, http.StatusForbidden, errBody("missing X-Requested-With: oprelease"))
				return
			}
		}
		h(w, r)
	}
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool { return decodeN(w, r, v, 64<<10) }

func decodeN(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	dec := json.NewDecoder(io.LimitReader(r.Body, limit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeJSON(w, http.StatusBadRequest, errBody("invalid JSON body: "+err.Error()))
		return false
	}
	return true
}

func login(r *http.Request) string {
	id, _ := webauth.IdentityFrom(r.Context())
	return id.Login
}

func errBody(msg string) map[string]string { return map[string]string{"error": userMessage(msg)} }

func lifecycleCode(err error) int {
	switch {
	case errors.Is(err, lifecycle.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, lifecycle.ErrSelfApproval), errors.Is(err, lifecycle.ErrNotApprover):
		return http.StatusForbidden
	case errors.Is(err, lifecycle.ErrNotInOrder), errors.Is(err, lifecycle.ErrNotAwaiting), errors.Is(err, lifecycle.ErrBadTransition),
		errors.Is(err, lifecycle.ErrNoRollback), errors.Is(err, lifecycle.ErrInProgress), errors.Is(err, lifecycle.ErrNotLive):
		return http.StatusConflict
	case errors.Is(err, lifecycle.ErrUnknownEnv), errors.Is(err, approval.ErrInvalid):
		return http.StatusBadRequest
	}
	return http.StatusInternalServerError
}

func gitCode(err error) int {
	switch {
	case errors.Is(err, gitserver.ErrNotFound), errors.Is(err, gitserver.ErrFileNotFound):
		return http.StatusNotFound
	case errors.Is(err, gitserver.ErrInvalidName), errors.Is(err, gitserver.ErrBadRef), errors.Is(err, gitserver.ErrEmptyCommit):
		return http.StatusBadRequest
	case errors.Is(err, gitserver.ErrStale), errors.Is(err, gitserver.ErrBranchExists), errors.Is(err, gitserver.ErrEmptyRepo):
		return http.StatusConflict
	case errors.Is(err, gitserver.ErrTooLarge):
		return http.StatusRequestEntityTooLarge
	}
	return http.StatusInternalServerError
}

// inbox is the approvals inbox of login. A customer account sees only the
// deployments of repositories that deliver its engagements.
func (o Options) inbox(who string) []lifecycle.InboxItem {
	items := o.roleInbox(who, o.Lifecycle.Inbox(who))
	if !o.Roles.Customer(who) {
		return items
	}
	mine := o.customerRepos(who)
	out := []lifecycle.InboxItem{}
	for _, it := range items {
		if mine[strings.TrimPrefix(it.Deployment.Repo, gitserver.SourcePrefix)] {
			out = append(out, it)
		}
	}
	return out
}

// roleInbox marks approvals the person's role does not allow as not theirs
// to decide, so the console shows no Approve button for them.
func (o Options) roleInbox(who string, items []lifecycle.InboxItem) []lifecycle.InboxItem {
	for i, it := range items {
		d := it.Deployment
		if it.CanDecide && !o.Roles.Can(who, rbac.Approve, rbac.Scope{Environment: d.Environment, Repo: strings.TrimPrefix(d.Repo, gitserver.SourcePrefix)}) {
			items[i].CanDecide = false
			items[i].Why = "your role (" + o.Roles.roleNames(who) + ") does not approve " + d.Environment
		}
	}
	return items
}

// customerRepos are the repositories of the engagements a customer account
// is invited to.
func (o Options) customerRepos(who string) map[string]bool {
	mine := map[string]bool{}
	if o.Engagements == nil {
		return mine
	}
	for _, e := range o.Engagements.List() {
		if e.Invited(who) {
			for _, r := range e.Repos {
				mine[r] = true
			}
		}
	}
	return mine
}

// auditTrail is one hash-chained journal as the Audit trail page shows it.
type auditTrail struct {
	Entries  []journal.Entry `json:"entries"`
	Verified bool            `json:"verified"`
	Error    string          `json:"error,omitempty"`
}

// auditView is both audit journals: the engagement journal (scope,
// documents, sign-offs) and the release journal (releases, approvals,
// deployments). A customer account sees only the entries of its own
// engagements.
func (o Options) auditView(who string) map[string]any {
	customer := o.Roles.Customer(who)
	out := map[string]any{}
	if es := o.Engagements; es != nil {
		t := auditTrail{Entries: []journal.Entry{}}
		all, err := es.Audit("")
		if err != nil {
			t.Error = err.Error()
		}
		for _, e := range all {
			if customer {
				g, ok := es.Get(e.Detail["engagement"])
				if !ok || !g.Invited(who) {
					continue
				}
			}
			t.Entries = append(t.Entries, e)
		}
		if verr := es.VerifyAudit(); verr != nil {
			t.Error = verr.Error()
		}
		t.Verified = t.Error == ""
		out["engagements"] = t
	}
	if lc := o.Lifecycle; lc != nil && !customer {
		t := auditTrail{Entries: []journal.Entry{}}
		es, err := lc.Audit()
		if err != nil {
			t.Error = err.Error()
		}
		t.Entries = append(t.Entries, es...)
		if verr := lc.VerifyAudit(); verr != nil {
			t.Error = verr.Error()
		}
		t.Verified = t.Error == ""
		out["releases"] = t
	}
	return out
}
