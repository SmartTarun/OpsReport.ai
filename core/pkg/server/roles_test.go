package server

import (
	"context"
	"net/http"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/engagements"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/gitserver"
)

// A customer account reads and signs off; every other change is refused.
// Server-wide settings are for admins only.
func TestRoles_CustomerAndAdmin(t *testing.T) {
	c := setupConsoleWith(t, func(o *Options) { o.Roles = Roles{Customers: []string{"bob"}, Admins: []string{"tarun"}} })
	c.auth.AllowedLogins = append(c.auth.AllowedLogins, "carol")
	ctx := context.Background()
	if _, err := c.repos.Create(ctx, "tarun", "infra", "main"); err != nil {
		t.Fatal(err)
	}
	head, err := c.repos.Commit(ctx, gitserver.CommitRequest{Owner: "tarun", Name: "infra", Branch: "main", Author: "tarun", Message: "init",
		Writes: map[string]string{"README.md": "# infra\n"}})
	if err != nil {
		t.Fatal(err)
	}
	var f map[string]bool
	if c.call("bob", "GET", "/api/features", nil, &f); !f["customer"] || f["admin"] {
		t.Fatalf("customer features %v", f)
	}
	if c.call("alice", "GET", "/api/features", nil, &f); f["customer"] || f["admin"] {
		t.Fatalf("team member features %v", f)
	}

	// Writes a customer may not make.
	for _, w := range []struct {
		method, path string
		body         any
	}{
		{"POST", "/api/repos/tarun/infra/commits", map[string]any{"branch": "main", "parent": head, "message": "x", "writes": map[string]string{"x": "y"}}},
		{"POST", "/api/repos", map[string]string{"Name": "mine"}},
		{"POST", "/api/tokens", map[string]string{"Label": "laptop"}},
		{"POST", "/api/engagements", map[string]any{"name": "n", "customer": "c"}},
		{"PUT", "/api/ai/settings", map[string]any{"config": map[string]string{"kind": "ollama", "model": "m"}}},
	} {
		if code := c.call("bob", w.method, w.path, w.body, nil); code != http.StatusForbidden {
			t.Errorf("customer %s %s = %d, want 403", w.method, w.path, code)
		}
	}
	// A team member who is not an admin cannot change server-wide settings.
	if code := c.call("alice", "PUT", "/api/ai/settings", map[string]any{"config": map[string]string{"kind": "ollama", "model": "m"}}, nil); code != http.StatusForbidden {
		t.Fatalf("non-admin changed AI settings: %d", code)
	}
	if code := c.call("tarun", "DELETE", "/api/ai/settings", nil, nil); code != http.StatusOK {
		t.Fatalf("admin reset AI settings: %d", code)
	}

	// What a customer may do: ask, and give the customer's sign-off.
	var e engagements.Engagement
	if code := c.call("alice", "POST", "/api/engagements", map[string]any{"name": "Orders", "customer": "Acme", "sponsors": []string{"bob"}}, &e); code != 201 {
		t.Fatalf("create %d", code)
	}
	var q engagements.Requirement
	c.call("alice", "POST", "/api/engagements/"+e.ID+"/requirements", map[string]any{"title": "Nightly export", "priority": "must"}, &q)
	q.Status = "delivered"
	if code := c.call("alice", "PUT", "/api/engagements/"+e.ID+"/requirements/"+q.ID, q, &q); code != 200 {
		t.Fatalf("deliver %d", code)
	}
	if code := c.call("bob", "PUT", "/api/engagements/"+e.ID+"/requirements/"+q.ID, q, nil); code != http.StatusForbidden {
		t.Fatalf("customer edited a requirement: %d", code)
	}
	if code := c.call("alice", "POST", "/api/engagements/"+e.ID+"/requirements/"+q.ID+"/signoff", map[string]string{"decision": "approve"}, nil); code != http.StatusForbidden {
		t.Fatalf("delivery team signed its own requirement: %d", code)
	}
	if code := c.call("bob", "POST", "/api/engagements/"+e.ID+"/requirements/"+q.ID+"/signoff", map[string]string{"decision": "approve"}, &q); code != 200 || q.Status != "signed-off" {
		t.Fatalf("customer sign-off %d %+v", code, q)
	}
	if code := c.call("bob", "POST", "/api/engagements/"+e.ID+"/chat", map[string]string{"question": "Status?"}, nil); code != 200 {
		t.Fatalf("customer chat %d", code)
	}
}

// Delivery-team pages stay closed to customer accounts, even by URL.
func TestRoles_CustomerCannotReadTeamPages(t *testing.T) {
	c := setupConsoleWith(t, func(o *Options) { o.Roles = Roles{Customers: []string{"bob"}} })
	for _, p := range []string{"/api/repos", "/api/modules", "/api/runs", "/api/tokens", "/api/ai/settings"} {
		if code := c.call("bob", "GET", p, nil, nil); code != http.StatusForbidden {
			t.Errorf("customer GET %s = %d, want 403", p, code)
		}
		if code := c.call("alice", "GET", p, nil, nil); code == http.StatusForbidden {
			t.Errorf("team GET %s refused", p)
		}
	}
	for _, p := range []string{"/api/engagements", "/api/approvals", "/api/audit", "/api/fde/today"} {
		if code := c.call("bob", "GET", p, nil, nil); code == http.StatusForbidden {
			t.Errorf("customer GET %s refused", p)
		}
	}
}

// A customer account sees only the engagements it is invited to, by every
// route: list, home, the engagement itself, its records, the map and the
// audit trail. The delivery team still sees everything.
func TestRoles_CustomerSeesOnlyInvitedEngagements(t *testing.T) {
	c := setupConsoleWith(t, func(o *Options) { o.Roles = Roles{Customers: []string{"bob", "dana"}} })
	c.auth.AllowedLogins = append(c.auth.AllowedLogins, "dana")
	var mine, theirs engagements.Engagement
	if code := c.call("alice", "POST", "/api/engagements", map[string]any{"name": "Orders", "customer": "Acme", "sponsors": []string{"bob"}}, &mine); code != 201 {
		t.Fatalf("create %d", code)
	}
	if code := c.call("alice", "POST", "/api/engagements", map[string]any{"name": "Payments", "customer": "Northbank", "sponsors": []string{"dana"}}, &theirs); code != 201 {
		t.Fatalf("create %d", code)
	}
	// Only customer accounts can be sponsors.
	if code := c.call("alice", "POST", "/api/engagements", map[string]any{"name": "X", "customer": "Y", "sponsors": []string{"carol"}}, nil); code != http.StatusBadRequest {
		t.Fatalf("non-customer sponsor accepted: %d", code)
	}
	var q engagements.Requirement
	c.call("alice", "POST", "/api/engagements/"+theirs.ID+"/requirements", map[string]any{"title": "Card payments", "priority": "must"}, &q)
	q.Status = "delivered"
	c.call("alice", "PUT", "/api/engagements/"+theirs.ID+"/requirements/"+q.ID, q, &q)

	// A delivered item counts as unsent until the team asks the customer.
	var tc engagementCard
	if c.call("alice", "GET", "/api/engagements/"+theirs.ID, nil, &tc); tc.Unsent != 1 || tc.AwaitingCustomer != 1 {
		t.Fatalf("before asking: unsent %d awaiting %d", tc.Unsent, tc.AwaitingCustomer)
	}
	c.call("alice", "POST", "/api/engagements/"+theirs.ID+"/signoff-request", map[string]string{}, nil)
	if c.call("alice", "GET", "/api/engagements/"+theirs.ID, nil, &tc); tc.Unsent != 0 || tc.AwaitingCustomer != 1 {
		t.Fatalf("after asking: unsent %d awaiting %d", tc.Unsent, tc.AwaitingCustomer)
	}
	var list []engagementCard
	c.call("bob", "GET", "/api/engagements", nil, &list)
	if len(list) != 1 || list[0].ID != mine.ID {
		t.Fatalf("customer list = %+v", list)
	}
	var today struct{ Engagements []engagementCard }
	c.call("bob", "GET", "/api/fde/today", nil, &today)
	if len(today.Engagements) != 1 || today.Engagements[0].ID != mine.ID {
		t.Fatalf("customer home = %+v", today.Engagements)
	}
	c.call("alice", "GET", "/api/engagements", nil, &list)
	if len(list) != 2 {
		t.Fatalf("team sees %d engagements", len(list))
	}
	for _, p := range []string{"", "/documents", "/requirements", "/decks", "/evidence", "/chat", "/deliverables"} {
		if code := c.call("bob", "GET", "/api/engagements/"+theirs.ID+p, nil, nil); code != http.StatusNotFound {
			t.Errorf("customer GET other engagement%s = %d, want 404", p, code)
		}
		if code := c.call("dana", "GET", "/api/engagements/"+theirs.ID+p, nil, nil); code != http.StatusOK {
			t.Errorf("sponsor GET own engagement%s = %d", p, code)
		}
	}
	if code := c.call("bob", "POST", "/api/engagements/"+theirs.ID+"/requirements/"+q.ID+"/signoff", map[string]string{"decision": "approve"}, nil); code != http.StatusNotFound {
		t.Fatalf("customer signed another customer's requirement: %d", code)
	}
	if code := c.call("bob", "POST", "/api/engagements/"+theirs.ID+"/chat", map[string]string{"question": "budget?"}, nil); code != http.StatusNotFound {
		t.Fatalf("customer asked about another engagement: %d", code)
	}
	if code := c.call("dana", "POST", "/api/engagements/"+theirs.ID+"/requirements/"+q.ID+"/signoff", map[string]string{"decision": "approve"}, nil); code != http.StatusOK {
		t.Fatalf("sponsor sign-off: %d", code)
	}
	// The sponsor agrees the scope; another customer and the team cannot.
	if code := c.call("bob", "POST", "/api/engagements/"+theirs.ID+"/scope/signoff", map[string]string{"decision": "approve"}, nil); code != http.StatusNotFound {
		t.Fatalf("other customer agreed the scope: %d", code)
	}
	if code := c.call("alice", "POST", "/api/engagements/"+theirs.ID+"/scope/signoff", map[string]string{"decision": "approve"}, nil); code != http.StatusForbidden {
		t.Fatalf("team agreed its own scope: %d", code)
	}
	var card engagementCard
	if code := c.call("dana", "POST", "/api/engagements/"+theirs.ID+"/scope/signoff", map[string]string{"decision": "approve"}, &card); code != http.StatusOK || !card.Scope.Agreed {
		t.Fatalf("sponsor scope agreement: %d %+v", code, card.Scope)
	}
	// Removing a sponsor takes the engagement away from them.
	theirs.Sponsors = []string{}
	if code := c.call("alice", "PUT", "/api/engagements/"+theirs.ID, theirs, nil); code != 200 {
		t.Fatalf("update %d", code)
	}
	if code := c.call("dana", "GET", "/api/engagements/"+theirs.ID, nil, nil); code != http.StatusNotFound {
		t.Fatalf("removed sponsor still sees the engagement: %d", code)
	}
	// The audit trail never answers null, and a customer sees only its own entries.
	var audit struct {
		Engagements auditTrail
		Releases    *auditTrail
	}
	c.call("bob", "GET", "/api/audit", nil, &audit)
	if audit.Releases != nil || !audit.Engagements.Verified {
		t.Fatalf("customer audit %+v", audit)
	}
	for _, e := range audit.Engagements.Entries {
		if e.Detail["engagement"] != mine.ID {
			t.Fatalf("customer audit shows %v", e.Detail)
		}
	}
	audit.Releases = nil
	c.call("alice", "GET", "/api/audit", nil, &audit)
	if audit.Releases == nil || audit.Releases.Entries == nil {
		t.Fatalf("team audit has no release journal: %+v", audit.Releases)
	}
	for _, p := range []string{"/api/releases", "/api/environments", "/api/graph/objects?type=engagement"} {
		if code := c.call("bob", "GET", p, nil, nil); code != http.StatusForbidden {
			t.Errorf("customer GET %s = %d, want 403", p, code)
		}
	}
}
