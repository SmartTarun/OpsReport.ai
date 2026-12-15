package pipelinefile

import (
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func TestTemplateIsValid(t *testing.T) {
	f, err := Parse([]byte(Template("payments", "https://x/schema/oprelease.json")))
	if err != nil {
		t.Fatal(err)
	}
	if f.Name != "payments" || len(f.Workspaces) != 2 || len(f.Monitoring.Probes) != 2 || *f.Monitoring.Probes[1].Max != 0.01 {
		t.Fatalf("%+v", f)
	}
	prod, err := f.For("prod")
	if err != nil {
		t.Fatal(err)
	}
	if prod.Budget.MonthlyLimit != 5000 || prod.Vars["app"]["instance_type"] != "m5.large" || prod.Vars["app"]["region"] != "us-east-1" {
		t.Fatalf("%+v", prod)
	}
	if got := prod.Environ("app"); got[0] != "TF_VAR_instance_type=m5.large" {
		t.Fatalf("%v", got)
	}
	qa, _ := f.For("qa") // no overrides: defaults
	if qa.Budget.MaxIncrease != 200 || qa.Vars["app"]["instance_type"] != "" {
		t.Fatalf("%+v", qa)
	}
	if time := qa.Health.Window; time == 0 {
		t.Fatal("no window")
	}
}

func TestProblemsHaveLines(t *testing.T) {
	src := `version: 1
workspaces:
  - name: app
    dir: ../outside
    dependsOn: [ghost]
checks:
  - name: both
    terraform: fmt
    run: make test
variables:
  environment: prod
monitoring:
  probes:
    - name: p
      type: http
`
	_, err := Parse([]byte(src))
	var pe *Error
	if !errors.As(err, &pe) || !errors.Is(err, ErrInvalid) {
		t.Fatalf("%v", err)
	}
	got := map[string]int{}
	for _, p := range pe.Problems {
		got[p.Path] = p.Line
	}
	want := map[string]int{"workspaces[0].dir": 4, "workspaces[0].dependsOn[0]": 5, "checks[0]": 7, "variables.environment": 11, "monitoring": 12}
	for k, l := range want {
		if got[k] != l {
			t.Errorf("%s: line %d, want %d (all: %v)", k, got[k], l, got)
		}
	}
}

func TestStrictAndCycles(t *testing.T) {
	cases := map[string]string{
		"unknown field": "version: 1\nworkspace: []\n",
		"bad yaml":      "version: 1\nworkspaces: [\n",
		"empty":         "  \n",
		"cycle": `version: 1
workspaces: [{name: a, dir: a, dependsOn: [b]}, {name: b, dir: b, dependsOn: [a]}]
monitoring: {probes: [{name: p, type: http, url: http://x}]}`,
		"unpinned image": `version: 1
artifacts: [{name: api, image: "ghcr.io/x/api:latest"}]
workspaces: [{name: a, dir: a}]
monitoring: {probes: [{name: p, type: http, url: http://x}]}`,
		"module range": `version: 1
modules: [{name: vpc, version: "^1.2"}]
workspaces: [{name: a, dir: a}]
monitoring: {probes: [{name: p, type: http, url: http://x}]}`,
		"reserved policy": `version: 1
workspaces: [{name: a, dir: a}]
policies: {rules: [{id: cost.budget, category: cost, query: data.x}]}
monitoring: {probes: [{name: p, type: http, url: http://x}]}`,
		"prom without bounds": `version: 1
workspaces: [{name: a, dir: a}]
monitoring: {probes: [{name: p, type: prometheus, url: http://x, query: up}]}`,
	}
	for name, src := range cases {
		if _, err := Parse([]byte(src)); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err=%v", name, err)
		}
	}
	f, err := Parse([]byte(`{"version":1,"policies":{"rules":[{"id":"s","category":"security","query":"data.s"},{"id":"n","category":"network","query":"data.n"}]},"workspaces":[{"name":"c","dir":"c","dependsOn":["b"]},{"name":"b","dir":"b","dependsOn":["a"]},{"name":"a","dir":"a"}],
	 "monitoring":{"probes":[{"name":"p","type":"http","url":"http://x"}]}}`)) // JSON works too
	if err != nil {
		t.Fatal(err)
	}
	if o, _ := f.Order(); strings.Join(o, ",") != "a,b,c" {
		t.Fatalf("order %v", o)
	}
}

func TestTrigger(t *testing.T) {
	f := File{Trigger: Trigger{Branches: []string{"main", "release/*"}, Paths: []string{"infra/**", "*.tf"}}}
	for _, c := range []struct {
		branch  string
		changed []string
		want    bool
	}{
		{"main", []string{"infra/app/main.tf"}, true},
		{"release/1.2", []string{"infra/x"}, true},
		{"release/1.2/hotfix", []string{"infra/x"}, false},
		{"feature/x", []string{"infra/x"}, false},
		{"main", []string{"docs/readme.md"}, false},
		{"main", []string{"root.tf"}, true},
		{"main", nil, true},
	} {
		if got, why := f.Triggered(c.branch, "main", c.changed); got != c.want {
			t.Errorf("%s %v: got %v (%s)", c.branch, c.changed, got, why)
		}
	}
	if ok, _ := (File{}).Triggered("dev", "main", nil); ok {
		t.Error("non-default branch triggered without trigger.branches")
	}
}

// The published schema and the Go types describe the same fields.
func TestSchemaMatchesTypes(t *testing.T) {
	var s map[string]any
	if err := json.Unmarshal(Schema(), &s); err != nil {
		t.Fatal(err)
	}
	defs := s["$defs"].(map[string]any)
	resolve := func(n map[string]any) map[string]any {
		for {
			if r, ok := n["$ref"].(string); ok {
				n = defs[strings.TrimPrefix(r, "#/$defs/")].(map[string]any)
				continue
			}
			if it, ok := n["items"].(map[string]any); ok && n["type"] == "array" {
				n = it
				continue
			}
			if ap, ok := n["additionalProperties"].(map[string]any); ok && n["properties"] == nil {
				n = ap
				continue
			}
			return n
		}
	}
	var walk func(t *testing.T, path string, typ reflect.Type, node map[string]any)
	walk = func(t *testing.T, path string, typ reflect.Type, node map[string]any) {
		for typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice || (typ.Kind() == reflect.Map && typ.Elem().Kind() != reflect.Interface) {
			typ = typ.Elem()
		}
		if typ.Kind() != reflect.Struct {
			return
		}
		node = resolve(node)
		props, _ := node["properties"].(map[string]any)
		var goKeys, schemaKeys []string
		for i := 0; i < typ.NumField(); i++ {
			f := typ.Field(i)
			key := strings.Split(f.Tag.Get("yaml"), ",")[0]
			if key == "" || key == "-" {
				continue
			}
			goKeys = append(goKeys, key)
			if p, ok := props[key].(map[string]any); ok {
				walk(t, path+"."+key, f.Type, p)
			}
		}
		for k := range props {
			schemaKeys = append(schemaKeys, k)
		}
		sort.Strings(goKeys)
		sort.Strings(schemaKeys)
		if !reflect.DeepEqual(goKeys, schemaKeys) {
			t.Errorf("%s: Go fields %v, schema properties %v", path, goKeys, schemaKeys)
		}
	}
	walk(t, "$", reflect.TypeOf(File{}), s)
}

func TestExampleFileIsValid(t *testing.T) {
	f, err := Load("../../../examples/pipeline/.oprelease.yml")
	if err != nil {
		t.Fatal(err)
	}
	if o, _ := f.Order(); strings.Join(o, ",") != "network,database,app" {
		t.Fatalf("order %v", o)
	}
	prod, err := f.For("prod")
	if err != nil || len(prod.Health.Probes) != 4 || !prod.Budget.DenyUnpriced || prod.Vars["app"]["multi_az"] != "true" {
		t.Fatalf("%+v %v", prod, err)
	}
}
