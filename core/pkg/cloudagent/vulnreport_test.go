package cloudagent

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func vulnScan(t *testing.T, a *Agent, at time.Time) Report {
	t.Helper()
	a.Now = func() time.Time { return at }
	rep, err := a.Scan(context.Background(), ScanInput{
		Scope:       "acme",
		Environment: Env{Name: "prod", Production: true},
		Scanners: []ScannerReport{
			{Name: "storefront image", Data: json.RawMessage(read(t, "trivy-storefront.json"))},
			{Name: "checkov", Data: json.RawMessage(read(t, "checkov.sarif"))},
		},
	}, "maya")
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func TestVulnerabilityReport(t *testing.T) {
	mem, err := OpenMemory(filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer mem.Close()
	a := &Agent{Memory: mem}
	first := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	vulnScan(t, a, first)
	now := time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)
	rep := vulnScan(t, a, now)

	vr, err := a.VulnerabilityReport(context.Background(), rep, VulnSLA{})
	if err != nil {
		t.Fatal(err)
	}
	if vr.Total == 0 || vr.Total != len(vr.Items) {
		t.Fatalf("total %d items %d", vr.Total, len(vr.Items))
	}
	if vr.ScanDigest == "" || !strings.HasPrefix(vr.ScanDigest, "sha256:") && len(vr.ScanDigest) < 32 {
		t.Fatalf("digest %q", vr.ScanDigest)
	}
	sum := 0
	for _, n := range vr.BySeverity {
		sum += n
	}
	if sum != vr.Total || vr.Fixable+vr.NoFix != vr.Total-vr.ByKind["config"]-vr.ByKind["code"] {
		t.Fatalf("counts do not add up: %+v", vr)
	}
	// Items first seen on 1 Nov: a critical (7 days) is overdue by 19 Dec.
	var crit *VulnItem
	for i := range vr.Items {
		if vr.Items[i].Severity == Critical {
			crit = &vr.Items[i]
			break
		}
	}
	if crit == nil {
		t.Fatal("no critical vulnerability in the Acme data")
	}
	if !crit.FirstSeen.Equal(first) || !crit.DueBy.Equal(first.AddDate(0, 0, 7)) || !crit.Overdue {
		t.Fatalf("critical SLA wrong: %+v", crit)
	}
	if vr.Overdue == 0 {
		t.Fatal("overdue not counted")
	}
	// Upgrades are grouped: one line per package, fixing every CVE it has.
	if len(vr.Upgrades) == 0 || vr.Upgrades[0].Fixes == 0 || vr.Upgrades[0].To == "" {
		t.Fatalf("upgrades %+v", vr.Upgrades)
	}
	md := vr.Markdown()
	for _, want := range []string{"# Vulnerability report", "acme", "Overdue", "Fix first", crit.ID, "sha256"} {
		if !strings.Contains(md, want) {
			t.Fatalf("markdown lacks %q:\n%s", want, md)
		}
	}
	// Same input, same report: the report is a pure function of scan + memory.
	again, _ := a.VulnerabilityReport(context.Background(), rep, VulnSLA{})
	if again.Markdown() != md {
		t.Fatal("report is not deterministic")
	}
}

func TestVulnerabilityReportAcceptedAndNoMemory(t *testing.T) {
	a := &Agent{}
	rep := vulnScan(t, a, time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC))
	rep.Findings[0].Accepted, rep.Findings[0].AcceptedBy = true, "maya"
	vr, err := a.VulnerabilityReport(context.Background(), rep, VulnSLA{Critical: 1})
	if err != nil {
		t.Fatal(err)
	}
	if vr.Accepted != 1 {
		t.Fatalf("accepted %d", vr.Accepted)
	}
	for _, it := range vr.Items {
		if it.Accepted && it.Overdue {
			t.Fatal("an accepted risk cannot be overdue")
		}
		if !it.FirstSeen.Equal(rep.At) {
			t.Fatalf("without memory first seen is the scan time: %+v", it)
		}
	}
	if _, err := a.VulnerabilityReport(context.Background(), Report{}, VulnSLA{}); err == nil {
		t.Fatal("empty report accepted")
	}
}
