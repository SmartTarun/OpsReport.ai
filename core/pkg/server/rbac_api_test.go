package server

import (
	"slices"
	"strings"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/engagements"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/github"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/lifecycle"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/rbac"
)

// TestRolesAndTeams walks an organisation admin setting up two FDE teams, a
// team admin running theirs, and every role being held to its scope.
func TestRolesAndTeams(t *testing.T) {
	var st *rbac.Store
	c := setupConsoleWith(t, func(o *Options) {
		var err error
		if st, err = rbac.Open(t.TempDir()); err != nil {
			t.Fatal(err)
		}
		o.Roles.RBAC = st
		o.Auth.AllowedLogins = append(o.Auth.AllowedLogins, "priya", "maya", "sam", "vic", "dana", "eve", "nobody")
	})
	// Bootstrap: before anyone is organisation admin, the delivery team may
	// assign one (default role delivery lead).
	st.Default = rbac.DeliveryLead
	if code := c.call("tarun", "POST", "/api/rbac/bindings", rbac.Binding{Subject: "tarun", Role: rbac.Admin}, nil); code != 201 {
		t.Fatalf("bootstrap admin: %d", code)
	}
	st.Default = "" // from here on, only assigned roles count
	var e map[string]any
	if code := c.call("alice", "POST", "/api/rbac/teams", map[string]string{"name": "Payments"}, &e); code != 403 {
		t.Fatalf("non-admin created a team: %d %v", code, e)
	}
	var pay, retail rbac.Team
	c.call("tarun", "POST", "/api/rbac/teams", map[string]string{"name": "Payments FDEs"}, &pay)
	c.call("tarun", "POST", "/api/rbac/teams", map[string]string{"name": "Retail FDEs"}, &retail)
	var n1, n2 engagements.Engagement
	c.call("tarun", "POST", "/api/engagements", map[string]any{"name": "Gateway", "customer": "Northbank"}, &n1)
	c.call("tarun", "POST", "/api/engagements", map[string]any{"name": "Stores", "customer": "Greenleaf"}, &n2)
	if code := c.call("tarun", "PUT", "/api/rbac/teams/"+pay.ID, map[string]any{"engagements": []string{n1.ID}, "repos": []string{"o/app"}}, nil); code != 200 {
		t.Fatal(code)
	}
	c.call("tarun", "PUT", "/api/rbac/teams/"+retail.ID, map[string]any{"engagements": []string{n2.ID}}, nil)
	// the team can be sent back as it was read
	back := map[string]any{"id": retail.ID, "name": retail.Name, "createdBy": "tarun", "createdAt": "2026-12-20T00:00:00Z", "engagements": []string{n2.ID}}
	if code := c.call("tarun", "PUT", "/api/rbac/teams/"+retail.ID, back, nil); code != 200 {
		t.Fatalf("team as read: %d", code)
	}
	back["id"] = pay.ID
	if code := c.call("tarun", "PUT", "/api/rbac/teams/"+retail.ID, back, nil); code != 400 {
		t.Fatalf("mismatched id: %d", code)
	}
	for _, b := range []rbac.Binding{
		{Subject: "priya", Role: rbac.TeamAdmin, Team: pay.ID},
		{Subject: "sam", Role: rbac.Approver, Environment: "qa"},
		{Subject: "group:retail-fdes", Role: rbac.FDE, Team: retail.ID},
		{Subject: "dana", Role: rbac.Customer, Engagement: n1.ID},
	} {
		if code := c.call("tarun", "POST", "/api/rbac/bindings", b, nil); code != 201 {
			t.Fatalf("%+v: %d", b, code)
		}
	}

	// The team admin adds an FDE to their own team, and nowhere else.
	if code := c.call("priya", "POST", "/api/rbac/bindings", rbac.Binding{Subject: "maya", Role: rbac.FDE, Team: pay.ID}, nil); code != 201 {
		t.Fatalf("team admin in own team: %d", code)
	}
	for _, b := range []rbac.Binding{{Subject: "maya", Role: rbac.FDE, Team: retail.ID}, {Subject: "maya", Role: rbac.DeliveryLead}, {Subject: "priya", Role: rbac.Admin}} {
		if code := c.call("priya", "POST", "/api/rbac/bindings", b, &e); code != 403 {
			t.Fatalf("team admin granted %+v: %d", b, code)
		}
	}
	if code := c.call("priya", "PUT", "/api/rbac/teams/"+pay.ID, map[string]any{"engagements": []string{n1.ID, n2.ID}}, &e); code != 403 {
		t.Fatalf("team admin took another team's engagement: %d %v", code, e)
	}
	if code := c.call("priya", "POST", "/api/rbac/teams", map[string]string{"name": "Mine"}, nil); code != 403 {
		t.Fatal("team admin created a team")
	}
	if code := c.call("priya", "PUT", "/api/ai/settings", map[string]any{"kind": "ollama"}, nil); code != 403 {
		t.Fatalf("team admin changed server settings: %d", code)
	}
	var view struct {
		Teams    []rbac.Team    `json:"teams"`
		Bindings []rbac.Binding `json:"bindings"`
		Me       struct {
			OrgAdmin bool     `json:"orgAdmin"`
			AdminOf  []string `json:"adminOf"`
		} `json:"me"`
	}
	c.call("priya", "GET", "/api/rbac", nil, &view)
	if view.Me.OrgAdmin || len(view.Teams) != 1 || view.Teams[0].ID != pay.ID {
		t.Fatalf("team admin sees other teams: %+v", view)
	}
	for _, b := range view.Bindings {
		if b.Team == retail.ID || b.Environment == "qa" {
			t.Fatalf("team admin sees another team's roles: %+v", b)
		}
	}
	c.call("tarun", "GET", "/api/rbac", nil, &view)
	if !view.Me.OrgAdmin || len(view.Teams) != 2 {
		t.Fatalf("org admin view: %+v", view.Me)
	}

	// Engagements: each team sees its own.
	var list []engagements.Engagement
	c.call("maya", "GET", "/api/engagements", nil, &list)
	if len(list) != 1 || list[0].ID != n1.ID {
		t.Fatalf("maya sees %+v", list)
	}
	if code := c.call("maya", "GET", "/api/engagements/"+n2.ID, nil, nil); code != 404 {
		t.Fatalf("maya opened the other team's engagement: %d", code)
	}
	if code := c.call("maya", "POST", "/api/engagements/"+n1.ID+"/requirements", map[string]any{"title": "Nightly export", "priority": "must"}, nil); code != 201 {
		t.Fatalf("maya edits her team's engagement: %d", code)
	}
	if code := c.call("vic", "POST", "/api/engagements/"+n1.ID+"/requirements", map[string]any{"title": "x", "priority": "must"}, nil); code != 404 {
		t.Fatalf("an outsider wrote to the engagement: %d", code)
	}
	if code := c.call("nobody", "GET", "/api/engagements/"+n1.ID, nil, nil); code != 404 {
		t.Fatalf("someone with no role: %d", code)
	}
	if code := c.call("nobody", "GET", "/api/releases", nil, nil); code != 403 {
		t.Fatalf("someone with no role reads releases: %d", code)
	}
	// A new engagement made by a team member lands in their team.
	var n3 engagements.Engagement
	if code := c.call("maya", "POST", "/api/engagements", map[string]any{"name": "Cards", "customer": "Northbank"}, &n3); code != 201 {
		t.Fatalf("maya creates: %d", code)
	}
	if st.TeamOf(rbac.Scope{Engagement: n3.ID}) != pay.ID {
		t.Fatal("new engagement not placed in maya's team")
	}

	// Releases: an FDE promotes but cannot approve; the qa approver approves
	// qa only.
	if code, out := post(t, c.srv.URL, "push", "d1", mainPush, github.Sign(secret, mainPush)); code != 202 {
		t.Fatalf("push %d %v", code, out)
	}
	dev := c.lc.Deployments(nil)[0]
	c.lc.Start(dev.ID, "run-dev")
	c.lc.Finish(dev.ID, lifecycle.Outcome{Succeeded: true, ConfigRootHashes: map[string]string{"net": "sha256:1"}})
	var qa lifecycle.Deployment
	for _, d := range c.lc.Deployments(nil) {
		if d.Environment == "qa" {
			qa = d
		}
	}
	if qa.ID == "" {
		t.Fatal("no qa deployment")
	}
	// What the console shows: maya's inbox says she cannot decide; sam's says he can.
	var inbox []lifecycle.InboxItem
	c.call("maya", "GET", "/api/approvals", nil, &inbox)
	if len(inbox) != 1 || inbox[0].CanDecide || !strings.Contains(inbox[0].Why, "does not approve qa") {
		t.Fatalf("maya's inbox: %+v", inbox)
	}
	c.call("sam", "GET", "/api/approvals", nil, &inbox)
	if len(inbox) != 1 || !inbox[0].CanDecide {
		t.Fatalf("sam's inbox: %+v", inbox)
	}
	var perms struct {
		Release          map[string]map[string][]rbac.Action `json:"release"`
		Code             map[string]bool                     `json:"code"`
		Engagements      map[string][]rbac.Action            `json:"engagements"`
		CreateEngagement bool                                `json:"createEngagement"`
	}
	c.call("maya", "GET", "/api/permissions", nil, &perms)
	if q := perms.Release["o/app"]["qa"]; !slices.Contains(q, rbac.Promote) || slices.Contains(q, rbac.Approve) || !perms.Code["o/app"] || !perms.CreateEngagement {
		t.Fatalf("maya's permissions: %+v", perms)
	}
	if !slices.Contains(perms.Engagements[n1.ID], rbac.EditEngagement) || perms.Engagements[n2.ID] != nil {
		t.Fatalf("maya's engagement permissions: %+v", perms.Engagements)
	}
	c.call("sam", "GET", "/api/permissions", nil, &perms)
	if q := perms.Release["o/app"]["qa"]; slices.Contains(q, rbac.Promote) || !slices.Contains(q, rbac.Approve) || perms.Code["o/app"] || perms.CreateEngagement ||
		slices.Contains(perms.Release["o/app"]["prod"], rbac.Approve) || slices.Contains(perms.Engagements[n1.ID], rbac.EditEngagement) {
		t.Fatalf("sam's permissions: %+v", perms)
	}
	if code := c.call("maya", "POST", "/api/deployments/"+qa.ID+"/decision", map[string]string{"decision": "approve"}, &e); code != 403 {
		t.Fatalf("FDE approved: %d %v", code, e)
	}
	if code := c.call("sam", "POST", "/api/deployments/"+qa.ID+"/decision", map[string]string{"decision": "approve"}, &e); code != 200 {
		t.Fatalf("qa approver: %d %v", code, e)
	}
	rel := c.lc.Releases()[0]
	if code := c.call("vic", "POST", "/api/releases/"+rel.ID+"/promote", map[string]string{"environment": "prod"}, nil); code != 403 {
		t.Fatalf("a retail FDE promoted a payments release: %d", code)
	}
	if code := c.call("sam", "POST", "/api/environments/prod/rollback", map[string]string{"repo": "o/app"}, nil); code != 403 {
		t.Fatalf("approver rolled back: %d", code)
	}

	// A group from the identity provider gives vic the retail FDE role.
	st.NoteGroups("vic", []string{"retail-fdes"})
	if code := c.call("vic", "GET", "/api/engagements/"+n2.ID, nil, nil); code != 200 {
		t.Fatalf("group role: %d", code)
	}
	if code := c.call("vic", "GET", "/api/engagements/"+n1.ID, nil, nil); code != 404 {
		t.Fatalf("group role outside its team: %d", code)
	}

	// The customer: their engagement only, and sign-offs.
	c.call("dana", "GET", "/api/engagements", nil, &list)
	if len(list) != 1 || list[0].ID != n1.ID {
		t.Fatalf("customer sees %+v", list)
	}
	st.NoteGroups("eve", []string{"sponsors"})
	c.call("eve", "GET", "/api/engagements", nil, &list)
	if len(list) != 0 {
		t.Fatalf("a customer role without an engagement opened %d", len(list))
	}
	if code := c.call("dana", "GET", "/api/releases", nil, nil); code != 403 {
		t.Fatal("customer reads releases")
	}

	// Removing a role takes effect at once; the last admin cannot remove
	// themselves; every change is in the audit trail.
	var mayaRole rbac.Binding
	for _, b := range st.Bindings() {
		if b.Subject == "maya" {
			mayaRole = b
		}
	}
	if code := c.call("priya", "DELETE", "/api/rbac/bindings/"+mayaRole.ID, nil, nil); code != 200 {
		t.Fatalf("team admin removes: %d", code)
	}
	if code := c.call("maya", "GET", "/api/engagements/"+n1.ID, nil, nil); code != 404 {
		t.Fatal("removed role still works")
	}
	for _, b := range st.Bindings() {
		if b.Role == rbac.Admin {
			if code := c.call("tarun", "DELETE", "/api/rbac/bindings/"+b.ID, nil, nil); code != 400 {
				t.Fatalf("last admin removed themselves: %d", code)
			}
		}
	}
	var audit []map[string]any
	c.call("tarun", "GET", "/api/rbac/audit", nil, &audit)
	kinds := map[string]int{}
	for _, a := range audit {
		kinds[a["kind"].(string)]++
	}
	if kinds["rbac.role.granted"] < 6 || kinds["rbac.role.revoked"] != 1 || kinds["rbac.team.created"] != 2 {
		t.Fatalf("audit: %v", kinds)
	}
	var paudit []map[string]any
	c.call("priya", "GET", "/api/rbac/audit", nil, &paudit)
	for _, a := range paudit {
		if d, _ := a["detail"].(map[string]any); d["team"] != pay.ID {
			t.Fatalf("team admin sees other audit entries: %v", a)
		}
	}
	var feats map[string]any
	c.call("tarun", "GET", "/api/features", nil, &feats)
	if feats["orgAdmin"] != true || feats["rbac"] != true {
		t.Fatalf("features: %v", feats)
	}
	c.call("priya", "GET", "/api/features", nil, &feats)
	if feats["orgAdmin"] != false || feats["teamAdmin"] != true {
		t.Fatalf("features: %v", feats)
	}
}
