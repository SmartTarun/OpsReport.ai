//go:build unix

package filelock_test

import (
	"testing"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/lock"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/lock/filelock"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/lock/locktest"
)

func TestConformance(t *testing.T) {
	locktest.Run(t, func(t *testing.T) (lock.Locker, func(time.Duration)) {
		c := locktest.NewFakeClock()
		l, err := filelock.New(t.TempDir(), filelock.WithClock(c.Now))
		if err != nil {
			t.Fatal(err)
		}
		return l, c.Advance
	})
}
