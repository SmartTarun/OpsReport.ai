package assistant

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/engagements"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/modules"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/pipelinefile"
)

// corpus is the text drafting works from, with where each part came from.
type corpus struct {
	reqs  []engagements.Requirement
	docs  map[string]string // document name -> text
	order []string          // document names in reading order; nil sorts by name
}

func (a *Assistant) corpus(eid string) corpus {
	c := corpus{reqs: a.Eng.Requirements(eid), docs: map[string]string{}}
	for _, d := range a.Eng.Documents(eid) {
		if _, txt, err := a.Eng.DocumentText(eid, d.ID); err == nil {
			c.docs[d.Name] = txt
		}
	}
	return c
}

func reqText(r engagements.Requirement) string {
	return r.Title + ". " + r.Detail + ". " + strings.Join(r.Acceptance, ". ")
}

// cite returns the ids of requirements (and names of documents) mentioning re.
func (c corpus) cite(re *regexp.Regexp) []string {
	var out []string
	for _, r := range c.reqs {
		if re.MatchString(reqText(r)) {
			out = append(out, r.ID)
		}
	}
	names := make([]string, 0, len(c.docs))
	for n := range c.docs {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if re.MatchString(c.docs[n]) {
			out = append(out, n)
		}
	}
	return out
}

func (c corpus) find(re *regexp.Regexp) []string {
	for _, r := range c.reqs {
		if m := re.FindStringSubmatch(reqText(r)); m != nil {
			return m
		}
	}
	names := make([]string, 0, len(c.docs))
	for n := range c.docs {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if m := re.FindStringSubmatch(c.docs[n]); m != nil {
			return m
		}
	}
	return nil
}

var (
	reNetwork  = regexp.MustCompile(`(?i)\b(vpc|network|subnets?|private (link|network)|segmentation)\b`)
	reDatabase = regexp.MustCompile(`(?i)\b(database|postgres(ql)?|rds|sql|data store)\b`)
	reWAF      = regexp.MustCompile(`(?i)\b(waf|web application firewall|rate[- ]limit(ing|ed)?|ddos|abusive)\b`)
	reEncrypt  = regexp.MustCompile(`(?i)\b(encrypt(ed|ion)?|kms|aes-?256)\b`)
	reBudget   = regexp.MustCompile(`(?i)budget[^0-9$€£]{0,40}(?:usd|\$|€|£)?\s*([0-9][0-9,]*(?:\.[0-9]+)?)\s*(k\b|thousand)?`)
	reLatency  = regexp.MustCompile(`(?i)(p9[059]|latency)[^0-9]{0,30}([0-9]+(?:\.[0-9]+)?)\s*(ms|milliseconds|s|seconds)\b`)
	reRegion   = regexp.MustCompile(`\b((?:us|eu|ap|ca|sa|me|af|il)-(?:north|south|east|west|central|northeast|southeast|northwest|southwest)-[1-9])\b`)
	reErrRate  = regexp.MustCompile(`(?i)error[- ]rate[^0-9]{0,30}([0-9]+(?:\.[0-9]+)?)\s*%`)
	reURL      = regexp.MustCompile(`https://[A-Za-z0-9.-]+\.[A-Za-z]{2,}(?:/[A-Za-z0-9._/-]*)?`)
	reYAML     = regexp.MustCompile("(?s)```(?:ya?ml)?\\s*\\n(.*?)```")
)

// plan is what the rules derived from the requirements.
type plan struct {
	name     string
	mods     []modules.Module // to use, from the catalog
	missing  []string         // suggested modules not in the catalog
	network  bool
	database bool
	waf      bool
	encrypt  bool
	budget   float64
	region   string
	pct      string  // latency percentile: p90, p95 or p99
	latency  float64 // seconds
	errRate  float64 // fraction
	url      string
	cites    map[string][]string
}

func (a *Assistant) derive(ctx context.Context, e engagements.Engagement, c corpus) plan {
	p := plan{name: engagements.Slug(e.Name), cites: map[string][]string{}}
	note := func(k string, re *regexp.Regexp) bool {
		ids := c.cite(re)
		p.cites[k] = ids
		return len(ids) > 0
	}
	p.network = note("network", reNetwork)
	p.database = note("database", reDatabase)
	p.waf = note("waf", reWAF)
	p.encrypt = note("encrypt", reEncrypt)
	if m := c.find(reBudget); m != nil {
		v, _ := strconv.ParseFloat(strings.ReplaceAll(m[1], ",", ""), 64)
		if m[2] != "" {
			v *= 1000
		}
		p.budget = v
		note("budget", reBudget)
	}
	if m := c.find(reRegion); m != nil {
		p.region = m[1]
		note("region", reRegion)
	}
	if m := c.find(reLatency); m != nil {
		v, _ := strconv.ParseFloat(m[2], 64)
		if strings.HasPrefix(strings.ToLower(m[3]), "m") {
			v /= 1000
		}
		p.latency, p.pct = v, "p95"
		if strings.HasPrefix(strings.ToLower(m[1]), "p") {
			p.pct = strings.ToLower(m[1])
		}
		note("latency", reLatency)
	}
	if m := c.find(reErrRate); m != nil {
		v, _ := strconv.ParseFloat(m[1], 64)
		p.errRate = v / 100
		note("errrate", reErrRate)
	}
	if m := c.find(reURL); m != nil {
		p.url = strings.TrimRight(m[0], ".") // a URL ending a sentence
	}
	var catalog []modules.Module
	if a.Modules != nil {
		catalog, _ = a.Modules(ctx)
	}
	byName := map[string]modules.Module{}
	for _, m := range catalog {
		byName[m.Name] = m
	}
	want := func(ok bool, names ...string) {
		if !ok {
			return
		}
		for _, n := range names {
			if m, ok := byName[n]; ok && m.Latest != "" {
				p.mods = append(p.mods, m)
				return
			}
		}
		p.missing = append(p.missing, names[0])
	}
	want(p.network || p.database, "vpc")
	want(p.database, "rds-postgres", "postgres", "rds")
	want(p.waf, "waf")
	return p
}

func comment(ids []string) string {
	if len(ids) == 0 {
		return ""
	}
	return "   # from " + strings.Join(ids, ", ")
}

func round(v float64) float64 { return math.Round(v*100) / 100 }

// rulesPipeline writes a .oprelease.yml from the derived plan. It is
// deterministic, so the same requirements always draft the same file.
func (a *Assistant) rulesPipeline(e engagements.Engagement, p plan) string {
	var b strings.Builder
	if a.SchemaURL != "" {
		fmt.Fprintf(&b, "# yaml-language-server: $schema=%s\n", a.SchemaURL)
	}
	fmt.Fprintf(&b, "# Drafted by the Ops-release.ai assistant for %s (%s) from the engagement's\n# business requirements and documents. Review, then sign off to commit.\n", e.Customer, e.Name)
	fmt.Fprintf(&b, "version: 1\nname: %s\n\ntrigger:\n  branches: [main]\n  paths: [\"infra/**\", \"policies/**\", \".oprelease.yml\"]\n\n", p.name)
	if p.region != "" {
		fmt.Fprintf(&b, "variables:\n  region: %s%s\n", p.region, comment(p.cites["region"]))
	} else {
		b.WriteString("variables:\n  region: us-east-1               # not in the documents: set the customer's region\n")
	}
	fmt.Fprintf(&b, "  tags: {customer: %q, engagement: %q}\n\n", e.Customer, e.ID)
	if len(p.mods) > 0 {
		b.WriteString("modules:                         # predefined modules (Modules page)\n")
		for _, m := range p.mods {
			fmt.Fprintf(&b, "  - name: %s\n    version: %s\n", m.Name, m.Latest)
		}
		b.WriteString("\n")
	}
	if len(p.missing) > 0 {
		fmt.Fprintf(&b, "# Suggested modules not yet in the catalog: %s\n\n", strings.Join(p.missing, ", "))
	}
	b.WriteString("workspaces:                      # applied in dependency order, one lease each\n")
	var deps []string
	if p.network || p.database {
		fmt.Fprintf(&b, "  - name: network\n    dir: infra/network%s\n", comment(p.cites["network"]))
		deps = append(deps, "network")
	}
	if p.database {
		fmt.Fprintf(&b, "  - name: database\n    dir: infra/database%s\n    dependsOn: [network]\n", comment(p.cites["database"]))
		deps = append(deps, "database")
	}
	b.WriteString("  - name: app\n    dir: infra/app\n")
	if len(deps) > 0 {
		fmt.Fprintf(&b, "    dependsOn: [%s]\n", strings.Join(deps, ", "))
	}
	b.WriteString("\nchecks:\n  - name: Terraform format\n    terraform: fmt\n  - name: Terraform validate\n    terraform: validate\n\n")
	b.WriteString("policies:                        # each result is a signed compliance attestation\n  dir: policies\n  rules:\n")
	b.WriteString("    - id: security.baseline\n      category: security\n      query: data.oprelease.security.deny\n")
	if p.encrypt {
		fmt.Fprintf(&b, "    - id: security.encryption-at-rest%s\n      category: security\n      query: data.oprelease.encryption.deny\n", comment(p.cites["encrypt"]))
	}
	b.WriteString("    - id: network.no-public-exposure\n      category: network\n      query: data.oprelease.network.deny\n")
	if p.waf {
		fmt.Fprintf(&b, "    - id: network.waf-in-front%s\n      category: network\n      query: data.oprelease.waf.deny\n", comment(p.cites["waf"]))
	}
	if p.budget > 0 {
		fmt.Fprintf(&b, "\ncost:                            # sealed as the signed cost.budget gate%s\n  monthlyLimit: %g\n  maxIncrease: %g\n",
			comment(p.cites["budget"]), round(p.budget), round(math.Max(50, math.Round(p.budget*0.1))))
	}
	url := p.url
	if url == "" {
		url = "https://" + p.name + ".example.com/healthz   # replace with the service URL"
	}
	b.WriteString("\nmonitoring:                      # unhealthy within the window -> automatic rollback\n  window: 3m\n  interval: 10s\n  consecutive: 3\n  probes:\n")
	fmt.Fprintf(&b, "    - name: Service health\n      type: http\n      url: %s\n", url)
	if p.errRate > 0 {
		fmt.Fprintf(&b, "    - name: Error rate under %g%%%s\n      type: prometheus\n      url: http://prometheus.monitoring:9090\n      query: sum(rate(http_requests_total{code=~\"5..\"}[5m])) / sum(rate(http_requests_total[5m]))\n      max: %g\n",
			p.errRate*100, comment(p.cites["errrate"]), p.errRate)
	}
	if p.latency > 0 {
		q := map[string]string{"p90": "0.90", "p95": "0.95", "p99": "0.99"}[p.pct]
		fmt.Fprintf(&b, "    - name: %s latency under %gms%s\n      type: prometheus\n      url: http://prometheus.monitoring:9090\n      query: histogram_quantile(%s, sum(rate(http_request_duration_seconds_bucket[5m])) by (le))\n      max: %g\n",
			p.pct, round(p.latency*1000), comment(p.cites["latency"]), q, p.latency)
	}
	return b.String()
}

func problems(err error) []string {
	if err == nil {
		return nil
	}
	var pe *pipelinefile.Error
	if errors.As(err, &pe) {
		var out []string
		for _, p := range pe.Problems {
			out = append(out, p.String())
		}
		return out
	}
	return []string{err.Error()}
}

// validate parses a drafted file and checks its modules exist.
func validate(content string, catalog map[string]bool) []string {
	f, err := pipelinefile.Parse([]byte(content))
	ps := problems(err)
	if err == nil && catalog != nil {
		for i, m := range f.Modules {
			if !catalog[m.Name] {
				ps = append(ps, fmt.Sprintf("modules[%d].name: %q is not in the module catalog", i, m.Name))
			}
		}
	}
	return ps
}

// facts are what a pipeline draft must carry from the documents: the text
// the file must contain, and how to say it to a person.
func (p plan) facts() [][3]string {
	var out [][3]string // {must contain, found as, cited from}
	cite := func(k string) string { return strings.Join(p.cites[k], ", ") }
	if p.region != "" {
		out = append(out, [3]string{"region: " + p.region, "Region " + p.region, cite("region")})
	}
	if p.budget > 0 {
		out = append(out, [3]string{fmt.Sprintf("monthlyLimit: %g", round(p.budget)), "Monthly budget " + thousands(round(p.budget)), cite("budget")})
	}
	if p.latency > 0 {
		out = append(out, [3]string{fmt.Sprintf("max: %g", p.latency), fmt.Sprintf("%s latency under %gms", p.pct, round(p.latency*1000)), cite("latency")})
	}
	return out
}

// checks compares the final file with the facts of the documents.
func (p plan) checks(content string) []string {
	var out []string
	for _, f := range p.facts() {
		if strings.Contains(content, f[0]) {
			out = append(out, f[1]+" from "+f[2])
		} else {
			out = append(out, "Differs from the documents: "+f[1]+" ("+f[2]+") is not in the draft")
		}
	}
	if p.region == "" {
		out = append(out, "Not in the documents: the AWS region. The draft uses us-east-1 until you set it.")
	}
	if p.budget == 0 {
		out = append(out, "Not in the documents: a monthly budget, so there is no cost gate.")
	}
	if p.url == "" {
		out = append(out, "Not in the documents: the service health URL. Replace the placeholder before go-live.")
	}
	return out
}

// factProblems are the documents' facts a model's file left out or changed.
func (p plan) factProblems(y string) []string {
	var out []string
	for _, f := range p.facts() {
		if !strings.Contains(y, f[0]) {
			out = append(out, "keep `"+f[0]+"`: it comes from "+f[2])
		}
	}
	return out
}

func (p plan) sources() []string {
	seen := map[string]bool{}
	var out []string
	keys := make([]string, 0, len(p.cites))
	for k := range p.cites {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		for _, id := range p.cites[k] {
			if !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
	}
	return out
}

// DraftPipeline drafts a .oprelease.yml for repo from the engagement's
// requirements and documents. With a model it asks the model and validates
// the result (one retry with the problems fed back); otherwise, or if the
// model's file still does not validate, it uses deterministic rules. The
// result is a draft deliverable that must be signed off before it is applied.
func (a *Assistant) DraftPipeline(ctx context.Context, eid, repo, by string) (engagements.Deliverable, error) {
	e, ok := a.Eng.Get(eid)
	if !ok {
		return engagements.Deliverable{}, engagements.ErrNotFound
	}
	c := a.corpus(eid)
	p := a.derive(ctx, e, c)
	var catalog map[string]bool
	if a.Modules != nil {
		if ms, err := a.Modules(ctx); err == nil {
			catalog = map[string]bool{}
			for _, m := range ms {
				catalog[m.Name] = true
			}
		}
	}
	content, gen := a.rulesPipeline(e, p), "rules"
	if a.Status(ctx).Mode == "model" {
		if y, ok := a.modelPipeline(ctx, e, c, p, content, catalog); ok {
			content, gen = y, modelName(ctx, a.LLM)
		}
	}
	checks := p.checks(content)
	if st, err := StarterFiles(content, func(dir, suffix string) bool {
		return a.RepoHas != nil && repo != "" && a.RepoHas(ctx, repo, dir, suffix)
	}); err == nil {
		if n := StarterNote(st); n != "" {
			checks = append(checks, n)
		}
	}
	return a.Eng.AddDeliverable(engagements.Deliverable{
		EngagementID: eid, Kind: "pipeline", Title: "Pipeline for " + e.Name, Content: content,
		Repo: repo, Path: ".oprelease.yml", Problems: validate(content, catalog), GeneratedBy: gen, Sources: p.sources(),
		Checks: checks,
	}, by)
}

func (a *Assistant) modelPipeline(ctx context.Context, e engagements.Engagement, c corpus, p plan, starter string, catalog map[string]bool) (string, bool) {
	var reqs strings.Builder
	for _, r := range c.reqs {
		fmt.Fprintf(&reqs, "- %s %s (%s): %s %s\n", r.ID, r.Title, r.Priority, r.Detail, strings.Join(r.Acceptance, "; "))
	}
	var mods []string
	for n := range catalog {
		mods = append(mods, n)
	}
	sort.Strings(mods)
	keep := "none"
	if fs := p.facts(); len(fs) > 0 {
		var k []string
		for _, f := range fs {
			k = append(k, "`"+f[0]+"`")
		}
		keep = strings.Join(k, ", ")
	}
	prompt := fmt.Sprintf(`Write an Ops-release.ai pipeline file (.oprelease.yml) for the customer engagement %q (%s).
Business requirements:
%s
Available predefined modules: %s.
Facts from the customer's documents that must stay exactly as written: %s.
Start from this valid draft and improve it so that it covers the requirements. Keep the same schema: only the keys used in the draft are allowed, policies must keep at least one security and one network rule, module versions must be exact.
Reply with the complete file in one yaml code block and nothing else.

%s`, e.Name, e.Customer, reqs.String(), strings.Join(mods, ", "), keep, "```yaml\n"+starter+"```")
	msgs := []ChatMessage{{Role: "system", Content: "You write Ops-release.ai pipeline files. Reply with one yaml code block."}, {Role: "user", Content: prompt}}
	for try := 0; try < 2; try++ {
		out, err := a.LLM.Chat(ctx, msgs)
		if err != nil {
			return "", false
		}
		y := out
		if m := reYAML.FindStringSubmatch(out); m != nil {
			y = m[1]
		}
		ps := append(validate(y, catalog), p.factProblems(y)...)
		if len(ps) == 0 {
			return y, true
		}
		msgs = append(msgs, ChatMessage{Role: "assistant", Content: out},
			ChatMessage{Role: "user", Content: "The file has these problems; reply with the corrected file only:\n- " + strings.Join(ps, "\n- ")})
	}
	return "", false
}

// DraftGoLivePlan drafts a go-live plan from the engagement, its requirements
// and the live delivery state. The plan is factual and deterministic; with a
// model, an executive summary is added on top.
func (a *Assistant) DraftGoLivePlan(ctx context.Context, eid, by string) (engagements.Deliverable, error) {
	e, ok := a.Eng.Get(eid)
	if !ok {
		return engagements.Deliverable{}, engagements.ErrNotFound
	}
	reqs := a.Eng.Requirements(eid)
	facts := a.Facts.For(e)
	var b strings.Builder
	fmt.Fprintf(&b, "# Go-live plan: %s\n\n", e.Name)
	fmt.Fprintf(&b, "**Customer:** %s  \n**Stage:** %s  \n", e.Customer, e.Stage)
	if e.GoLive != "" {
		fmt.Fprintf(&b, "**Go-live date:** %s", e.GoLive)
		if t, err := time.Parse("2006-01-02", e.GoLive); err == nil {
			days := int(math.Ceil(t.Sub(a.now().Truncate(24*time.Hour)).Hours() / 24))
			fmt.Fprintf(&b, " (%d days)", days)
		}
		b.WriteString("  \n")
	}
	if len(e.Team) > 0 {
		fmt.Fprintf(&b, "**Delivery team:** %s  \n", strings.Join(e.Team, ", "))
	}
	if len(e.Repos) > 0 {
		fmt.Fprintf(&b, "**Repositories:** %s\n", strings.Join(e.Repos, ", "))
	}
	b.WriteString("\n## Scope: business requirements\n\n| Id | Requirement | Priority | Status |\n|---|---|---|---|\n")
	open := 0
	for _, r := range reqs {
		fmt.Fprintf(&b, "| %s | %s | %s | %s |\n", r.ID, strings.ReplaceAll(r.Title, "|", "/"), r.Priority, r.Status)
		if r.Status != "signed-off" {
			open++
		}
	}
	if len(reqs) == 0 {
		b.WriteString("| | No business requirements recorded yet | | |\n")
	}
	b.WriteString("\n## Readiness\n\n")
	musts := 0
	for _, r := range reqs {
		if r.Priority == "must" && r.Status != "delivered" && r.Status != "signed-off" {
			musts++
		}
	}
	check := func(ok bool, s string) {
		box := " "
		if ok {
			box = "x"
		}
		fmt.Fprintf(&b, "- [%s] %s\n", box, s)
	}
	check(musts == 0, fmt.Sprintf("All must-have requirements delivered (%d outstanding)", musts))
	check(len(reqs) > 0 && open == 0, fmt.Sprintf("Customer sign-off on every requirement (%d of %d signed off)", len(reqs)-open, len(reqs)))
	awaiting := 0
	for _, f := range facts {
		if strings.HasPrefix(f.Title, "Awaiting sign-off") {
			awaiting++
		}
	}
	check(awaiting == 0, fmt.Sprintf("No deployments waiting for approval (%d waiting)", awaiting))
	check(false, "Rollback rehearsed: the last known-good release is recorded and restores automatically if health checks fail")
	check(false, "Customer change window and communication plan agreed")
	if len(facts) > 0 {
		b.WriteString("\n## Current delivery status\n\n")
		for _, f := range facts {
			fmt.Fprintf(&b, "- **%s:** %s\n", f.Title, f.Text)
		}
	}
	envs := e.Environments
	if len(envs) == 0 {
		envs = []string{"dev", "qa", "prod"}
	}
	b.WriteString("\n## Cutover steps\n\n")
	for i, env := range envs {
		fmt.Fprintf(&b, "%d. Release to **%s**: policy and cost gates re-checked, approvals signed, applied under an environment lock, health checks verified.\n", i+1, env)
	}
	fmt.Fprintf(&b, "%d. Customer acceptance against each requirement's criteria; sign-off recorded and signed in Ops-release.ai.\n", len(envs)+1)
	b.WriteString("\n## Rollback\n\nIf health checks fail after a release, Ops-release.ai restores the last known-good release automatically and records it. A manual rollback is a promotion of that same signed release.\n")
	if e.Handover != nil && e.Handover.Hypercare != "" { // what was agreed with the customer
		b.WriteString("\n## Hypercare\n\n" + e.Handover.Hypercare + ". Daily health review, open issues triaged against the requirements, then hand-over and engagement close.\n")
		if len(e.Handover.Owners) > 0 {
			b.WriteString("\nOwners after hand-over:\n\n- " + strings.Join(e.Handover.Owners, "\n- ") + "\n")
		}
	} else {
		b.WriteString("\n## Hypercare\n\nTwo weeks after go-live (agree the length and contacts with the customer and add them to the engagement): daily health review, open issues triaged against the requirements, then hand-over and engagement close.\n")
	}
	b.WriteString("\n## Compliance evidence\n\nExport the engagement evidence pack (signed requirement sign-offs, approvals, policy attestations and the audit trail) from the Evidence tab.\n")
	content, gen := b.String(), "rules"
	if a.Status(ctx).Mode == "model" {
		facts := planFacts(reqs)
		prompt := "Write a three-sentence executive summary for a customer stakeholder of this go-live plan. Plain business language, no headings, no preamble. State the status exactly as these facts give it and claim nothing more: " + facts + "\n\n" + content
		if s, err := a.LLM.Chat(ctx, []ChatMessage{{Role: "user", Content: prompt}}); err == nil && s != "" {
			if s = cleanSummary(s); s != "" && !overclaims(s, reqs) && len(ungrounded(s, content+"\n"+facts)) == 0 {
				content = strings.Replace(content, "\n## Scope", "\n## Executive summary\n\n"+s+"\n\n## Scope", 1)
				gen = modelName(ctx, a.LLM)
			}
		}
	}
	if gen == "rules" {
		content = strings.Replace(content, "\n## Scope", "\n## Executive summary\n\n"+planFacts(reqs)+"\n\n## Scope", 1)
	}
	var src []string
	for _, r := range reqs {
		src = append(src, r.ID)
	}
	return a.Eng.AddDeliverable(engagements.Deliverable{
		EngagementID: eid, Kind: "golive-plan", Title: "Go-live plan for " + e.Name, Content: content,
		Path: "docs/go-live-plan.md", GeneratedBy: gen, Sources: src,
	}, by)
}

// thousands writes 12500 as 12,500.
func thousands(v float64) string {
	s := strconv.FormatFloat(v, 'f', -1, 64)
	whole, frac, _ := strings.Cut(s, ".")
	var b strings.Builder
	for i, c := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	if frac != "" {
		b.WriteString("." + frac)
	}
	return b.String()
}

func mustStatus(reqs []engagements.Requirement) (done, total int, open []string) {
	for _, r := range reqs {
		if r.Priority != "must" {
			continue
		}
		total++
		if r.Status == "signed-off" || r.Status == "delivered" {
			done++
		} else {
			open = append(open, r.Title)
		}
	}
	return
}

// planFacts is the plan's status in one or two plain sentences.
func planFacts(reqs []engagements.Requirement) string {
	done, total, open := mustStatus(reqs)
	signed := 0
	for _, r := range reqs {
		if r.Status == "signed-off" {
			signed++
		}
	}
	s := fmt.Sprintf("%d of %d must-have requirements are delivered and %d of %d requirements are signed off by the customer.", done, total, signed, len(reqs))
	if len(open) > 0 {
		s += " Still open before go-live: " + strings.Join(open, ", ") + "."
	}
	return s
}

var (
	preambleRE = regexp.MustCompile(`(?i)^\s*(here(?:'s| is)|sure|certainly|below is)\b[^\n]*:\s*\n+`)
	allMustRE  = regexp.MustCompile(`(?i)\ball\b[^.]{0,30}\b(must|requirements)\b[^.]{0,30}\b(deliver|complet|done|met)|\b(deliver|complet|met)\w*\s+(?:all|every)\b[^.]{0,20}\b(must|requirement)`)
)

func cleanSummary(s string) string {
	return strings.TrimSpace(preambleRE.ReplaceAllString(strings.TrimSpace(s), ""))
}

// overclaims is true when a summary says everything is delivered and it is not.
func overclaims(s string, reqs []engagements.Requirement) bool {
	done, total, _ := mustStatus(reqs)
	return done < total && allMustRE.MatchString(s)
}
