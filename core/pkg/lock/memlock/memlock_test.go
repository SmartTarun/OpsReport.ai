package memlock_test

import (
	"testing"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/lock"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/lock/locktest"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/lock/memlock"
)

func TestConformance(t *testing.T) {
	locktest.Run(t, func(t *testing.T) (lock.Locker, func(time.Duration)) {
		c := locktest.NewFakeClock()
		return memlock.New(memlock.WithClock(c.Now)), c.Advance
	})
}
