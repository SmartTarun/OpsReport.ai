package server

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/lease"
)

// The pipeline page shows which state and deploy locks are held right now.
func TestLocks_ListsHeldAndExpiredLocks(t *testing.T) {
	c := setupConsoleWith(t, func(o *Options) { o.Roles = Roles{Customers: []string{"bob"}} })
	m := lease.NewManager(c.eng.Leases())
	ctx := context.Background()
	if _, err := m.Acquire(ctx, "tfstate/hosted:maya/orders-infra/dev/app", "runner-a", time.Minute); err != nil {
		t.Fatal(err)
	}
	gone, _ := m.Acquire(ctx, "deploy/hosted:maya/orders-api/dev", "runner-a", time.Minute)
	if err := m.Release(ctx, gone); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Acquire(ctx, "deploy/hosted:maya/orders-api/qa", "runner-dead", time.Millisecond); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	var out struct {
		Now   time.Time `json:"now"`
		Locks []struct {
			Key, Holder, State string
			Token              uint64
			ExpiresAt          time.Time
		} `json:"locks"`
	}
	if code := c.call("alice", "GET", "/api/pipeline/locks", nil, &out); code != 200 {
		t.Fatalf("GET %d", code)
	}
	if len(out.Locks) != 2 || out.Now.IsZero() {
		t.Fatalf("released locks are not listed: %+v", out)
	}
	byKey := map[string]string{}
	for _, l := range out.Locks {
		byKey[l.Key] = l.State + " " + l.Holder
	}
	if byKey["tfstate/hosted:maya/orders-infra/dev/app"] != "held runner-a" || byKey["deploy/hosted:maya/orders-api/qa"] != "expired runner-dead" {
		t.Fatalf("%v", byKey)
	}
	if code := c.call("bob", "GET", "/api/pipeline/locks", nil, nil); code != http.StatusForbidden {
		t.Fatalf("customer GET %d", code)
	}
}
