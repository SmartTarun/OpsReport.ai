// Package monitor checks the health of released infrastructure. It provides
// probes (LocalStack/AWS service health, S3, SQS, DynamoDB, HTTP), the
// post-apply verification gate that decides between "promote" and
// "roll back to the last known-good bundle", a background monitor, and a
// Prometheus text-format metrics registry that an OpenTelemetry collector can
// scrape. Open core, standard library only.
package monitor

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/awsapi"
)

// Result is one probe observation.
type Result struct {
	Probe     string        `json:"probe"`
	Type      string        `json:"type"`
	OK        bool          `json:"ok"`
	Detail    string        `json:"detail,omitempty"`
	Latency   time.Duration `json:"latencyNs"`
	CheckedAt time.Time     `json:"checkedAt"`
}

// Probe checks one thing.
type Probe interface {
	Name() string
	Type() string
	Check(ctx context.Context) error
}

// Run executes p with a timeout and times it.
func Run(ctx context.Context, p Probe, timeout time.Duration) Result {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	start := time.Now()
	err := p.Check(cctx)
	r := Result{Probe: p.Name(), Type: p.Type(), OK: err == nil, Latency: time.Since(start), CheckedAt: start.UTC()}
	if err != nil {
		r.Detail = err.Error()
	}
	return r
}

// LocalStackHealth requires every listed service to be "running" or
// "available" in LocalStack's /_localstack/health endpoint.
type LocalStackHealth struct {
	ProbeName string
	Endpoint  string
	Services  []string
	HTTP      *http.Client
}

func (p LocalStackHealth) Name() string { return p.ProbeName }
func (LocalStackHealth) Type() string   { return "localstack" }

func (p LocalStackHealth) Check(ctx context.Context) error {
	body, err := httpGet(ctx, p.HTTP, strings.TrimRight(p.Endpoint, "/")+"/_localstack/health", http.StatusOK)
	if err != nil {
		return err
	}
	var h struct {
		Services map[string]string `json:"services"`
	}
	if err := json.Unmarshal(body, &h); err != nil {
		return fmt.Errorf("localstack health: %w", err)
	}
	var bad []string
	for _, s := range p.Services {
		switch st := h.Services[s]; st {
		case "running", "available":
		default:
			if st == "" {
				st = "missing"
			}
			bad = append(bad, s+"="+st)
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("services not healthy: %s", strings.Join(bad, ", "))
	}
	return nil
}

// HTTPCheck expects an HTTP GET to return ExpectStatus (default 200).
type HTTPCheck struct {
	ProbeName    string
	URL          string
	ExpectStatus int
	HTTP         *http.Client
}

func (p HTTPCheck) Name() string { return p.ProbeName }
func (HTTPCheck) Type() string   { return "http" }
func (p HTTPCheck) Check(ctx context.Context) error {
	want := p.ExpectStatus
	if want == 0 {
		want = http.StatusOK
	}
	_, err := httpGet(ctx, p.HTTP, p.URL, want)
	return err
}

func httpGet(ctx context.Context, hc *http.Client, url string, want int) ([]byte, error) {
	if hc == nil {
		hc = http.DefaultClient
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != want {
		return body, fmt.Errorf("GET %s: HTTP %d, want %d", url, resp.StatusCode, want)
	}
	return body, nil
}

// S3Bucket requires the bucket to exist.
type S3Bucket struct {
	ProbeName, Bucket string
	AWS               *awsapi.Client
}

func (p S3Bucket) Name() string                    { return p.ProbeName }
func (S3Bucket) Type() string                      { return "s3_bucket" }
func (p S3Bucket) Check(ctx context.Context) error { return p.AWS.HeadBucket(ctx, p.Bucket) }

// S3Object requires the object to exist.
type S3Object struct {
	ProbeName, Bucket, Key string
	AWS                    *awsapi.Client
}

func (p S3Object) Name() string { return p.ProbeName }
func (S3Object) Type() string   { return "s3_object" }
func (p S3Object) Check(ctx context.Context) error {
	return p.AWS.HeadObject(ctx, p.Bucket, p.Key)
}

// SQSQueue requires the queue to exist.
type SQSQueue struct {
	ProbeName, Queue string
	AWS              *awsapi.Client
}

func (p SQSQueue) Name() string { return p.ProbeName }
func (SQSQueue) Type() string   { return "sqs_queue" }
func (p SQSQueue) Check(ctx context.Context) error {
	_, err := p.AWS.GetQueueURL(ctx, p.Queue)
	return err
}

// DynamoDBTable requires the table to be ACTIVE.
type DynamoDBTable struct {
	ProbeName, Table string
	AWS              *awsapi.Client
}

func (p DynamoDBTable) Name() string { return p.ProbeName }
func (DynamoDBTable) Type() string   { return "dynamodb_table" }
func (p DynamoDBTable) Check(ctx context.Context) error {
	st, err := p.AWS.TableStatus(ctx, p.Table)
	if err != nil {
		return err
	}
	if st != "ACTIVE" {
		return fmt.Errorf("table %s is %s", p.Table, st)
	}
	return nil
}
