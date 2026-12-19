package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/cloudagent"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/qeagent"
)

// The agent commands run offline on files: no server, no network, no model.

func readJSONFile(path string, v any) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// cloudScan: opsrelease cloud-agent scan --plan prod=plan.json [--usage u.json] [--series s.json] [--scanner trivy.json] [--env prod --production] [--sign key] [--fail-on high]
func cloudScan(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlags("cloud-agent scan", stderr)
	var plans, scanners multi
	fs.Var(&plans, "plan", "terraform show -json output, as [workspace=]file (repeatable)")
	fs.Var(&scanners, "scanner", "Trivy JSON, Grype JSON or SARIF file (repeatable)")
	usage := fs.String("usage", "", "utilisation JSON (address -> {cpuAvg, cpuP95, days, attached})")
	series := fs.String("series", "", "metric series JSON for anomaly detection")
	envName := fs.String("env", "", "environment name, e.g. prod")
	prod := fs.Bool("production", false, "production rules: keep high availability")
	key := fs.String("sign", "", "policy signing key: write a DSSE-signed report")
	out := fs.String("out", "", "write the report (or signed envelope) to this file")
	vulnOut := fs.String("vuln-report", "", "also write the vulnerability report (Markdown) to this file")
	failOn := fs.String("fail-on", "high", "lowest security/vulnerability severity that fails (critical|high|medium|low)")
	asJSON := jsonFlag(fs)
	if _, err := parse(fs, args); err != nil {
		return exitUsage
	}
	in := cloudagent.ScanInput{Environment: cloudagent.Env{Name: *envName, Production: *prod}, Plans: map[string]json.RawMessage{}}
	for _, p := range plans {
		ws, file, ok := strings.Cut(p, "=")
		if !ok {
			file, ws = p, strings.TrimSuffix(filepath.Base(p), filepath.Ext(p))
		}
		raw, err := os.ReadFile(file)
		if err != nil {
			return fail(stderr, exitErr, err)
		}
		in.Plans[ws] = raw
	}
	for _, s := range scanners {
		raw, err := os.ReadFile(s)
		if err != nil {
			return fail(stderr, exitErr, err)
		}
		in.Scanners = append(in.Scanners, cloudagent.ScannerReport{Name: filepath.Base(s), Data: raw})
	}
	if *usage != "" {
		if err := readJSONFile(*usage, &in.Usage); err != nil {
			return fail(stderr, exitErr, err)
		}
	}
	if *series != "" {
		if err := readJSONFile(*series, &in.Series); err != nil {
			return fail(stderr, exitErr, err)
		}
	}
	rep, err := (&cloudagent.Agent{}).Scan(ctx, in, "cli")
	if err != nil {
		return fail(stderr, exitUsage, err)
	}
	var doc any = rep
	if *key != "" {
		s, err := loadSigner(*key)
		if err != nil {
			return fail(stderr, exitErr, err)
		}
		env, err := cloudagent.Sign(rep, s)
		if err != nil {
			return fail(stderr, exitErr, err)
		}
		doc = env
	}
	if *out != "" {
		b, _ := json.MarshalIndent(doc, "", "  ")
		if err := writeAtomic(*out, append(b, '\n')); err != nil {
			return fail(stderr, exitErr, err)
		}
	}
	if *vulnOut != "" {
		vr, err := (&cloudagent.Agent{}).VulnerabilityReport(ctx, rep, cloudagent.VulnSLA{})
		if err != nil {
			return fail(stderr, exitErr, err)
		}
		if err := writeAtomic(*vulnOut, []byte(vr.Markdown())); err != nil {
			return fail(stderr, exitErr, err)
		}
	}
	violations := cloudagent.Thresholds{FailOn: *failOn}.Check(rep)
	if *asJSON {
		writeJSON(stdout, doc)
	} else {
		d, _ := rep.Digest()
		fmt.Fprintf(stdout, "Score %d/100 · %d resources on %s · report %s\n", rep.Score, rep.Resources, strings.Join(rep.Clouds, ", "), d)
		fmt.Fprintf(stdout, "Security: %v  Vulnerabilities: %v  Savings: %.2f %s a month  Anomalies: %d\n\n",
			bySeverity(rep.Summary.Security), bySeverity(rep.Summary.Vulnerabilities), rep.Summary.MonthlySavings, rep.Summary.Currency, rep.Summary.Anomalies)
		rows := [][]string{}
		for _, f := range rep.Findings {
			save := ""
			if f.MonthlySaving > 0 {
				save = fmt.Sprintf("%.2f", f.MonthlySaving)
			}
			rows = append(rows, []string{f.Severity, f.Category, clip(f.Title, 48), clip(f.Resource, 44), save})
		}
		table(stdout, []string{"SEVERITY", "TYPE", "FINDING", "RESOURCE", "SAVES/MO"}, rows)
		if len(violations) > 0 {
			fmt.Fprintf(stdout, "\nGate: FAIL\n  - %s\n", strings.Join(violations, "\n  - "))
		} else {
			fmt.Fprintln(stdout, "\nGate: PASS")
		}
	}
	if len(violations) > 0 {
		return exitDenied
	}
	return exitOK
}

// cloudAdvise: opsrelease cloud-agent advise --brd brd.pdf [--json]
func cloudAdvise(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlags("cloud-agent advise", stderr)
	brd := fs.String("brd", "", "business requirements document (PDF, DOCX, Markdown or text)")
	asJSON := jsonFlag(fs)
	if _, err := parse(fs, args); err != nil || *brd == "" {
		fmt.Fprintln(stderr, "usage: cloud-agent advise --brd <file> [--json]")
		return exitUsage
	}
	raw, err := os.ReadFile(*brd)
	if err != nil {
		return fail(stderr, exitErr, err)
	}
	req, _, err := cloudagent.ExtractDocument(filepath.Base(*brd), raw)
	if err != nil {
		return fail(stderr, exitUsage, err)
	}
	adv := (&cloudagent.Agent{}).Advise(ctx, req, nil)
	if *asJSON {
		writeJSON(stdout, adv)
		return exitOK
	}
	fmt.Fprintln(stdout, adv.Summary)
	for _, o := range adv.Options {
		fmt.Fprintf(stdout, "\n%s · %s · %s: %.2f %s a month on demand, %.2f after savings\n", o.Label, o.Pattern, o.Region, o.Monthly, adv.Currency, o.Optimized)
		rows := [][]string{}
		for _, c := range o.Components {
			rows = append(rows, []string{c.Role, clip(c.Service, 50), clip(c.Size, 40), fmt.Sprint(c.Count), fmt.Sprintf("%.2f", c.Monthly)})
		}
		table(stdout, []string{"ROLE", "SERVICE", "SIZE", "N", "MONTHLY"}, rows)
	}
	fmt.Fprintf(stdout, "\n%s\n", adv.PriceSource)
	return exitOK
}

// qeReview: opsrelease qe review --junit run1.xml --junit run2.xml [--coverage lcov.info] [--baseline 80] [--defects defects.json]
func qeReview(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlags("qe review", stderr)
	var runs multi
	fs.Var(&runs, "junit", "JUnit XML of one run, oldest first (repeatable)")
	cov := fs.String("coverage", "", "Cobertura XML, LCOV or Go cover profile")
	baseline := fs.Float64("baseline", -1, "coverage on main, in percent, for the delta")
	defects := fs.String("defects", "", "defects JSON exported from your tracker")
	asJSON := jsonFlag(fs)
	if _, err := parse(fs, args); err != nil {
		return exitUsage
	}
	in := qeagent.Input{}
	for _, r := range runs {
		raw, err := os.ReadFile(r)
		if err != nil {
			return fail(stderr, exitErr, err)
		}
		in.Runs = append(in.Runs, qeagent.Run{Name: filepath.Base(r), JUnit: string(raw)})
	}
	if *cov != "" {
		raw, err := os.ReadFile(*cov)
		if err != nil {
			return fail(stderr, exitErr, err)
		}
		in.Coverage = &qeagent.Coverage{Data: string(raw)}
	}
	if *baseline >= 0 {
		in.BaselineCoverage = baseline
	}
	if *defects != "" {
		if err := readJSONFile(*defects, &in.Defects); err != nil {
			return fail(stderr, exitErr, err)
		}
	}
	rep, err := (&qeagent.Agent{}).Review(ctx, in)
	if err != nil {
		return fail(stderr, exitUsage, err)
	}
	if *asJSON {
		writeJSON(stdout, rep)
	} else {
		fmt.Fprintln(stdout, rep.Summary)
		for _, a := range rep.Advice {
			fmt.Fprintln(stdout, "  - "+a)
		}
	}
	if !rep.Pass {
		return exitDenied
	}
	return exitOK
}

// bySeverity writes counts worst first, e.g. "6 critical, 3 high".
func bySeverity(m map[string]int) string {
	var parts []string
	for _, s := range []string{"critical", "high", "medium", "low", "info"} {
		if m[s] > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", m[s], s))
		}
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, ", ")
}
