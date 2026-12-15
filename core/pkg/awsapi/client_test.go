package awsapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func fake(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ") {
			t.Errorf("unsigned request %s %s", r.Method, r.URL)
		}
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	return &Client{Endpoint: srv.URL, Creds: Credentials{AccessKeyID: "test", SecretAccessKey: "test"}}
}

func TestCreateBucket_IdempotentWhenOwned(t *testing.T) {
	c := fake(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != "/tfstate" {
			t.Errorf("got %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("X-Amz-Content-Sha256") == "" {
			t.Error("s3 request without x-amz-content-sha256")
		}
		w.WriteHeader(http.StatusConflict)
		io.WriteString(w, `<Error><Code>BucketAlreadyOwnedByYou</Code><Message>mine</Message></Error>`)
	})
	if err := c.CreateBucket(context.Background(), "tfstate"); err != nil {
		t.Fatal(err)
	}
}

func TestCreateBucket_OtherErrorsSurface(t *testing.T) {
	c := fake(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		io.WriteString(w, `<Error><Code>BucketAlreadyExists</Code><Message>taken</Message></Error>`)
	})
	err := c.CreateBucket(context.Background(), "tfstate")
	if !IsCode(err, "BucketAlreadyExists") {
		t.Fatalf("want BucketAlreadyExists, got %v", err)
	}
}

func TestHeadObject_NotFound(t *testing.T) {
	c := fake(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/b/dir/healthz.json" || r.Method != http.MethodHead {
			t.Errorf("got %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusNotFound)
	})
	if err := c.HeadObject(context.Background(), "b", "dir/healthz.json"); !IsNotFound(err) {
		t.Fatalf("want not found, got %v", err)
	}
}

func TestEnsureLockTable_ExistingTableWaitsForActive(t *testing.T) {
	var describes atomic.Int32
	c := fake(t, func(w http.ResponseWriter, r *http.Request) {
		target := r.Header.Get("X-Amz-Target")
		body, _ := io.ReadAll(r.Body)
		switch target {
		case "DynamoDB_20120810.CreateTable":
			var in map[string]any
			_ = json.Unmarshal(body, &in)
			if in["TableName"] != "locks" {
				t.Errorf("bad create body %s", body)
			}
			w.WriteHeader(400)
			io.WriteString(w, `{"__type":"com.amazonaws.dynamodb.v20120810#ResourceInUseException","message":"exists"}`)
		case "DynamoDB_20120810.DescribeTable":
			st := "CREATING"
			if describes.Add(1) > 1 {
				st = "ACTIVE"
			}
			io.WriteString(w, `{"Table":{"TableStatus":"`+st+`"}}`)
		default:
			t.Errorf("unexpected target %q", target)
		}
	})
	if err := c.EnsureLockTable(context.Background(), "locks"); err != nil {
		t.Fatal(err)
	}
	if describes.Load() != 2 {
		t.Fatalf("expected to poll until ACTIVE, polled %d", describes.Load())
	}
}

func TestGetQueueURL(t *testing.T) {
	c := fake(t, func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Form.Get("Action") != "GetQueueUrl" || r.Form.Get("QueueName") != "orders" {
			t.Errorf("bad form %v", r.Form)
		}
		io.WriteString(w, `<GetQueueUrlResponse><GetQueueUrlResult><QueueUrl>http://q/000000000000/orders</QueueUrl></GetQueueUrlResult></GetQueueUrlResponse>`)
	})
	u, err := c.GetQueueURL(context.Background(), "orders")
	if err != nil || u != "http://q/000000000000/orders" {
		t.Fatalf("%q %v", u, err)
	}
}

func TestGetQueueURL_Missing(t *testing.T) {
	c := fake(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		io.WriteString(w, `<ErrorResponse><Error><Code>AWS.SimpleQueueService.NonExistentQueue</Code><Message>nope</Message></Error></ErrorResponse>`)
	})
	if _, err := c.GetQueueURL(context.Background(), "orders"); !IsNotFound(err) {
		t.Fatalf("want not found, got %v", err)
	}
}
