package monitor

import (
	"fmt"
	"io"
	"sort"
	"strings"
	"sync"
)

// Registry is a tiny Prometheus text-format (0.0.4) metrics registry.
type Registry struct {
	mu     sync.Mutex
	help   map[string]string
	kind   map[string]string
	values map[string]map[string]float64 // name -> rendered labels -> value
}

func NewRegistry() *Registry {
	return &Registry{help: map[string]string{}, kind: map[string]string{}, values: map[string]map[string]float64{}}
}

func (r *Registry) declare(name, kind, help string) {
	if _, ok := r.kind[name]; !ok {
		r.kind[name], r.help[name] = kind, help
		r.values[name] = map[string]float64{}
	}
}

// Add increments a counter.
func (r *Registry) Add(name, help string, v float64, labels ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.declare(name, "counter", help)
	r.values[name][renderLabels(labels)] += v
}

// Set sets a gauge.
func (r *Registry) Set(name, help string, v float64, labels ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.declare(name, "gauge", help)
	r.values[name][renderLabels(labels)] = v
}

// Get returns a metric value (0 if unset).
func (r *Registry) Get(name string, labels ...string) float64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.values[name][renderLabels(labels)]
}

// WritePrometheus writes all metrics in name order.
func (r *Registry) WritePrometheus(w io.Writer) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	names := make([]string, 0, len(r.kind))
	for n := range r.kind {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if _, err := fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n", n, r.help[n], n, r.kind[n]); err != nil {
			return err
		}
		keys := make([]string, 0, len(r.values[n]))
		for k := range r.values[n] {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if _, err := fmt.Fprintf(w, "%s%s %g\n", n, k, r.values[n][k]); err != nil {
				return err
			}
		}
	}
	return nil
}

// ObserveProbes records probe results as gauges.
func (r *Registry) ObserveProbes(rs []Result) {
	for _, res := range rs {
		up := 0.0
		if res.OK {
			up = 1
		}
		r.Set("oprelease_probe_up", "1 if the last probe check passed", up, "probe", res.Probe, "type", res.Type)
		r.Set("oprelease_probe_latency_seconds", "latency of the last probe check", res.Latency.Seconds(), "probe", res.Probe, "type", res.Type)
		r.Add("oprelease_probe_checks_total", "probe checks by outcome", 1, "probe", res.Probe, "ok", fmt.Sprint(res.OK))
	}
}

// renderLabels renders k,v pairs as {k="v",...} with Prometheus escaping.
func renderLabels(kv []string) string {
	if len(kv) == 0 {
		return ""
	}
	if len(kv)%2 != 0 {
		panic("monitor: odd number of label arguments")
	}
	esc := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	parts := make([]string, 0, len(kv)/2)
	for i := 0; i < len(kv); i += 2 {
		parts = append(parts, kv[i]+`="`+esc.Replace(kv[i+1])+`"`)
	}
	return "{" + strings.Join(parts, ",") + "}"
}
