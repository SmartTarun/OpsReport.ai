// Package qeagent is the quality engineering (QE) agent: it turns test
// results, coverage and defect data into quality metrics, finds flaky tests,
// spots quality trends and decides whether a release meets its quality gate.
//
// Inputs are the files test tools already write: JUnit XML (almost every
// test runner), Cobertura XML or LCOV coverage, Go cover profiles, and a
// plain JSON list of defects exported from any tracker. Everything is
// computed locally and deterministically; a model only words the summary.
//
// The QE agent is one specialist in the agent registry (package agents). It
// can hand off to the cloud agent so one readiness check covers both product
// quality and the infrastructure it ships to.
package qeagent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/agents"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/llm"
)

// ErrInput is a bad request.
var ErrInput = errors.New("qeagent: invalid input")

// Run is one test run (one JUnit file, or several merged).
type Run struct {
	Name  string `json:"name"` // e.g. "build 412" or a commit
	JUnit string `json:"junit"`
}

// Coverage is a coverage report.
type Coverage struct {
	Format string `json:"format,omitempty"` // cobertura | lcov | go ("" = detect)
	Data   string `json:"data"`
}

// Defect is one bug from a tracker export.
type Defect struct {
	ID        string     `json:"id"`
	Severity  string     `json:"severity"` // critical | high | medium | low
	Status    string     `json:"status"`   // open | closed | resolved | ...
	Component string     `json:"component,omitempty"`
	Found     string     `json:"foundIn,omitempty"` // qa | production
	Created   time.Time  `json:"created"`
	Resolved  *time.Time `json:"resolved,omitempty"`
}

// Input is what the QE agent reviews. Runs are oldest first.
type Input struct {
	Runs             []Run     `json:"runs"`
	Coverage         *Coverage `json:"coverage,omitempty"`
	BaselineCoverage *float64  `json:"baselineCoverage,omitempty"` // percent on main, for the delta
	Defects          []Defect  `json:"defects,omitempty"`
	Gate             Gate      `json:"gate,omitempty"`
}

// Gate is a release quality gate. Zero values use the defaults.
type Gate struct {
	MinPassRate     float64 `json:"minPassRate,omitempty"`     // percent, default 100 on the latest run (flaky tests excluded)
	MinCoverage     float64 `json:"minCoverage,omitempty"`     // percent, default 0 (off)
	MaxCoverageDrop float64 `json:"maxCoverageDrop,omitempty"` // points, default 1
	MaxOpenCritical int     `json:"maxOpenCritical,omitempty"` // default 0
	MaxOpenHigh     int     `json:"maxOpenHigh,omitempty"`     // -1 = ignore; default 3
	MaxFlaky        int     `json:"maxFlaky,omitempty"`        // -1 = ignore; default 5
}

// TestResult is one test's outcome in one run.
type TestResult struct {
	Name    string  `json:"name"`   // suite.class.name
	Status  string  `json:"status"` // passed | failed | skipped
	Time    float64 `json:"time"`
	Message string  `json:"message,omitempty"`
}

// Flaky is a test whose result flipped between pass and fail more than once.
type Flaky struct {
	Name     string  `json:"name"`
	Passes   int     `json:"passes"`
	Failures int     `json:"failures"`
	Rate     float64 `json:"failureRate"` // percent
}

// Metrics is the quality picture.
type Metrics struct {
	Runs          int            `json:"runs"`
	Tests         int            `json:"tests"` // in the latest run
	Passed        int            `json:"passed"`
	Failed        int            `json:"failed"`
	Skipped       int            `json:"skipped"`
	PassRate      float64        `json:"passRate"`      // latest run, percent
	PassRateTrend []float64      `json:"passRateTrend"` // per run
	Duration      float64        `json:"durationSeconds"`
	SlowTests     []TestResult   `json:"slowTests,omitempty"`
	FailedTests   []TestResult   `json:"failedTests,omitempty"` // in the latest run, flaky ones excluded
	Flaky         []Flaky        `json:"flaky"`
	Coverage      *float64       `json:"coverage,omitempty"` // percent
	CoverageDelta *float64       `json:"coverageDelta,omitempty"`
	OpenDefects   map[string]int `json:"openDefects"`
	DefectsOpened int            `json:"defectsOpened30d"`
	DefectsClosed int            `json:"defectsClosed30d"`
	MTTRHours     float64        `json:"mttrHours,omitempty"`  // mean time to resolve, last 90 days
	EscapeRate    float64        `json:"escapeRate,omitempty"` // percent of defects found in production
	Hotspots      []string       `json:"hotspots,omitempty"`   // components with most open defects
	Score         int            `json:"score"`                // 0-100
}

// Report is metrics plus the gate decision.
type Report struct {
	Metrics Metrics  `json:"metrics"`
	Pass    bool     `json:"pass"`
	Reasons []string `json:"reasons,omitempty"` // why the gate failed
	Advice  []string `json:"advice"`
	Summary string   `json:"summary"`
	Model   string   `json:"model,omitempty"`
}

// Agent is the QE agent.
type Agent struct {
	LLM llm.Provider
	Now func() time.Time
}

func (a *Agent) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

// junit -----------------------------------------------------------------------

type xCase struct {
	Name      string    `xml:"name,attr"`
	Classname string    `xml:"classname,attr"`
	Time      string    `xml:"time,attr"`
	Failure   *xMessage `xml:"failure"`
	Error     *xMessage `xml:"error"`
	Skipped   *xMessage `xml:"skipped"`
}
type xMessage struct {
	Message string `xml:"message,attr"`
	Text    string `xml:",chardata"`
}
type xSuite struct {
	Name   string   `xml:"name,attr"`
	Cases  []xCase  `xml:"testcase"`
	Suites []xSuite `xml:"testsuite"`
}

// ParseJUnit reads JUnit XML (<testsuites> or a single <testsuite>).
func ParseJUnit(data string) ([]TestResult, error) {
	var root struct {
		XMLName xml.Name
		xSuite
	}
	if err := xml.Unmarshal([]byte(data), &root); err != nil {
		return nil, fmt.Errorf("%w: JUnit XML: %v", ErrInput, err)
	}
	var out []TestResult
	var walk func(s xSuite)
	walk = func(s xSuite) {
		for _, c := range s.Cases {
			name := c.Name
			if c.Classname != "" {
				name = c.Classname + "." + c.Name
			} else if s.Name != "" {
				name = s.Name + "." + c.Name
			}
			t, _ := strconv.ParseFloat(c.Time, 64)
			r := TestResult{Name: name, Status: "passed", Time: t}
			switch {
			case c.Failure != nil:
				r.Status, r.Message = "failed", firstLine(c.Failure.Message, c.Failure.Text)
			case c.Error != nil:
				r.Status, r.Message = "failed", firstLine(c.Error.Message, c.Error.Text)
			case c.Skipped != nil:
				r.Status = "skipped"
			}
			out = append(out, r)
		}
		for _, sub := range s.Suites {
			walk(sub)
		}
	}
	walk(root.xSuite)
	return out, nil
}

func firstLine(a, b string) string {
	s := strings.TrimSpace(a)
	if s == "" {
		s = strings.TrimSpace(b)
	}
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 200 {
		s = s[:197] + "..."
	}
	return s
}

// coverage --------------------------------------------------------------------

// ParseCoverage returns line coverage in percent.
func ParseCoverage(c Coverage) (float64, error) {
	f := c.Format
	d := strings.TrimSpace(c.Data)
	if f == "" {
		switch {
		case strings.HasPrefix(d, "<"):
			f = "cobertura"
		case strings.HasPrefix(d, "mode:"):
			f = "go"
		case strings.Contains(d, "SF:") || strings.Contains(d, "LF:"):
			f = "lcov"
		}
	}
	switch f {
	case "cobertura":
		var x struct {
			LineRate string `xml:"line-rate,attr"`
		}
		if err := xml.Unmarshal([]byte(d), &x); err != nil {
			return 0, fmt.Errorf("%w: Cobertura XML: %v", ErrInput, err)
		}
		v, err := strconv.ParseFloat(x.LineRate, 64)
		if err != nil {
			return 0, fmt.Errorf("%w: Cobertura line-rate", ErrInput)
		}
		return round1(v * 100), nil
	case "lcov":
		var lf, lh float64
		sc := bufio.NewScanner(strings.NewReader(d))
		for sc.Scan() {
			l := sc.Text()
			if v, ok := strings.CutPrefix(l, "LF:"); ok {
				n, _ := strconv.ParseFloat(v, 64)
				lf += n
			} else if v, ok := strings.CutPrefix(l, "LH:"); ok {
				n, _ := strconv.ParseFloat(v, 64)
				lh += n
			}
		}
		if lf == 0 {
			return 0, fmt.Errorf("%w: LCOV has no LF lines", ErrInput)
		}
		return round1(lh / lf * 100), nil
	case "go":
		// mode: set / file:start.col,end.col statements count
		var total, covered float64
		seen := map[string]bool{}
		sc := bufio.NewScanner(bytes.NewBufferString(d))
		for sc.Scan() {
			l := sc.Text()
			if strings.HasPrefix(l, "mode:") || l == "" {
				continue
			}
			f := strings.Fields(l)
			if len(f) != 3 {
				continue
			}
			stmts, _ := strconv.ParseFloat(f[1], 64)
			count, _ := strconv.ParseFloat(f[2], 64)
			if seen[f[0]] { // merged profiles repeat blocks
				continue
			}
			seen[f[0]] = true
			total += stmts
			if count > 0 {
				covered += stmts
			}
		}
		if total == 0 {
			return 0, fmt.Errorf("%w: Go cover profile has no blocks", ErrInput)
		}
		return round1(covered / total * 100), nil
	}
	return 0, fmt.Errorf("%w: coverage must be Cobertura XML, LCOV or a Go cover profile", ErrInput)
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }

// review ----------------------------------------------------------------------

func (g Gate) norm() Gate {
	if g.MinPassRate == 0 {
		g.MinPassRate = 100
	}
	if g.MaxCoverageDrop == 0 {
		g.MaxCoverageDrop = 1
	}
	if g.MaxOpenHigh == 0 {
		g.MaxOpenHigh = 3
	}
	if g.MaxFlaky == 0 {
		g.MaxFlaky = 5
	}
	return g
}

func open(d Defect) bool {
	s := strings.ToLower(d.Status)
	return !(s == "closed" || s == "resolved" || s == "done" || s == "fixed" || s == "won't fix" || s == "wontfix")
}

// Review computes metrics and the gate decision.
func (a *Agent) Review(ctx context.Context, in Input) (Report, error) {
	if len(in.Runs) == 0 && in.Coverage == nil && len(in.Defects) == 0 {
		return Report{}, fmt.Errorf("%w: give test runs (JUnit XML), coverage or defects", ErrInput)
	}
	m := Metrics{OpenDefects: map[string]int{}, Flaky: []Flaky{}, PassRateTrend: []float64{}}
	// A flaky test flips between pass and fail more than once across runs.
	// One flip from pass to fail is a regression, not flakiness.
	type hist struct {
		pass, fail, flips int
		last              string
	}
	h := map[string]*hist{}
	var latest []TestResult
	for i, r := range in.Runs {
		rs, err := ParseJUnit(r.JUnit)
		if err != nil {
			return Report{}, fmt.Errorf("run %q: %w", r.Name, err)
		}
		p, f := 0, 0
		for _, t := range rs {
			x := h[t.Name]
			if x == nil {
				x = &hist{}
				h[t.Name] = x
			}
			switch t.Status {
			case "passed":
				x.pass++
				p++
			case "failed":
				x.fail++
				f++
			}
			if t.Status != "skipped" {
				if x.last != "" && x.last != t.Status {
					x.flips++
				}
				x.last = t.Status
			}
		}
		rate := 0.0
		if p+f > 0 {
			rate = round1(float64(p) / float64(p+f) * 100)
		}
		m.PassRateTrend = append(m.PassRateTrend, rate)
		if i == len(in.Runs)-1 {
			latest = rs
		}
	}
	m.Runs = len(in.Runs)
	flaky := map[string]bool{}
	for name, x := range h {
		if x.flips >= 2 {
			flaky[name] = true
			m.Flaky = append(m.Flaky, Flaky{Name: name, Passes: x.pass, Failures: x.fail, Rate: round1(float64(x.fail) / float64(x.pass+x.fail) * 100)})
		}
	}
	sort.Slice(m.Flaky, func(i, j int) bool {
		if m.Flaky[i].Rate != m.Flaky[j].Rate {
			return m.Flaky[i].Rate > m.Flaky[j].Rate
		}
		return m.Flaky[i].Name < m.Flaky[j].Name
	})
	counted := 0
	for _, t := range latest {
		m.Tests++
		m.Duration += t.Time
		switch t.Status {
		case "passed":
			m.Passed++
			counted++
		case "failed":
			m.Failed++
			if !flaky[t.Name] {
				m.FailedTests = append(m.FailedTests, t)
				counted++
			}
		case "skipped":
			m.Skipped++
		}
	}
	m.Duration = round1(m.Duration)
	if counted > 0 {
		real := 0
		for _, t := range latest {
			if t.Status == "passed" {
				real++
			}
		}
		m.PassRate = round1(float64(real) / float64(counted) * 100)
	}
	slow := append([]TestResult(nil), latest...)
	sort.Slice(slow, func(i, j int) bool { return slow[i].Time > slow[j].Time })
	for _, t := range slow {
		if len(m.SlowTests) >= 5 || t.Time < 5 {
			break
		}
		if t.Status == "skipped" {
			continue
		}
		m.SlowTests = append(m.SlowTests, t)
	}
	if in.Coverage != nil {
		c, err := ParseCoverage(*in.Coverage)
		if err != nil {
			return Report{}, err
		}
		m.Coverage = &c
		if in.BaselineCoverage != nil {
			d := round1(c - *in.BaselineCoverage)
			m.CoverageDelta = &d
		}
	}
	now := a.now()
	comp := map[string]int{}
	var ttr []float64
	prod, total := 0, 0
	for _, d := range in.Defects {
		sev := strings.ToLower(d.Severity)
		total++
		if strings.EqualFold(d.Found, "production") {
			prod++
		}
		if open(d) {
			m.OpenDefects[sev]++
			if d.Component != "" {
				comp[d.Component]++
			}
		}
		if now.Sub(d.Created) <= 30*24*time.Hour {
			m.DefectsOpened++
		}
		if d.Resolved != nil {
			if now.Sub(*d.Resolved) <= 30*24*time.Hour {
				m.DefectsClosed++
			}
			if now.Sub(*d.Resolved) <= 90*24*time.Hour {
				ttr = append(ttr, d.Resolved.Sub(d.Created).Hours())
			}
		}
	}
	if len(ttr) > 0 {
		s := 0.0
		for _, x := range ttr {
			s += x
		}
		m.MTTRHours = round1(s / float64(len(ttr)))
	}
	if total > 0 {
		m.EscapeRate = round1(float64(prod) / float64(total) * 100)
	}
	type kv struct {
		k string
		v int
	}
	var cs []kv
	for k, v := range comp {
		cs = append(cs, kv{k, v})
	}
	sort.Slice(cs, func(i, j int) bool {
		if cs[i].v != cs[j].v {
			return cs[i].v > cs[j].v
		}
		return cs[i].k < cs[j].k
	})
	for i, c := range cs {
		if i >= 3 {
			break
		}
		m.Hotspots = append(m.Hotspots, fmt.Sprintf("%s (%d open)", c.k, c.v))
	}

	rep := Report{Metrics: m}
	g := in.Gate.norm()
	if len(in.Runs) > 0 && m.PassRate < g.MinPassRate {
		rep.Reasons = append(rep.Reasons, fmt.Sprintf("pass rate %.1f%% is below %.1f%% (%s)", m.PassRate, g.MinPassRate, count(len(m.FailedTests), "failing test", "failing tests")))
	}
	if m.Coverage != nil && g.MinCoverage > 0 && *m.Coverage < g.MinCoverage {
		rep.Reasons = append(rep.Reasons, fmt.Sprintf("coverage %.1f%% is below %.1f%%", *m.Coverage, g.MinCoverage))
	}
	if m.CoverageDelta != nil && -*m.CoverageDelta > g.MaxCoverageDrop {
		rep.Reasons = append(rep.Reasons, fmt.Sprintf("coverage dropped %.1f points (allowed %.1f)", -*m.CoverageDelta, g.MaxCoverageDrop))
	}
	if m.OpenDefects["critical"] > g.MaxOpenCritical {
		rep.Reasons = append(rep.Reasons, fmt.Sprintf("%s (allowed %d)", count(m.OpenDefects["critical"], "open critical defect", "open critical defects"), g.MaxOpenCritical))
	}
	if g.MaxOpenHigh >= 0 && m.OpenDefects["high"] > g.MaxOpenHigh {
		rep.Reasons = append(rep.Reasons, fmt.Sprintf("%d open high defects (allowed %d)", m.OpenDefects["high"], g.MaxOpenHigh))
	}
	if g.MaxFlaky >= 0 && len(m.Flaky) > g.MaxFlaky {
		rep.Reasons = append(rep.Reasons, fmt.Sprintf("%s (allowed %d)", count(len(m.Flaky), "flaky test", "flaky tests"), g.MaxFlaky))
	}
	rep.Pass = len(rep.Reasons) == 0

	score := 100.0
	if len(in.Runs) > 0 {
		score -= (100 - m.PassRate) * 2
	}
	score -= float64(len(m.Flaky)) * 2
	score -= float64(m.OpenDefects["critical"])*15 + float64(m.OpenDefects["high"])*5
	if m.Coverage != nil && *m.Coverage < 60 {
		score -= (60 - *m.Coverage) / 2
	}
	m.Score = int(math.Max(0, math.Min(100, math.Round(score))))
	rep.Metrics.Score = m.Score

	if len(m.Flaky) > 0 {
		rep.Advice = append(rep.Advice, fmt.Sprintf("Quarantine and fix %s, starting with %s: flaky tests hide real failures.", count(len(m.Flaky), "the flaky test", "the flaky tests"), m.Flaky[0].Name))
	}
	if len(m.FailedTests) > 0 {
		rep.Advice = append(rep.Advice, fmt.Sprintf("Fix %s before release, starting with %s.", count(len(m.FailedTests), "failing test", "failing tests"), m.FailedTests[0].Name))
	}
	if m.CoverageDelta != nil && *m.CoverageDelta < 0 {
		rep.Advice = append(rep.Advice, "Add tests for the new code: coverage went down against main.")
	}
	if len(m.Hotspots) > 0 {
		rep.Advice = append(rep.Advice, "Most open defects are in "+strings.Join(m.Hotspots, ", ")+": worth a focused test pass.")
	}
	if m.EscapeRate > 20 {
		rep.Advice = append(rep.Advice, fmt.Sprintf("%.0f%% of defects were found in production: add end-to-end tests for the paths customers hit.", m.EscapeRate))
	}
	if len(m.SlowTests) > 0 {
		rep.Advice = append(rep.Advice, fmt.Sprintf("The slowest test (%s) takes %.0fs: speeding it up shortens every pipeline.", m.SlowTests[0].Name, m.SlowTests[0].Time))
	}
	if len(rep.Advice) == 0 {
		rep.Advice = []string{"Quality looks healthy: keep the gate as it is."}
	}
	verdict := "meets"
	if !rep.Pass {
		verdict = "does not meet"
	}
	rep.Summary = fmt.Sprintf("This release %s the quality gate. Quality score %d/100.", verdict, m.Score)
	if len(in.Runs) > 0 {
		rep.Summary += fmt.Sprintf(" Pass rate %.1f%% over %d tests, %d flaky.", m.PassRate, m.Tests, len(m.Flaky))
	}
	if m.Coverage != nil {
		rep.Summary += fmt.Sprintf(" Coverage %.1f%%.", *m.Coverage)
	}
	if len(in.Defects) > 0 {
		rep.Summary += fmt.Sprintf(" Open defects: %d critical, %d high.", m.OpenDefects["critical"], m.OpenDefects["high"])
	}
	if len(rep.Reasons) > 0 {
		rep.Summary += " Blocking: " + strings.Join(rep.Reasons, "; ") + "."
	}
	if a.LLM != nil && a.LLM.Ready(ctx) == nil {
		if text, err := a.LLM.Chat(ctx, []llm.ChatMessage{{Role: "system", Content: "You are a QE lead. In under 120 words, explain this release's quality to a product manager using only the facts given. No invented numbers."}, {Role: "user", Content: rep.Summary + "\nAdvice: " + strings.Join(rep.Advice, " ")}}); err == nil && strings.TrimSpace(text) != "" {
			rep.Summary, rep.Model = strings.TrimSpace(text), llm.ModelName(ctx, a.LLM)
		}
	}
	return rep, nil
}

// AgentName is the QE agent's name in the registry.
const AgentName = "qe"

// Card describes the QE agent's skills.
func (a *Agent) Card() agents.Card {
	return agents.Card{
		Name:        AgentName,
		Description: "QE agent: quality metrics from test results, coverage and defects; flaky tests; release quality gate.",
		Edition:     "community",
		Skills: []agents.Skill{
			{Name: "qe.metrics", Description: "Quality metrics and gate decision from JUnit runs, coverage and defects.", Input: map[string]string{"runs": "[{name, junit}] oldest first", "coverage": "{format, data}", "baselineCoverage": "percent", "defects": "[Defect]", "gate": "Gate"}, Output: "Report",
				Run: func(ctx context.Context, c agents.Call) (any, error) {
					var in Input
					if err := c.Decode(&in); err != nil {
						return nil, err
					}
					return a.Review(ctx, in)
				}},
			{Name: "qe.readiness", Description: "Release readiness: product quality from this agent, plus infrastructure from the cloud agent when Terraform plans are given.", Input: map[string]string{"quality": "as for qe.metrics", "cloud": "as for cloud.scan (optional)"}, Output: "{quality, cloud, ready}",
				Run: func(ctx context.Context, c agents.Call) (any, error) {
					var in struct {
						Quality Input           `json:"quality"`
						Cloud   *map[string]any `json:"cloud"`
					}
					if err := c.Decode(&in); err != nil {
						return nil, err
					}
					q, err := a.Review(ctx, in.Quality)
					if err != nil {
						return nil, err
					}
					out := map[string]any{"quality": q, "ready": q.Pass}
					if in.Cloud != nil {
						raw, err := c.Handoff(ctx, "cloud.scan", "readiness includes the infrastructure", *in.Cloud)
						if err != nil {
							return nil, err
						}
						var cr struct {
							Score   int `json:"score"`
							Summary struct {
								Security        map[string]int `json:"security"`
								Vulnerabilities map[string]int `json:"vulnerabilities"`
							} `json:"summary"`
						}
						_ = jsonUnmarshal(raw, &cr)
						blocking := cr.Summary.Security["critical"] + cr.Summary.Security["high"] + cr.Summary.Vulnerabilities["critical"]
						out["cloud"] = rawJSON(raw)
						out["ready"] = q.Pass && blocking == 0
					}
					return out, nil
				}},
		},
	}
}

func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }

// rawJSON keeps a hand-off result as-is in the combined output.
type rawJSON json.RawMessage

func (r rawJSON) MarshalJSON() ([]byte, error) { return []byte(r), nil }

// count writes "1 failing test" or "3 failing tests". A leading "the " moves
// before the number: "the 2 flaky tests".
func count(n int, one, many string) string {
	w := many
	if n == 1 {
		w = one
	}
	if rest, ok := strings.CutPrefix(w, "the "); ok {
		return fmt.Sprintf("the %d %s", n, rest)
	}
	return fmt.Sprintf("%d %s", n, w)
}
