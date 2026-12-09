package lease_test

import (
	"testing"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/lease"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/lock"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/lock/locktest"
)

// The fenced lease manager must satisfy the repo-wide lock.Locker contract.
func TestLockerConformance(t *testing.T) {
	for name, mk := range stores() {
		t.Run(name, func(t *testing.T) {
			locktest.Run(t, func(t *testing.T) (lock.Locker, func(time.Duration)) {
				c := locktest.NewFakeClock()
				return lease.AsLocker(lease.NewManager(mk(t), lease.WithClock(c.Now))), c.Advance
			})
		})
	}
}
