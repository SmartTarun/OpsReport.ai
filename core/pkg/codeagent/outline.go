package codeagent

import (
	"fmt"
	"path"
	"regexp"
	"strings"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/pipelinefile"
)

var tfBlockRE = regexp.MustCompile(`^\s*(resource|data|module|variable|output|provider|locals|terraform)\b\s*(?:"([^"]+)")?\s*(?:"([^"]+)")?`)

// Outline describes a file without a model: Terraform blocks, a pipeline
// file's stages and problems, or the headings of other files.
func Outline(p, content string) string {
	base := path.Base(p)
	lines := strings.Split(content, "\n")
	var b strings.Builder
	switch {
	case base == ".oprelease.yml" || base == ".oprelease.yaml":
		f, err := pipelinefile.Parse([]byte(content))
		fmt.Fprintf(&b, "**%s** is the Ops-release.ai pipeline file (%d lines).\n", p, len(lines))
		if err != nil {
			b.WriteString("\nIt does not validate yet:\n")
			for _, ps := range Check(p, content) {
				b.WriteString("- " + ps + "\n")
			}
			return b.String()
		}
		fmt.Fprintf(&b, "\n- Pipeline **%s**, triggered on branches %s\n", f.Name, strings.Join(f.Trigger.Branches, ", "))
		if order, err := f.Order(); err == nil && len(order) > 0 {
			fmt.Fprintf(&b, "- Workspaces in apply order: %s\n", strings.Join(order, " -> "))
		}
		if len(f.Modules) > 0 {
			var ms []string
			for _, m := range f.Modules {
				ms = append(ms, m.Name+"@"+m.Version)
			}
			fmt.Fprintf(&b, "- Predefined modules: %s\n", strings.Join(ms, ", "))
		}
		fmt.Fprintf(&b, "- %d checks, %d policy rules", len(f.Checks), len(f.Policies.Rules))
		if f.Cost.MonthlyLimit > 0 {
			fmt.Fprintf(&b, ", cost gate (monthly limit %g)", f.Cost.MonthlyLimit)
		}
		b.WriteString("\n")
		if len(f.Monitoring.Probes) > 0 {
			fmt.Fprintf(&b, "- %d health probes over a %s window; unhealthy means automatic rollback\n", len(f.Monitoring.Probes), f.Monitoring.Window)
		}
		var envs []string
		for n := range f.Environments {
			envs = append(envs, n)
		}
		if len(envs) > 0 {
			fmt.Fprintf(&b, "- Environment overrides: %s\n", strings.Join(sortStrings(envs), ", "))
		}
		b.WriteString("\nThe file validates against the schema.")
		return b.String()
	case strings.HasSuffix(base, ".tf"):
		kinds := map[string][]string{}
		order := []string{"terraform", "provider", "module", "resource", "data", "variable", "locals", "output"}
		for i, l := range lines {
			m := tfBlockRE.FindStringSubmatch(l)
			if m == nil || strings.HasPrefix(l, " ") || strings.HasPrefix(l, "\t") {
				continue
			}
			name := strings.TrimSpace(strings.Join([]string{m[2], m[3]}, "."))
			name = strings.Trim(name, ".")
			if name == "" {
				name = m[1]
			}
			kinds[m[1]] = append(kinds[m[1]], fmt.Sprintf("`%s` (line %d)", name, i+1))
		}
		fmt.Fprintf(&b, "**%s** is Terraform (%d lines).\n", p, len(lines))
		labels := map[string]string{"terraform": "Settings", "provider": "Providers", "module": "Modules", "resource": "Resources",
			"data": "Data sources", "variable": "Inputs (variables)", "locals": "Locals", "output": "Outputs"}
		any := false
		for _, k := range order {
			if len(kinds[k]) == 0 {
				continue
			}
			any = true
			fmt.Fprintf(&b, "\n- %s: %s", labels[k], strings.Join(kinds[k], ", "))
		}
		if !any {
			b.WriteString("\nNo Terraform blocks found.")
		}
		return b.String()
	}
	fmt.Fprintf(&b, "**%s**: %d lines", p, len(lines))
	var heads []string
	for i, l := range lines {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "#") && strings.HasSuffix(base, ".md") || strings.HasPrefix(t, "func ") || strings.HasPrefix(t, "def ") ||
			strings.HasPrefix(t, "class ") || strings.HasPrefix(t, "package ") || strings.HasPrefix(t, "function ") {
			heads = append(heads, fmt.Sprintf("line %d: `%s`", i+1, clip(t, 80)))
		}
		if len(heads) == 20 {
			break
		}
	}
	if len(heads) > 0 {
		b.WriteString(".\n\n- " + strings.Join(heads, "\n- "))
	} else {
		b.WriteString(".")
	}
	return b.String()
}

func sortStrings(s []string) []string {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
	return s
}
