package fleet

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/agents"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/cloudagent"
)

const acme = "../../examples/cloud-agent/acme-retail"

func scan(t *testing.T, env cloudagent.Env, plan string, withSeries bool) cloudagent.Report {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(acme, plan))
	if err != nil {
		t.Fatal(err)
	}
	in := cloudagent.ScanInput{Environment: env, Plans: map[string]json.RawMessage{env.Name: raw}}
	if withSeries {
		s, _ := os.ReadFile(filepath.Join(acme, "series-prod.json"))
		json.Unmarshal(s, &in.Series)
	}
	a := &cloudagent.Agent{Now: func() time.Time { return time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC) }}
	r, err := a.Scan(context.Background(), in, "fleet-test")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestFleetPosture(t *testing.T) {
	prod := scan(t, cloudagent.Env{Name: "prod", Production: true}, "plan-prod.json", true)
	dev := scan(t, cloudagent.Env{Name: "dev"}, "plan-dev.json", false)
	envs := []Environment{
		{Tenant: "acme", Name: "prod", Report: prod},
		{Tenant: "acme", Name: "dev", Report: dev},
		{Tenant: "globex", Name: "prod", Report: prod}, // same golden module, same problems
	}
	p := Summarize(envs)
	if p.Environments != 3 || p.Tenants != 2 || p.Worst[0].Score != 0 || p.Worst[len(p.Worst)-1].Name != "dev" {
		t.Fatalf("posture: %+v", p)
	}
	if len(p.Recurring) == 0 || len(p.Recurring[0].Environments) != 2 || p.Recurring[0].Environments[0] != "acme/prod" {
		t.Fatalf("recurring: %+v", p.Recurring)
	}
	if len(p.Incidents) != 2 || len(p.Incidents[0].Tenants) != 2 {
		t.Fatalf("incidents: %+v", p.Incidents)
	}
	if p.Critical != 2*prod.Summary.Security[cloudagent.Critical] {
		t.Fatalf("critical %d", p.Critical)
	}
}

func TestFleetSkill(t *testing.T) {
	reg := agents.NewRegistry()
	if err := reg.Register(Card()); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Invoke(context.Background(), "fleet.posture", "", "admin", map[string]any{}); err == nil {
		t.Fatal("empty input must fail")
	}
	dev := scan(t, cloudagent.Env{Name: "dev"}, "plan-dev.json", false)
	res, err := reg.Invoke(context.Background(), "fleet.posture", "", "admin", map[string]any{"environments": []Environment{{Tenant: "a", Name: "dev", Report: dev}}})
	if err != nil || len(res.Output) == 0 {
		t.Fatal(err)
	}
}
