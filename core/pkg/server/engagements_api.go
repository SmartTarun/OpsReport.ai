package server

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/assistant"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/deck"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/engagements"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/gitserver"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/lifecycle"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/pipeline"
)

func engCode(err error) int {
	switch {
	case errors.Is(err, engagements.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, engagements.ErrInvalid), errors.Is(err, engagements.ErrUnsupported):
		return http.StatusBadRequest
	case errors.Is(err, engagements.ErrState):
		return http.StatusConflict
	case errors.Is(err, engagements.ErrSelfSignOff), errors.Is(err, engagements.ErrNotSample):
		return http.StatusForbidden
	}
	return gitCode(err)
}

// engagementCard is an engagement with the counts the FDE home shows.
type engagementCard struct {
	engagements.Engagement
	DaysToGoLive     *int                   `json:"daysToGoLive,omitempty"`
	Documents        int                    `json:"documents"`
	Requirements     int                    `json:"requirements"`
	SignedOff        int                    `json:"signedOff"`
	MustOpen         int                    `json:"mustOpen"`
	DraftDeliverable int                    `json:"draftDeliverables"`
	AwaitingApproval int                    `json:"awaitingApproval"`
	AwaitingCustomer int                    `json:"awaitingCustomer"` // delivered, not yet signed off
	Decks            int                    `json:"decks"`
	Proposed         int                    `json:"proposed"` // requirements not yet agreed
	Unsent           int                    `json:"unsent"`   // delivered since the team last asked the customer
	Scope            engagements.ScopeState `json:"scope"`
}

func (o Options) card(e engagements.Engagement, now time.Time) engagementCard {
	es := o.Engagements
	c := engagementCard{Engagement: e, Documents: len(es.Documents(e.ID))}
	if t, err := time.Parse("2006-01-02", e.GoLive); err == nil {
		d := int(t.Sub(now.Truncate(24*time.Hour)).Hours() / 24)
		c.DaysToGoLive = &d
	}
	reqs := es.Requirements(e.ID)
	for _, r := range engagements.AwaitingCustomer(reqs) {
		c.AwaitingCustomer++
		if e.SignOffRequestedAt == nil || r.UpdatedAt.After(*e.SignOffRequestedAt) {
			c.Unsent++
		}
	}
	c.Decks = len(es.Decks(e.ID))
	c.Scope = es.Scope(e.ID)
	for _, r := range reqs {
		c.Requirements++
		if r.Status == "proposed" {
			c.Proposed++
		}
		if r.Status == "signed-off" {
			c.SignedOff++
		}
		if r.Priority == "must" && r.Status != "delivered" && r.Status != "signed-off" {
			c.MustOpen++
		}
	}
	for _, d := range es.Deliverables(e.ID) {
		if d.Status == "draft" {
			c.DraftDeliverable++
		}
	}
	if o.Lifecycle != nil {
		mine := map[string]bool{}
		for _, r := range e.Repos {
			mine[r] = true
		}
		c.AwaitingApproval = len(o.Lifecycle.Deployments(func(d lifecycle.Deployment) bool {
			return d.Status == lifecycle.AwaitingApproval && mine[strings.TrimPrefix(d.Repo, gitserver.SourcePrefix)]
		}))
	}
	return c
}

func (o Options) reindex() {
	if o.Reindex != nil {
		o.Reindex()
	}
}

func validText(s string, n int) bool { return len(s) <= n && utf8.ValidString(s) }

// registerEngagements serves the FDE workspace: customer engagements, their
// documents and business requirements, the assistant, deliverables, the
// evidence pack and the FDE home ("My day").
func (o Options) registerEngagements(mux *http.ServeMux) {
	es := o.Engagements
	if es == nil {
		return
	}
	a := o.Auth
	api := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, a.Require(o.guard(jsonOnly(h)))) }
	fail := func(w http.ResponseWriter, err error) { writeJSON(w, engCode(err), errBody(err.Error())) }
	now := time.Now
	// A requirement linked to a release is delivered when that release is
	// live in its last environment. The customer still signs it off.
	if lc := o.Lifecycle; lc != nil {
		lc.OnFinished(func(d lifecycle.Deployment) {
			if d.Status != lifecycle.Succeeded {
				return
			}
			if n, err := lc.Next(d.ReleaseID); err == nil && n.Waiting == "done" {
				if len(es.MarkDelivered(d.ReleaseID, n.Detail)) > 0 {
					o.reindex()
				}
			}
		})
	}
	eng := func(w http.ResponseWriter, r *http.Request) (engagements.Engagement, bool) {
		e, ok := es.Get(r.PathValue("id"))
		if !ok {
			writeJSON(w, http.StatusNotFound, errBody("no such engagement"))
		}
		return e, ok
	}

	api("GET /api/engagements", func(w http.ResponseWriter, r *http.Request) {
		out := []engagementCard{}
		for _, e := range es.List() {
			if o.sees(login(r), e) {
				out = append(out, o.card(e, now()))
			}
		}
		writeJSON(w, http.StatusOK, out)
	})
	api("POST /api/engagements", func(w http.ResponseWriter, r *http.Request) {
		var in engagements.Engagement
		if !decode(w, r, &in) {
			return
		}
		in.Sample = false // only POST /api/engagements/sample makes the sample
		if err := o.checkSponsors(in.Sponsors); err != nil {
			fail(w, err)
			return
		}
		e, err := es.Create(in, login(r))
		if err != nil {
			fail(w, err)
			return
		}
		o.placeNewEngagement(login(r), e.ID, r.URL.Query().Get("team"))
		o.reindex()
		writeJSON(w, http.StatusCreated, e)
	})
	// The sample engagement: a filled-in workspace a new user can explore,
	// then delete in one click.
	api("POST /api/engagements/sample", func(w http.ResponseWriter, r *http.Request) {
		e, err := es.CreateSample(login(r))
		if err != nil {
			fail(w, err)
			return
		}
		o.placeNewEngagement(login(r), e.ID, r.URL.Query().Get("team"))
		o.reindex()
		writeJSON(w, http.StatusCreated, e)
	})
	api("DELETE /api/engagements/{id}", func(w http.ResponseWriter, r *http.Request) {
		if err := es.DeleteSample(r.PathValue("id"), login(r)); err != nil {
			fail(w, err)
			return
		}
		o.reindex()
		w.WriteHeader(http.StatusNoContent)
	})
	api("GET /api/engagements/{id}", func(w http.ResponseWriter, r *http.Request) {
		if e, ok := eng(w, r); ok {
			writeJSON(w, http.StatusOK, o.card(e, now()))
		}
	})
	api("PUT /api/engagements/{id}", func(w http.ResponseWriter, r *http.Request) {
		// The body may be what GET returned, counts and all: those read-only
		// fields are ignored, and a field nobody knows is still refused.
		var card engagementCard
		if !decode(w, r, &card) {
			return
		}
		in := card.Engagement
		if err := o.checkSponsors(in.Sponsors); err != nil {
			fail(w, err)
			return
		}
		e, err := es.Update(r.PathValue("id"), in, login(r))
		if err != nil {
			fail(w, err)
			return
		}
		o.reindex()
		writeJSON(w, http.StatusOK, e)
	})

	// Documents arrive as base64 inside JSON, so uploads keep the same CSRF
	// protection as every other write.
	api("GET /api/engagements/{id}/documents", func(w http.ResponseWriter, r *http.Request) {
		if e, ok := eng(w, r); ok {
			writeJSON(w, http.StatusOK, es.Documents(e.ID))
		}
	})
	api("POST /api/engagements/{id}/documents", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Name     string `json:"name"`
			Category string `json:"category"`
			Content  string `json:"contentBase64"`
		}
		if !decodeN(w, r, &in, engagements.MaxDocBytes*4/3+(64<<10)) {
			return
		}
		raw, err := base64.StdEncoding.DecodeString(in.Content)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, errBody("contentBase64 is not valid base64"))
			return
		}
		d, err := es.AddDocument(r.PathValue("id"), in.Name, in.Category, raw, login(r))
		if err != nil {
			fail(w, err)
			return
		}
		o.reindex()
		writeJSON(w, http.StatusCreated, d)
	})
	api("GET /api/engagements/{id}/documents/{doc}/text", func(w http.ResponseWriter, r *http.Request) {
		d, txt, err := es.DocumentText(r.PathValue("id"), r.PathValue("doc"))
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"document": d, "text": txt})
	})
	api("GET /api/engagements/{id}/documents/{doc}/file", func(w http.ResponseWriter, r *http.Request) {
		d, raw, err := es.DocumentFile(r.PathValue("id"), r.PathValue("doc"))
		if err != nil {
			fail(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", "attachment; filename="+strconv.Quote(d.Name))
		_, _ = w.Write(raw)
	})
	// Client presentation: the customer's look, the request for sign-off and
	// the decks generated from the engagement.
	api("PUT /api/engagements/{id}/brand", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Primary    string `json:"primary"`
			Accent     string `json:"accent"`
			HideCredit bool   `json:"hideCredit"`
		}
		if !decode(w, r, &in) {
			return
		}
		e, err := es.SetBrand(r.PathValue("id"), in.Primary, in.Accent, in.HideCredit, login(r))
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, e)
	})
	api("PUT /api/engagements/{id}/brand/logo", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Content string `json:"contentBase64"`
		}
		if !decodeN(w, r, &in, engagements.MaxLogoBytes*4/3+(16<<10)) {
			return
		}
		raw, err := base64.StdEncoding.DecodeString(in.Content)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, errBody("contentBase64 is not valid base64"))
			return
		}
		e, err := es.SetLogo(r.PathValue("id"), raw, login(r))
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, e)
	})
	api("GET /api/engagements/{id}/brand/logo", func(w http.ResponseWriter, r *http.Request) {
		raw, typ, err := es.Logo(r.PathValue("id"))
		if err != nil {
			fail(w, err)
			return
		}
		w.Header().Set("Content-Type", "image/"+typ)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write(raw)
	})
	api("POST /api/engagements/{id}/signoff-request", func(w http.ResponseWriter, r *http.Request) {
		e, n, err := es.RequestSignOff(r.PathValue("id"), login(r))
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"engagement": e, "requirements": n})
	})
	api("GET /api/engagements/{id}/decks", func(w http.ResponseWriter, r *http.Request) {
		if e, ok := eng(w, r); ok {
			writeJSON(w, http.StatusOK, es.Decks(e.ID))
		}
	})
	// The deck's slides with drafted speaker notes; with assistant set, the
	// model rewrites the notes (facts stay as drafted).
	api("POST /api/engagements/{id}/decks/outline", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Kind      string `json:"kind"`
			Assistant bool   `json:"assistant"`
		}
		if !decode(w, r, &in) {
			return
		}
		e, ok := eng(w, r)
		if !ok {
			return
		}
		out, err := es.DeckOutline(e.ID, in.Kind, o.deckInput(r.Context(), e, login(r), nil), login(r))
		if err != nil {
			fail(w, err)
			return
		}
		byModel := false
		if in.Assistant && o.Assistant != nil {
			out, byModel = o.Assistant.DeckNotes(r.Context(), e, out)
		}
		writeJSON(w, http.StatusOK, map[string]any{"slides": out, "byModel": byModel})
	})
	api("PUT /api/engagements/{id}/brand/template", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Name    string `json:"name"`
			Content string `json:"contentBase64"`
		}
		if !decodeN(w, r, &in, deck.MaxTemplateBytes*4/3+(16<<10)) {
			return
		}
		raw, err := base64.StdEncoding.DecodeString(in.Content)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, errBody("contentBase64 is not valid base64"))
			return
		}
		e, err := es.SetTemplate(r.PathValue("id"), in.Name, raw, login(r))
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, e)
	})
	api("POST /api/engagements/{id}/decks", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Kind  string   `json:"kind"`
			Notes []string `json:"notes"`
		}
		if !decodeN(w, r, &in, 256<<10) {
			return
		}
		e, ok := eng(w, r)
		if !ok {
			return
		}
		d, err := es.MakeDeck(e.ID, in.Kind, login(r), o.deckInput(r.Context(), e, login(r), in.Notes))
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, d)
	})
	api("GET /api/engagements/{id}/decks/{deck}/file", func(w http.ResponseWriter, r *http.Request) {
		d, raw, err := es.DeckFile(r.PathValue("id"), r.PathValue("deck"))
		if err != nil {
			fail(w, err)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.presentationml.presentation")
		w.Header().Set("Content-Disposition", "attachment; filename="+strconv.Quote(d.FileName))
		_, _ = w.Write(raw)
	})
	api("GET /api/engagements/{id}/search", func(w http.ResponseWriter, r *http.Request) {
		if e, ok := eng(w, r); ok {
			writeJSON(w, http.StatusOK, es.Search(e.ID, r.URL.Query().Get("q"), 10))
		}
	})

	// Key terms of every contract (lease, services agreement), each with the
	// clause it was read from, and what to check.
	api("GET /api/engagements/{id}/abstracts", func(w http.ResponseWriter, r *http.Request) {
		if e, ok := eng(w, r); ok {
			writeJSON(w, http.StatusOK, es.Abstracts(e.ID))
		}
	})
	api("GET /api/engagements/{id}/requirements", func(w http.ResponseWriter, r *http.Request) {
		if e, ok := eng(w, r); ok {
			writeJSON(w, http.StatusOK, o.linkStatus(es.Requirements(e.ID)))
		}
	})
	api("POST /api/engagements/{id}/requirements", func(w http.ResponseWriter, r *http.Request) {
		var in engagements.Requirement
		if !decode(w, r, &in) {
			return
		}
		q, err := es.AddRequirement(r.PathValue("id"), in, login(r))
		if err != nil {
			fail(w, err)
			return
		}
		o.reindex()
		writeJSON(w, http.StatusCreated, q)
	})
	api("PUT /api/engagements/{id}/requirements/{rid}", func(w http.ResponseWriter, r *http.Request) {
		var in engagements.Requirement
		if !decode(w, r, &in) {
			return
		}
		q, err := es.UpdateRequirement(r.PathValue("id"), r.PathValue("rid"), in, login(r))
		if err != nil {
			fail(w, err)
			return
		}
		// Linked to a release that is already live in its last environment:
		// it is delivered now, not at the release's next deployment.
		if lc := o.Lifecycle; lc != nil {
			for _, l := range q.Delivery {
				if l.Kind != "release" {
					continue
				}
				if n, err := lc.Next(l.Ref); err == nil && n.Waiting == "done" {
					es.MarkDelivered(l.Ref, n.Detail)
				}
			}
			for _, x := range es.Requirements(r.PathValue("id")) {
				if x.ID == q.ID {
					q = x
				}
			}
		}
		o.reindex()
		writeJSON(w, http.StatusOK, q)
	})
	type signIn struct {
		Decision string `json:"decision"`
		Comment  string `json:"comment"`
	}
	api("POST /api/engagements/{id}/requirements/{rid}/signoff", func(w http.ResponseWriter, r *http.Request) {
		var in signIn
		if !decode(w, r, &in) {
			return
		}
		if !validText(in.Comment, 2000) {
			writeJSON(w, http.StatusBadRequest, errBody("comment must be valid text up to 2000 bytes"))
			return
		}
		q, err := es.SignOffRequirement(r.PathValue("id"), r.PathValue("rid"), login(r), in.Decision, in.Comment)
		if err != nil {
			fail(w, err)
			return
		}
		o.reindex()
		writeJSON(w, http.StatusOK, q)
	})
	// The customer agrees (or sends back) the whole scope in one signed decision.
	api("POST /api/engagements/{id}/scope/signoff", func(w http.ResponseWriter, r *http.Request) {
		var in signIn
		if !decode(w, r, &in) {
			return
		}
		if !validText(in.Comment, 2000) {
			writeJSON(w, http.StatusBadRequest, errBody("comment must be valid text up to 2000 bytes"))
			return
		}
		e, err := es.SignOffScope(r.PathValue("id"), login(r), in.Decision, in.Comment)
		if err != nil {
			fail(w, err)
			return
		}
		o.reindex()
		writeJSON(w, http.StatusOK, o.card(e, now()))
	})

	// Assistant.
	as := o.Assistant
	if as != nil && as.RepoHas == nil && o.Repos != nil {
		as.RepoHas = func(ctx context.Context, full, dir, suffix string) bool {
			owner, name, ok := strings.Cut(full, "/")
			if !ok {
				return false
			}
			repo, err := o.Repos.Get(ctx, owner, name)
			if err != nil {
				return false
			}
			return o.repoHas(ctx, owner, name, repo.DefaultBranch, dir, suffix)
		}
	}
	api("GET /api/assistant/status", func(w http.ResponseWriter, r *http.Request) {
		if as == nil {
			writeJSON(w, http.StatusOK, assistant.Status{Mode: "off"})
			return
		}
		writeJSON(w, http.StatusOK, as.Status(r.Context()))
	})
	api("GET /api/engagements/{id}/chat", func(w http.ResponseWriter, r *http.Request) {
		if e, ok := eng(w, r); ok {
			writeJSON(w, http.StatusOK, es.Messages(e.ID, 200))
		}
	})
	api("POST /api/engagements/{id}/chat", func(w http.ResponseWriter, r *http.Request) {
		if as == nil {
			writeJSON(w, http.StatusServiceUnavailable, errBody("the assistant is turned off"))
			return
		}
		var in struct {
			Question string `json:"question"`
		}
		if !decode(w, r, &in) {
			return
		}
		m, err := as.Ask(r.Context(), r.PathValue("id"), login(r), in.Question)
		if err != nil {
			fail(w, err)
			return
		}
		if m.Deliverable != "" {
			o.reindex()
		}
		writeJSON(w, http.StatusOK, m)
	})

	// Deliverables: drafted by the assistant, signed off by a person, then
	// committed to a branch of the hosted repository for review.
	// Requirements the documents imply, for the team to accept into the scope.
	api("POST /api/engagements/{id}/requirements/suggest", func(w http.ResponseWriter, r *http.Request) {
		if as == nil {
			writeJSON(w, http.StatusServiceUnavailable, errBody("the assistant is turned off"))
			return
		}
		s, by, err := as.SuggestRequirements(r.Context(), r.PathValue("id"))
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"suggestions": s, "by": by})
	})
	api("GET /api/engagements/{id}/deliverables", func(w http.ResponseWriter, r *http.Request) {
		if e, ok := eng(w, r); ok {
			writeJSON(w, http.StatusOK, es.Deliverables(e.ID))
		}
	})
	api("POST /api/engagements/{id}/deliverables", func(w http.ResponseWriter, r *http.Request) {
		if as == nil {
			writeJSON(w, http.StatusServiceUnavailable, errBody("the assistant is turned off"))
			return
		}
		var in struct {
			Kind string `json:"kind"`
			Repo string `json:"repo"`
		}
		if !decode(w, r, &in) {
			return
		}
		e, ok := eng(w, r)
		if !ok {
			return
		}
		var d engagements.Deliverable
		var err error
		switch in.Kind {
		case "pipeline":
			if in.Repo == "" && len(e.Repos) > 0 {
				in.Repo = e.Repos[0]
			}
			d, err = as.DraftPipeline(r.Context(), e.ID, in.Repo, login(r))
		case "golive-plan":
			d, err = as.DraftGoLivePlan(r.Context(), e.ID, login(r))
		default:
			err = fmt.Errorf("%w: kind must be pipeline or golive-plan", engagements.ErrInvalid)
		}
		if err != nil {
			fail(w, err)
			return
		}
		o.reindex()
		writeJSON(w, http.StatusCreated, d)
	})
	api("POST /api/engagements/{id}/deliverables/{did}/signoff", func(w http.ResponseWriter, r *http.Request) {
		var in signIn
		if !decode(w, r, &in) {
			return
		}
		if !validText(in.Comment, 2000) {
			writeJSON(w, http.StatusBadRequest, errBody("comment must be valid text up to 2000 bytes"))
			return
		}
		d, err := es.SignOffDeliverable(r.PathValue("id"), r.PathValue("did"), login(r), in.Decision, in.Comment)
		if err != nil {
			fail(w, err)
			return
		}
		o.reindex()
		writeJSON(w, http.StatusOK, d)
	})
	api("POST /api/engagements/{id}/deliverables/{did}/apply", func(w http.ResponseWriter, r *http.Request) {
		e, ok := eng(w, r)
		if !ok {
			return
		}
		rp := o.Repos
		if rp == nil {
			writeJSON(w, http.StatusServiceUnavailable, errBody("built-in repositories are turned off"))
			return
		}
		d, err := es.Apply(e.ID, r.PathValue("did"), login(r), func(d engagements.Deliverable) (string, string, error) {
			full := d.Repo
			if full == "" && len(e.Repos) > 0 {
				full = e.Repos[0]
			}
			owner, name, ok := strings.Cut(full, "/")
			if !ok {
				return "", "", fmt.Errorf("%w: the engagement has no hosted repository", engagements.ErrInvalid)
			}
			repo, err := rp.Get(r.Context(), owner, name)
			if err != nil {
				return "", "", err
			}
			parent := ""
			if bs, err := rp.Branches(r.Context(), owner, name); err == nil {
				for _, b := range bs {
					if b.Name == repo.DefaultBranch {
						parent = b.Commit
					}
				}
			}
			branch := "assistant/" + d.ID
			sha, err := rp.Commit(r.Context(), gitserver.CommitRequest{Owner: owner, Name: name, Branch: branch, Parent: parent, Author: login(r),
				Message: fmt.Sprintf("%s\n\nDrafted by the Ops-release.ai assistant (%s) for engagement %s and signed off by %s.\nContent digest: %s",
					d.Title, d.GeneratedBy, e.ID, d.SignOff.By, d.Digest),
				Writes: o.deliverableWrites(r.Context(), owner, name, repo.DefaultBranch, parent, d)})
			return branch, sha, err
		})
		if err != nil {
			fail(w, err)
			return
		}
		o.reindex()
		writeJSON(w, http.StatusOK, d)
	})

	// Evidence pack: signed sign-offs re-verified, approvals of the
	// engagement's deployments, and the audit trail.
	// Merge a committed draft into the default branch: one commit that writes
	// the signed file there, which starts a release like any push.
	api("POST /api/engagements/{id}/deliverables/{did}/merge", func(w http.ResponseWriter, r *http.Request) {
		e, ok := eng(w, r)
		if !ok {
			return
		}
		rp := o.Repos
		if rp == nil {
			writeJSON(w, http.StatusServiceUnavailable, errBody("built-in repositories are turned off"))
			return
		}
		d, err := es.Merge(e.ID, r.PathValue("did"), login(r), func(d engagements.Deliverable) (string, error) {
			full := d.Repo
			if full == "" && len(e.Repos) > 0 {
				full = e.Repos[0]
			}
			owner, name, ok := strings.Cut(full, "/")
			if !ok {
				return "", fmt.Errorf("%w: the engagement has no hosted repository", engagements.ErrInvalid)
			}
			repo, err := rp.Get(r.Context(), owner, name)
			if err != nil {
				return "", err
			}
			parent := ""
			if bs, err := rp.Branches(r.Context(), owner, name); err == nil {
				for _, b := range bs {
					if b.Name == repo.DefaultBranch {
						parent = b.Commit
					}
				}
			}
			return rp.Commit(r.Context(), gitserver.CommitRequest{Owner: owner, Name: name, Branch: repo.DefaultBranch, Parent: parent, Author: login(r),
				Message: fmt.Sprintf("Merge %s: %s\n\nReviewed on branch %s (commit %s), signed off by %s, merged by %s.\nContent digest: %s",
					d.AppliedBranch, d.Title, d.AppliedBranch, d.AppliedCommit, d.SignOff.By, login(r), d.Digest),
				Writes: o.deliverableWrites(r.Context(), owner, name, repo.DefaultBranch, parent, d)})
		})
		if err != nil {
			fail(w, err)
			return
		}
		o.reindex()
		writeJSON(w, http.StatusOK, d)
	})
	api("GET /api/engagements/{id}/evidence", func(w http.ResponseWriter, r *http.Request) {
		ev, err := es.Evidence(r.PathValue("id"))
		if err != nil {
			fail(w, err)
			return
		}
		out := map[string]any{"evidence": ev, "deployments": []lifecycle.Deployment{}, "runs": []pipeline.PolicySummary{}}
		mine := map[string]bool{}
		for _, rp := range ev.Engagement.Repos {
			mine[rp] = true
		}
		if o.Lifecycle != nil {
			out["deployments"] = o.Lifecycle.Deployments(func(d lifecycle.Deployment) bool { return mine[strings.TrimPrefix(d.Repo, gitserver.SourcePrefix)] })
		}
		if o.Engine != nil {
			type runEvidence struct {
				ID, Environment, Commit, Status, BundleDigest string
				Policies                                      []pipeline.PolicySummary
				Kind                                          string                   `json:"Kind,omitempty"`
				Release                                       string                   `json:"Release,omitempty"`
				Package                                       *pipeline.PackageSummary `json:"Package,omitempty"` // app runs: the sealed, attested build
			}
			var runs []runEvidence
			for _, rn := range o.Engine.Store().List() {
				if mine[strings.TrimPrefix(rn.Repo, gitserver.SourcePrefix)] && rn.BundleDigest != "" {
					var pkg *pipeline.PackageSummary
					if rn.Package != nil {
						p := *rn.Package
						p.Steps = nil // outputs are on the run; the evidence keeps the digest and results
						pkg = &p
					}
					runs = append(runs, runEvidence{rn.ID, rn.Environment, rn.Commit, string(rn.Status), rn.BundleDigest, rn.Policies, rn.Kind, rn.ReleaseID, pkg})
				}
			}
			sort.Slice(runs, func(i, j int) bool { return runs[i].ID > runs[j].ID })
			out["runs"] = runs
		}
		// The cloud agent's newest scan of each environment, signed, and the
		// hosting estimate the scope was costed with.
		out["scans"] = o.lastScans(r.Context(), ev.Engagement.ID)
		if adv := o.lastAdvice(r.Context(), ev.Engagement.ID); adv != nil && len(adv.Options) > 0 {
			out["hostingEstimate"] = map[string]any{"recommended": adv.Options[0].Label, "pattern": adv.Options[0].Pattern, "region": adv.Options[0].Region,
				"monthly": adv.Options[0].Monthly, "monthlyOptimized": adv.Options[0].Optimized, "currency": adv.Currency, "budget": adv.Budget}
		}
		if r.URL.Query().Get("download") == "1" {
			w.Header().Set("Content-Disposition", "attachment; filename="+strconv.Quote("evidence-"+ev.Engagement.ID+".json"))
		}
		writeJSON(w, http.StatusOK, out)
	})

	// FDE home: what needs me today.
	api("GET /api/fde/today", func(w http.ResponseWriter, r *http.Request) {
		cards := []engagementCard{}
		for _, e := range es.List() {
			if o.sees(login(r), e) {
				cards = append(cards, o.card(e, now()))
			}
		}
		out := map[string]any{"engagements": cards, "approvals": []lifecycle.InboxItem{}, "runs": []pipeline.Run{}}
		if o.Lifecycle != nil {
			out["approvals"] = o.inbox(login(r))
		}
		if o.Engine != nil && !o.Roles.Customer(login(r)) {
			runs := o.Engine.Store().List()
			sort.Slice(runs, func(i, j int) bool { return runs[i].CreatedAt.After(runs[j].CreatedAt) })
			if len(runs) > 6 {
				runs = runs[:6]
			}
			out["runs"] = runs
		}
		if as != nil {
			out["assistant"] = as.Status(r.Context())
		} else {
			out["assistant"] = assistant.Status{Mode: "off"}
		}
		writeJSON(w, http.StatusOK, out)
	})
}

// deliveryFacts is where each of the engagement's repositories stands in
// each environment, in the customer's words.
// linkStatus fills in where each linked release or repository is now.
func (o Options) linkStatus(rs []engagements.Requirement) []engagements.Requirement {
	if o.Lifecycle == nil {
		return rs
	}
	var ov []lifecycle.RepoOverview
	for i := range rs {
		links := append([]engagements.DeliveryLink(nil), rs[i].Delivery...)
		for j := range links {
			l := &links[j]
			switch l.Kind {
			case "release":
				if n, err := o.Lifecycle.Next(l.Ref); err == nil {
					l.Status, l.Live = n.Detail, n.Waiting == "done"
				} else {
					l.Status = "no such release"
				}
			case "repo":
				if ov == nil {
					ov = o.Lifecycle.Overview()
				}
				l.Status = "not released yet"
				for _, ro := range ov {
					if strings.TrimPrefix(ro.Repo, gitserver.SourcePrefix) != l.Ref || len(ro.Envs) == 0 {
						continue
					}
					last := ro.Envs[len(ro.Envs)-1]
					if last.Current != nil {
						l.Status, l.Live = "live in "+last.Environment+" ("+last.Current.ReleaseID+")", true
					} else {
						l.Status = "not live in " + last.Environment + " yet"
					}
				}
			}
		}
		rs[i].Delivery = links
	}
	return rs
}

func (o Options) deliveryFacts(e engagements.Engagement) []engagements.DeliveryFact {
	out := []engagements.DeliveryFact{}
	if o.Lifecycle == nil {
		return out
	}
	mine := map[string]bool{}
	for _, r := range e.Repos {
		mine[r] = true
	}
	words := map[lifecycle.Status]string{lifecycle.AwaitingApproval: "waiting for approval"}
	for _, ro := range o.Lifecycle.Overview() {
		repo := strings.TrimPrefix(ro.Repo, gitserver.SourcePrefix)
		if !mine[repo] {
			continue
		}
		for _, env := range ro.Envs {
			d := env.Current
			status := "live"
			if env.Latest != nil && (d == nil || env.Latest.ID != d.ID) && env.Latest.Status == lifecycle.AwaitingApproval {
				d, status = env.Latest, words[lifecycle.AwaitingApproval]
			}
			if d == nil {
				out = append(out, engagements.DeliveryFact{Repo: repo, Environment: env.Environment, Status: "not deployed"})
				continue
			}
			v := d.Commit
			if len(v) > 7 {
				v = v[:7]
			}
			out = append(out, engagements.DeliveryFact{Repo: repo, Environment: env.Environment, Version: v, Status: status, At: d.UpdatedAt})
		}
	}
	return out
}

// repoHas reports whether a hosted repository's ref holds a file ending in
// suffix directly in dir.
func (o *Options) repoHas(ctx context.Context, owner, name, ref, dir, suffix string) bool {
	if o.Repos == nil || ref == "" {
		return false
	}
	es, err := o.Repos.Tree(ctx, owner, name, ref, dir)
	if err != nil {
		return false
	}
	for _, e := range es {
		if e.Type == "blob" && strings.HasSuffix(e.Name, suffix) {
			return true
		}
	}
	return false
}

// deliverableWrites is the drafted file plus, for a pipeline, the starter
// Terraform and policies it needs that the default branch does not have.
func (o *Options) deliverableWrites(ctx context.Context, owner, name, branch, head string, d engagements.Deliverable) map[string]string {
	w := map[string]string{d.Path: d.Content}
	if d.Kind != "pipeline" || head == "" && branch == "" {
		return w
	}
	st, err := assistant.StarterFiles(d.Content, func(dir, suffix string) bool {
		return head != "" && o.repoHas(ctx, owner, name, branch, dir, suffix)
	})
	if err != nil {
		return w
	}
	for p, c := range st {
		w[p] = c
	}
	return w
}
