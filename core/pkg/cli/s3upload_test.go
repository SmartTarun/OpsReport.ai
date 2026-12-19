package cli

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestS3UploadSignsEveryFile(t *testing.T) {
	var mu sync.Mutex
	got := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=AKIDTEST/") {
			http.Error(w, "<Error><Code>AccessDenied</Code></Error>", 403)
			return
		}
		if r.URL.Path == "/missing-bucket" {
			http.Error(w, "", 404)
			return
		}
		if r.Method == http.MethodPut {
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			got[r.URL.Path] = r.Header.Get("Content-Type") + "|" + r.Header.Get("X-Amz-Server-Side-Encryption") + "|" + string(b)
			mu.Unlock()
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "css"), 0o755)
	os.WriteFile(filepath.Join(dir, "index.html"), []byte("<h1>rent roll</h1>"), 0o644)
	os.WriteFile(filepath.Join(dir, "css", "site.css"), []byte("body{}"), 0o644)
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIDTEST")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "secret")
	t.Setenv("AWS_REGION", "us-east-1")
	t.Setenv("AWS_ENDPOINT_URL", srv.URL)
	var out, errb bytes.Buffer
	if code := Run(context.Background(), []string{"s3", "upload", dir, "s3://harbourline-dev-leasing/reports"}, &out, &errb); code != 0 {
		t.Fatalf("code %d: %s", code, errb.String())
	}
	if got["/harbourline-dev-leasing/reports/index.html"] != "text/html; charset=utf-8|AES256|<h1>rent roll</h1>" ||
		!strings.HasPrefix(got["/harbourline-dev-leasing/reports/css/site.css"], "text/css") {
		t.Fatalf("%v", got)
	}
	if !strings.Contains(out.String(), "2 files uploaded") {
		t.Fatal(out.String())
	}
	errb.Reset()
	if code := Run(context.Background(), []string{"s3", "upload", dir, "s3://missing-bucket/x"}, &out, &errb); code == 0 ||
		!strings.Contains(errb.String(), "run the infrastructure pipeline") {
		t.Fatalf("missing bucket: %d %s", code, errb.String())
	}
	t.Setenv("AWS_ACCESS_KEY_ID", "")
	errb.Reset()
	if code := Run(context.Background(), []string{"s3", "upload", dir, "s3://b/x"}, &out, &errb); code == 0 || !strings.Contains(errb.String(), "no AWS credentials") {
		t.Fatalf("%d %s", code, errb.String())
	}
	if code := Run(context.Background(), []string{"s3", "upload", dir}, &out, &errb); code != exitUsage {
		t.Fatal("bad arguments accepted")
	}
}
