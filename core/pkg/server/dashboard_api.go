package server

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/engagements"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/gitserver"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/lifecycle"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/pipelinefile"
)

// environmentCost is the estimated monthly cost of what is live in one
// environment, next to the budget in that release's own pipeline file.
type environmentCost struct {
	Repo        string  `json:"repo"`
	Environment string  `json:"environment"`
	Monthly     float64 `json:"monthly"`
	Limit       float64 `json:"limit,omitempty"` // 0 = no monthly limit found
	Currency    string  `json:"currency"`
}

// engagementBoard is one engagement on the dashboard.
type engagementBoard struct {
	engagementCard
	engagements.Summary
	Approvals []lifecycle.InboxItem `json:"approvals"`
	Costs     []environmentCost     `json:"costs"`
}

// registerDashboard serves the dashboard: every engagement's stories,
// agreements, waiting approvals and cost in one reply. Read only.
func (o Options) registerDashboard(mux *http.ServeMux) {
	es := o.Engagements
	if es == nil {
		return
	}
	mux.Handle("GET /api/fde/dashboard", o.Auth.Require(o.guard(jsonOnly(func(w http.ResponseWriter, r *http.Request) {
		var inbox []lifecycle.InboxItem
		var live []lifecycle.RepoOverview
		if o.Lifecycle != nil {
			inbox, live = o.roleInbox(login(r), o.Lifecycle.Inbox(login(r))), o.Lifecycle.Overview()
		}
		out := []engagementBoard{}
		for _, e := range es.List() {
			sum, err := es.Summary(e.ID)
			if err != nil {
				writeJSON(w, engCode(err), errBody(err.Error()))
				return
			}
			b := engagementBoard{engagementCard: o.card(e, time.Now()), Summary: sum, Approvals: []lifecycle.InboxItem{}, Costs: []environmentCost{}}
			mine := map[string]bool{}
			for _, rp := range e.Repos {
				mine[rp] = true
			}
			for _, it := range inbox {
				if mine[strings.TrimPrefix(it.Deployment.Repo, gitserver.SourcePrefix)] {
					b.Approvals = append(b.Approvals, it)
				}
			}
			for _, ro := range live {
				if mine[strings.TrimPrefix(ro.Repo, gitserver.SourcePrefix)] {
					b.Costs = append(b.Costs, o.liveCosts(r.Context(), ro)...)
				}
			}
			out = append(out, b)
		}
		writeJSON(w, http.StatusOK, out)
	}))))
}

// liveCosts returns the sealed cost estimate of each environment's current
// deployment. Environments without an estimate are left out.
func (o Options) liveCosts(ctx context.Context, ro lifecycle.RepoOverview) []environmentCost {
	var out []environmentCost
	if o.Engine == nil {
		return out
	}
	for _, es := range ro.Envs {
		if es.Current == nil {
			continue
		}
		run, ok := o.Engine.Store().Get(es.Current.RunID)
		if !ok || run.Cost == nil {
			continue
		}
		out = append(out, environmentCost{Repo: strings.TrimPrefix(ro.Repo, gitserver.SourcePrefix), Environment: es.Environment,
			Monthly: run.Cost.After, Currency: run.Cost.Currency, Limit: o.monthlyLimit(ctx, ro.Repo, es.Current.Commit, es.Environment)})
	}
	return out
}

// monthlyLimit reads the budget for env from a hosted repository's pipeline
// file at commit; 0 when there is none.
func (o Options) monthlyLimit(ctx context.Context, repo, commit, env string) float64 {
	full, hosted := strings.CutPrefix(repo, gitserver.SourcePrefix)
	owner, name, ok := strings.Cut(full, "/")
	if !hosted || !ok || o.Repos == nil {
		return 0
	}
	for _, p := range pipelinefile.Names {
		raw, err := o.Repos.Blob(ctx, owner, name, commit, p)
		if err != nil {
			continue
		}
		f, err := pipelinefile.Parse(raw)
		if err != nil {
			return 0
		}
		rs, err := f.For(env)
		if err != nil {
			return 0
		}
		return rs.Budget.MonthlyLimit
	}
	return 0
}
