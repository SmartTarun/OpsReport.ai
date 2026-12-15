package assistant

import (
	"fmt"
	"sort"
	"strings"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/engagements"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/gitserver"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/lifecycle"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/pipeline"
)

// Fact is one piece of live delivery data given to the assistant.
type Fact struct {
	ID    string `json:"id"` // L1, L2, ...
	Title string `json:"title"`
	Text  string `json:"text"`
}

// FactSource reads the live delivery record. Any field may be nil.
type FactSource struct {
	Lifecycle *lifecycle.Service
	Runs      *pipeline.Store
}

// repoName normalises a release identity ("hosted:acme/x") to owner/name.
func repoName(r string) string { return strings.TrimPrefix(r, gitserver.SourcePrefix) }

func short(c string) string {
	if len(c) > 7 {
		return c[:7]
	}
	return c
}

// For returns facts about the engagement's repositories, newest first.
func (f FactSource) For(e engagements.Engagement) []Fact {
	mine := map[string]bool{}
	for _, r := range e.Repos {
		mine[r] = true
	}
	var out []Fact
	add := func(title, format string, a ...any) {
		out = append(out, Fact{ID: fmt.Sprintf("L%d", len(out)+1), Title: title, Text: fmt.Sprintf(format, a...)})
	}
	if f.Lifecycle != nil {
		for _, ro := range f.Lifecycle.Overview() {
			if !mine[repoName(ro.Repo)] {
				continue
			}
			var parts []string
			for _, es := range ro.Envs {
				switch {
				case es.Latest == nil:
					parts = append(parts, es.Environment+": not deployed")
				case es.Current != nil && es.Latest.ID == es.Current.ID:
					parts = append(parts, fmt.Sprintf("%s: live at %s", es.Environment, short(es.Current.Commit)))
				case es.Current != nil:
					parts = append(parts, fmt.Sprintf("%s: live at %s, newer %s is %s", es.Environment, short(es.Current.Commit), short(es.Latest.Commit), strings.ReplaceAll(string(es.Latest.Status), "_", " ")))
				default:
					parts = append(parts, fmt.Sprintf("%s: %s is %s", es.Environment, short(es.Latest.Commit), strings.ReplaceAll(string(es.Latest.Status), "_", " ")))
				}
			}
			add("Environments of "+repoName(ro.Repo), "%s (lifecycle %s)", strings.Join(parts, "; "), ro.Lifecycle)
		}
		for _, d := range f.Lifecycle.Deployments(func(d lifecycle.Deployment) bool {
			return d.Status == lifecycle.AwaitingApproval && mine[repoName(d.Repo)]
		}) {
			add("Awaiting sign-off: "+d.Environment, "Release %s of %s (%s) is waiting for %d approval(s) before it can go to %s; %d received so far, requested by %s.",
				d.ReleaseID, repoName(d.Repo), short(d.Commit), d.Required, d.Environment, len(d.Approvers), d.RequestedBy)
		}
	}
	if f.Runs != nil {
		runs := f.Runs.List()
		sort.Slice(runs, func(i, j int) bool { return runs[i].CreatedAt.After(runs[j].CreatedAt) })
		n := 0
		for _, r := range runs {
			if !mine[repoName(r.Repo)] || n >= 3 {
				continue
			}
			n++
			env := r.Environment
			if env == "" {
				env = "default"
			}
			var b strings.Builder
			fmt.Fprintf(&b, "Deployment run %s of %s at %s to %s: %s", r.ID, repoName(r.Repo), short(r.Commit), env, strings.ReplaceAll(string(r.Status), "_", " "))
			if r.Reason != "" {
				fmt.Fprintf(&b, " (%s)", r.Reason)
			}
			b.WriteString(".")
			denied := 0
			for _, p := range r.Policies {
				if p.Decision != "allow" {
					denied++
					fmt.Fprintf(&b, " Policy %s (%s) denied: %s.", p.ID, p.Category, strings.Join(p.Violations, "; "))
				}
			}
			if len(r.Policies) > 0 && denied == 0 {
				fmt.Fprintf(&b, " All %d compliance policies passed.", len(r.Policies))
			}
			if r.Cost != nil {
				fmt.Fprintf(&b, " Estimated monthly cost %.2f %s (change %+.2f).", r.Cost.After, r.Cost.Currency, r.Cost.Delta)
			}
			if v := r.Verification; v != nil {
				if v.Healthy {
					b.WriteString(" Health checks passed after release.")
				} else {
					b.WriteString(" Health checks failed after release.")
				}
			}
			add("Latest deployment run", "%s", b.String())
		}
	}
	return out
}
