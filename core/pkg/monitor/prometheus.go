package monitor

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// PromThreshold runs a Prometheus instant query (any server speaking the
// Prometheus HTTP API, including OpenTelemetry collectors' Prometheus
// backends, Thanos, Mimir and VictoriaMetrics) and fails when the result is
// missing or outside [Min, Max].
type PromThreshold struct {
	ProbeName string
	URL       string // base URL, e.g. http://prometheus:9090
	Query     string
	Min, Max  *float64
	HTTP      *http.Client
}

func (p PromThreshold) Name() string { return p.ProbeName }
func (PromThreshold) Type() string   { return "prometheus" }

func (p PromThreshold) Check(ctx context.Context) error {
	u := strings.TrimRight(p.URL, "/") + "/api/v1/query?query=" + url.QueryEscape(p.Query)
	body, err := httpGet(ctx, p.HTTP, u, http.StatusOK)
	if err != nil {
		return err
	}
	var r struct {
		Status string `json:"status"`
		Data   struct {
			ResultType string          `json:"resultType"`
			Result     json.RawMessage `json:"result"`
		} `json:"data"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return fmt.Errorf("prometheus: %w", err)
	}
	if r.Status != "success" {
		return fmt.Errorf("prometheus: %s", r.Error)
	}
	var pair []any
	switch r.Data.ResultType {
	case "scalar":
		_ = json.Unmarshal(r.Data.Result, &pair)
	case "vector":
		var vec []struct {
			Value []any `json:"value"`
		}
		_ = json.Unmarshal(r.Data.Result, &vec)
		if len(vec) != 1 {
			return fmt.Errorf("prometheus: query returned %d series, want exactly 1", len(vec))
		}
		pair = vec[0].Value
	default:
		return fmt.Errorf("prometheus: unsupported result type %q", r.Data.ResultType)
	}
	if len(pair) != 2 {
		return fmt.Errorf("prometheus: no value")
	}
	s, _ := pair[1].(string)
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return fmt.Errorf("prometheus: value %q: %w", s, err)
	}
	if p.Min != nil && v < *p.Min {
		return fmt.Errorf("%s = %g, below the minimum %g", p.Query, v, *p.Min)
	}
	if p.Max != nil && v > *p.Max {
		return fmt.Errorf("%s = %g, above the maximum %g", p.Query, v, *p.Max)
	}
	return nil
}
