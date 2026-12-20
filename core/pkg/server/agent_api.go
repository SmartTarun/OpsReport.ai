package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"strings"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/codeagent"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/gitserver"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/llm"
)

const (
	aiScope       = "default" // one provider for the whole server
	maxAgentBody  = 2 << 20   // an open file and some history
	aiTestTimeout = 20 * time.Second
)

// aiForm is the provider form. The key only ever travels in this direction.
type aiForm struct {
	Config  *llm.Config `json:"config"`
	APIKey  string      `json:"apiKey"`
	KeepKey bool        `json:"keepKey"`
}

func (f aiForm) key() string {
	if f.KeepKey && f.APIKey == "" {
		return llm.KeepKey
	}
	return f.APIKey
}

// registerAISettings serves the choice of model provider for the assistant
// and the coding agent. Replies carry llm.Setting, which has no key: only
// whether one is stored and its last four characters.
func (o Options) registerAISettings(mux *http.ServeMux) {
	st := o.AISettings
	if st == nil {
		return
	}
	api := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, o.Auth.Require(o.guard(jsonOnly(h)))) }
	current := func(w http.ResponseWriter) {
		out := map[string]any{"setting": nil, "default": o.AIDefault}
		if s, ok := st.Get(aiScope); ok {
			out["setting"] = s
		}
		writeJSON(w, http.StatusOK, out)
	}

	api("GET /api/ai/providers", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, http.StatusOK, llm.Kinds) })
	api("GET /api/ai/settings", func(w http.ResponseWriter, r *http.Request) { current(w) })
	api("PUT /api/ai/settings", func(w http.ResponseWriter, r *http.Request) {
		var in aiForm
		if !decode(w, r, &in) {
			return
		}
		if in.Config == nil {
			writeJSON(w, http.StatusBadRequest, errBody("config is required"))
			return
		}
		if err := in.Config.Validate(in.key() != ""); err != nil {
			writeJSON(w, http.StatusBadRequest, errBody(err.Error()))
			return
		}
		if in.KeepKey && in.APIKey == "" {
			// The stored key may not fit this provider or endpoint.
			if _, err := st.Preview(aiScope, *in.Config, llm.KeepKey, nil); err != nil {
				writeJSON(w, http.StatusBadRequest, errBody(err.Error()))
				return
			}
		}
		if _, err := st.Put(aiScope, *in.Config, in.key(), login(r)); err != nil {
			writeJSON(w, http.StatusInternalServerError, errBody(err.Error()))
			return
		}
		current(w)
	})
	api("DELETE /api/ai/settings", func(w http.ResponseWriter, r *http.Request) {
		if err := st.Delete(aiScope, login(r)); err != nil {
			writeJSON(w, http.StatusInternalServerError, errBody(err.Error()))
			return
		}
		current(w)
	})
	// Tests the form as filled in, or the saved setting when the body has no
	// config. Testers only list models, so this never costs anything.
	api("POST /api/ai/settings/test", func(w http.ResponseWriter, r *http.Request) {
		var in aiForm
		if !decode(w, r, &in) {
			return
		}
		var p llm.Provider
		var err error
		// Testing a new endpoint makes the server call any URL given, so it
		// is for the people who may set it; anyone may test the current one.
		if in.Config != nil && !o.Roles.Admin(login(r)) {
			writeJSON(w, http.StatusForbidden, errBody("only people who may change the AI settings can test a new endpoint"))
			return
		}
		if in.Config != nil {
			p, err = st.Preview(aiScope, *in.Config, in.key(), nil)
		} else {
			p, _, err = st.Provider(aiScope, nil)
		}
		if err == nil {
			ctx, cancel := context.WithTimeout(r.Context(), aiTestTimeout)
			defer cancel()
			if t, ok := p.(llm.Tester); ok {
				err = t.Test(ctx)
			} else {
				err = p.Ready(ctx)
			}
		}
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		out := map[string]any{"ok": true, "model": p.Name()}
		if d, ok := p.(llm.Describer); ok {
			out["detail"] = d.Describe()
		}
		writeJSON(w, http.StatusOK, out)
	})
}

// agentCode maps agent errors. Anything unknown came from the model provider.
func agentCode(err error) int {
	switch {
	case errors.Is(err, codeagent.ErrInvalid):
		return http.StatusBadRequest
	case errors.Is(err, codeagent.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, codeagent.ErrState):
		return http.StatusConflict
	case errors.Is(err, codeagent.ErrNoModel):
		return http.StatusServiceUnavailable
	}
	if c := gitCode(err); c != http.StatusInternalServerError {
		return c
	}
	return http.StatusBadGateway
}

// proposalView is a proposal and whether its sign-off still verifies over
// the exact content.
type proposalView struct {
	codeagent.Proposal
	Verified bool `json:"verified"`
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		s = string(r[:n])
	}
	return s
}

// registerAgent serves the coding agent of one hosted repository. The agent
// only suggests: changes reach the repository as the person's own commit, or
// as a signed-off proposal committed to the review branch agent/<id>.
func (o Options) registerAgent(mux *http.ServeMux) {
	ag, rp, ps := o.Agent, o.Repos, o.Proposals
	if ag == nil || rp == nil {
		return
	}
	fail := func(w http.ResponseWriter, err error) { writeJSON(w, agentCode(err), errBody(err.Error())) }
	const base = "/api/repos/{owner}/{name}/agent/"
	// api resolves the repository first, so every route is scoped to one.
	api := func(method, route string, h func(http.ResponseWriter, *http.Request, gitserver.Repo)) {
		mux.Handle(method+" "+base+route, o.Auth.Require(o.guard(jsonOnly(func(w http.ResponseWriter, r *http.Request) {
			repo, err := rp.Get(r.Context(), r.PathValue("owner"), r.PathValue("name"))
			if err != nil {
				fail(w, err)
				return
			}
			h(w, r, repo)
		}))))
	}

	api("GET", "status", func(w http.ResponseWriter, r *http.Request, _ gitserver.Repo) {
		writeJSON(w, http.StatusOK, ag.Status(r.Context()))
	})
	api("POST", "ask", func(w http.ResponseWriter, r *http.Request, repo gitserver.Repo) {
		var in codeagent.AskRequest
		if !decodeN(w, r, &in, maxAgentBody) {
			return
		}
		in.File.Repo = repo.FullName
		a, err := ag.Ask(r.Context(), in)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, a)
	})
	api("POST", "complete", func(w http.ResponseWriter, r *http.Request, _ gitserver.Repo) {
		var in codeagent.CompleteRequest
		if !decodeN(w, r, &in, maxAgentBody) {
			return
		}
		text, err := ag.Complete(r.Context(), in)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"text": text})
	})
	api("POST", "edit", func(w http.ResponseWriter, r *http.Request, repo gitserver.Repo) {
		var in codeagent.EditRequest
		if !decodeN(w, r, &in, 2*maxAgentBody) { // the file and its split around the selection
			return
		}
		in.File.Repo = repo.FullName
		ed, err := ag.Edit(r.Context(), in)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, ed)
	})
	api("POST", "generate", func(w http.ResponseWriter, r *http.Request, repo gitserver.Repo) {
		var in struct {
			Kind        string            `json:"kind"`
			Ref         string            `json:"ref"`
			Dir         string            `json:"dir"`
			Requirement string            `json:"requirement"`
			Files       map[string]string `json:"files"` // unsaved editor text, over the repository's
		}
		if !decodeN(w, r, &in, maxAgentBody) {
			return
		}
		ctx, owner, name := r.Context(), r.PathValue("owner"), r.PathValue("name")
		g := codeagent.GenerateRequest{Kind: in.Kind, Repo: repo.FullName, Dir: in.Dir, Requirement: in.Requirement, Files: map[string]string{}}
		if !repo.Empty {
			var err error
			if g.Paths, err = rp.TreeAll(ctx, owner, name, in.Ref); err != nil {
				fail(w, err)
				return
			}
		}
		if in.Kind == "terraform-test" {
			dir := path.Clean(in.Dir)
			for _, p := range g.Paths {
				if path.Dir(p) != dir || !strings.HasSuffix(p, ".tf") {
					continue
				}
				b, err := rp.Blob(ctx, owner, name, in.Ref, p)
				if err != nil {
					fail(w, err)
					return
				}
				g.Files[p] = string(b)
			}
		}
		known := map[string]bool{}
		for _, p := range g.Paths {
			known[p] = true
		}
		for p, c := range in.Files {
			g.Files[p] = c
			if !known[p] {
				g.Paths = append(g.Paths, p)
			}
		}
		out, err := ag.Generate(ctx, g)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, out)
	})

	if ps == nil {
		return
	}
	view := func(p codeagent.Proposal) proposalView {
		return proposalView{Proposal: p, Verified: ps.Verify(p) == nil}
	}
	// mine loads the proposal of the path, only if it belongs to this repository.
	mine := func(w http.ResponseWriter, r *http.Request, repo gitserver.Repo) (codeagent.Proposal, bool) {
		p, err := ps.Get(r.PathValue("id"))
		if err == nil && p.Repo != repo.FullName {
			err = codeagent.ErrNotFound
		}
		if err != nil {
			fail(w, err)
			return p, false
		}
		return p, true
	}

	api("GET", "proposals", func(w http.ResponseWriter, r *http.Request, repo gitserver.Repo) {
		out := []proposalView{}
		for _, p := range ps.List(repo.FullName) {
			out = append(out, view(p))
		}
		writeJSON(w, http.StatusOK, out)
	})
	api("POST", "proposals", func(w http.ResponseWriter, r *http.Request, repo gitserver.Repo) {
		var in struct {
			BaseRef     string            `json:"baseRef"`
			Head        string            `json:"head"` // the commit the change was made on, if known
			Title       string            `json:"title"`
			Instruction string            `json:"instruction"`
			Files       map[string]string `json:"files"`
			GeneratedBy string            `json:"generatedBy"` // "rules", or anything else for the model in use
		}
		if !decodeN(w, r, &in, gitserver.MaxEditBytes+(1<<20)) {
			return
		}
		if !validText(in.Instruction, 8000) {
			fail(w, fmt.Errorf("%w: the instruction must be valid text up to 8000 bytes", codeagent.ErrInvalid))
			return
		}
		if in.BaseRef == "" {
			in.BaseRef = repo.DefaultBranch
		}
		bs, err := rp.Branches(r.Context(), r.PathValue("owner"), r.PathValue("name"))
		if err != nil {
			fail(w, err)
			return
		}
		head := ""
		for _, b := range bs {
			if b.Name == in.BaseRef {
				head = b.Commit
			}
		}
		if head == "" {
			fail(w, fmt.Errorf("%w: no branch %q with commits", codeagent.ErrInvalid, in.BaseRef))
			return
		}
		if in.Head != "" && in.Head != head {
			fail(w, gitserver.ErrStale) // whole-file writes would undo the newer commits
			return
		}
		// The server names the model; the browser only says whether one was used.
		by := "rules"
		if in.GeneratedBy != "rules" && ag.LLM != nil && ag.LLM.Name() != "" {
			by = ag.LLM.Name()
		}
		p, err := ps.Create(codeagent.Proposal{Repo: repo.FullName, BaseRef: in.BaseRef, BaseCommit: head, Title: oneLine(in.Title, 120),
			Instruction: in.Instruction, Files: in.Files, GeneratedBy: by}, login(r))
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, view(p))
	})
	api("POST", "proposals/{id}/signoff", func(w http.ResponseWriter, r *http.Request, repo gitserver.Repo) {
		var in struct {
			Decision string `json:"decision"`
			Comment  string `json:"comment"`
		}
		if !decode(w, r, &in) {
			return
		}
		if !validText(in.Comment, 2000) {
			fail(w, fmt.Errorf("%w: comment must be valid text up to 2000 bytes", codeagent.ErrInvalid))
			return
		}
		p, ok := mine(w, r, repo)
		if !ok {
			return
		}
		p, err := ps.SignOff(p.ID, login(r), in.Decision, in.Comment)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, view(p))
	})
	api("POST", "proposals/{id}/apply", func(w http.ResponseWriter, r *http.Request, repo gitserver.Repo) {
		p, ok := mine(w, r, repo)
		if !ok {
			return
		}
		owner, name := r.PathValue("owner"), r.PathValue("name")
		p, err := ps.Apply(p.ID, login(r), func(p codeagent.Proposal) (string, string, error) {
			branch := codeagent.Branch(p.ID)
			sha, err := rp.Commit(r.Context(), gitserver.CommitRequest{Owner: owner, Name: name, Branch: branch, Parent: p.BaseCommit, Author: login(r),
				Message: fmt.Sprintf("%s\n\nSuggested by the Ops-release.ai coding agent (%s) for %s and signed off by %s.\nContent digest: %s",
					p.Title, p.GeneratedBy, p.CreatedBy, p.SignOff.By, p.Digest),
				Writes: p.Files, Deletes: p.Deletes})
			if errors.Is(err, gitserver.ErrStale) {
				if got, ok := o.committed(r.Context(), owner, name, branch, p); ok {
					return branch, got, nil
				}
				err = fmt.Errorf("%w: branch %s already exists with a different change; delete it or create a new proposal", codeagent.ErrState, branch)
			}
			return branch, sha, err
		})
		if err != nil {
			fail(w, err)
			return
		}
		o.reindex()
		writeJSON(w, http.StatusOK, view(p))
	})
}

// committed finds the commit a crashed apply left on the review branch: one
// commit on the base that contains exactly the signed change. It keeps apply
// idempotent without trusting whatever else could be on that branch.
func (o Options) committed(ctx context.Context, owner, name, branch string, p codeagent.Proposal) (string, bool) {
	d, err := o.Repos.Show(ctx, owner, name, branch)
	if err != nil || d.Parent != p.BaseCommit {
		return "", false
	}
	deleted := map[string]bool{}
	for _, f := range p.Deletes {
		deleted[f] = true
	}
	for _, f := range d.Files {
		_, wrote := p.Files[f.Path]
		if !wrote && !deleted[f.Path] || f.OldPath != "" && !deleted[f.OldPath] && f.OldPath != f.Path {
			return "", false
		}
	}
	for f, want := range p.Files {
		if got, err := o.Repos.Blob(ctx, owner, name, d.SHA, f); err != nil || string(got) != want {
			return "", false
		}
	}
	for f := range deleted {
		if _, err := o.Repos.Blob(ctx, owner, name, d.SHA, f); err == nil {
			return "", false
		}
	}
	return d.SHA, true
}
