// Package codeagent is the coding agent in the repository editor: a pair
// programmer that explains code, suggests inline completions, rewrites a
// selection on request (shown as a diff to accept or reject) and generates
// Terraform, .oprelease.yml pipeline files and Terraform tests.
//
// It uses whichever model the workspace configured (package llm: a local
// Llama through Ollama by default, or the customer's Claude, OpenAI, Azure
// OpenAI, Gemini, Bedrock, Mistral or OpenAI-compatible account). Without a
// model it still outlines files and generates pipeline files and test
// scaffolds from deterministic rules.
//
// The agent never writes to a repository by itself. Accepted edits either
// stay in the editor as the person's own working changes, or become a
// Proposal: a set of file changes that a person signs off (a DSSE-signed
// statement over the exact content) before it is committed to a review
// branch agent/<id>, where it goes through the normal release pipeline.
package codeagent

import (
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/llm"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/modules"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/pipelinefile"
)

// ErrNoModel means the request needs a model and none is available.
var ErrNoModel = errors.New("codeagent: this needs a model; pick one in Settings > AI provider (a local Ollama model is free)")

// ErrInvalid is a bad request.
var ErrInvalid = errors.New("codeagent: invalid request")

// Limits on what is sent to a model.
const (
	maxFile    = 24000 // characters of the open file
	maxPrefix  = 4000
	maxSuffix  = 1500
	maxHistory = 6
)

// Engine answers coding requests. It is stateless; proposals live in Store.
type Engine struct {
	LLM llm.Provider // nil: rules and outlines only
	// SchemaURL is put at the top of generated pipeline files.
	SchemaURL string
}

// Status is the agent's model status.
type Status struct {
	Mode   string `json:"mode"` // model | offline
	Model  string `json:"model,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// Status reports whether a model is answering.
func (e *Engine) Status(ctx context.Context) Status {
	if e.LLM == nil {
		return Status{Mode: "offline", Detail: "no model configured: outlines and rule-based generation only"}
	}
	if err := e.LLM.Ready(ctx); err != nil {
		return Status{Mode: "offline", Model: llm.ModelName(ctx, e.LLM), Detail: err.Error()}
	}
	st := Status{Mode: "model", Model: llm.ModelName(ctx, e.LLM)}
	st.Detail = llm.Description(ctx, e.LLM)
	return st
}

func (e *Engine) ready(ctx context.Context) bool {
	return e.LLM != nil && e.LLM.Ready(ctx) == nil
}

// File is the open file the request is about.
type File struct {
	Repo     string `json:"repo"` // owner/name
	Ref      string `json:"ref"`
	Path     string `json:"path"`
	Content  string `json:"content"`
	Selected string `json:"selected,omitempty"` // selected text, if any
}

func lang(p string) string {
	switch strings.ToLower(path.Ext(p)) {
	case ".tf", ".hcl", ".tfvars":
		return "hcl"
	case ".yml", ".yaml":
		return "yaml"
	case ".json":
		return "json"
	case ".go":
		return "go"
	case ".py":
		return "python"
	case ".js", ".mjs":
		return "javascript"
	case ".ts":
		return "typescript"
	case ".rego":
		return "rego"
	case ".sh":
		return "bash"
	case ".md":
		return "markdown"
	}
	return ""
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "\n... (truncated)"
}

const systemPrompt = `You are the Ops-release.ai coding agent, a pair programmer inside the repository editor of a release governance platform used by Forward Deployed Engineers.
You help with Terraform, the .oprelease.yml pipeline file, Open Policy Agent (Rego) policies, tests and application code.
Rules:
- Be accurate and concise. Lead with the answer, then short bullet points. Refer to line numbers when useful.
- When you show code, use fenced code blocks with a language tag.
- You cannot change the repository yourself. Suggested changes are reviewed by a person, shown as a diff and signed off before they are committed to a review branch.
- Never invent secrets or credentials; use variables or the platform's secret store.
- .oprelease.yml rules: stages run in a fixed order (checks, plan, signed bundle with policy and cost gates, preflight, approvals, lease-locked apply, verify, known-good or rollback). Approvals are configured in the platform, never in the file.`

// AskRequest is a chat question about the open file.
type AskRequest struct {
	File     File              `json:"file"`
	Question string            `json:"question"`
	History  []llm.ChatMessage `json:"history,omitempty"`
	Files    []string          `json:"files,omitempty"` // other paths in the repo, for context
}

// Answer is the agent's reply.
type Answer struct {
	Text  string `json:"text"`
	Mode  string `json:"mode"` // model | offline
	Model string `json:"model,omitempty"`
}

// fileContext describes the open file. Line numbers help a chat answer point
// at code, but must stay out of edit prompts: models copy them into the code.
func fileContext(f File, files []string, lineNumbers bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Repository: %s (ref %s)\nOpen file: %s\n", f.Repo, f.Ref, f.Path)
	if len(files) > 0 {
		fs := files
		if len(fs) > 200 {
			fs = fs[:200]
		}
		fmt.Fprintf(&b, "Other files: %s\n", strings.Join(fs, ", "))
	}
	content := clip(f.Content, maxFile)
	if lineNumbers {
		content = numbered(content)
	}
	fmt.Fprintf(&b, "\n```%s\n%s\n```\n", lang(f.Path), content)
	if f.Selected != "" {
		fmt.Fprintf(&b, "\nSelected text:\n```%s\n%s\n```\n", lang(f.Path), clip(f.Selected, maxFile/2))
	}
	return b.String()
}

func numbered(s string) string {
	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = fmt.Sprintf("%4d| %s", i+1, lines[i])
	}
	return strings.Join(lines, "\n")
}

var gutterRE = regexp.MustCompile(`^ *(\d+)\| ?`)

// unnumber removes a line-number gutter when every line has one and the
// numbers count up, and otherwise returns s unchanged.
func unnumber(s string) string {
	lines := strings.Split(s, "\n")
	prev := 0
	for i, l := range lines {
		m := gutterRE.FindStringSubmatch(l)
		if m == nil {
			return s
		}
		n, err := strconv.Atoi(m[1])
		if err != nil || (i > 0 && n != prev+1) {
			return s
		}
		prev, lines[i] = n, l[len(m[0]):]
	}
	return strings.Join(lines, "\n")
}

// Ask answers a question about the open file. Without a model it returns an
// outline of the file and its validation problems.
func (e *Engine) Ask(ctx context.Context, r AskRequest) (Answer, error) {
	if strings.TrimSpace(r.Question) == "" {
		return Answer{}, fmt.Errorf("%w: ask a question", ErrInvalid)
	}
	if !e.ready(ctx) {
		return Answer{Text: Outline(r.File.Path, r.File.Content) +
			"\n\nFor free-form explanations and code suggestions, pick a model in Settings > AI provider. A local Ollama model is free and keeps code on this machine.",
			Mode: "offline"}, nil
	}
	msgs := []llm.ChatMessage{{Role: "system", Content: systemPrompt + "\n\nCONTEXT\n" + fileContext(r.File, r.Files, true)}}
	h := r.History
	if len(h) > maxHistory {
		h = h[len(h)-maxHistory:]
	}
	for _, m := range h {
		if m.Role == "user" || m.Role == "assistant" {
			msgs = append(msgs, llm.ChatMessage{Role: m.Role, Content: clip(m.Content, 8000)})
		}
	}
	msgs = append(msgs, llm.ChatMessage{Role: "user", Content: r.Question})
	out, err := e.LLM.Chat(ctx, msgs)
	if err != nil {
		return Answer{}, err
	}
	return Answer{Text: out, Mode: "model", Model: llm.ModelName(ctx, e.LLM)}, nil
}

// CompleteRequest asks for an inline completion at the cursor.
type CompleteRequest struct {
	Path   string `json:"path"`
	Prefix string `json:"prefix"`
	Suffix string `json:"suffix"`
}

// Complete returns text to insert at the cursor ("" when there is nothing
// useful or no model). Completions are short: at most 12 lines.
func (e *Engine) Complete(ctx context.Context, r CompleteRequest) (string, error) {
	if !e.ready(ctx) {
		return "", nil
	}
	pre, suf := r.Prefix, r.Suffix
	if len(pre) > maxPrefix {
		pre = pre[len(pre)-maxPrefix:]
	}
	if len(suf) > maxSuffix {
		suf = suf[:maxSuffix]
	}
	if strings.TrimSpace(pre) == "" {
		return "", nil
	}
	msgs := []llm.ChatMessage{
		{Role: "system", Content: "You are a code completion engine. Reply with ONLY the text to insert at <CURSOR>: no explanation, no code fences, no repetition of the text before or after the cursor. Reply with an empty message if nothing fits."},
		{Role: "user", Content: fmt.Sprintf("File: %s\n\n%s<CURSOR>%s", r.Path, pre, suf)},
	}
	out, err := e.LLM.Chat(ctx, msgs)
	if err != nil {
		return "", err
	}
	out = stripFence(out)
	// Drop an echoed prefix line, a common small-model habit.
	if last := lastLine(pre); last != "" && strings.HasPrefix(out, last) && len(strings.TrimSpace(last)) > 0 {
		out = strings.TrimPrefix(out, last)
	}
	lines := strings.Split(out, "\n")
	if len(lines) > 12 {
		lines = lines[:12]
	}
	return strings.TrimRight(strings.Join(lines, "\n"), " \t"), nil
}

func lastLine(s string) string {
	if i := strings.LastIndex(s, "\n"); i >= 0 {
		return s[i+1:]
	}
	return s
}

var fenceRE = regexp.MustCompile("(?s)```[a-zA-Z0-9_+-]*[ \t]*\r?\n(.*?)\r?\n?```")

// stripFence returns the first fenced code block, or s without stray fences.
func stripFence(s string) string {
	if m := fenceRE.FindStringSubmatch(s); m != nil {
		return m[1]
	}
	return strings.Trim(strings.TrimSpace(s), "`")
}

// EditRequest asks to rewrite the selection (or the whole file).
type EditRequest struct {
	File        File   `json:"file"`
	Before      string `json:"before"` // text before the selection
	After       string `json:"after"`  // text after the selection
	Instruction string `json:"instruction"`
}

// Edit is a proposed change, shown as a diff in the editor.
type Edit struct {
	Path        string   `json:"path"`
	Original    string   `json:"original"`
	Content     string   `json:"content"`     // the whole file after the change
	Replacement string   `json:"replacement"` // the new text for the selection
	Problems    []string `json:"problems,omitempty"`
	Model       string   `json:"model"`
}

// Edit rewrites the selected text (the whole file when nothing is selected)
// following the instruction. It needs a model.
func (e *Engine) Edit(ctx context.Context, r EditRequest) (Edit, error) {
	if strings.TrimSpace(r.Instruction) == "" {
		return Edit{}, fmt.Errorf("%w: say what to change", ErrInvalid)
	}
	sel := r.File.Selected
	if sel == "" && r.Before == "" && r.After == "" {
		sel = r.File.Content
	}
	if r.Before+sel+r.After != r.File.Content {
		return Edit{}, fmt.Errorf("%w: the selection does not match the file", ErrInvalid)
	}
	if !e.ready(ctx) {
		return Edit{}, ErrNoModel
	}
	whole := sel == r.File.Content
	if len(r.File.Content) > maxFile && whole || len(sel) > maxFile/2 && !whole {
		// The prompt would be cut, and the reply would delete the rest.
		return Edit{}, fmt.Errorf("%w: that is too much text to rewrite at once; select a smaller part", ErrInvalid)
	}
	what := "the SELECTED text"
	if whole {
		what = "the WHOLE file"
	}
	msgs := []llm.ChatMessage{
		{Role: "system", Content: systemPrompt + "\n\nYou are editing code. Reply with ONLY the new version of " + what + " in one fenced code block. Keep everything else, including indentation and style, unchanged unless the instruction says otherwise."},
		{Role: "user", Content: fmt.Sprintf("%s\nInstruction: %s", fileContext(r.File, nil, false), r.Instruction)},
	}
	out, err := e.LLM.Chat(ctx, msgs)
	if err != nil {
		return Edit{}, err
	}
	rep := unnumber(stripFence(out))
	if !whole {
		// Keep the selection's surrounding line breaks.
		if strings.HasSuffix(sel, "\n") && !strings.HasSuffix(rep, "\n") {
			rep += "\n"
		}
	} else if strings.HasSuffix(r.File.Content, "\n") && !strings.HasSuffix(rep, "\n") {
		rep += "\n"
	}
	ed := Edit{Path: r.File.Path, Original: r.File.Content, Replacement: rep, Content: r.Before + rep + r.After, Model: llm.ModelName(ctx, e.LLM)}
	ed.Problems = Check(ed.Path, ed.Content)
	return ed, nil
}

// Check validates a file the platform understands (.oprelease.yml today).
func Check(p, content string) []string {
	base := path.Base(p)
	if base != ".oprelease.yml" && base != ".oprelease.yaml" {
		return nil
	}
	_, err := pipelinefile.Parse([]byte(content))
	if err == nil {
		return nil
	}
	var pe *pipelinefile.Error
	if errors.As(err, &pe) {
		out := make([]string, 0, len(pe.Problems))
		for _, p := range pe.Problems {
			out = append(out, p.String())
		}
		return out
	}
	return []string{err.Error()}
}

// GenerateRequest asks for a new file.
type GenerateRequest struct {
	Kind        string            `json:"kind"` // pipeline | terraform-test | terraform
	Repo        string            `json:"repo"`
	Dir         string            `json:"dir,omitempty"`         // for terraform-test and terraform
	Files       map[string]string `json:"files,omitempty"`       // path -> content of relevant files (the dir's .tf files)
	Paths       []string          `json:"paths,omitempty"`       // every path in the repo
	Requirement string            `json:"requirement,omitempty"` // what to build, in plain words
}

// Generated is a generated file set, shown as a diff before it is kept.
type Generated struct {
	Files       map[string]string `json:"files"`
	Problems    []string          `json:"problems,omitempty"`
	GeneratedBy string            `json:"generatedBy"` // model name or "rules"
	Notes       string            `json:"notes,omitempty"`
}

// Generate creates files. Pipeline files and test scaffolds have
// deterministic rules (used without a model, and as the starting point
// for one); Terraform from a requirement needs a model.
func (e *Engine) Generate(ctx context.Context, r GenerateRequest) (Generated, error) {
	switch r.Kind {
	case "pipeline":
		return e.genPipeline(ctx, r)
	case "terraform-test":
		return e.genTest(ctx, r)
	case "terraform":
		return e.genTerraform(ctx, r)
	}
	return Generated{}, fmt.Errorf("%w: kind must be pipeline, terraform-test or terraform", ErrInvalid)
}

// workspaces finds Terraform roots: directories with .tf files, outside
// .modules and tests folders.
func workspaces(paths []string) []string {
	set := map[string]bool{}
	for _, p := range paths {
		if !strings.HasSuffix(p, ".tf") || strings.Contains(p, "/.modules/") || strings.HasPrefix(p, ".modules/") {
			continue
		}
		d := path.Dir(p)
		if d == "." || strings.Contains("/"+d+"/", "/modules/") || strings.Contains("/"+d+"/", "/tests/") || strings.Contains("/"+d+"/", "/examples/") {
			continue
		}
		set[d] = true
	}
	out := make([]string, 0, len(set))
	for d := range set {
		out = append(out, d)
	}
	// Network roots come first: the others are applied on top of them.
	sort.Slice(out, func(i, j int) bool {
		if a, b := isNetwork(out[i]), isNetwork(out[j]); a != b {
			return a
		}
		return out[i] < out[j]
	})
	return out
}

func isNetwork(dir string) bool {
	switch ident(path.Base(dir)) {
	case "network", "networking", "vpc":
		return true
	}
	return false
}

var identClean = regexp.MustCompile(`[^a-z0-9-]+`)

func ident(s string) string {
	s = identClean.ReplaceAllString(strings.ToLower(s), "-")
	s = strings.Trim(s, "-")
	if s == "" || s[0] < 'a' || s[0] > 'z' {
		s = "ws-" + s
	}
	return strings.TrimRight(s, "-")
}

// rulesPipeline writes a valid .oprelease.yml for the Terraform roots found
// in the repository.
func (e *Engine) rulesPipeline(r GenerateRequest) string {
	name := ident(path.Base(r.Repo))
	if name == "ws" || name == "ws-" {
		name = "my-service"
	}
	var b strings.Builder
	if e.SchemaURL != "" {
		fmt.Fprintf(&b, "# yaml-language-server: $schema=%s\n", e.SchemaURL)
	}
	b.WriteString("# Generated by the Ops-release.ai coding agent from the Terraform roots in this\n# repository. Review the diff, then keep it or propose it for sign-off.\n")
	fmt.Fprintf(&b, "version: 1\nname: %s\n\ntrigger:\n  branches: [main]\n  paths: [\"infra/**\", \"policies/**\", \".oprelease.yml\"]\n\n", name)
	b.WriteString("variables:\n  region: us-east-1\n\n")
	b.WriteString("workspaces:                      # applied in this order, one lease each\n")
	ws := workspaces(r.Paths)
	if len(ws) == 0 {
		ws = []string{"infra/app"}
		b.WriteString("  # No Terraform found yet: add infra/app/main.tf\n")
	}
	seen := map[string]bool{}
	var prev string
	for _, d := range ws {
		n := ident(path.Base(d))
		for seen[n] {
			n += "-2"
		}
		seen[n] = true
		fmt.Fprintf(&b, "  - name: %s\n    dir: %s\n", n, d)
		if prev != "" && (n == "app" || strings.Contains(n, "service")) {
			fmt.Fprintf(&b, "    dependsOn: [%s]\n", prev)
		}
		if prev == "" {
			prev = n
		}
	}
	b.WriteString("\nchecks:\n  - name: Terraform format\n    terraform: fmt\n  - name: Terraform validate\n    terraform: validate\n\n")
	b.WriteString("policies:                        # each result is a signed compliance attestation\n  dir: policies\n  rules:\n    - id: security.baseline\n      category: security\n      query: data.oprelease.security.deny\n    - id: network.baseline\n      category: network\n      query: data.oprelease.network.deny\n\n")
	b.WriteString("cost:                            # sealed as the signed cost.budget gate\n  maxIncrease: 200\n  monthlyLimit: 1000\n\n")
	fmt.Fprintf(&b, "monitoring:                      # unhealthy within the window -> automatic rollback\n  window: 2m\n  interval: 10s\n  consecutive: 3\n  probes:\n    - name: Service health\n      type: http\n      url: https://%s.example.com/healthz   # replace with the service URL\n", name)
	return b.String()
}

func (e *Engine) genPipeline(ctx context.Context, r GenerateRequest) (Generated, error) {
	starter := e.rulesPipeline(r)
	g := Generated{Files: map[string]string{".oprelease.yml": starter}, GeneratedBy: "rules"}
	if !e.ready(ctx) || strings.TrimSpace(r.Requirement) == "" {
		g.Problems = Check(".oprelease.yml", starter)
		return g, nil
	}
	// With a requirement and a model: adapt the valid starter, validate, and
	// retry once with the problems; fall back to the starter if it still fails.
	ask := fmt.Sprintf("Adapt this valid .oprelease.yml to the requirement. Keep version: 1, the stage keys and valid YAML. Do not add approvals. Reply with the whole file in one ```yaml block.\n\nRequirement:\n%s\n\nStarter:\n```yaml\n%s```", r.Requirement, starter)
	msgs := []llm.ChatMessage{{Role: "system", Content: systemPrompt}, {Role: "user", Content: ask}}
	for try := 0; try < 2; try++ {
		out, err := e.LLM.Chat(ctx, msgs)
		if err != nil {
			break
		}
		content := stripFence(out)
		if !strings.HasSuffix(content, "\n") {
			content += "\n"
		}
		ps := Check(".oprelease.yml", content)
		if len(ps) == 0 {
			return Generated{Files: map[string]string{".oprelease.yml": content}, GeneratedBy: llm.ModelName(ctx, e.LLM)}, nil
		}
		msgs = append(msgs, llm.ChatMessage{Role: "assistant", Content: out},
			llm.ChatMessage{Role: "user", Content: "That file has validation problems:\n- " + strings.Join(ps, "\n- ") + "\nFix them and reply with the whole file."})
	}
	g.Notes = "The model's file did not validate, so this is the rule-based file."
	return g, nil
}

func hclValue(in modules.Input) string {
	t := strings.ReplaceAll(in.Type, " ", "")
	switch {
	case strings.HasPrefix(t, "number"):
		return "1"
	case strings.HasPrefix(t, "bool"):
		return "true"
	case strings.HasPrefix(t, "list") || strings.HasPrefix(t, "set") || strings.HasPrefix(t, "tuple"):
		return "[]"
	case strings.HasPrefix(t, "map") || strings.HasPrefix(t, "object"):
		return "{}"
	}
	return fmt.Sprintf("%q", "test-"+strings.ReplaceAll(in.Name, "_", "-"))
}

// rulesTest writes a Terraform test (terraform test, 1.6+) for dir: a plan
// run with every required variable set, and checks that the variables with
// defaults keep them.
func rulesTest(dir string, files map[string]string) (string, string) {
	var ins []modules.Input
	var outs []string
	names := make([]string, 0, len(files))
	for p := range files {
		names = append(names, p)
	}
	sort.Strings(names)
	for _, p := range names {
		if path.Dir(p) != dir || !strings.HasSuffix(p, ".tf") {
			continue
		}
		i, o := modules.ParseHCL(files[p])
		ins, outs = append(ins, i...), append(outs, o...)
	}
	name := path.Base(dir)
	var b strings.Builder
	fmt.Fprintf(&b, "# Terraform test for %s, generated by the Ops-release.ai coding agent.\n# Run with `terraform test` (Terraform 1.6 or later). Plans only: no resources are created.\n\n", dir)
	var req []modules.Input
	for _, in := range ins {
		if in.Required {
			req = append(req, in)
		}
	}
	if len(req) > 0 {
		b.WriteString("variables {\n")
		for _, in := range req {
			fmt.Fprintf(&b, "  %s = %s\n", in.Name, hclValue(in))
		}
		b.WriteString("}\n\n")
	}
	fmt.Fprintf(&b, "run \"%s_plans\" {\n  command = plan\n", ident(name))
	for _, in := range ins {
		if in.Required || in.Default == "" || strings.ContainsAny(in.Default, "{[") {
			continue
		}
		fmt.Fprintf(&b, "\n  assert {\n    condition     = var.%s == %s\n    error_message = \"%s should default to %s\"\n  }\n", in.Name, in.Default, in.Name, strings.ReplaceAll(in.Default, `"`, `'`))
	}
	b.WriteString("}\n")
	if len(outs) > 0 {
		fmt.Fprintf(&b, "\n# Outputs to check after an apply run: %s\n", strings.Join(outs, ", "))
	}
	return path.Join(dir, "tests", ident(name)+".tftest.hcl"), b.String()
}

func (e *Engine) genTest(ctx context.Context, r GenerateRequest) (Generated, error) {
	dir := strings.Trim(path.Clean(r.Dir), "/")
	if r.Dir == "" || dir == "." || strings.HasPrefix(dir, "..") {
		return Generated{}, fmt.Errorf("%w: pick a Terraform folder", ErrInvalid)
	}
	p, content := rulesTest(dir, r.Files)
	g := Generated{Files: map[string]string{p: content}, GeneratedBy: "rules"}
	if !e.ready(ctx) {
		return g, nil
	}
	var src strings.Builder
	for f, c := range r.Files {
		if path.Dir(f) == dir {
			fmt.Fprintf(&src, "\n# %s\n%s\n", f, clip(c, 8000))
		}
	}
	ask := fmt.Sprintf("Improve this Terraform test file (terraform test, HCL) for the module below. Keep `command = plan` runs only (no resources may be created), keep the variables block, and add meaningful assert blocks on resource attributes known at plan time. Reply with the whole test file in one ```hcl block.\n\nTest file:\n```hcl\n%s```\n\nModule:%s", content, src.String())
	out, err := e.LLM.Chat(ctx, []llm.ChatMessage{{Role: "system", Content: systemPrompt}, {Role: "user", Content: ask}})
	if err != nil {
		g.Notes = "The model did not answer, so this is the rule-based test: " + err.Error()
		return g, nil
	}
	t := stripFence(out)
	if !strings.Contains(t, "run \"") || strings.Contains(t, "command = apply") {
		g.Notes = "The model's test was not a plan-only Terraform test, so this is the rule-based test."
		return g, nil
	}
	if !strings.HasSuffix(t, "\n") {
		t += "\n"
	}
	return Generated{Files: map[string]string{p: t}, GeneratedBy: llm.ModelName(ctx, e.LLM)}, nil
}

var fileHeadRE = regexp.MustCompile(`(?m)^#\s*(?:File:\s*)?([\w./-]+\.tf)\s*$`)

func (e *Engine) genTerraform(ctx context.Context, r GenerateRequest) (Generated, error) {
	dir := strings.Trim(path.Clean(r.Dir), "/")
	if r.Dir == "" || dir == "." || strings.HasPrefix(dir, "..") {
		dir = "infra/app"
	}
	if strings.TrimSpace(r.Requirement) == "" {
		return Generated{}, fmt.Errorf("%w: describe what to build", ErrInvalid)
	}
	if !e.ready(ctx) {
		return Generated{}, ErrNoModel
	}
	ask := fmt.Sprintf("Write Terraform for this requirement in folder %s. Use variables for anything environment-specific (region, sizes, names) and include `variable \"aws_endpoint\"` only if the folder already has it. Return three files, main.tf, variables.tf and outputs.tf, each in its own ```hcl block whose first line is a comment `# main.tf` (or the file name).\n\nRequirement:\n%s", dir, r.Requirement)
	out, err := e.LLM.Chat(ctx, []llm.ChatMessage{{Role: "system", Content: systemPrompt}, {Role: "user", Content: ask}})
	if err != nil {
		return Generated{}, err
	}
	files := map[string]string{}
	for i, m := range fenceRE.FindAllStringSubmatch(out, -1) {
		body := m[1]
		name := fmt.Sprintf("main%d.tf", i+1)
		if h := fileHeadRE.FindStringSubmatch(body); h != nil {
			name = path.Base(h[1])
			body = strings.TrimLeft(strings.Replace(body, h[0], "", 1), "\n")
		} else if i == 0 {
			name = "main.tf"
		}
		if !strings.HasSuffix(body, "\n") {
			body += "\n"
		}
		files[path.Join(dir, name)] = body
	}
	if len(files) == 0 {
		return Generated{}, errors.New("codeagent: the model returned no Terraform code")
	}
	return Generated{Files: files, GeneratedBy: llm.ModelName(ctx, e.LLM), Notes: "Generated by a model: run the plan and the checks before you rely on it."}, nil
}
