package awsapi

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Client calls AWS (or an emulator when Endpoint is set).
type Client struct {
	Endpoint string // e.g. http://localhost:4566; empty = real AWS regional endpoints
	Region   string // default us-east-1
	Creds    Credentials
	HTTP     *http.Client
	Now      func() time.Time
}

// APIError is a non-2xx AWS response.
type APIError struct {
	Service string
	Status  int
	Code    string
	Message string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("awsapi: %s: HTTP %d %s: %s", e.Service, e.Status, e.Code, e.Message)
}

// IsCode reports whether err is an APIError with one of the given codes.
func IsCode(err error, codes ...string) bool {
	var ae *APIError
	if !errors.As(err, &ae) {
		return false
	}
	for _, c := range codes {
		if strings.HasSuffix(ae.Code, c) {
			return true
		}
	}
	return false
}

// IsNotFound reports whether err is a 404 or a not-found error code.
func IsNotFound(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && (ae.Status == http.StatusNotFound ||
		IsCode(err, "ResourceNotFoundException", "NonExistentQueue", "QueueDoesNotExist", "NoSuchBucket", "NoSuchKey"))
}

func (c *Client) region() string {
	if c.Region == "" {
		return "us-east-1"
	}
	return c.Region
}

func (c *Client) baseURL(service string) string {
	if c.Endpoint != "" {
		return strings.TrimRight(c.Endpoint, "/")
	}
	return "https://" + service + "." + c.region() + ".amazonaws.com"
}

func (c *Client) do(ctx context.Context, service, method, path, query string, hdr http.Header, body []byte) (*http.Response, []byte, error) {
	u := c.baseURL(service) + path
	if query != "" {
		u += "?" + query
	}
	req, err := http.NewRequestWithContext(ctx, method, u, bytes.NewReader(body))
	if err != nil {
		return nil, nil, err
	}
	for k, v := range hdr {
		req.Header[k] = v
	}
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	signV4(req, body, c.Creds, c.region(), service, now(), service == "s3")
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("awsapi: %s %s: %w", service, method, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return resp, nil, err
	}
	if resp.StatusCode/100 != 2 {
		return resp, raw, parseError(service, resp.StatusCode, raw)
	}
	return resp, raw, nil
}

func parseError(service string, status int, raw []byte) error {
	e := &APIError{Service: service, Status: status}
	var j struct {
		Type    string `json:"__type"`
		Message string `json:"message"`
		Msg2    string `json:"Message"`
	}
	if json.Unmarshal(raw, &j) == nil && j.Type != "" {
		e.Code, e.Message = j.Type, j.Message+j.Msg2
		return e
	}
	var x struct {
		Code    string `xml:"Code"`
		Message string `xml:"Message"`
		Error   struct {
			Code    string `xml:"Code"`
			Message string `xml:"Message"`
		} `xml:"Error"`
	}
	if xml.Unmarshal(raw, &x) == nil {
		e.Code, e.Message = x.Code+x.Error.Code, x.Message+x.Error.Message
	}
	if e.Code == "" {
		e.Code = http.StatusText(status)
	}
	return e
}

// ---- S3 -------------------------------------------------------------------

func s3Path(bucket, key string) string {
	p := "/" + url.PathEscape(bucket)
	if key != "" {
		segs := strings.Split(key, "/")
		for i, s := range segs {
			segs[i] = url.PathEscape(s)
		}
		p += "/" + strings.Join(segs, "/")
	}
	return p
}

// CreateBucket creates bucket; it is idempotent for buckets this account owns.
func (c *Client) CreateBucket(ctx context.Context, bucket string) error {
	var body []byte
	if c.region() != "us-east-1" {
		body = []byte(`<CreateBucketConfiguration xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><LocationConstraint>` +
			c.region() + `</LocationConstraint></CreateBucketConfiguration>`)
	}
	_, _, err := c.do(ctx, "s3", http.MethodPut, s3Path(bucket, ""), "", nil, body)
	if IsCode(err, "BucketAlreadyOwnedByYou") {
		return nil
	}
	return err
}

// HeadBucket returns nil if the bucket exists and is reachable.
func (c *Client) HeadBucket(ctx context.Context, bucket string) error {
	_, _, err := c.do(ctx, "s3", http.MethodHead, s3Path(bucket, ""), "", nil, nil)
	return err
}

// GetObject returns an object's bytes.
func (c *Client) GetObject(ctx context.Context, bucket, key string) ([]byte, error) {
	_, raw, err := c.do(ctx, "s3", http.MethodGet, s3Path(bucket, key), "", nil, nil)
	return raw, err
}

// PutObject uploads one object, signed with SigV4. contentType may be empty.
// The bucket's default encryption applies; AES256 is asked for explicitly so
// an upload never lands unencrypted.
func (c *Client) PutObject(ctx context.Context, bucket, key, contentType string, body []byte) error {
	h := http.Header{"X-Amz-Server-Side-Encryption": {"AES256"}}
	if contentType != "" {
		h.Set("Content-Type", contentType)
	}
	_, _, err := c.do(ctx, "s3", http.MethodPut, s3Path(bucket, key), "", h, body)
	return err
}

// HeadObject returns nil if the object exists.
func (c *Client) HeadObject(ctx context.Context, bucket, key string) error {
	_, _, err := c.do(ctx, "s3", http.MethodHead, s3Path(bucket, key), "", nil, nil)
	return err
}

// ---- DynamoDB (JSON 1.0 protocol) ------------------------------------------

// DynamoDB calls a DynamoDB action (e.g. "DescribeTable") with a JSON payload
// and decodes the JSON response into out (may be nil).
func (c *Client) DynamoDB(ctx context.Context, action string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	h := http.Header{}
	h.Set("Content-Type", "application/x-amz-json-1.0")
	h.Set("X-Amz-Target", "DynamoDB_20120810."+action)
	_, raw, err := c.do(ctx, "dynamodb", http.MethodPost, "/", "", h, body)
	if err != nil || out == nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

// EnsureLockTable creates the Terraform S3-backend lock table (hash key
// LockID, on-demand billing) if it does not exist, and waits until ACTIVE.
func (c *Client) EnsureLockTable(ctx context.Context, table string) error {
	err := c.DynamoDB(ctx, "CreateTable", map[string]any{
		"TableName":            table,
		"BillingMode":          "PAY_PER_REQUEST",
		"AttributeDefinitions": []map[string]string{{"AttributeName": "LockID", "AttributeType": "S"}},
		"KeySchema":            []map[string]string{{"AttributeName": "LockID", "KeyType": "HASH"}},
	}, nil)
	if err != nil && !IsCode(err, "ResourceInUseException") {
		return err
	}
	for {
		st, err := c.TableStatus(ctx, table)
		if err != nil {
			return err
		}
		if st == "ACTIVE" {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// TableStatus returns DescribeTable's TableStatus.
func (c *Client) TableStatus(ctx context.Context, table string) (string, error) {
	var out struct {
		Table struct {
			TableStatus string `json:"TableStatus"`
		} `json:"Table"`
	}
	err := c.DynamoDB(ctx, "DescribeTable", map[string]string{"TableName": table}, &out)
	return out.Table.TableStatus, err
}

// ---- SQS (query protocol) --------------------------------------------------

// SQS calls an SQS action with the query protocol and returns the XML body.
func (c *Client) SQS(ctx context.Context, action string, params url.Values) ([]byte, error) {
	form := url.Values{"Action": {action}, "Version": {"2012-11-05"}}
	for k, v := range params {
		form[k] = v
	}
	h := http.Header{}
	h.Set("Content-Type", "application/x-www-form-urlencoded")
	_, raw, err := c.do(ctx, "sqs", http.MethodPost, "/", "", h, []byte(form.Encode()))
	return raw, err
}

// GetQueueURL resolves a queue name to its URL.
func (c *Client) GetQueueURL(ctx context.Context, name string) (string, error) {
	raw, err := c.SQS(ctx, "GetQueueUrl", url.Values{"QueueName": {name}})
	if err != nil {
		return "", err
	}
	var out struct {
		URL string `xml:"GetQueueUrlResult>QueueUrl"`
	}
	if err := xml.Unmarshal(raw, &out); err != nil || out.URL == "" {
		return "", fmt.Errorf("awsapi: sqs GetQueueUrl: unexpected response: %.200s", raw)
	}
	return out.URL, nil
}
