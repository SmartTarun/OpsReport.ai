package monitor

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/awsapi"
)

type fn struct {
	name string
	f    func() error
}

func (p fn) Name() string                { return p.name }
func (fn) Type() string                  { return "fake" }
func (p fn) Check(context.Context) error { return p.f() }

func fastSpec(consecutive int, window time.Duration) HealthSpec {
	return HealthSpec{Window: Duration(window), Interval: Duration(5 * time.Millisecond), Consecutive: consecutive,
		Timeout: Duration(time.Second), Probes: []ProbeSpec{{Name: "x", Type: "http", URL: "http://x"}}}
}

func TestVerify_HealthyAfterConsecutiveGreenRounds(t *testing.T) {
	var n atomic.Int32
	flaky := fn{"flaky", func() error {
		if n.Add(1) <= 2 {
			return errors.New("warming up")
		}
		return nil
	}}
	var observed atomic.Int32
	v := Verify(context.Background(), fastSpec(3, time.Second), []Probe{flaky}, func([]Result) { observed.Add(1) })
	if !v.Healthy || v.Rounds != 5 || v.Streak != 3 {
		t.Fatalf("got %+v", v)
	}
	if observed.Load() != 5 {
		t.Fatalf("observer saw %d rounds", observed.Load())
	}
}

func TestVerify_StreakResetsOnFailure(t *testing.T) {
	var n atomic.Int32
	// green, green, red, green, green, green
	p := fn{"p", func() error {
		if n.Add(1) == 3 {
			return errors.New("blip")
		}
		return nil
	}}
	v := Verify(context.Background(), fastSpec(3, time.Second), []Probe{p}, nil)
	if !v.Healthy || v.Rounds != 6 {
		t.Fatalf("got %+v", v)
	}
}

func TestVerify_UnhealthyWhenWindowElapses(t *testing.T) {
	bad := fn{"orders-queue", func() error { return errors.New("queue missing") }}
	v := Verify(context.Background(), fastSpec(2, 40*time.Millisecond), []Probe{bad}, nil)
	if v.Healthy || !strings.Contains(v.Reason, "orders-queue: queue missing") {
		t.Fatalf("got %+v", v)
	}
}

func TestVerify_CancelledIsUnhealthy(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	bad := fn{"p", func() error { return errors.New("down") }}
	s := fastSpec(2, time.Hour)
	if v := Verify(ctx, s, []Probe{bad}, nil); v.Healthy || !strings.Contains(v.Reason, "cancelled") {
		t.Fatalf("got %+v", v)
	}
}

func TestLocalStackHealth(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/_localstack/health" {
			t.Errorf("path %s", r.URL.Path)
		}
		io.WriteString(w, `{"services":{"s3":"running","sqs":"available","dynamodb":"error"},"edition":"community"}`)
	}))
	defer srv.Close()
	ok := LocalStackHealth{ProbeName: "ls", Endpoint: srv.URL, Services: []string{"s3", "sqs"}}
	if err := ok.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	bad := LocalStackHealth{ProbeName: "ls", Endpoint: srv.URL, Services: []string{"s3", "dynamodb", "lambda"}}
	err := bad.Check(context.Background())
	if err == nil || !strings.Contains(err.Error(), "dynamodb=error") || !strings.Contains(err.Error(), "lambda=missing") {
		t.Fatalf("got %v", err)
	}
}

func TestAWSProbes_AgainstFakeEndpoint(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodHead && r.URL.Path == "/assets":
		case r.Method == http.MethodHead && r.URL.Path == "/assets/healthz.json":
			w.WriteHeader(404)
		case r.Header.Get("X-Amz-Target") == "DynamoDB_20120810.DescribeTable":
			io.WriteString(w, `{"Table":{"TableStatus":"ACTIVE"}}`)
		default:
			_ = r.ParseForm()
			io.WriteString(w, `<GetQueueUrlResponse><GetQueueUrlResult><QueueUrl>u</QueueUrl></GetQueueUrlResult></GetQueueUrlResponse>`)
		}
	}))
	defer srv.Close()
	aws := &awsapi.Client{Endpoint: srv.URL, Creds: awsapi.Credentials{AccessKeyID: "t", SecretAccessKey: "t"}}
	spec := HealthSpec{Probes: []ProbeSpec{
		{Name: "bucket", Type: "s3_bucket", Bucket: "assets"},
		{Name: "obj", Type: "s3_object", Bucket: "assets", Key: "healthz.json"},
		{Name: "table", Type: "dynamodb_table", Table: "orders"},
		{Name: "queue", Type: "sqs_queue", Queue: "orders"},
	}}
	rs := RunAll(context.Background(), spec.Build(Env{AWS: aws}), time.Second)
	got := map[string]bool{}
	for _, r := range rs {
		got[r.Probe] = r.OK
	}
	want := map[string]bool{"bucket": true, "obj": false, "table": true, "queue": true}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: ok=%v want %v (%+v)", k, got[k], v, rs)
		}
	}
}

func TestLoadHealthSpec(t *testing.T) {
	dir := t.TempDir()
	write := func(s string) string {
		p := filepath.Join(dir, "h.json")
		os.WriteFile(p, []byte(s), 0o644)
		return p
	}
	s, err := LoadHealthSpec(write(`{"window":"30s","probes":[{"name":"q","type":"sqs_queue","queue":"orders"}]}`))
	if err != nil || time.Duration(s.Window) != 30*time.Second || s.Consecutive != 3 || time.Duration(s.Interval) != 2*time.Second {
		t.Fatalf("%+v %v", s, err)
	}
	for name, bad := range map[string]string{
		"no probes":     `{"probes":[]}`,
		"unknown type":  `{"probes":[{"name":"a","type":"ftp"}]}`,
		"missing field": `{"probes":[{"name":"a","type":"s3_object","bucket":"b"}]}`,
		"dup names":     `{"probes":[{"name":"a","type":"http","url":"u"},{"name":"a","type":"http","url":"u"}]}`,
		"unknown field": `{"probes":[{"name":"a","type":"http","url":"u","bogus":1}]}`,
		"window short":  `{"window":"1s","interval":"1s","consecutive":5,"probes":[{"name":"a","type":"http","url":"u"}]}`,
	} {
		if _, err := LoadHealthSpec(write(bad)); !errors.Is(err, ErrInvalidHealthSpec) {
			t.Errorf("%s: want ErrInvalidHealthSpec, got %v", name, err)
		}
	}
}

func TestRegistry_PrometheusText(t *testing.T) {
	r := NewRegistry()
	r.Add("oprelease_runs_total", "runs", 1, "status", "succeeded")
	r.Add("oprelease_runs_total", "runs", 2, "status", "succeeded")
	r.ObserveProbes([]Result{{Probe: `q"1`, Type: "sqs_queue", OK: true, Latency: 250 * time.Millisecond}})
	var b strings.Builder
	if err := r.WritePrometheus(&b); err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{
		"# TYPE oprelease_runs_total counter",
		`oprelease_runs_total{status="succeeded"} 3`,
		`oprelease_probe_up{probe="q\"1",type="sqs_queue"} 1`,
		`oprelease_probe_latency_seconds{probe="q\"1",type="sqs_queue"} 0.25`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
}

func TestMonitor_CheckNowUpdatesHealthAndMetrics(t *testing.T) {
	up := atomic.Bool{}
	m := &Monitor{Metrics: NewRegistry()}
	m.SetProbes([]Probe{fn{"p", func() error {
		if up.Load() {
			return nil
		}
		return errors.New("down")
	}}})
	if m.Healthy() {
		t.Fatal("healthy before first round")
	}
	m.CheckNow(context.Background())
	if m.Healthy() || m.Metrics.Get("oprelease_release_healthy") != 0 {
		t.Fatal("should be unhealthy")
	}
	up.Store(true)
	m.CheckNow(context.Background())
	if !m.Healthy() || m.Metrics.Get("oprelease_release_healthy") != 1 {
		t.Fatal("should be healthy")
	}
}
