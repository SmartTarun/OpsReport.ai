package cloudagent

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
)

// Category of a finding.
const (
	Security = "security"
	Cost     = "cost"
	Anomaly  = "anomaly"
)

// Severity levels, lowest first.
const (
	Info     = "info"
	Low      = "low"
	Medium   = "medium"
	High     = "high"
	Critical = "critical"
)

var rank = map[string]int{Info: 0, Low: 1, Medium: 2, High: 3, Critical: 4}

// SeverityRank orders severities (unknown = -1).
func SeverityRank(s string) int {
	if r, ok := rank[strings.ToLower(s)]; ok {
		return r
	}
	return -1
}

// Finding is one thing the agent wants a person to look at.
type Finding struct {
	ID       string `json:"id"`   // stable across scans: rule + resource
	Rule     string `json:"rule"` // e.g. SEC-AWS-S3-PUBLIC
	Category string `json:"category"`
	Severity string `json:"severity"`
	Cloud    string `json:"cloud,omitempty"`
	Resource string `json:"resource,omitempty"` // Terraform address, or metric name for anomalies
	Title    string `json:"title"`
	Detail   string `json:"detail"`
	Fix      string `json:"fix"`
	// MonthlySaving is the estimated saving per month for cost findings.
	MonthlySaving float64 `json:"monthlySaving,omitempty"`
	// Accepted is set when a person accepted this risk earlier (agent memory).
	Accepted   bool   `json:"accepted,omitempty"`
	AcceptedBy string `json:"acceptedBy,omitempty"`
	// New is set when the finding was not in the previous scan.
	New bool `json:"new,omitempty"`
	// Vuln carries scanner details for vulnerability findings.
	Vuln *VulnInfo `json:"vuln,omitempty"`
}

// VulnInfo is what a scanner said about one vulnerability.
type VulnInfo struct {
	ID        string   `json:"id"`                  // CVE, GHSA or check id
	Kind      string   `json:"kind"`                // package | config | code
	Package   string   `json:"package,omitempty"`   // affected package
	Installed string   `json:"installed,omitempty"` // installed version
	Fixed     string   `json:"fixed,omitempty"`     // first fixed version, or remediation for config checks
	Where     []string `json:"where,omitempty"`     // scanner + target
}

func findingID(rule, resource string) string {
	sum := sha256.Sum256([]byte(rule + "\x00" + resource))
	return rule + ":" + hex.EncodeToString(sum[:6])
}

func newFinding(rule, cat, sev string, r Resource, title, detail, fix string) Finding {
	return Finding{ID: findingID(rule, r.Address), Rule: rule, Category: cat, Severity: sev, Cloud: r.Cloud, Resource: r.Address, Title: title, Detail: detail, Fix: fix}
}

// sortFindings puts the most severe first, then the biggest saving, then by id.
func sortFindings(fs []Finding) {
	sort.SliceStable(fs, func(i, j int) bool {
		a, b := fs[i], fs[j]
		if ra, rb := SeverityRank(a.Severity), SeverityRank(b.Severity); ra != rb {
			return ra > rb
		}
		if a.MonthlySaving != b.MonthlySaving {
			return a.MonthlySaving > b.MonthlySaving
		}
		return a.ID < b.ID
	})
}

func money(v float64, cur string) string { return fmt.Sprintf("%.2f %s", v, cur) }
