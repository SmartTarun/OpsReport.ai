package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/engagements"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/gitserver"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/graph"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/webauth"
)

func TestEngagementsAPI_FromRequirementsToSignedCommit(t *testing.T) {
	c := setupConsole(t)
	ctx := context.Background()
	// A hosted repository with one commit on main.
	if _, err := c.repos.Create(ctx, "tarun", "payments-infra", "main"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.repos.Commit(ctx, gitserver.CommitRequest{Owner: "tarun", Name: "payments-infra", Branch: "main", Author: "tarun", Message: "init",
		Writes: map[string]string{"README.md": "# infra\n"}}); err != nil {
		t.Fatal(err)
	}
	var e engagements.Engagement
	if code := c.call("tarun", "POST", "/api/engagements", map[string]any{"name": "Payments platform", "customer": "Acme Bank", "goLive": "2027-02-01",
		"repos": []string{"tarun/payments-infra"}, "environments": []string{"dev", "qa", "prod"}}, &e); code != 201 {
		t.Fatalf("create %d", code)
	}
	doc := base64.StdEncoding.EncodeToString([]byte("# SOW\n\nMonthly cloud budget is $3,000. Customer data lives in a PostgreSQL database."))
	var d engagements.Document
	if code := c.call("tarun", "POST", "/api/engagements/"+e.ID+"/documents", map[string]string{"name": "sow.md", "category": "sow", "contentBase64": doc}, &d); code != 201 {
		t.Fatalf("upload %d", code)
	}
	if code := c.call("tarun", "POST", "/api/engagements/"+e.ID+"/documents", map[string]string{"name": "x.exe", "category": "other", "contentBase64": doc}, nil); code != 400 {
		t.Fatalf("exe upload %d", code)
	}
	var q engagements.Requirement
	c.call("tarun", "POST", "/api/engagements/"+e.ID+"/requirements", map[string]any{"title": "Managed PostgreSQL", "priority": "must", "sourceDoc": d.ID}, &q)
	if code := c.call("alice", "POST", "/api/engagements/"+e.ID+"/requirements/"+q.ID+"/signoff", map[string]string{"decision": "approve"}, nil); code != http.StatusConflict {
		t.Fatalf("sign-off before delivery %d", code)
	}
	// Ask the assistant (no model configured: offline answer from the docs).
	var m engagements.Message
	if code := c.call("tarun", "POST", "/api/engagements/"+e.ID+"/chat", map[string]string{"question": "What is the budget?"}, &m); code != 200 ||
		m.Mode != "offline" || !strings.Contains(m.Text, "3,000") {
		t.Fatalf("chat %d %+v", code, m)
	}
	// Draft, sign off, apply.
	var dl engagements.Deliverable
	if code := c.call("tarun", "POST", "/api/engagements/"+e.ID+"/deliverables", map[string]string{"kind": "pipeline"}, &dl); code != 201 || len(dl.Problems) != 0 {
		t.Fatalf("draft %d %+v", code, dl)
	}
	if code := c.call("tarun", "POST", "/api/engagements/"+e.ID+"/deliverables/"+dl.ID+"/apply", map[string]string{}, nil); code != http.StatusConflict {
		t.Fatalf("apply before sign-off %d", code)
	}
	if code := c.call("alice", "POST", "/api/engagements/"+e.ID+"/deliverables/"+dl.ID+"/signoff", map[string]string{"decision": "approve", "comment": "looks right"}, &dl); code != 200 || dl.SignOff.By != "alice" {
		t.Fatalf("sign-off %d %+v", code, dl)
	}
	if code := c.call("tarun", "POST", "/api/engagements/"+e.ID+"/deliverables/"+dl.ID+"/apply", map[string]string{}, &dl); code != 200 || dl.Status != "applied" {
		t.Fatalf("apply %d %+v", code, dl)
	}
	blob, err := c.repos.Blob(ctx, "tarun", "payments-infra", dl.AppliedBranch, ".oprelease.yml")
	if err != nil || !strings.Contains(string(blob), "monthlyLimit: 3000") {
		t.Fatalf("committed file %v %s", err, blob)
	}
	// Merge puts the signed file on main; merging twice is refused.
	if code := c.call("tarun", "POST", "/api/engagements/"+e.ID+"/deliverables/"+dl.ID+"/merge", map[string]string{}, &dl); code != 200 || dl.Status != "merged" || dl.MergedCommit == "" {
		t.Fatalf("merge %d %+v", code, dl)
	}
	if blob, err := c.repos.Blob(ctx, "tarun", "payments-infra", "main", ".oprelease.yml"); err != nil || !strings.Contains(string(blob), "monthlyLimit: 3000") {
		t.Fatalf("file on main %v %s", err, blob)
	}
	// The repository had no Terraform or policies: starters came with it, so
	// the first release can run, and the draft said so.
	if !strings.Contains(strings.Join(dl.Checks, "\n"), "starter files come with the commit") {
		t.Fatalf("checks %v", dl.Checks)
	}
	for _, f := range []string{"infra/app/main.tf", "policies/security.rego", "policies/network.rego"} {
		if blob, err := c.repos.Blob(ctx, "tarun", "payments-infra", "main", f); err != nil || len(blob) == 0 {
			t.Fatalf("starter %s on main: %v", f, err)
		}
	}
	if code := c.call("tarun", "POST", "/api/engagements/"+e.ID+"/deliverables/"+dl.ID+"/merge", map[string]string{}, nil); code != http.StatusConflict {
		t.Fatalf("merged twice: %d", code)
	}
	// Evidence pack and FDE home.
	var ev struct {
		Evidence engagements.Evidence
	}
	if code := c.call("tarun", "GET", "/api/engagements/"+e.ID+"/evidence", nil, &ev); code != 200 || len(ev.Evidence.SignOffs) != 1 ||
		!ev.Evidence.SignOffs[0].Verified || !ev.Evidence.AuditIntact {
		t.Fatalf("evidence %d %+v", code, ev)
	}
	var today struct {
		Engagements []struct {
			ID                string
			DaysToGoLive      *int
			Documents         int
			DraftDeliverables int
		}
		Assistant struct{ Mode string }
	}
	if c.call("tarun", "GET", "/api/fde/today", nil, &today); len(today.Engagements) != 1 || today.Engagements[0].Documents != 1 ||
		today.Engagements[0].DaysToGoLive == nil || today.Assistant.Mode != "offline" {
		t.Fatalf("today %+v", today)
	}
	// The engagement is in the data layer, linked to the repository.
	if _, err := c.graph.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	sub, _ := c.graph.G.Lineage(ctx, graph.Ref{Type: "engagement", ID: e.ID}, 2, 100)
	found := map[string]bool{}
	for _, o := range sub.Objects {
		found[o.Ref.String()] = true
	}
	if !found["repository:hosted:tarun/payments-infra"] || !found["customer:acme-bank"] || !found["deliverable:"+dl.ID] {
		t.Fatalf("lineage %v", found)
	}
}

func TestEngagementsAPI_WritesNeedCSRFHeader(t *testing.T) {
	c := setupConsole(t)
	req, _ := http.NewRequest("POST", c.srv.URL+"/api/engagements", strings.NewReader(`{"name":"x","customer":"y"}`))
	req.Header.Set("Content-Type", "application/json")
	v, _ := c.auth.Issue(webauth.Identity{Login: "tarun"})
	req.AddCookie(&http.Cookie{Name: webauth.SessionCookie, Value: v})
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusForbidden || len(c.es.List()) != 0 {
		t.Fatalf("write without X-Requested-With: %d", res.StatusCode)
	}
}

func TestEngagementsAPI_SampleEngagement(t *testing.T) {
	c := setupConsole(t)
	var e engagements.Engagement
	if code := c.call("tarun", "POST", "/api/engagements/sample", map[string]any{}, &e); code != 201 || !e.Sample {
		t.Fatalf("sample %d %+v", code, e)
	}
	var reqs []engagements.Requirement
	if c.call("tarun", "GET", "/api/engagements/"+e.ID+"/requirements", nil, &reqs); len(reqs) != 4 {
		t.Fatalf("sample requirements: %d", len(reqs))
	}
	var real engagements.Engagement
	c.call("tarun", "POST", "/api/engagements", map[string]any{"name": "Real", "customer": "Bank"}, &real)
	if code := c.call("tarun", "DELETE", "/api/engagements/"+real.ID, nil, nil); code != http.StatusForbidden {
		t.Fatalf("real engagement delete %d", code)
	}
	if code := c.call("tarun", "DELETE", "/api/engagements/"+e.ID, nil, nil); code != http.StatusNoContent {
		t.Fatalf("sample delete %d", code)
	}
	if code := c.call("tarun", "GET", "/api/engagements/"+e.ID, nil, nil); code != http.StatusNotFound {
		t.Fatalf("sample still there %d", code)
	}
}

func TestEngagementsAPI_ClientDeckAndSignOffRequest(t *testing.T) {
	c := setupConsoleWith(t, func(o *Options) { o.Roles = Roles{Customers: []string{"bob"}} })
	var e engagements.Engagement
	c.call("tarun", "POST", "/api/engagements/sample", map[string]any{}, &e)

	if code := c.call("tarun", "PUT", "/api/engagements/"+e.ID+"/brand", map[string]any{"primary": "#C8102E", "accent": "FFB81C"}, &e); code != 200 || e.Brand == nil || e.Brand.Primary != "C8102E" {
		t.Fatalf("brand %d %+v", code, e.Brand)
	}
	if code := c.call("tarun", "PUT", "/api/engagements/"+e.ID+"/brand", map[string]any{"primary": "red"}, nil); code != 400 {
		t.Fatalf("bad colour %d", code)
	}
	png := base64.StdEncoding.EncodeToString(append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 32)...))
	if code := c.call("tarun", "PUT", "/api/engagements/"+e.ID+"/brand/logo", map[string]any{"contentBase64": png}, nil); code != 200 {
		t.Fatalf("logo %d", code)
	}
	if code := c.call("bob", "PUT", "/api/engagements/"+e.ID+"/brand", map[string]any{"primary": "000000"}, nil); code != 403 {
		t.Fatalf("customer changed the brand: %d", code)
	}

	var card engagementCard
	c.call("tarun", "GET", "/api/engagements/"+e.ID, nil, &card)
	if card.AwaitingCustomer != 1 || card.SignOffRequestedAt != nil {
		t.Fatalf("card before request %+v", card)
	}
	if code := c.call("bob", "POST", "/api/engagements/"+e.ID+"/signoff-request", map[string]any{}, nil); code != 403 {
		t.Fatalf("customer asked themselves: %d", code)
	}
	if code := c.call("tarun", "POST", "/api/engagements/"+e.ID+"/signoff-request", map[string]any{}, nil); code != 200 {
		t.Fatalf("request %d", code)
	}
	c.call("tarun", "GET", "/api/engagements/"+e.ID, nil, &card)
	if card.SignOffRequestedAt == nil {
		t.Fatal("request not on the card")
	}

	var d engagements.DeckRecord
	if code := c.call("tarun", "POST", "/api/engagements/"+e.ID+"/decks", map[string]any{"kind": "scope-review"}, &d); code != 201 || d.Slides < 4 {
		t.Fatalf("deck %d %+v", code, d)
	}
	if code := c.call("tarun", "POST", "/api/engagements/"+e.ID+"/decks", map[string]any{"kind": "other"}, nil); code != 400 {
		t.Fatalf("unknown kind %d", code)
	}
	var outline struct {
		Slides []engagements.SlideOutline `json:"slides"`
	}
	if code := c.call("tarun", "POST", "/api/engagements/"+e.ID+"/decks/outline", map[string]any{"kind": "handover", "assistant": true}, &outline); code != 200 || len(outline.Slides) < 4 {
		t.Fatalf("outline %d %+v", code, outline)
	}
	notes := []string{"", "Edited note"}
	if code := c.call("tarun", "POST", "/api/engagements/"+e.ID+"/decks", map[string]any{"kind": "handover", "notes": notes}, nil); code != 201 {
		t.Fatalf("handover deck %d", code)
	}
	if code := c.call("tarun", "PUT", "/api/engagements/"+e.ID+"/brand/template", map[string]any{"name": "x.pptx", "contentBase64": png}, nil); code != 400 {
		t.Fatalf("png accepted as template: %d", code)
	}
	var list []engagements.DeckRecord
	if c.call("bob", "GET", "/api/engagements/"+e.ID+"/decks", nil, &list); len(list) != 2 {
		t.Fatalf("customer cannot list decks: %d", len(list))
	}
	req, _ := http.NewRequest("GET", c.srv.URL+"/api/engagements/"+e.ID+"/decks/"+d.ID+"/file", nil)
	v, _ := c.auth.Issue(webauth.Identity{Login: "tarun"})
	req.AddCookie(&http.Cookie{Name: webauth.SessionCookie, Value: v})
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 || !bytes.HasPrefix(raw, []byte("PK")) || !strings.Contains(res.Header.Get("Content-Disposition"), ".pptx") {
		t.Fatalf("download %d %q", res.StatusCode, res.Header.Get("Content-Disposition"))
	}
}
