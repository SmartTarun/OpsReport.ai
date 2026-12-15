package monitor

import (
	"context"
	"time"
)

// Verification is the outcome of the post-apply verification gate.
type Verification struct {
	Healthy bool     `json:"healthy"`
	Rounds  int      `json:"rounds"`
	Streak  int      `json:"streak"` // consecutive all-green rounds at the end
	Last    []Result `json:"last"`   // results of the final round
	Reason  string   `json:"reason,omitempty"`
}

// Verify runs every probe each Interval until Consecutive all-green rounds in
// a row are seen (healthy) or Window elapses (unhealthy: the caller rolls
// back). A cancelled ctx returns unhealthy with the cancellation reason.
// observe, if non-nil, receives every round's results (for metrics).
func Verify(ctx context.Context, s HealthSpec, probes []Probe, observe func([]Result)) Verification {
	s = s.WithDefaults()
	deadline := time.Now().Add(time.Duration(s.Window))
	var v Verification
	for {
		v.Rounds++
		v.Last = RunAll(ctx, probes, time.Duration(s.Timeout))
		if observe != nil {
			observe(v.Last)
		}
		if allOK(v.Last) {
			v.Streak++
		} else {
			v.Streak = 0
		}
		if v.Streak >= s.Consecutive {
			v.Healthy = true
			return v
		}
		next := time.Now().Add(time.Duration(s.Interval))
		if next.After(deadline) {
			v.Reason = "verification window elapsed: " + failing(v.Last)
			return v
		}
		select {
		case <-ctx.Done():
			v.Reason = "verification cancelled: " + context.Cause(ctx).Error()
			return v
		case <-time.After(time.Until(next)):
		}
	}
}

// RunAll runs probes concurrently and returns results in probe order.
func RunAll(ctx context.Context, probes []Probe, timeout time.Duration) []Result {
	out := make([]Result, len(probes))
	done := make(chan struct{}, len(probes))
	for i, p := range probes {
		go func() {
			out[i] = Run(ctx, p, timeout)
			done <- struct{}{}
		}()
	}
	for range probes {
		<-done
	}
	return out
}

func allOK(rs []Result) bool {
	for _, r := range rs {
		if !r.OK {
			return false
		}
	}
	return true
}

func failing(rs []Result) string {
	s := ""
	for _, r := range rs {
		if !r.OK {
			if s != "" {
				s += "; "
			}
			s += r.Probe + ": " + r.Detail
		}
	}
	if s == "" {
		return "not enough consecutive healthy rounds"
	}
	return s
}
