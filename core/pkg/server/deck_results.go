package server

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/cloudagent"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/engagements"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/gitserver"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/pipeline"
)

// deckInput is what a client deck needs beyond the engagement record: what
// runs where, people's names and the business results.
func (o Options) deckInput(ctx context.Context, e engagements.Engagement, author string, notes []string) engagements.DeckInput {
	return engagements.DeckInput{Notes: notes, Delivery: o.deliveryFacts(e), Author: o.Roles.AllNames()[author], Names: o.Roles.AllNames(),
		Results: o.deckResults(ctx, e)}
}

// deckResults gathers the figures to show the customer: what the release in
// the last environment produced (its results file), the requirements signed
// off, the latest signed security scan and the hosting estimate.
func (o Options) deckResults(ctx context.Context, e engagements.Engagement) []engagements.DeckResult {
	var out []engagements.DeckResult
	out = append(out, o.releaseResults(e)...)
	if reqs := o.Engagements.Requirements(e.ID); len(reqs) > 0 {
		n := 0
		for _, r := range reqs {
			if r.Status == "signed-off" {
				n++
			}
		}
		out = append(out, engagements.DeckResult{Label: "Requirements signed off", Value: fmt.Sprintf("%d of %d", n, len(reqs)), Source: "signed sign-offs in Ops-release.ai"})
	}
	if sc := o.lastScans(ctx, e.ID); len(sc) > 0 {
		s := sc[0] // production first
		out = append(out, engagements.DeckResult{Label: "Security and cost score (" + s.Environment + ")", Value: fmt.Sprintf("%d/100", s.Score),
			Source: fmt.Sprintf("signed cloud agent scan of %d resources, %s", s.Resources, s.At.Format("2 Jan 2006"))})
	}
	if adv := o.lastAdvice(ctx, e.ID); adv != nil && len(adv.Options) > 0 {
		best := adv.Options[0]
		v := fmt.Sprintf("%s %s a month", adv.Currency, money(best.Optimized))
		src := fmt.Sprintf("cloud agent estimate: %s, %s, %s", best.Label, best.Pattern, best.Region)
		if adv.Budget != "" {
			src += ", budget " + adv.Budget
		}
		out = append(out, engagements.DeckResult{Label: "Hosting estimate", Value: v, Source: src})
	}
	return out
}

// releaseResults reads the results file of the newest verified release of
// each engagement repository in its furthest environment.
func (o Options) releaseResults(e engagements.Engagement) []engagements.DeckResult {
	if o.Engine == nil {
		return nil
	}
	envRank := func(env string) int { return slices.Index(e.Environments, env) }
	mine := map[string]bool{}
	for _, r := range e.Repos {
		mine[r] = true
	}
	best := map[string]pipeline.Run{}
	for _, rn := range o.Engine.Store().List() {
		repo := strings.TrimPrefix(rn.Repo, gitserver.SourcePrefix)
		if !mine[repo] || rn.Status != pipeline.StatusSucceeded || rn.Package == nil || len(rn.Package.Results) == 0 {
			continue
		}
		b, ok := best[repo]
		if !ok || envRank(rn.Environment) > envRank(b.Environment) || envRank(rn.Environment) == envRank(b.Environment) && rn.CreatedAt.After(b.CreatedAt) {
			best[repo] = rn
		}
	}
	var out []engagements.DeckResult
	for _, repo := range e.Repos {
		rn, ok := best[repo]
		if !ok {
			continue
		}
		src := repo + " " + rn.ReleaseID + " in " + rn.Environment
		if rn.ReleaseID == "" {
			src = repo + " at " + rn.Commit[:min(7, len(rn.Commit))]
		}
		cur := "" // a "currency" result names the money figures' currency
		for _, it := range rn.Package.Results {
			if strings.EqualFold(it.Key, "currency") {
				cur = strings.ToUpper(strings.TrimSpace(it.Value))
			}
		}
		for _, it := range rn.Package.Results {
			if k := strings.ToLower(it.Key); k == "status" || k == "ok" || k == "health" || k == "currency" {
				continue // a health flag or the unit, not a business figure
			}
			v := figure(it.Key, it.Value)
			if cur != "" && moneyKeyRE.MatchString(it.Key) && !strings.HasSuffix(v, "%") {
				v = cur + " " + v
			}
			out = append(out, engagements.DeckResult{Label: humanKey(it.Key), Value: v, Source: src})
		}
	}
	return out
}

// humanKey turns "cam_balance" into "CAM balance" and "asof" into "As of".
func humanKey(k string) string {
	switch strings.ToLower(k) {
	case "asof", "as_of":
		return "Figures as of"
	case "month", "period":
		return "Period"
	}
	for _, suf := range []string{"_pct", "_percent", "-pct"} {
		if strings.HasSuffix(strings.ToLower(k), suf) {
			return humanKey(k[:len(k)-len(suf)]) // the value carries the %
		}
	}
	words := strings.Fields(strings.NewReplacer("_", " ", "-", " ").Replace(k))
	for i, w := range words {
		if len(w) <= 4 && slices.Contains([]string{"cam", "cpi", "noi", "sla", "kpi", "api", "id", "usd", "eur", "gbp", "gl", "ar", "ap"}, strings.ToLower(w)) {
			words[i] = strings.ToUpper(w)
		}
	}
	s := strings.Join(words, " ")
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// figure writes a number with thousands separators ("470,310.87").
func figure(key, v string) string {
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || strings.Contains(strings.ToLower(key), "version") {
		return v
	}
	if kl := strings.ToLower(key); strings.HasSuffix(kl, "pct") || strings.HasSuffix(kl, "percent") || strings.HasSuffix(kl, "rate_pct") {
		return strconv.FormatFloat(f, 'f', -1, 64) + "%"
	}
	if f == float64(int64(f)) && !strings.Contains(v, ".") {
		return group(strconv.FormatInt(int64(f), 10))
	}
	whole, frac, _ := strings.Cut(strconv.FormatFloat(f, 'f', 2, 64), ".")
	return group(whole) + "." + frac
}

var moneyKeyRE = regexp.MustCompile(`(?i)(value|rent|revenue|cost|credit|penalt|liabil|balance|saving|spend|price|fee|amount|owed|loss|spoil)`)

func money(f float64) string { return figure("", strconv.FormatFloat(f, 'f', 2, 64)) }

func group(s string) string {
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	var b strings.Builder
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	if neg {
		return "-" + b.String()
	}
	return b.String()
}

// scanEvidence is the newest cloud agent scan of one environment, for the
// evidence pack and the decks: its digest, its place in the agent's
// hash-chained memory and, where the server signs reports, the signature.
type scanEvidence struct {
	Environment string         `json:"environment"`
	Production  bool           `json:"production"`
	At          time.Time      `json:"at"`
	Score       int            `json:"score"`
	Resources   int            `json:"resources"`
	Findings    int            `json:"findings"`
	Digest      string         `json:"digest"`
	MemoryHash  string         `json:"memoryHash"`
	Envelope    *dsse.Envelope `json:"envelope,omitempty"`
}

func (o Options) lastScans(ctx context.Context, eid string) []scanEvidence {
	a := o.CloudAgent.Agent
	if a == nil || a.Memory == nil {
		return nil
	}
	es, err := a.Memory.List(ctx, eid, cloudagent.KindScan, 200)
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	var out []scanEvidence
	for _, en := range es { // newest first
		var r cloudagent.Report
		if json.Unmarshal(en.Body, &r) != nil || seen[r.Environment.Name] {
			continue
		}
		seen[r.Environment.Name] = true
		d, _ := r.Digest()
		se := scanEvidence{Environment: r.Environment.Name, Production: r.Environment.Production, At: r.At, Score: r.Score,
			Resources: r.Resources, Findings: len(r.Findings), Digest: d, MemoryHash: en.Hash}
		if o.CloudAgent.Signer != nil {
			if env, err := cloudagent.Sign(r, o.CloudAgent.Signer); err == nil {
				se.Envelope = &env
			}
		}
		out = append(out, se)
	}
	slices.SortStableFunc(out, func(a, b scanEvidence) int {
		if a.Production != b.Production {
			if a.Production {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Environment, b.Environment)
	})
	return out
}

func (o Options) lastAdvice(ctx context.Context, eid string) *cloudagent.Advice {
	a := o.CloudAgent.Agent
	if a == nil || a.Memory == nil {
		return nil
	}
	es, err := a.Memory.List(ctx, eid, cloudagent.KindAdvice, 1)
	if err != nil || len(es) == 0 {
		return nil
	}
	var adv cloudagent.Advice
	if json.Unmarshal(es[0].Body, &adv) != nil {
		return nil
	}
	return &adv
}
