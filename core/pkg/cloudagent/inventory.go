// Package cloudagent is the built-in cloud agent: it reviews a customer's
// AWS, Azure and GCP infrastructure, as Terraform sees it, for security
// risks, cost savings and anomalies, and it reads a business requirements
// document (BRD) to recommend where and how to host an application at the
// lowest cost that still meets the requirements.
//
// Every check is a deterministic rule over Terraform plan or state JSON and
// metric series, so the agent works offline, costs nothing to run and gives
// the same answer twice. A language model (package llm: GitHub Copilot, a
// local Ollama model or the customer's own provider) is only used to explain
// results and draft emails, and only ever sees findings, never raw resource
// attributes, so secrets in state cannot leak to a model.
//
// Reports are content-addressed (Digest) and can be DSSE-signed (Sign), so a
// scan result can travel inside a release bundle as an immutable,
// verifiable attestation. Gate turns a report into a fail-closed policy gate.
//
// The agent is read-only: it never changes infrastructure. Fleet-wide and
// multi-tenant views are an Enterprise module built on this package.
package cloudagent

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// Cloud names.
const (
	AWS   = "aws"
	Azure = "azure"
	GCP   = "gcp"
)

// Resource is one managed resource and the attributes Terraform knows.
type Resource struct {
	Address string         `json:"address"`
	Type    string         `json:"type"`
	Cloud   string         `json:"cloud"`
	Action  string         `json:"action,omitempty"` // from a plan: create | update | delete | replace | no-op
	Attrs   map[string]any `json:"-"`
}

// Inventory is the set of resources the agent reviews.
type Inventory struct {
	Workspace string     `json:"workspace,omitempty"`
	Resources []Resource `json:"resources"`
}

// CloudOf returns the cloud a resource type belongs to ("" if none).
func CloudOf(typ string) string {
	switch {
	case strings.HasPrefix(typ, "aws_"):
		return AWS
	case strings.HasPrefix(typ, "azurerm_"):
		return Azure
	case strings.HasPrefix(typ, "google_"):
		return GCP
	}
	return ""
}

// Parse reads `terraform show -json` output for either a saved plan or the
// current state and returns the resources that will exist (deleted
// resources and data sources are left out).
func Parse(workspace string, raw []byte) (Inventory, error) {
	var doc struct {
		ResourceChanges []struct {
			Address string `json:"address"`
			Mode    string `json:"mode"`
			Type    string `json:"type"`
			Change  struct {
				Actions []string       `json:"actions"`
				After   map[string]any `json:"after"`
			} `json:"change"`
		} `json:"resource_changes"`
		Values *struct {
			RootModule module `json:"root_module"`
		} `json:"values"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return Inventory{}, fmt.Errorf("cloudagent: %s is not terraform show -json output: %w", name(workspace), err)
	}
	inv := Inventory{Workspace: workspace, Resources: []Resource{}}
	switch {
	case doc.ResourceChanges != nil:
		for _, rc := range doc.ResourceChanges {
			act := action(rc.Change.Actions)
			if rc.Mode == "data" || act == "delete" || rc.Change.After == nil {
				continue
			}
			inv.Resources = append(inv.Resources, Resource{Address: rc.Address, Type: rc.Type, Cloud: CloudOf(rc.Type), Action: act, Attrs: rc.Change.After})
		}
	case doc.Values != nil:
		doc.Values.RootModule.walk(func(r stateResource) {
			if r.Mode == "data" {
				return
			}
			inv.Resources = append(inv.Resources, Resource{Address: r.Address, Type: r.Type, Cloud: CloudOf(r.Type), Attrs: r.Values})
		})
	default:
		return inv, fmt.Errorf("cloudagent: %s has neither resource_changes (a plan) nor values (a state)", name(workspace))
	}
	sort.Slice(inv.Resources, func(i, j int) bool { return inv.Resources[i].Address < inv.Resources[j].Address })
	return inv, nil
}

func name(ws string) string {
	if ws == "" {
		return "the input"
	}
	return "workspace " + ws
}

type stateResource struct {
	Address string         `json:"address"`
	Mode    string         `json:"mode"`
	Type    string         `json:"type"`
	Values  map[string]any `json:"values"`
}

type module struct {
	Resources    []stateResource `json:"resources"`
	ChildModules []module        `json:"child_modules"`
}

func (m module) walk(f func(stateResource)) {
	for _, r := range m.Resources {
		f(r)
	}
	for _, c := range m.ChildModules {
		c.walk(f)
	}
}

func action(a []string) string {
	switch {
	case len(a) == 2:
		return "replace"
	case len(a) == 1 && a[0] == "read":
		return "no-op"
	case len(a) == 1:
		return a[0]
	}
	return "no-op"
}

// Merge joins inventories (several workspaces of one environment).
func Merge(invs ...Inventory) Inventory {
	out := Inventory{Resources: []Resource{}}
	var ws []string
	for _, in := range invs {
		if in.Workspace != "" {
			ws = append(ws, in.Workspace)
		}
		for _, r := range in.Resources {
			if in.Workspace != "" && !strings.HasPrefix(r.Address, in.Workspace+":") {
				r.Address = in.Workspace + ":" + r.Address
			}
			out.Resources = append(out.Resources, r)
		}
	}
	out.Workspace = strings.Join(ws, ",")
	sort.Slice(out.Resources, func(i, j int) bool { return out.Resources[i].Address < out.Resources[j].Address })
	return out
}

// attribute helpers ---------------------------------------------------------

func str(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case nil:
		return ""
	case float64:
		return fmt.Sprint(x)
	case bool:
		if x {
			return "true"
		}
		return "false"
	}
	return fmt.Sprint(v)
}

func (r Resource) s(k string) string { return str(r.Attrs[k]) }

func (r Resource) b(k string) (val, set bool) {
	v, ok := r.Attrs[k]
	if !ok || v == nil {
		return false, false
	}
	switch x := v.(type) {
	case bool:
		return x, true
	case string:
		return strings.EqualFold(x, "true"), true
	}
	return false, false
}

func (r Resource) n(k string) (float64, bool) {
	switch x := r.Attrs[k].(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case string:
		var f float64
		_, err := fmt.Sscan(x, &f)
		return f, err == nil
	}
	return 0, false
}

// list returns a nested block or list attribute as a list of objects.
func list(v any) []map[string]any {
	switch x := v.(type) {
	case []any:
		var out []map[string]any
		for _, e := range x {
			if m, ok := e.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	case map[string]any:
		return []map[string]any{x}
	}
	return nil
}

func strs(v any) []string {
	switch x := v.(type) {
	case []any:
		var out []string
		for _, e := range x {
			out = append(out, str(e))
		}
		return out
	case string:
		return []string{x}
	}
	return nil
}
