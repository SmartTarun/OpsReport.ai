// Package pipelinefile reads .oprelease.yml, the pipeline-as-code file a
// team keeps in its repository. One file declares what a release of the
// repository is (Terraform workspaces, artifacts, catalog modules), how it
// is checked (fmt/validate/scripts, OPA policies, a cost budget) and what
// "healthy" means after it is applied (probes and metric thresholds that
// trigger automatic rollback), with per-environment overrides.
//
// The release stages themselves are fixed and not configurable: checks ->
// plan -> sealed, signed bundle with policy and cost attestations ->
// preflight -> approvals -> lease-locked apply -> verify -> known-good or
// rollback. The file configures each stage; it cannot skip one. Approvals
// are not in the file on purpose: they belong to the environment (platform
// configuration), so a repository cannot lower its own approval bar.
package pipelinefile

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/cost"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/modules"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/monitor"
)

// Names the engine looks for, in order.
var Names = []string{".oprelease.yml", ".oprelease.yaml"}

//go:embed oprelease.schema.json
var schema []byte

// Schema returns the JSON Schema of the file (draft 2020-12).
func Schema() []byte { return schema }

var ErrInvalid = errors.New("pipelinefile: invalid")

// File is .oprelease.yml.
type File struct {
	Version      int                    `yaml:"version" json:"version"`
	Name         string                 `yaml:"name" json:"name"`
	Trigger      Trigger                `yaml:"trigger" json:"trigger"`
	Variables    map[string]any         `yaml:"variables" json:"variables,omitempty"`
	Artifacts    []Artifact             `yaml:"artifacts" json:"artifacts,omitempty"`
	Modules      []ModuleRef            `yaml:"modules" json:"modules,omitempty"`
	Workspaces   []Workspace            `yaml:"workspaces" json:"workspaces"`
	Checks       []Check                `yaml:"checks" json:"checks,omitempty"`
	Policies     Policies               `yaml:"policies" json:"policies"`
	Cost         cost.Budget            `yaml:"cost" json:"cost"`
	Monitoring   Monitoring             `yaml:"monitoring" json:"monitoring"`
	Environments map[string]Environment `yaml:"environments" json:"environments,omitempty"`
}

// Trigger selects the pushes that start a release.
type Trigger struct {
	Branches []string `yaml:"branches" json:"branches,omitempty"` // globs; default: the default branch
	Paths    []string `yaml:"paths" json:"paths,omitempty"`       // globs; default: any change
}

// Artifact is a container image pinned by digest.
type Artifact struct {
	Name  string `yaml:"name" json:"name"`
	Image string `yaml:"image" json:"image"` // repository@sha256:<hex>
}

// ModuleRef pins a catalog module; it is vendored into every workspace as
// .modules/<name> (use source = "./.modules/<name>").
type ModuleRef struct {
	Name    string `yaml:"name" json:"name"`
	Version string `yaml:"version" json:"version"` // exact, e.g. 1.2.0
}

// Workspace is a Terraform root module.
type Workspace struct {
	Name      string         `yaml:"name" json:"name"`
	Dir       string         `yaml:"dir" json:"dir"`
	DependsOn []string       `yaml:"dependsOn" json:"dependsOn,omitempty"`
	Variables map[string]any `yaml:"variables" json:"variables,omitempty"`
}

// Check runs before planning; any failure stops the release.
type Check struct {
	Name      string `yaml:"name" json:"name"`
	Terraform string `yaml:"terraform" json:"terraform,omitempty"` // fmt | validate (every workspace)
	Run       string `yaml:"run" json:"run,omitempty"`             // shell command, repo root; server must allow scripts
	Timeout   string `yaml:"timeout" json:"timeout,omitempty"`     // default 10m
}

// Policies are OPA rules evaluated against the plans and sealed as signed
// attestations in the bundle.
type Policies struct {
	Dir   string `yaml:"dir" json:"dir,omitempty"` // .rego files; default "policies"
	Rules []Rule `yaml:"rules" json:"rules,omitempty"`
}

// Rule is one policy gate.
type Rule struct {
	ID       string `yaml:"id" json:"id"`
	Category string `yaml:"category" json:"category"` // security | network | cost
	Query    string `yaml:"query" json:"query"`       // e.g. data.oprelease.network.deny
}

// Monitoring declares post-apply verification. Failing it rolls the release
// back to the last known-good bundle automatically.
type Monitoring struct {
	Window      string              `yaml:"window" json:"window,omitempty"`
	Interval    string              `yaml:"interval" json:"interval,omitempty"`
	Consecutive int                 `yaml:"consecutive" json:"consecutive,omitempty"`
	Timeout     string              `yaml:"timeout" json:"timeout,omitempty"`
	Probes      []monitor.ProbeSpec `yaml:"probes" json:"probes"`
}

// Environment overrides values for one environment.
type Environment struct {
	Variables map[string]any      `yaml:"variables" json:"variables,omitempty"`
	Cost      *cost.Budget        `yaml:"cost" json:"cost,omitempty"`
	Probes    []monitor.ProbeSpec `yaml:"probes" json:"probes,omitempty"` // added to monitoring.probes
}

// Problem is one validation finding.
type Problem struct {
	Path    string `json:"path"`
	Line    int    `json:"line,omitempty"`
	Message string `json:"message"`
}

func (p Problem) String() string {
	if p.Line > 0 {
		return fmt.Sprintf("line %d: %s: %s", p.Line, p.Path, p.Message)
	}
	return p.Path + ": " + p.Message
}

// Error carries every problem found.
type Error struct{ Problems []Problem }

func (e *Error) Error() string {
	var s []string
	for _, p := range e.Problems {
		s = append(s, p.String())
	}
	return ErrInvalid.Error() + ": " + strings.Join(s, "; ")
}
func (e *Error) Unwrap() error { return ErrInvalid }

var lineRE = regexp.MustCompile(`line (\d+)`)

// Parse strictly decodes and validates a file (YAML or JSON).
func Parse(raw []byte) (File, error) {
	var f File
	if len(bytes.TrimSpace(raw)) == 0 {
		return f, &Error{[]Problem{{Path: "$", Message: "the file is empty"}}}
	}
	if len(raw) > 1<<20 {
		return f, &Error{[]Problem{{Path: "$", Message: "the file is larger than 1 MiB"}}}
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		p := Problem{Path: "$", Message: strings.TrimPrefix(err.Error(), "yaml: ")}
		if m := lineRE.FindStringSubmatch(err.Error()); m != nil {
			fmt.Sscan(m[1], &p.Line)
		}
		return f, &Error{[]Problem{p}}
	}
	var root yaml.Node
	_ = yaml.Unmarshal(raw, &root)
	if probs := f.validate(); len(probs) > 0 {
		for i := range probs {
			probs[i].Line = lineOf(&root, probs[i].Path)
		}
		return f, &Error{probs}
	}
	return f, nil
}

// Find returns the path of the pipeline file in dir, or "".
func Find(dir string) string {
	for _, n := range Names {
		if st, err := os.Stat(filepath.Join(dir, n)); err == nil && st.Mode().IsRegular() {
			return filepath.Join(dir, n)
		}
	}
	return ""
}

// Load reads and parses a file.
func Load(p string) (File, error) {
	raw, err := os.ReadFile(p)
	if err != nil {
		return File{}, err
	}
	return Parse(raw)
}

var (
	identRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	varRE   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
	imageRE = regexp.MustCompile(`^[^@\s]+@sha256:[0-9a-f]{64}$`)
	// set by the server; a repository may not override them
	reservedVars = map[string]bool{"environment": true, "aws_endpoint": true}
)

func safeRel(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") || strings.Contains(p, "\\") {
		return false
	}
	c := path.Clean(p)
	return c != ".." && !strings.HasPrefix(c, "../")
}

func (f File) validate() []Problem {
	var ps []Problem
	add := func(p, m string, a ...any) { ps = append(ps, Problem{Path: p, Message: fmt.Sprintf(m, a...)}) }
	if f.Version != 1 {
		add("version", "must be 1")
	}
	if f.Name != "" && !identRE.MatchString(f.Name) {
		add("name", "use lowercase letters, digits, - and _")
	}
	for i, g := range append(append([]string{}, f.Trigger.Branches...), f.Trigger.Paths...) {
		if _, err := globRE(g); err != nil || g == "" {
			add(fmt.Sprintf("trigger[%d]", i), "invalid pattern %q", g)
		}
	}
	checkVars := func(p string, vs map[string]any) {
		for k, v := range vs {
			switch {
			case !varRE.MatchString(k):
				add(p+"."+k, "not a valid Terraform variable name")
			case reservedVars[k]:
				add(p+"."+k, "is set by Ops-release.ai and cannot be overridden")
			case v == nil:
				add(p+"."+k, "has no value")
			}
		}
	}
	checkVars("variables", f.Variables)
	seen := map[string]bool{}
	for i, a := range f.Artifacts {
		p := fmt.Sprintf("artifacts[%d]", i)
		if !identRE.MatchString(a.Name) || seen["a/"+a.Name] {
			add(p+".name", "required, unique, lowercase")
		}
		seen["a/"+a.Name] = true
		if !imageRE.MatchString(a.Image) {
			add(p+".image", "must be pinned by digest: repository@sha256:<64 hex>")
		}
	}
	for i, m := range f.Modules {
		p := fmt.Sprintf("modules[%d]", i)
		if !modules.ValidName(m.Name) || seen["m/"+m.Name] {
			add(p+".name", "required, unique, lowercase")
		}
		seen["m/"+m.Name] = true
		if !modules.ValidVersion(m.Version) {
			add(p+".version", "must be an exact version such as 1.2.0")
		}
	}
	if len(f.Workspaces) == 0 {
		add("workspaces", "declare at least one Terraform workspace")
	}
	names := map[string]bool{}
	for i, w := range f.Workspaces {
		p := fmt.Sprintf("workspaces[%d]", i)
		if !identRE.MatchString(w.Name) || names[w.Name] {
			add(p+".name", "required, unique, lowercase")
		}
		names[w.Name] = true
		if !safeRel(w.Dir) {
			add(p+".dir", "must be a relative path inside the repository")
		}
		checkVars(p+".variables", w.Variables)
	}
	for i, w := range f.Workspaces {
		for j, d := range w.DependsOn {
			if !names[d] || d == w.Name {
				add(fmt.Sprintf("workspaces[%d].dependsOn[%d]", i, j), "unknown workspace %q", d)
			}
		}
	}
	if len(ps) == 0 {
		if _, err := f.Order(); err != nil {
			add("workspaces", "%v", err)
		}
	}
	for i, c := range f.Checks {
		p := fmt.Sprintf("checks[%d]", i)
		if c.Name == "" {
			add(p+".name", "required")
		}
		switch {
		case (c.Terraform == "") == (c.Run == ""):
			add(p, "set exactly one of terraform or run")
		case c.Terraform != "" && c.Terraform != "fmt" && c.Terraform != "validate":
			add(p+".terraform", "must be fmt or validate")
		}
		if c.Timeout != "" {
			if d, err := time.ParseDuration(c.Timeout); err != nil || d <= 0 || d > time.Hour {
				add(p+".timeout", "a duration up to 1h, e.g. 10m")
			}
		}
	}
	if f.Policies.Dir != "" && !safeRel(f.Policies.Dir) {
		add("policies.dir", "must be a relative path inside the repository")
	}
	for i, r := range f.Policies.Rules {
		p := fmt.Sprintf("policies.rules[%d]", i)
		if r.ID == "" || seen["p/"+r.ID] || r.ID == CostPolicyID {
			add(p+".id", "required and unique (%s is reserved)", CostPolicyID)
		}
		seen["p/"+r.ID] = true
		if r.Category != "security" && r.Category != "network" && r.Category != "cost" {
			add(p+".category", "must be security, network or cost")
		}
		if !strings.HasPrefix(r.Query, "data.") {
			add(p+".query", "an OPA query such as data.oprelease.network.deny")
		}
	}
	cats := map[string]bool{"cost": true} // the built-in cost gate covers cost
	for _, r := range f.Policies.Rules {
		cats[r.Category] = true
	}
	for _, c := range []string{"security", "network"} {
		if !cats[c] {
			add("policies.rules", "add at least one %s rule: every bundle carries signed security, network and cost attestations", c)
		}
	}
	checkBudget := func(p string, b cost.Budget) {
		if b.MonthlyLimit < 0 || b.MaxIncrease < 0 {
			add(p, "limits cannot be negative")
		}
	}
	checkBudget("cost", f.Cost)
	if _, err := f.health(nil); err != nil {
		add("monitoring", "%s", strings.TrimPrefix(err.Error(), monitor.ErrInvalidHealthSpec.Error()+": "))
	}
	envs := make([]string, 0, len(f.Environments))
	for n := range f.Environments {
		envs = append(envs, n)
	}
	sort.Strings(envs)
	for _, n := range envs {
		e := f.Environments[n]
		p := "environments." + n
		if !identRE.MatchString(n) {
			add(p, "environment names are lowercase")
		}
		checkVars(p+".variables", e.Variables)
		if e.Cost != nil {
			checkBudget(p+".cost", *e.Cost)
		}
		if len(e.Probes) > 0 {
			if _, err := f.health(e.Probes); err != nil {
				add(p+".probes", "%s", strings.TrimPrefix(err.Error(), monitor.ErrInvalidHealthSpec.Error()+": "))
			}
		}
	}
	return ps
}

// Order returns workspace names in dependency order (stable: file order
// among independent workspaces).
func (f File) Order() ([]string, error) {
	state := map[string]int{} // 0 new, 1 visiting, 2 done
	deps := map[string][]string{}
	for _, w := range f.Workspaces {
		deps[w.Name] = w.DependsOn
	}
	var out []string
	var visit func(n string, trail []string) error
	visit = func(n string, trail []string) error {
		switch state[n] {
		case 1:
			return fmt.Errorf("dependency cycle: %s", strings.Join(append(trail, n), " -> "))
		case 2:
			return nil
		}
		state[n] = 1
		for _, d := range deps[n] {
			if err := visit(d, append(trail, n)); err != nil {
				return err
			}
		}
		state[n] = 2
		out = append(out, n)
		return nil
	}
	for _, w := range f.Workspaces {
		if err := visit(w.Name, nil); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func dur(s string) (monitor.Duration, error) {
	if s == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(s)
	return monitor.Duration(d), err
}

// health builds the verification spec, with extra probes for an environment.
func (f File) health(extra []monitor.ProbeSpec) (monitor.HealthSpec, error) {
	m := f.Monitoring
	h := monitor.HealthSpec{Consecutive: m.Consecutive, Probes: append(append([]monitor.ProbeSpec{}, m.Probes...), extra...)}
	var err error
	for _, x := range []struct {
		s string
		d *monitor.Duration
	}{{m.Window, &h.Window}, {m.Interval, &h.Interval}, {m.Timeout, &h.Timeout}} {
		if *x.d, err = dur(x.s); err != nil {
			return h, fmt.Errorf("%w: %q is not a duration (e.g. 30s)", monitor.ErrInvalidHealthSpec, x.s)
		}
	}
	h = h.WithDefaults() // same defaults and validation as oprelease.health.json
	return h, h.Validate()
}

func tfValue(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	raw, _ := json.Marshal(normalize(v))
	return string(raw)
}

// normalize turns YAML maps into JSON-encodable maps.
func normalize(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, e := range x {
			out[k] = normalize(e)
		}
		return out
	case map[any]any:
		out := map[string]any{}
		for k, e := range x {
			out[fmt.Sprint(k)] = normalize(e)
		}
		return out
	case []any:
		for i := range x {
			x[i] = normalize(x[i])
		}
	}
	return v
}

// CostPolicyID is the built-in cost gate sealed into every bundle built
// from a pipeline file.
const CostPolicyID = "cost.budget"

// Resolved is the file applied to one environment.
type Resolved struct {
	Environment string
	Order       []string                     // workspaces in apply order
	Dirs        map[string]string            // workspace -> dir (relative)
	Vars        map[string]map[string]string // workspace -> TF_VAR name -> value
	Budget      cost.Budget
	Health      monitor.HealthSpec
}

// For applies environment overrides: variables merge global <- environment
// <- workspace; the environment's cost budget replaces the default; its
// probes are added to the default probes.
func (f File) For(env string) (Resolved, error) {
	e := f.Environments[env]
	r := Resolved{Environment: env, Dirs: map[string]string{}, Vars: map[string]map[string]string{}, Budget: f.Cost}
	var err error
	if r.Order, err = f.Order(); err != nil {
		return r, err
	}
	if e.Cost != nil {
		r.Budget = *e.Cost
	}
	if r.Health, err = f.health(e.Probes); err != nil {
		return r, err
	}
	for _, w := range f.Workspaces {
		vs := map[string]string{}
		for _, src := range []map[string]any{f.Variables, e.Variables, w.Variables} {
			for k, v := range src {
				vs[k] = tfValue(v)
			}
		}
		r.Vars[w.Name], r.Dirs[w.Name] = vs, w.Dir
	}
	return r, nil
}

// Environ returns TF_VAR_* entries for a workspace, sorted.
func (r Resolved) Environ(ws string) []string {
	var out []string
	for k, v := range r.Vars[ws] {
		out = append(out, "TF_VAR_"+k+"="+v)
	}
	sort.Strings(out)
	return out
}

// globRE compiles a branch/path glob: * matches within a path segment, **
// across segments, ? one character.
func globRE(g string) (*regexp.Regexp, error) {
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(g); i++ {
		switch c := g[i]; c {
		case '*':
			if i+1 < len(g) && g[i+1] == '*' {
				b.WriteString(".*")
				i++
				if i+1 < len(g) && g[i+1] == '/' {
					i++
					b.WriteString("/?")
				}
			} else {
				b.WriteString("[^/]*")
			}
		case '?':
			b.WriteString("[^/]")
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	return regexp.Compile(b.String())
}

func matchAny(globs []string, s string) bool {
	for _, g := range globs {
		if re, err := globRE(g); err == nil && re.MatchString(s) {
			return true
		}
	}
	return false
}

// Triggered reports whether a push to branch changing files starts a
// release. defaultBranch applies when the file lists no branches; changed
// == nil means unknown (treated as matching).
func (f File) Triggered(branch, defaultBranch string, changed []string) (bool, string) {
	if len(f.Trigger.Branches) == 0 {
		if branch != defaultBranch {
			return false, "branch " + branch + " is not the default branch"
		}
	} else if !matchAny(f.Trigger.Branches, branch) {
		return false, "branch " + branch + " does not match trigger.branches"
	}
	if len(f.Trigger.Paths) == 0 || changed == nil {
		return true, ""
	}
	for _, c := range changed {
		if matchAny(f.Trigger.Paths, c) {
			return true, ""
		}
	}
	return false, "no changed file matches trigger.paths"
}

// lineOf finds the line of a validation path such as
// "workspaces[1].dependsOn[0]" in the parsed document (0 when unknown).
func lineOf(root *yaml.Node, p string) int {
	n := root
	if n.Kind == yaml.DocumentNode && len(n.Content) > 0 {
		n = n.Content[0]
	}
	line := 0
	for _, part := range strings.FieldsFunc(p, func(r rune) bool { return r == '.' }) {
		key, idx := part, -1
		if i := strings.IndexByte(part, '['); i >= 0 {
			key = part[:i]
			fmt.Sscanf(part[i:], "[%d]", &idx)
		}
		if key == "$" {
			continue
		}
		if n.Kind != yaml.MappingNode {
			return line
		}
		found := false
		for i := 0; i+1 < len(n.Content); i += 2 {
			if n.Content[i].Value == key {
				line, n, found = n.Content[i].Line, n.Content[i+1], true
				break
			}
		}
		if !found {
			return line
		}
		if idx >= 0 {
			if n.Kind != yaml.SequenceNode || idx >= len(n.Content) {
				return line
			}
			n = n.Content[idx]
			line = n.Line
		}
	}
	return line
}
