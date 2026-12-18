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
	if code := c.call("alice", "POST", "/api/engagements", map[string]any{"name": "Orders", "customer": "Acme"}, &e); code != 201 {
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
