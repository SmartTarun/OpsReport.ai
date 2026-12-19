package lease_test

import (
	"context"
	"testing"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/lease"
)

// The console lists the locks held right now; released leases stay as
// tombstones (they keep the fencing token) but are not held.
func TestListShowsEveryRecordSortedByKey(t *testing.T) {
	for name, mk := range stores() {
		t.Run(name, func(t *testing.T) {
			s := mk(t)
			l, ok := s.(lease.Lister)
			if !ok {
				t.Fatalf("%T does not list", s)
			}
			m := lease.NewManager(s)
			ctx := context.Background()
			a, _ := m.Acquire(ctx, "tfstate/b", "runner-1", time.Minute)
			if _, err := m.Acquire(ctx, "deploy/a", "runner-2", time.Minute); err != nil {
				t.Fatal(err)
			}
			if err := m.Release(ctx, a); err != nil {
				t.Fatal(err)
			}
			got, err := l.List(ctx)
			if err != nil || len(got) != 2 || got[0].Key != "deploy/a" || got[1].Key != "tfstate/b" {
				t.Fatalf("%+v %v", got, err)
			}
			if got[0].Holder != "runner-2" || got[1].Holder != "" || got[1].Token != a.Token {
				t.Fatalf("%+v", got)
			}
		})
	}
}
