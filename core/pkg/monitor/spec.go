package monitor

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/awsapi"
)

var ErrInvalidHealthSpec = errors.New("monitor: invalid health spec")

// HealthSpec is checked into the application repo (oprelease.health.json)
// next to the release spec. It declares what "healthy" means for this
// release and how long verification may take before it rolls back.
type HealthSpec struct {
	Window      Duration    `json:"window"`      // give up (and roll back) after this long; default 60s
	Interval    Duration    `json:"interval"`    // between rounds; default 2s
	Consecutive int         `json:"consecutive"` // all-green rounds in a row required; default 3
	Timeout     Duration    `json:"timeout"`     // per probe; default 5s
	Probes      []ProbeSpec `json:"probes"`
}

// ProbeSpec declares one probe. Fields used depend on Type.
type ProbeSpec struct {
	Name         string   `yaml:"name,omitempty" json:"name"`
	Type         string   `yaml:"type,omitempty" json:"type"` // localstack | s3_bucket | s3_object | sqs_queue | dynamodb_table | http | prometheus
	Services     []string `yaml:"services,omitempty" json:"services,omitempty"`
	Bucket       string   `yaml:"bucket,omitempty" json:"bucket,omitempty"`
	Key          string   `yaml:"key,omitempty" json:"key,omitempty"`
	Queue        string   `yaml:"queue,omitempty" json:"queue,omitempty"`
	Table        string   `yaml:"table,omitempty" json:"table,omitempty"`
	URL          string   `yaml:"url,omitempty" json:"url,omitempty"`
	ExpectStatus int      `yaml:"expectStatus,omitempty" json:"expectStatus,omitempty"`
	// prometheus: an instant query whose single value must stay within
	// [Min, Max] (e.g. error rate, p95 latency). Nil bounds are not checked.
	Query string   `yaml:"query,omitempty" json:"query,omitempty"`
	Min   *float64 `yaml:"min,omitempty" json:"min,omitempty"`
	Max   *float64 `yaml:"max,omitempty" json:"max,omitempty"`
}

// Duration is a time.Duration that reads "30s" style JSON strings.
type Duration time.Duration

func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	v, err := time.ParseDuration(s)
	*d = Duration(v)
	return err
}

func (d Duration) MarshalJSON() ([]byte, error) { return json.Marshal(time.Duration(d).String()) }

// LoadHealthSpec strictly parses a health spec file.
func LoadHealthSpec(path string) (HealthSpec, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return HealthSpec{}, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var s HealthSpec
	if err := dec.Decode(&s); err != nil {
		return HealthSpec{}, fmt.Errorf("%w: %s: %v", ErrInvalidHealthSpec, path, err)
	}
	s = s.WithDefaults()
	return s, s.Validate()
}

// WithDefaults fills unset timings (60s window, 2s interval, 3 rounds, 5s timeout).
func (s HealthSpec) WithDefaults() HealthSpec {
	if s.Window == 0 {
		s.Window = Duration(60 * time.Second)
	}
	if s.Interval == 0 {
		s.Interval = Duration(2 * time.Second)
	}
	if s.Consecutive == 0 {
		s.Consecutive = 3
	}
	if s.Timeout == 0 {
		s.Timeout = Duration(5 * time.Second)
	}
	return s
}

// Validate rejects specs that could never pass or would pass vacuously.
func (s HealthSpec) Validate() error {
	bad := func(f string, a ...any) error {
		return fmt.Errorf("%w: %s", ErrInvalidHealthSpec, fmt.Sprintf(f, a...))
	}
	if len(s.Probes) == 0 {
		return bad("at least one probe is required")
	}
	seen := map[string]bool{}
	for i, p := range s.Probes {
		if p.Name == "" || seen[p.Name] {
			return bad("probe %d: name is required and must be unique", i)
		}
		seen[p.Name] = true
		need := map[string][]string{
			"localstack": {p.firstService()}, "s3_bucket": {p.Bucket}, "s3_object": {p.Bucket, p.Key},
			"sqs_queue": {p.Queue}, "dynamodb_table": {p.Table}, "http": {p.URL}, "prometheus": {p.URL, p.Query},
		}
		fields, ok := need[p.Type]
		if !ok {
			return bad("probe %q: unknown type %q", p.Name, p.Type)
		}
		for _, f := range fields {
			if f == "" {
				return bad("probe %q: missing required field for type %s", p.Name, p.Type)
			}
		}
		if p.Type == "prometheus" && p.Min == nil && p.Max == nil {
			return bad("probe %q: a prometheus probe needs min or max", p.Name)
		}
	}
	if s.Consecutive < 1 || time.Duration(s.Interval)*time.Duration(s.Consecutive-1) > time.Duration(s.Window) {
		return bad("window %s is too short for %d consecutive rounds every %s",
			time.Duration(s.Window), s.Consecutive, time.Duration(s.Interval))
	}
	return nil
}

func (p ProbeSpec) firstService() string {
	if len(p.Services) == 0 {
		return ""
	}
	return p.Services[0]
}

// Env is what probes need from the environment (not from the repo).
type Env struct {
	AWS                *awsapi.Client
	LocalStackEndpoint string // for "localstack" probes; default AWS.Endpoint
	HTTP               *http.Client
}

// Build instantiates the declared probes.
func (s HealthSpec) Build(env Env) []Probe {
	ls := env.LocalStackEndpoint
	if ls == "" && env.AWS != nil {
		ls = env.AWS.Endpoint
	}
	out := make([]Probe, 0, len(s.Probes))
	for _, p := range s.Probes {
		switch p.Type {
		case "localstack":
			out = append(out, LocalStackHealth{ProbeName: p.Name, Endpoint: ls, Services: p.Services, HTTP: env.HTTP})
		case "s3_bucket":
			out = append(out, S3Bucket{ProbeName: p.Name, Bucket: p.Bucket, AWS: env.AWS})
		case "s3_object":
			out = append(out, S3Object{ProbeName: p.Name, Bucket: p.Bucket, Key: p.Key, AWS: env.AWS})
		case "sqs_queue":
			out = append(out, SQSQueue{ProbeName: p.Name, Queue: p.Queue, AWS: env.AWS})
		case "dynamodb_table":
			out = append(out, DynamoDBTable{ProbeName: p.Name, Table: p.Table, AWS: env.AWS})
		case "http":
			out = append(out, HTTPCheck{ProbeName: p.Name, URL: p.URL, ExpectStatus: p.ExpectStatus, HTTP: env.HTTP})
		case "prometheus":
			out = append(out, PromThreshold{ProbeName: p.Name, URL: p.URL, Query: p.Query, Min: p.Min, Max: p.Max, HTTP: env.HTTP})
		}
	}
	return out
}
