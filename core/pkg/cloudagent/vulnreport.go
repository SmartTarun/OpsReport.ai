package cloudagent

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

// VulnSLA is how many days each severity may stay open. Zero means the default:
// critical 7, high 30, medium 90, low 180, info none.
type VulnSLA struct {
	Critical int `json:"critical,omitempty"`
	High     int `json:"high,omitempty"`
	Medium   int `json:"medium,omitempty"`
	Low      int `json:"low,omitempty"`
}

func (s VulnSLA) days(sev string) int {
	pick := func(v, d int) int {
		if v > 0 {
			return v
		}
		return d
	}
	switch sev {
	case Critical:
		return pick(s.Critical, 7)
	case High:
		return pick(s.High, 30)
	case Medium:
		return pick(s.Medium, 90)
	case Low:
		return pick(s.Low, 180)
	}
	return 0
}

// VulnItem is one vulnerability in the report.
type VulnItem struct {
	FindingID string    `json:"findingId"`
	ID        string    `json:"id"`
	Severity  string    `json:"severity"`
	Kind      string    `json:"kind"`
	Package   string    `json:"package,omitempty"`
	Installed string    `json:"installed,omitempty"`
	Fixed     string    `json:"fixed,omitempty"`
	Title     string    `json:"title"`
	Fix       string    `json:"fix"`
	Where     []string  `json:"where,omitempty"`
	FirstSeen time.Time `json:"firstSeen"`
	DueBy     time.Time `json:"dueBy,omitempty"` // zero when the severity has no SLA
	Overdue   bool      `json:"overdue,omitempty"`
	New       bool      `json:"new,omitempty"`
	Accepted  bool      `json:"accepted,omitempty"`
	By        string    `json:"acceptedBy,omitempty"`
}

// Upgrade is one package upgrade and how many vulnerabilities it closes.
type Upgrade struct {
	Package string `json:"package"`
	From    string `json:"from,omitempty"`
	To      string `json:"to"`
	Fixes   int    `json:"fixes"`
	Worst   string `json:"worst"`
}

// VulnReport is the vulnerability management view of one signed scan: what is
// open, how bad, what is overdue against the SLA, and the upgrades that close
// the most. It is derived only from the scan and agent memory, so the same
// inputs always give the same report, and ScanDigest ties it to the signed scan.
type VulnReport struct {
	Scope       string         `json:"scope"`
	Environment string         `json:"environment"`
	At          time.Time      `json:"at"`
	ScanDigest  string         `json:"scanDigest"`
	SLA         map[string]int `json:"slaDays"`
	Total       int            `json:"total"`
	BySeverity  map[string]int `json:"bySeverity"`
	ByKind      map[string]int `json:"byKind"`
	Fixable     int            `json:"fixable"` // packages with a fixed version
	NoFix       int            `json:"noFix"`   // packages without one yet
	Overdue     int            `json:"overdue"`
	New         int            `json:"new"`
	Accepted    int            `json:"accepted"`
	Resolved    int            `json:"resolved"` // all findings closed since the previous scan
	Upgrades    []Upgrade      `json:"upgrades"`
	Items       []VulnItem     `json:"items"`
}

// VulnerabilityReport builds the report for a scan. With memory it dates each
// vulnerability from the first scan of this scope and environment that had it;
// without memory, from this scan.
func (a *Agent) VulnerabilityReport(ctx context.Context, rep Report, sla VulnSLA) (VulnReport, error) {
	if rep.At.IsZero() {
		return VulnReport{}, fmt.Errorf("%w: no scan report", ErrInput)
	}
	digest, err := rep.Digest()
	if err != nil {
		return VulnReport{}, err
	}
	first, err := a.firstSeen(ctx, rep)
	if err != nil {
		return VulnReport{}, err
	}
	vr := VulnReport{
		Scope: rep.Scope, Environment: rep.Environment.Name, At: rep.At, ScanDigest: digest,
		SLA:        map[string]int{},
		BySeverity: map[string]int{}, ByKind: map[string]int{},
		Resolved: len(rep.Resolved), Upgrades: []Upgrade{}, Items: []VulnItem{},
	}
	for _, s := range []string{Critical, High, Medium, Low} {
		vr.SLA[s] = sla.days(s)
	}
	ups := map[string]*Upgrade{}
	for _, f := range rep.Findings {
		if f.Category != Vulnerability {
			continue
		}
		v := VulnInfo{ID: f.Rule, Kind: strings.ToLower(strings.TrimPrefix(f.Rule, "VULN-"))}
		if f.Vuln != nil {
			v = *f.Vuln
		}
		it := VulnItem{FindingID: f.ID, ID: v.ID, Severity: f.Severity, Kind: v.Kind, Package: v.Package,
			Installed: v.Installed, Fixed: v.Fixed, Title: f.Title, Fix: f.Fix, Where: v.Where,
			FirstSeen: rep.At, New: f.New, Accepted: f.Accepted, By: f.AcceptedBy}
		if t, ok := first[f.ID]; ok && t.Before(rep.At) {
			it.FirstSeen = t
		}
		if d := sla.days(f.Severity); d > 0 {
			it.DueBy = it.FirstSeen.AddDate(0, 0, d)
			it.Overdue = !it.Accepted && rep.At.After(it.DueBy)
		}
		vr.Total++
		vr.BySeverity[f.Severity]++
		vr.ByKind[it.Kind]++
		if it.Kind == "package" {
			if it.Fixed != "" {
				vr.Fixable++
			} else {
				vr.NoFix++
			}
		}
		if it.Overdue {
			vr.Overdue++
		}
		if it.New {
			vr.New++
		}
		if it.Accepted {
			vr.Accepted++
		}
		if it.Kind == "package" && it.Fixed != "" && !it.Accepted {
			u := ups[it.Package]
			if u == nil {
				u = &Upgrade{Package: it.Package, From: it.Installed, Worst: Info}
				ups[it.Package] = u
			}
			u.Fixes++
			if laterVersion(it.Fixed, u.To) {
				u.To = it.Fixed
			}
			if SeverityRank(it.Severity) > SeverityRank(u.Worst) {
				u.Worst = it.Severity
			}
		}
		vr.Items = append(vr.Items, it)
	}
	sort.SliceStable(vr.Items, func(i, j int) bool {
		x, y := vr.Items[i], vr.Items[j]
		if x.Overdue != y.Overdue {
			return x.Overdue
		}
		if rx, ry := SeverityRank(x.Severity), SeverityRank(y.Severity); rx != ry {
			return rx > ry
		}
		if !x.DueBy.Equal(y.DueBy) {
			return x.DueBy.Before(y.DueBy)
		}
		return x.ID+x.Package < y.ID+y.Package
	})
	for _, u := range ups {
		vr.Upgrades = append(vr.Upgrades, *u)
	}
	sort.Slice(vr.Upgrades, func(i, j int) bool {
		x, y := vr.Upgrades[i], vr.Upgrades[j]
		if rx, ry := SeverityRank(x.Worst), SeverityRank(y.Worst); rx != ry {
			return rx > ry
		}
		if x.Fixes != y.Fixes {
			return x.Fixes > y.Fixes
		}
		return x.Package < y.Package
	})
	return vr, nil
}

// firstSeen maps finding id to the earliest scan of this scope and environment
// that contained it.
func (a *Agent) firstSeen(ctx context.Context, rep Report) (map[string]time.Time, error) {
	out := map[string]time.Time{}
	if a.Memory == nil || rep.Scope == "" {
		return out, nil
	}
	entries, err := a.Memory.List(ctx, rep.Scope, KindScan, 1000)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		var old Report
		if json.Unmarshal(e.Body, &old) != nil || old.Environment.Name != rep.Environment.Name {
			continue
		}
		for _, f := range old.Findings {
			if f.Category != Vulnerability {
				continue
			}
			if t, ok := out[f.ID]; !ok || old.At.Before(t) {
				out[f.ID] = old.At
			}
		}
	}
	return out, nil
}

// laterVersion reports whether a is a later version than b, comparing dotted
// numeric parts and falling back to text. Scanners may list several fixed
// versions; the upgrade must reach the highest one needed.
func laterVersion(a, b string) bool {
	if b == "" {
		return a != ""
	}
	pa, pb := strings.FieldsFunc(a, sep), strings.FieldsFunc(b, sep)
	for i := 0; i < len(pa) && i < len(pb); i++ {
		var na, nb int
		_, ea := fmt.Sscanf(pa[i], "%d", &na)
		_, eb := fmt.Sscanf(pb[i], "%d", &nb)
		if ea == nil && eb == nil && na != nb {
			return na > nb
		}
		if (ea != nil || eb != nil) && pa[i] != pb[i] {
			return pa[i] > pb[i]
		}
	}
	return len(pa) > len(pb)
}

func sep(r rune) bool { return r == '.' || r == '-' || r == '+' || r == ',' || r == ' ' }

// Markdown renders the report for people: a customer, an auditor or a release
// approver. It has no model-written text.
func (vr VulnReport) Markdown() string {
	var b strings.Builder
	day := func(t time.Time) string { return t.UTC().Format("2 Jan 2006") }
	fmt.Fprintf(&b, "# Vulnerability report\n\n")
	where := ""
	if vr.Scope != "" {
		where = "Engagement **" + vr.Scope + "**, "
	}
	if vr.Environment != "" {
		where += "environment **" + vr.Environment + "**, "
	}
	fmt.Fprintf(&b, "%s.\n\n", title(where+"scanned "+vr.At.UTC().Format("2 Jan 2006 15:04 MST")))
	fmt.Fprintf(&b, "Scan report digest `%s` (the digest the signed scan report carries).\n\n", vr.ScanDigest)
	b.WriteString("## Summary\n\n| | Count |\n|---|---|\n")
	for _, s := range []string{Critical, High, Medium, Low, Info} {
		fmt.Fprintf(&b, "| %s | %d |\n", title(s), vr.BySeverity[s])
	}
	fmt.Fprintf(&b, "| **Total open** | **%d** |\n\n", vr.Total)
	fmt.Fprintf(&b, "- Overdue against the SLA: **%d**\n", vr.Overdue)
	fmt.Fprintf(&b, "- New since the previous scan: %d; findings closed since then: %d\n", vr.New, vr.Resolved)
	fmt.Fprintf(&b, "- Packages with a fix available: %d; with no fix yet: %d\n", vr.Fixable, vr.NoFix)
	fmt.Fprintf(&b, "- Misconfigurations: %d; code issues: %d\n", vr.ByKind["config"], vr.ByKind["code"])
	fmt.Fprintf(&b, "- Accepted risks (recorded with a reason in agent memory): %d\n\n", vr.Accepted)
	fmt.Fprintf(&b, "SLA, days to fix from first seen: critical %d, high %d, medium %d, low %d.\n\n",
		vr.SLA[Critical], vr.SLA[High], vr.SLA[Medium], vr.SLA[Low])
	if len(vr.Upgrades) > 0 {
		b.WriteString("## Fix first\n\nThese upgrades close the most risk:\n\n| Package | From | To | Closes | Worst |\n|---|---|---|---|---|\n")
		for _, u := range vr.Upgrades {
			fmt.Fprintf(&b, "| %s | %s | %s | %d | %s |\n", u.Package, u.From, u.To, u.Fixes, title(u.Worst))
		}
		b.WriteString("\n")
	}
	b.WriteString("## All vulnerabilities\n\n| ID | Severity | Package or check | Fix | First seen | Due | Status |\n|---|---|---|---|---|---|---|\n")
	for _, it := range vr.Items {
		what := it.Package
		if it.Installed != "" {
			what += " " + it.Installed
		}
		if it.Kind != "package" && len(it.Where) > 0 {
			what = it.Where[0]
		}
		if what == "" {
			what = it.Kind
		}
		status := "Open"
		switch {
		case it.Accepted:
			status = "Accepted by " + it.By
		case it.Overdue:
			status = "**Overdue**"
		case it.New:
			status = "New"
		}
		due := "-"
		if !it.DueBy.IsZero() {
			due = day(it.DueBy)
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %s | %s |\n", it.ID, title(it.Severity), cell(what), cell(it.Fix), day(it.FirstSeen), due, status)
	}
	b.WriteString("\nFindings come from the customer's own scanners (Trivy, Grype, SARIF tools such as Checkov and tfsec), deduplicated across scanners. Nothing here was written by AI.\n")
	return b.String()
}

func title(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func cell(s string) string { return strings.ReplaceAll(strings.ReplaceAll(s, "|", "/"), "\n", " ") }
