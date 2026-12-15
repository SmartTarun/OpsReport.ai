package monitor

import (
	"context"
	"sync"
	"time"
)

// Monitor probes the currently released infrastructure on an interval, keeps
// the latest results and feeds them to a Registry. The pipeline swaps the
// probe set with SetProbes after each promotion or rollback.
type Monitor struct {
	Interval time.Duration
	Timeout  time.Duration
	Metrics  *Registry

	mu     sync.Mutex
	probes []Probe
	last   []Result
}

// SetProbes replaces the probe set.
func (m *Monitor) SetProbes(ps []Probe) {
	m.mu.Lock()
	m.probes = append([]Probe(nil), ps...)
	m.mu.Unlock()
}

// Last returns the latest results.
func (m *Monitor) Last() []Result {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Result(nil), m.last...)
}

// Healthy reports whether every probe in the latest round passed (false
// before the first round).
func (m *Monitor) Healthy() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.last) > 0 && allOK(m.last)
}

// CheckNow runs one round immediately.
func (m *Monitor) CheckNow(ctx context.Context) []Result {
	m.mu.Lock()
	ps := m.probes
	m.mu.Unlock()
	rs := RunAll(ctx, ps, m.Timeout)
	if m.Metrics != nil {
		m.Metrics.ObserveProbes(rs)
		healthy := 0.0
		if allOK(rs) && len(rs) > 0 {
			healthy = 1
		}
		m.Metrics.Set("oprelease_release_healthy", "1 if every probe of the current release passed in the last round", healthy)
	}
	m.mu.Lock()
	m.last = rs
	m.mu.Unlock()
	return rs
}

// Run checks every Interval until ctx is done.
func (m *Monitor) Run(ctx context.Context) {
	iv := m.Interval
	if iv <= 0 {
		iv = 15 * time.Second
	}
	t := time.NewTicker(iv)
	defer t.Stop()
	for {
		m.CheckNow(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
