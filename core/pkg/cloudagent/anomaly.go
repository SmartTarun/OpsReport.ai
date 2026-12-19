package cloudagent

import (
	"fmt"
	"math"
	"sort"
	"time"
)

// Point is one observation.
type Point struct {
	T time.Time `json:"t"`
	V float64   `json:"v"`
}

// Series is a metric over time: daily spend, error rate, latency, requests,
// IAM changes per day. Kind tells the agent how to read a change.
type Series struct {
	Name   string  `json:"name"`            // e.g. "spend.daily", "api.p95_ms"
	Kind   string  `json:"kind,omitempty"`  // cost | security | performance (default performance)
	Unit   string  `json:"unit,omitempty"`  // USD, ms, %, count
	Cloud  string  `json:"cloud,omitempty"` //
	Points []Point `json:"points"`
}

// AnomalyOptions tune detection.
type AnomalyOptions struct {
	Window    int     // baseline points before each point (default 14)
	Threshold float64 // robust z-score to flag (default 3.5)
	MinChange float64 // ignore changes smaller than this fraction of the baseline (default 0.5)
	// LookBack limits flags to the last N points (default all after the window).
	LookBack int
}

func (o AnomalyOptions) norm() AnomalyOptions {
	if o.Window <= 0 {
		o.Window = 14
	}
	if o.Threshold <= 0 {
		o.Threshold = 3.5
	}
	if o.MinChange <= 0 {
		o.MinChange = 0.5
	}
	return o
}

func median(xs []float64) float64 {
	s := append([]float64(nil), xs...)
	sort.Float64s(s)
	n := len(s)
	if n == 0 {
		return 0
	}
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

// robustZ is the modified z-score of v against a baseline (median and MAD).
// It is not thrown off by earlier spikes the way mean and standard deviation are.
func robustZ(base []float64, v float64) (z, med float64) {
	med = median(base)
	dev := make([]float64, len(base))
	for i, b := range base {
		dev[i] = math.Abs(b - med)
	}
	mad := median(dev)
	if mad == 0 {
		// flat baseline: fall back to mean absolute deviation, then to a relative scale
		var sum float64
		for _, d := range dev {
			sum += d
		}
		mad = sum / float64(len(dev)) / 0.7979 * 0.6745
		if mad == 0 {
			mad = math.Max(math.Abs(med)*0.05, 1e-9)
		}
	}
	return 0.6745 * (v - med) / mad, med
}

// DetectAnomalies flags points that break from their recent baseline.
// It is deterministic: the same series always gives the same findings.
func DetectAnomalies(series []Series, opt AnomalyOptions) []Finding {
	opt = opt.norm()
	out := []Finding{}
	for _, s := range series {
		pts := append([]Point(nil), s.Points...)
		sort.Slice(pts, func(i, j int) bool { return pts[i].T.Before(pts[j].T) })
		start := opt.Window
		if opt.LookBack > 0 && len(pts)-opt.LookBack > start {
			start = len(pts) - opt.LookBack
		}
		var worst *Finding
		worstZ := 0.0
		for i := start; i < len(pts); i++ {
			base := make([]float64, 0, opt.Window)
			for _, p := range pts[i-opt.Window : i] {
				base = append(base, p.V)
			}
			z, med := robustZ(base, pts[i].V)
			change := 0.0
			if med != 0 {
				change = (pts[i].V - med) / math.Abs(med)
			} else if pts[i].V != 0 {
				change = math.Inf(1)
			}
			if math.Abs(z) < opt.Threshold || math.Abs(change) < opt.MinChange {
				continue
			}
			// Drops matter for traffic, not for cost or errors.
			if z < 0 && s.Kind != "performance" {
				continue
			}
			if math.Abs(z) <= worstZ {
				continue
			}
			worstZ = math.Abs(z)
			f := anomalyFinding(s, pts[i], med, z, change)
			worst = &f
		}
		if worst != nil {
			out = append(out, *worst)
		}
	}
	return out
}

func anomalyFinding(s Series, p Point, med, z, change float64) Finding {
	dir := "rose"
	if z < 0 {
		dir = "fell"
	}
	sev := Medium
	if math.Abs(z) >= 8 {
		sev = High
	}
	pct := "from zero"
	if !math.IsInf(change, 0) {
		pct = fmt.Sprintf("%+.0f%%", change*100)
	}
	unit := " " + s.Unit
	switch s.Unit {
	case "", "count":
		unit = ""
	case "%":
		unit = "%"
	}
	detail := fmt.Sprintf("On %s %s %s to %s%s against a typical %s%s (%s, robust z %.1f).", p.T.Format("2 Jan 2006"), s.Name, dir, trim(p.V), unit, trim(med), unit, pct, z)
	r := Resource{Address: s.Name, Cloud: s.Cloud}
	switch s.Kind {
	case "cost":
		f := newFinding("ANOM-COST-SPIKE", Anomaly, sev, r, "Spend jumped", detail, "Check what was created or scaled that day (the release history shows every change), and look for runaway autoscaling, data transfer or a forgotten test environment.")
		if extra := p.V - med; extra > 0 {
			f.Detail += fmt.Sprintf(" That is about %s%s above a normal day.", trim(round2(extra)), unit)
		}
		return f
	case "security":
		if sev == Medium {
			sev = High
		}
		return newFinding("ANOM-SECURITY-ACTIVITY", Anomaly, sev, r, "Unusual security activity", detail, "Review the audit log for this period: who made the changes, from where, and whether they match an approved release.")
	}
	return newFinding("ANOM-METRIC", Anomaly, sev, r, "Metric broke from its baseline", detail, "Compare with the release history for that day; if a release caused it, roll back from the console.")
}

func trim(v float64) string {
	if v == math.Trunc(v) {
		return fmt.Sprintf("%.0f", v)
	}
	return fmt.Sprintf("%.2f", v)
}
