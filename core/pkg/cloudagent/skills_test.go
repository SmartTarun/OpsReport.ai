package cloudagent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/agents"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/qeagent"
)

// TestAgentsWorkTogether is the integration test: two specialist agents in
// one registry, with memory and RAG, handing work to each other.
func TestAgentsWorkTogether(t *testing.T) {
	ctx := context.Background()
	m, _ := openMem(t)
	idx := &agents.Index{}
	cloud := &Agent{Memory: m, Index: idx, Now: fixedNow}
	reg := agents.NewRegistry()
	if err := reg.Register(cloud.Card()); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register((&qeagent.Agent{Now: fixedNow}).Card()); err != nil {
		t.Fatal(err)
	}

	// BRD as a file (base64) -> advice; advice hands off to extraction,
	// which also indexes the document for questions later.
	brd := base64.StdEncoding.EncodeToString(read(t, "brd-storefront.md"))
	res, err := reg.Invoke(ctx, "cloud.advise", "acme", "maya", map[string]any{"document": map[string]any{"name": "brd-storefront.md", "base64": brd}})
	if err != nil {
		t.Fatal(err)
	}
	var adv Advice
	json.Unmarshal(res.Output, &adv)
	if adv.Recommended != AWS || len(res.Trace) != 1 {
		t.Fatalf("advice %s trace %+v", adv.Recommended, res.Trace)
	}
	if es, _ := m.List(ctx, "acme", KindAdvice, 10); len(es) != 1 {
		t.Fatal("advice not remembered")
	}

	// remember a decision, then ask a question answered from the BRD
	if _, err := reg.Invoke(ctx, "cloud.remember", "acme", "maya", Note{Text: "Customer chose AWS London on 18 Dec"}); err != nil {
		t.Fatal(err)
	}
	res, err = reg.Invoke(ctx, "cloud.ask", "acme", "maya", map[string]string{"question": "What is the recovery point objective RPO?"})
	if err != nil {
		t.Fatal(err)
	}
	var ans Answer
	json.Unmarshal(res.Output, &ans)
	if len(ans.Sources) == 0 || ans.Sources[0].Doc != "brd-storefront.md" || !strings.Contains(ans.Sources[0].Text, "RPO of 15 minutes") {
		t.Fatalf("answer: %+v", ans)
	}
	// another engagement sees nothing
	res, _ = reg.Invoke(ctx, "cloud.ask", "globex", "sam", map[string]string{"question": "RPO"})
	json.Unmarshal(res.Output, &ans)
	if len(ans.Sources) != 0 {
		t.Fatal("RAG crossed engagements")
	}

	// QE readiness hands off to the cloud scan
	var runs []qeagent.Run
	json.Unmarshal(read(t, "qe-runs.json"), &runs)
	in := map[string]any{
		"quality": map[string]any{"runs": runs, "gate": map[string]any{"minPassRate": 80}},
		"cloud":   map[string]any{"environment": map[string]any{"name": "prod", "production": true}, "plans": map[string]json.RawMessage{"prod": read(t, "plan-prod.json")}},
	}
	res, err = reg.Invoke(ctx, "qe.readiness", "acme", "maya", in)
	if err != nil {
		t.Fatal(err)
	}
	var ready struct {
		Ready   bool            `json:"ready"`
		Quality qeagent.Report  `json:"quality"`
		Cloud   json.RawMessage `json:"cloud"`
	}
	json.Unmarshal(res.Output, &ready)
	if ready.Ready || !ready.Quality.Pass || len(ready.Cloud) == 0 {
		t.Fatalf("quality passes, infra has critical findings, so not ready: %+v", ready.Quality.Reasons)
	}
	if scans, _ := m.List(ctx, "acme", KindScan, 10); len(scans) != 1 {
		t.Fatal("the handed-off scan is remembered under the same engagement")
	}
	if _, err := m.Verify(ctx); err != nil {
		t.Fatal(err)
	}
}
