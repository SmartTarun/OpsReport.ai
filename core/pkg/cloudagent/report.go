package cloudagent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/cost"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/policy"
)

// PayloadType is the DSSE payload type of a signed report.
const PayloadType = "application/vnd.oprelease.cloudagent.report+json"

// ReportVersion is the report schema.
const ReportVersion = "oprelease.cloudagent/v1"

// Summary counts a report's findings.
type Summary struct {
	Security        map[string]int `json:"security"`        // by severity
	Vulnerabilities map[string]int `json:"vulnerabilities"` // by severity
	CostFindings    int            `json:"costFindings"`
	Anomalies       int            `json:"anomalies"`
	MonthlyCost     float64        `json:"monthlyCost"`    // estimated, priced resources only
	MonthlySavings  float64        `json:"monthlySavings"` // sum of cost finding savings
	Currency        string         `json:"currency"`
	New             int            `json:"new"`      // findings not in the previous scan
	Resolved        int            `json:"resolved"` // previous findings that are gone
	Accepted        int            `json:"accepted"` // accepted risks (not counted against the score)
}

// Report is the result of one scan.
type Report struct {
	Version     string    `json:"version"`
	Scope       string    `json:"scope,omitempty"` // engagement id
	Environment Env       `json:"environment"`
	At          time.Time `json:"at"`
	Clouds      []string  `json:"clouds"`
	Resources   int       `json:"resources"`
	Score       int       `json:"score"` // 0-100, higher is healthier
	Summary     Summary   `json:"summary"`
	Findings    []Finding `json:"findings"`
	Resolved    []string  `json:"resolved,omitempty"` // ids of previous findings that are gone
	PriceSource string    `json:"priceSource,omitempty"`
}

// Digest is the sha256 of the report's canonical JSON. Any change to any
// field changes the digest, so a digest recorded in a release bundle pins
// the exact report.
func (r Report) Digest() (string, error) {
	raw, err := canonicalJSON(r)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}

// canonicalJSON is the report's stable encoding. encoding/json writes struct
// fields in declaration order and map keys sorted, so equal values always
// give equal bytes. (Package canonical's JCS profile allows integers only,
// and reports carry money amounts.)
func canonicalJSON(v any) ([]byte, error) { return json.Marshal(v) }

// Sign returns the report as a DSSE envelope over its canonical JSON.
func Sign(r Report, signers ...dsse.Signer) (dsse.Envelope, error) {
	raw, err := canonicalJSON(r)
	if err != nil {
		return dsse.Envelope{}, err
	}
	return dsse.Sign(PayloadType, raw, signers...)
}

// VulnPayloadType is the DSSE payload type of a signed vulnerability report.
const VulnPayloadType = "application/vnd.oprelease.cloudagent.vulnerabilities+json"

// SignVulnReport returns the vulnerability report as a DSSE envelope.
func SignVulnReport(vr VulnReport, signers ...dsse.Signer) (dsse.Envelope, error) {
	raw, err := canonicalJSON(vr)
	if err != nil {
		return dsse.Envelope{}, err
	}
	return dsse.Sign(VulnPayloadType, raw, signers...)
}

// VerifyVulnReport checks a signed vulnerability report and returns it.
func VerifyVulnReport(env dsse.Envelope, keys dsse.Keyring, threshold int) (VulnReport, []string, error) {
	raw, by, err := dsse.Verify(env, VulnPayloadType, keys, threshold)
	if err != nil {
		return VulnReport{}, by, err
	}
	var vr VulnReport
	if err := json.Unmarshal(raw, &vr); err != nil {
		return VulnReport{}, by, fmt.Errorf("cloudagent: signed vulnerability report: %w", err)
	}
	return vr, by, nil
}

// VerifyReport checks a signed report and returns it.
func VerifyReport(env dsse.Envelope, keys dsse.Keyring, threshold int) (Report, []string, error) {
	raw, by, err := dsse.Verify(env, PayloadType, keys, threshold)
	if err != nil {
		return Report{}, by, err
	}
	var r Report
	if err := json.Unmarshal(raw, &r); err != nil {
		return Report{}, by, fmt.Errorf("cloudagent: signed report: %w", err)
	}
	return r, by, nil
}

// ScanInput is everything one scan looks at. Only Plans is required.
type ScanInput struct {
	Scope       string                     `json:"scope,omitempty"`
	Environment Env                        `json:"environment"`
	Plans       map[string]json.RawMessage `json:"plans"` // workspace -> terraform show -json (plan or state)
	Usage       map[string]Usage           `json:"usage,omitempty"`
	Series      []Series                   `json:"series,omitempty"`
	Scanners    []ScannerReport            `json:"scanners,omitempty"` // Trivy, Grype, SARIF
	Vuln        VulnOptions                `json:"vulnOptions,omitempty"`
	Anomaly     AnomalyOptions             `json:"-"`
}

// ErrInput is a bad scan request.
var ErrInput = errors.New("cloudagent: invalid input")

func score(fs []Finding) int {
	s := 100
	for _, f := range fs {
		if f.Accepted {
			continue
		}
		switch f.Category {
		case Security, Anomaly, Vulnerability:
			switch f.Severity {
			case Critical:
				s -= 25
			case High:
				s -= 12
			case Medium:
				s -= 5
			case Low:
				s -= 2
			}
		case Cost:
			if f.MonthlySaving > 0 {
				s--
			}
		}
	}
	if s < 0 {
		s = 0
	}
	return s
}

// Scan runs every check and returns the report. It never changes anything
// except, when the agent has a Memory and the input a Scope, recording the
// scan so the next one can say what is new and what was fixed.
func (a *Agent) Scan(ctx context.Context, in ScanInput, actor string) (Report, error) {
	if len(in.Plans) == 0 && len(in.Scanners) == 0 {
		return Report{}, fmt.Errorf("%w: give at least one Terraform plan or state (terraform show -json) or a scanner report", ErrInput)
	}
	names := make([]string, 0, len(in.Plans))
	for n := range in.Plans {
		names = append(names, n)
	}
	sort.Strings(names)
	var invs []Inventory
	for _, n := range names {
		inv, err := Parse(n, in.Plans[n])
		if err != nil {
			return Report{}, fmt.Errorf("%w: %v", ErrInput, err)
		}
		invs = append(invs, inv)
	}
	inv := Inventory{Resources: []Resource{}}
	if len(invs) == 1 {
		inv = invs[0]
	} else if len(invs) > 1 {
		inv = Merge(invs...)
	}
	table := a.prices()
	fs := ScanSecurity(inv, a.rules())
	fs = append(fs, ScanCost(inv, table, in.Environment, in.Usage)...)
	fs = append(fs, DetectAnomalies(in.Series, in.Anomaly)...)
	vs, err := TriageVulnerabilities(in.Scanners, in.Vuln)
	if err != nil {
		return Report{}, err
	}
	fs = append(fs, vs...)

	// monthly cost of what will exist
	est := cost.Report{}
	if len(in.Plans) > 0 {
		est, _ = table.Estimate(in.Plans)
	}
	rep := Report{
		Version: ReportVersion, Scope: in.Scope, Environment: in.Environment, At: a.now().UTC().Truncate(time.Second),
		Resources: len(inv.Resources), PriceSource: table.Source,
		Summary: Summary{Security: map[string]int{}, Vulnerabilities: map[string]int{}, Currency: table.Currency, MonthlyCost: est.After},
	}
	clouds := map[string]bool{}
	for _, r := range inv.Resources {
		if r.Cloud != "" {
			clouds[r.Cloud] = true
		}
	}
	for c := range clouds {
		rep.Clouds = append(rep.Clouds, c)
	}
	sort.Strings(rep.Clouds)

	// memory: accepted risks and the previous scan
	if a.Memory != nil && in.Scope != "" {
		accepted, err := a.Memory.Accepted(ctx, in.Scope)
		if err != nil {
			return Report{}, err
		}
		prev, _, err := a.Memory.LastScan(ctx, in.Scope, in.Environment.Name)
		if err != nil {
			return Report{}, err
		}
		before := map[string]bool{}
		if prev != nil {
			for _, f := range prev.Findings {
				before[f.ID] = true
			}
		}
		now := map[string]bool{}
		for i := range fs {
			now[fs[i].ID] = true
			if by, ok := accepted[fs[i].ID]; ok {
				fs[i].Accepted, fs[i].AcceptedBy = true, by
			}
			if prev != nil && !before[fs[i].ID] {
				fs[i].New = true
			}
		}
		if prev != nil {
			for id := range before {
				if !now[id] {
					rep.Resolved = append(rep.Resolved, id)
				}
			}
			sort.Strings(rep.Resolved)
		}
	}
	sortFindings(fs)
	for _, f := range fs {
		switch f.Category {
		case Security:
			rep.Summary.Security[f.Severity]++
		case Cost:
			rep.Summary.CostFindings++
			rep.Summary.MonthlySavings += f.MonthlySaving
		case Anomaly:
			rep.Summary.Anomalies++
		case Vulnerability:
			rep.Summary.Vulnerabilities[f.Severity]++
		}
		if f.New {
			rep.Summary.New++
		}
		if f.Accepted {
			rep.Summary.Accepted++
		}
	}
	rep.Summary.MonthlySavings = round2(rep.Summary.MonthlySavings)
	rep.Summary.Resolved = len(rep.Resolved)
	rep.Findings = fs
	rep.Score = score(fs)

	if a.Memory != nil && in.Scope != "" {
		if err := a.Memory.SaveScan(ctx, rep, actor); err != nil {
			return Report{}, err
		}
	}
	return rep, nil
}

// Thresholds turn a report into a pass/fail gate.
type Thresholds struct {
	FailOn       string       `json:"failOn,omitempty" yaml:"failOn"`             // lowest unaccepted security severity that fails (default high)
	MaxAnomalies int          `json:"maxAnomalies,omitempty" yaml:"maxAnomalies"` // -1 = ignore; default 0 high/critical anomalies
	MinScore     int          `json:"minScore,omitempty" yaml:"minScore"`
	Budget       *cost.Budget `json:"budget,omitempty" yaml:"budget"`
}

// Check returns the reasons a report fails (empty = pass). Accepted risks
// never fail the gate; they are still in the signed report.
func (t Thresholds) Check(r Report) []string {
	var v []string
	failOn := t.FailOn
	if failOn == "" {
		failOn = High
	}
	min := SeverityRank(failOn)
	anoms := 0
	for _, f := range r.Findings {
		if f.Accepted {
			continue
		}
		switch f.Category {
		case Security, Vulnerability:
			if SeverityRank(f.Severity) >= min {
				v = append(v, fmt.Sprintf("%s %s: %s (%s)", f.Severity, f.Rule, f.Title, f.Resource))
			}
		case Anomaly:
			if SeverityRank(f.Severity) >= SeverityRank(High) {
				anoms++
			}
		}
	}
	if t.MaxAnomalies >= 0 && anoms > t.MaxAnomalies {
		v = append(v, fmt.Sprintf("%d high-severity anomalies (allowed %d)", anoms, t.MaxAnomalies))
	}
	if t.MinScore > 0 && r.Score < t.MinScore {
		v = append(v, fmt.Sprintf("score %d is below the minimum %d", r.Score, t.MinScore))
	}
	if t.Budget != nil && t.Budget.MonthlyLimit > 0 && r.Summary.MonthlyCost > t.Budget.MonthlyLimit {
		v = append(v, fmt.Sprintf("estimated monthly cost %s exceeds the limit of %s", money(r.Summary.MonthlyCost, r.Summary.Currency), money(t.Budget.MonthlyLimit, r.Summary.Currency)))
	}
	return v
}

// gate is a policy.Gate over a fixed report: side-effect free, so it can be
// re-evaluated during retries and rollbacks with the same answer.
type gate struct {
	r Report
	t Thresholds
}

// Gate returns a fail-closed promotion gate for the report.
func Gate(r Report, t Thresholds) policy.Gate { return gate{r, t} }

func (g gate) Name() string { return "cloud-agent" }

func (g gate) Evaluate(_ context.Context, _ policy.Subject) (policy.Decision, error) {
	d, err := g.r.Digest()
	if err != nil {
		return policy.Decision{}, err
	}
	if v := g.t.Check(g.r); len(v) > 0 {
		return policy.Decision{Allowed: false, Reason: strings.Join(v, "; ") + " [report " + d + "]"}, nil
	}
	return policy.Decision{Allowed: true, Reason: fmt.Sprintf("score %d, no blocking findings [report %s]", g.r.Score, d)}, nil
}
