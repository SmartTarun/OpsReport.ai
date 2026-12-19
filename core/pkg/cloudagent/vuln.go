package cloudagent

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// Vulnerability is the category of findings from scanners.
const Vulnerability = "vulnerability"

// ScannerReport is raw output from a free, local scanner. The agent reads:
//   - Trivy JSON (trivy image|fs|config --format json)
//   - Grype JSON (grype <target> -o json)
//   - SARIF 2.1 (Checkov, tfsec, Trivy --format sarif, Semgrep, CodeQL, ...)
//
// The agent does not download vulnerability databases or call any service:
// scanners run in the customer's pipeline and the agent triages what they found.
type ScannerReport struct {
	Name   string          `json:"name"`             // e.g. "storefront image"
	Format string          `json:"format,omitempty"` // trivy | grype | sarif ("" = detect)
	Data   json.RawMessage `json:"data"`
}

// VulnOptions tune triage.
type VulnOptions struct {
	// IgnoreUnfixed leaves out vulnerabilities with no fixed version.
	IgnoreUnfixed bool `json:"ignoreUnfixed,omitempty"`
	// MinSeverity leaves out anything below it (default low).
	MinSeverity string `json:"minSeverity,omitempty"`
}

func normSev(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "critical":
		return Critical
	case "high", "error":
		return High
	case "medium", "moderate", "warning":
		return Medium
	case "low", "note":
		return Low
	case "negligible", "none", "info", "unknown", "":
		return Info
	}
	return Info
}

type vuln struct {
	id, pkg, installed, fixed, sev, title, target, kind string
}

func detect(d json.RawMessage) string {
	var probe map[string]json.RawMessage
	if json.Unmarshal(d, &probe) != nil {
		return ""
	}
	switch {
	case probe["runs"] != nil && probe["version"] != nil:
		return "sarif"
	case probe["matches"] != nil:
		return "grype"
	case probe["Results"] != nil || probe["SchemaVersion"] != nil:
		return "trivy"
	}
	return ""
}

func parseTrivy(d json.RawMessage) ([]vuln, error) {
	var doc struct {
		ArtifactName string `json:"ArtifactName"`
		Results      []struct {
			Target          string `json:"Target"`
			Vulnerabilities []struct {
				VulnerabilityID  string `json:"VulnerabilityID"`
				PkgName          string `json:"PkgName"`
				InstalledVersion string `json:"InstalledVersion"`
				FixedVersion     string `json:"FixedVersion"`
				Severity         string `json:"Severity"`
				Title            string `json:"Title"`
			} `json:"Vulnerabilities"`
			Misconfigurations []struct {
				ID         string `json:"ID"`
				Title      string `json:"Title"`
				Severity   string `json:"Severity"`
				Resolution string `json:"Resolution"`
				Status     string `json:"Status"`
			} `json:"Misconfigurations"`
		} `json:"Results"`
	}
	if err := json.Unmarshal(d, &doc); err != nil {
		return nil, err
	}
	var out []vuln
	for _, r := range doc.Results {
		for _, v := range r.Vulnerabilities {
			out = append(out, vuln{v.VulnerabilityID, v.PkgName, v.InstalledVersion, v.FixedVersion, normSev(v.Severity), v.Title, r.Target, "package"})
		}
		for _, m := range r.Misconfigurations {
			if m.Status == "PASS" {
				continue
			}
			out = append(out, vuln{m.ID, "", "", m.Resolution, normSev(m.Severity), m.Title, r.Target, "config"})
		}
	}
	return out, nil
}

func parseGrype(d json.RawMessage) ([]vuln, error) {
	var doc struct {
		Matches []struct {
			Vulnerability struct {
				ID          string `json:"id"`
				Severity    string `json:"severity"`
				Description string `json:"description"`
				Fix         struct {
					Versions []string `json:"versions"`
					State    string   `json:"state"`
				} `json:"fix"`
			} `json:"vulnerability"`
			Artifact struct {
				Name      string `json:"name"`
				Version   string `json:"version"`
				Locations []struct {
					Path string `json:"path"`
				} `json:"locations"`
			} `json:"artifact"`
		} `json:"matches"`
	}
	if err := json.Unmarshal(d, &doc); err != nil {
		return nil, err
	}
	var out []vuln
	for _, m := range doc.Matches {
		target := ""
		if len(m.Artifact.Locations) > 0 {
			target = m.Artifact.Locations[0].Path
		}
		out = append(out, vuln{m.Vulnerability.ID, m.Artifact.Name, m.Artifact.Version, strings.Join(m.Vulnerability.Fix.Versions, ", "), normSev(m.Vulnerability.Severity), clip(m.Vulnerability.Description, 160), target, "package"})
	}
	return out, nil
}

func parseSARIF(d json.RawMessage) ([]vuln, error) {
	var doc struct {
		Runs []struct {
			Tool struct {
				Driver struct {
					Name  string `json:"name"`
					Rules []struct {
						ID               string `json:"id"`
						ShortDescription struct {
							Text string `json:"text"`
						} `json:"shortDescription"`
						Properties map[string]any `json:"properties"`
						Default    struct {
							Level string `json:"level"`
						} `json:"defaultConfiguration"`
					} `json:"rules"`
				} `json:"driver"`
			} `json:"tool"`
			Results []struct {
				RuleID  string `json:"ruleId"`
				Level   string `json:"level"`
				Message struct {
					Text string `json:"text"`
				} `json:"message"`
				Locations []struct {
					Physical struct {
						Artifact struct {
							URI string `json:"uri"`
						} `json:"artifactLocation"`
						Region struct {
							StartLine int `json:"startLine"`
						} `json:"region"`
					} `json:"physicalLocation"`
				} `json:"locations"`
			} `json:"results"`
		} `json:"runs"`
	}
	if err := json.Unmarshal(d, &doc); err != nil {
		return nil, err
	}
	var out []vuln
	for _, run := range doc.Runs {
		rules := map[string]struct{ title, sev string }{}
		for _, r := range run.Tool.Driver.Rules {
			sev := r.Default.Level
			if s, ok := r.Properties["security-severity"]; ok { // CVSS-style number as text
				var f float64
				fmt.Sscan(str(s), &f)
				switch {
				case f >= 9:
					sev = "critical"
				case f >= 7:
					sev = "high"
				case f >= 4:
					sev = "medium"
				case f > 0:
					sev = "low"
				}
			} else if s, ok := r.Properties["severity"]; ok {
				sev = str(s)
			}
			rules[r.ID] = struct{ title, sev string }{r.ShortDescription.Text, sev}
		}
		for _, res := range run.Results {
			ru := rules[res.RuleID]
			sev := ru.sev
			if sev == "" {
				sev = res.Level
			}
			target := ""
			if len(res.Locations) > 0 {
				l := res.Locations[0].Physical
				target = l.Artifact.URI
				if l.Region.StartLine > 0 {
					target += fmt.Sprintf(":%d", l.Region.StartLine)
				}
			}
			title := ru.title
			if title == "" {
				title = clip(res.Message.Text, 160)
			}
			out = append(out, vuln{res.RuleID, run.Tool.Driver.Name, "", "", normSev(sev), title, target, "code"})
		}
	}
	return out, nil
}

// TriageVulnerabilities turns scanner reports into findings: one per
// vulnerability and package (deduplicated across scanners and targets), with
// the fix, most severe first.
func TriageVulnerabilities(reports []ScannerReport, opt VulnOptions) ([]Finding, error) {
	min := SeverityRank(opt.MinSeverity)
	if min < 0 {
		min = SeverityRank(Low)
	}
	type key struct{ id, pkg string }
	merged := map[key]*Finding{}
	targets := map[key][]string{}
	for _, rep := range reports {
		format := rep.Format
		if format == "" {
			format = detect(rep.Data)
		}
		var vs []vuln
		var err error
		switch format {
		case "trivy":
			vs, err = parseTrivy(rep.Data)
		case "grype":
			vs, err = parseGrype(rep.Data)
		case "sarif":
			vs, err = parseSARIF(rep.Data)
		default:
			return nil, fmt.Errorf("%w: %s is not Trivy JSON, Grype JSON or SARIF", ErrInput, rep.Name)
		}
		if err != nil {
			return nil, fmt.Errorf("%w: %s: %v", ErrInput, rep.Name, err)
		}
		for _, v := range vs {
			if SeverityRank(v.sev) < min {
				continue
			}
			if opt.IgnoreUnfixed && v.kind == "package" && v.fixed == "" {
				continue
			}
			k := key{v.id, v.pkg}
			where := rep.Name
			if v.target != "" {
				where += " " + v.target
			}
			targets[k] = append(targets[k], where)
			if f, ok := merged[k]; ok {
				if SeverityRank(v.sev) > SeverityRank(f.Severity) {
					f.Severity = v.sev
				}
				continue
			}
			rule := "VULN-" + strings.ToUpper(v.kind)
			res := Resource{Address: v.pkg}
			if v.pkg == "" {
				res.Address = v.id
			}
			fix := "No fixed version yet: reduce exposure (remove the package, restrict network access) and watch for a fix."
			switch {
			case v.kind == "package" && v.fixed != "":
				fix = fmt.Sprintf("Upgrade %s from %s to %s and rebuild.", v.pkg, v.installed, v.fixed)
			case v.kind == "config" && v.fixed != "":
				fix = v.fixed
			case v.kind == "code":
				fix = "Fix the flagged code or configuration and re-run the scanner."
			}
			title := v.id
			if v.title != "" {
				title += ": " + v.title
			}
			f := newFinding(rule, Vulnerability, v.sev, res, clip(title, 160), "", fix)
			f.ID = findingID(rule, v.id+"|"+v.pkg)
			f.Vuln = &VulnInfo{ID: v.id, Kind: v.kind, Package: v.pkg, Installed: v.installed, Fixed: v.fixed}
			merged[k] = &f
		}
	}
	out := []Finding{}
	for k, f := range merged {
		ts := targets[k]
		sort.Strings(ts)
		ts = dedupe(ts)
		f.Vuln.Where = ts
		if len(ts) > 3 {
			f.Detail = fmt.Sprintf("Found in %s and %d more.", strings.Join(ts[:3], "; "), len(ts)-3)
		} else {
			f.Detail = "Found in " + strings.Join(ts, "; ") + "."
		}
		out = append(out, *f)
	}
	sortFindings(out)
	return out, nil
}

func dedupe(xs []string) []string {
	out := xs[:0]
	for i, x := range xs {
		if i == 0 || x != xs[i-1] {
			out = append(out, x)
		}
	}
	return out
}
