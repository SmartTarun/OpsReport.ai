package fleet

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/agents"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/cloudagent"
)

// Environment is one customer environment's latest cloud agent report.
type Environment struct {
	Tenant string            `json:"tenant"` // customer or engagement
	Name   string            `json:"name"`   // dev | staging | prod ...
	Report cloudagent.Report `json:"report"`
}

// EnvScore is one environment's place in the fleet.
type EnvScore struct {
	Tenant   string  `json:"tenant"`
	Name     string  `json:"name"`
	Score    int     `json:"score"`
	Critical int     `json:"critical"` // unaccepted critical security + vulnerability findings
	Savings  float64 `json:"monthlySavings"`
}

// Recurring is a rule that fires in several environments: fix it once, in
// the shared module or golden image, instead of tenant by tenant.
type Recurring struct {
	Rule         string   `json:"rule"`
	Title        string   `json:"title"`
	Severity     string   `json:"severity"`
	Environments []string `json:"environments"` // tenant/name
	Savings      float64  `json:"monthlySavings,omitempty"`
}

// Incident is the same kind of anomaly in several tenants on the same day:
// more likely a shared cause (a provider incident, a bad shared module, a
// pricing change) than one customer's problem.
type Incident struct {
	Rule    string   `json:"rule"`
	Day     string   `json:"day"`
	Tenants []string `json:"tenants"`
}

// Posture is the fleet-wide view across tenants. Enterprise edition.
type Posture struct {
	Environments int         `json:"environments"`
	Tenants      int         `json:"tenants"`
	AverageScore int         `json:"averageScore"`
	Critical     int         `json:"critical"`
	Savings      float64     `json:"monthlySavings"`
	Currency     string      `json:"currency"`
	Worst        []EnvScore  `json:"worst"`     // lowest scores first, up to 10
	Recurring    []Recurring `json:"recurring"` // rules in 2+ environments, most severe then most widespread first
	Incidents    []Incident  `json:"incidents"`
	Unsigned     []string    `json:"unsignedOrStale,omitempty"`
}

// Summarize builds the fleet view. It only reads the reports.
func Summarize(envs []Environment) Posture {
	p := Posture{Worst: []EnvScore{}, Recurring: []Recurring{}, Incidents: []Incident{}}
	tenants := map[string]bool{}
	rec := map[string]*Recurring{}
	inc := map[string]map[string]bool{}
	total := 0
	for _, e := range envs {
		tenants[e.Tenant] = true
		id := e.Tenant + "/" + e.Name
		r := e.Report
		if p.Currency == "" {
			p.Currency = r.Summary.Currency
		}
		s := EnvScore{Tenant: e.Tenant, Name: e.Name, Score: r.Score, Savings: r.Summary.MonthlySavings}
		seen := map[string]bool{}
		for _, f := range r.Findings {
			if f.Accepted {
				continue
			}
			if (f.Category == cloudagent.Security || f.Category == cloudagent.Vulnerability) && f.Severity == cloudagent.Critical {
				s.Critical++
			}
			if f.Category == cloudagent.Anomaly {
				day := ""
				if i := strings.Index(f.Detail, "On "); i == 0 {
					if j := strings.Index(f.Detail[3:], " "+f.Resource); j > 0 {
						day = f.Detail[3 : 3+j]
					}
				}
				if day != "" {
					k := f.Rule + "|" + day
					if inc[k] == nil {
						inc[k] = map[string]bool{}
					}
					inc[k][e.Tenant] = true
				}
				continue
			}
			if seen[f.Rule] {
				continue
			}
			seen[f.Rule] = true
			x := rec[f.Rule]
			if x == nil {
				x = &Recurring{Rule: f.Rule, Title: f.Title, Severity: f.Severity}
				rec[f.Rule] = x
			}
			x.Environments = append(x.Environments, id)
			x.Savings += f.MonthlySaving
			if cloudagent.SeverityRank(f.Severity) > cloudagent.SeverityRank(x.Severity) {
				x.Severity = f.Severity
			}
		}
		p.Critical += s.Critical
		p.Savings += s.Savings
		total += r.Score
		p.Worst = append(p.Worst, s)
	}
	p.Environments, p.Tenants = len(envs), len(tenants)
	if len(envs) > 0 {
		p.AverageScore = int(math.Round(float64(total) / float64(len(envs))))
	}
	p.Savings = math.Round(p.Savings*100) / 100
	sort.SliceStable(p.Worst, func(i, j int) bool {
		if p.Worst[i].Score != p.Worst[j].Score {
			return p.Worst[i].Score < p.Worst[j].Score
		}
		return p.Worst[i].Tenant+p.Worst[i].Name < p.Worst[j].Tenant+p.Worst[j].Name
	})
	if len(p.Worst) > 10 {
		p.Worst = p.Worst[:10]
	}
	for _, x := range rec {
		if len(x.Environments) >= 2 {
			sort.Strings(x.Environments)
			x.Savings = math.Round(x.Savings*100) / 100
			p.Recurring = append(p.Recurring, *x)
		}
	}
	sort.SliceStable(p.Recurring, func(i, j int) bool {
		a, b := p.Recurring[i], p.Recurring[j]
		if ra, rb := cloudagent.SeverityRank(a.Severity), cloudagent.SeverityRank(b.Severity); ra != rb {
			return ra > rb
		}
		if len(a.Environments) != len(b.Environments) {
			return len(a.Environments) > len(b.Environments)
		}
		return a.Rule < b.Rule
	})
	for k, ts := range inc {
		if len(ts) < 2 {
			continue
		}
		rule, day, _ := strings.Cut(k, "|")
		var list []string
		for t := range ts {
			list = append(list, t)
		}
		sort.Strings(list)
		p.Incidents = append(p.Incidents, Incident{Rule: rule, Day: day, Tenants: list})
	}
	sort.Slice(p.Incidents, func(i, j int) bool {
		return p.Incidents[i].Rule+p.Incidents[i].Day < p.Incidents[j].Rule+p.Incidents[j].Day
	})
	return p
}

// Card registers the fleet skill in the agent registry. The caller (the
// server, after its RBAC check) decides which tenants' reports are passed in:
// the skill never looks tenants up by itself, so it cannot widen access.
func Card() agents.Card {
	return agents.Card{
		Name:        "fleet",
		Description: "Fleet view across customers: worst environments, issues that recur across tenants, shared incidents.",
		Edition:     "enterprise",
		Skills: []agents.Skill{{
			Name: "fleet.posture", Description: "Summarize cloud agent reports across tenants.",
			Input: map[string]string{"environments": "[{tenant, name, report}]"}, Output: "Posture",
			Run: func(_ context.Context, c agents.Call) (any, error) {
				var in struct {
					Environments []Environment `json:"environments"`
				}
				if err := c.Decode(&in); err != nil {
					return nil, err
				}
				if len(in.Environments) == 0 {
					return nil, fmt.Errorf("%w: give at least one environment", agents.ErrInput)
				}
				return Summarize(in.Environments), nil
			},
		}},
	}
}
