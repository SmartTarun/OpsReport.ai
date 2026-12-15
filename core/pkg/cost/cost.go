// Package cost estimates the monthly cost of Terraform plans offline, from a
// list-price table (no network calls, so it works air-gapped), and checks
// the estimate against a budget. Pipelines use it as a signed policy gate.
package cost

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"sort"
	"strings"
)

//go:embed prices.json
var defaultPrices []byte

// Unit prices a numeric attribute (GB, capacity units).
type Unit struct {
	Attr       string             `json:"attr"`
	Price      float64            `json:"price"`                // per unit per month
	TypeAttr   string             `json:"typeAttr,omitempty"`   // attribute selecting a price from TypePrices
	TypePrices map[string]float64 `json:"typePrices,omitempty"` //
}

// Rule prices one resource type.
type Rule struct {
	Monthly        float64            `json:"monthly,omitempty"`  // fixed price
	Attr           string             `json:"attr,omitempty"`     // price by this attribute's value
	Prices         map[string]float64 `json:"prices,omitempty"`   //
	Multiply       string             `json:"multiply,omitempty"` // numeric attribute multiplying the price
	Double         string             `json:"double,omitempty"`   // boolean attribute doubling the price (multi-AZ)
	Units          []Unit             `json:"units,omitempty"`
	When           map[string]string  `json:"when,omitempty"` // price only when these attributes match
	Usage          string             `json:"usage,omitempty"`
	UsageOtherwise string             `json:"usageOtherwise,omitempty"`
}

// Table is a price list.
type Table struct {
	Currency  string          `json:"currency"`
	Source    string          `json:"source"`
	Resources map[string]Rule `json:"resources"`
	Free      []string        `json:"free"`
	free      map[string]bool
}

// Default returns the built-in table.
func Default() *Table {
	t, err := Parse(defaultPrices)
	if err != nil {
		panic(err)
	}
	return t
}

// Load reads a table file (same format as the built-in prices.json).
func Load(path string) (*Table, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(raw)
}

// Parse parses a table.
func Parse(raw []byte) (*Table, error) {
	var t Table
	if err := json.Unmarshal(raw, &t); err != nil {
		return nil, fmt.Errorf("cost: price table: %w", err)
	}
	if t.Currency == "" {
		t.Currency = "USD"
	}
	t.free = map[string]bool{}
	for _, f := range t.Free {
		t.free[f] = true
	}
	return &t, nil
}

// Line is one resource in a report.
type Line struct {
	Workspace string  `json:"workspace"`
	Address   string  `json:"address"`
	Type      string  `json:"type"`
	Action    string  `json:"action"` // create | update | delete | replace | no-op
	Before    float64 `json:"before"`
	After     float64 `json:"after"`
	Delta     float64 `json:"delta"`
	Detail    string  `json:"detail,omitempty"`
}

// Report is the estimate for a set of plans.
type Report struct {
	Currency string   `json:"currency"`
	Before   float64  `json:"monthlyBefore"`
	After    float64  `json:"monthlyAfter"`
	Delta    float64  `json:"monthlyDelta"`
	Lines    []Line   `json:"lines"`              // priced resources, biggest change first
	Usage    []Line   `json:"usageBased"`         // priced by usage, not estimated
	Unpriced []string `json:"unpriced,omitempty"` // types the table does not know
	Source   string   `json:"source"`
}

type plan struct {
	ResourceChanges []struct {
		Address string `json:"address"`
		Mode    string `json:"mode"`
		Type    string `json:"type"`
		Change  struct {
			Actions []string       `json:"actions"`
			Before  map[string]any `json:"before"`
			After   map[string]any `json:"after"`
		} `json:"change"`
	} `json:"resource_changes"`
}

func round(v float64) float64 { return math.Round(v*100) / 100 }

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

// Estimate prices plans (workspace -> `terraform show -json` output).
func (t *Table) Estimate(plans map[string]json.RawMessage) (Report, error) {
	r := Report{Currency: t.Currency, Lines: []Line{}, Usage: []Line{}, Source: t.Source}
	unpriced := map[string]bool{}
	names := make([]string, 0, len(plans))
	for n := range plans {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, ws := range names {
		var p plan
		if err := json.Unmarshal(plans[ws], &p); err != nil {
			return r, fmt.Errorf("cost: workspace %s: %w", ws, err)
		}
		for _, rc := range p.ResourceChanges {
			if rc.Mode == "data" {
				continue
			}
			act := action(rc.Change.Actions)
			rule, known := t.Resources[rc.Type]
			if !known {
				if !t.free[rc.Type] {
					unpriced[rc.Type] = true
				}
				continue
			}
			l := Line{Workspace: ws, Address: rc.Address, Type: rc.Type, Action: act}
			var usage string
			if rc.Change.Before != nil {
				l.Before, usage = rule.price(rc.Change.Before)
			}
			if rc.Change.After != nil && act != "delete" {
				l.After, usage = rule.price(rc.Change.After)
			}
			l.Before, l.After = round(l.Before), round(l.After)
			l.Delta = round(l.After - l.Before)
			if usage != "" && l.Before == 0 && l.After == 0 {
				l.Detail = usage
				r.Usage = append(r.Usage, l)
				continue
			}
			l.Detail = rule.detail(rc.Change.After, rc.Change.Before)
			r.Before += l.Before
			r.After += l.After
			r.Lines = append(r.Lines, l)
		}
	}
	for u := range unpriced {
		r.Unpriced = append(r.Unpriced, u)
	}
	sort.Strings(r.Unpriced)
	sort.SliceStable(r.Lines, func(i, j int) bool {
		if a, b := math.Abs(r.Lines[i].Delta), math.Abs(r.Lines[j].Delta); a != b {
			return a > b
		}
		if r.Lines[i].After != r.Lines[j].After {
			return r.Lines[i].After > r.Lines[j].After
		}
		return r.Lines[i].Address < r.Lines[j].Address
	})
	r.Before, r.After = round(r.Before), round(r.After)
	r.Delta = round(r.After - r.Before)
	return r, nil
}

func str(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case nil:
		return ""
	case float64:
		return fmt.Sprint(x)
	}
	return fmt.Sprint(v)
}

func num(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case string:
		var f float64
		_, err := fmt.Sscan(x, &f)
		return f, err == nil
	}
	return 0, false
}

// price returns the monthly price of one resource state, or a usage note.
func (r Rule) price(attrs map[string]any) (float64, string) {
	if r.Usage != "" {
		return 0, r.Usage
	}
	for k, want := range r.When {
		if !strings.EqualFold(str(attrs[k]), want) {
			return 0, r.UsageOtherwise
		}
	}
	p := r.Monthly
	if r.Attr != "" {
		p += r.Prices[str(attrs[r.Attr])]
	}
	if r.Multiply != "" {
		if n, ok := num(attrs[r.Multiply]); ok && n > 0 {
			p *= n
		}
	}
	if r.Double != "" && attrs[r.Double] == true {
		p *= 2
	}
	for _, u := range r.Units {
		n, ok := num(attrs[u.Attr])
		if !ok {
			continue
		}
		price := u.Price
		if u.TypeAttr != "" {
			if tp, ok := u.TypePrices[str(attrs[u.TypeAttr])]; ok {
				price = tp
			}
		}
		p += n * price
	}
	return p, ""
}

func (r Rule) detail(after, before map[string]any) string {
	attrs := after
	if attrs == nil {
		attrs = before
	}
	if r.Attr == "" || attrs == nil {
		return ""
	}
	v := str(attrs[r.Attr])
	if _, ok := r.Prices[v]; !ok && v != "" {
		return v + " (not in price table)"
	}
	return v
}

// Budget limits a release's estimated monthly cost.
type Budget struct {
	MonthlyLimit float64 `json:"monthlyLimit,omitempty" yaml:"monthlyLimit"` // total after the change
	MaxIncrease  float64 `json:"maxIncrease,omitempty" yaml:"maxIncrease"`   // delta of this change
	DenyUnpriced bool    `json:"denyUnpriced,omitempty" yaml:"denyUnpriced"` // unknown resource types fail the gate
}

// Check returns violations (empty = within budget).
func (b Budget) Check(r Report) []string {
	var v []string
	money := func(f float64) string { return fmt.Sprintf("%.2f %s", f, r.Currency) }
	if b.MonthlyLimit > 0 && r.After > b.MonthlyLimit {
		v = append(v, fmt.Sprintf("estimated monthly cost %s exceeds the limit of %s", money(r.After), money(b.MonthlyLimit)))
	}
	if b.MaxIncrease > 0 && r.Delta > b.MaxIncrease {
		v = append(v, fmt.Sprintf("this change adds %s a month, more than the allowed %s", money(r.Delta), money(b.MaxIncrease)))
	}
	if b.DenyUnpriced && len(r.Unpriced) > 0 {
		v = append(v, "resources without a known price: "+strings.Join(r.Unpriced, ", "))
	}
	return v
}
