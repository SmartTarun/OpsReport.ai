package awsapi

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// AWS SigV4 test suite vector "get-vanilla"
// (https://docs.aws.amazon.com/general/latest/gr/signature-v4-test-suite.html).
func TestSignV4_GetVanilla(t *testing.T) {
	req, _ := http.NewRequest(http.MethodGet, "https://example.amazonaws.com/", nil)
	creds := Credentials{AccessKeyID: "AKIDEXAMPLE", SecretAccessKey: "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY"}
	at := time.Date(2015, 8, 30, 12, 36, 0, 0, time.UTC)
	signV4(req, nil, creds, "us-east-1", "service", at, false)
	got := req.Header.Get("Authorization")
	want := "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/us-east-1/service/aws4_request, SignedHeaders=host;x-amz-date, Signature=5fa00fa31553b73ebf1942676e86291e8372ff2a2260956d9b8aae1d763fbf31"
	if got != want {
		t.Fatalf("authorization header\n got: %s\nwant: %s", got, want)
	}
}

func TestSignV4_SessionTokenAndPayloadHashAreSigned(t *testing.T) {
	req, _ := http.NewRequest(http.MethodPut, "http://localhost:4566/my-bucket", nil)
	creds := Credentials{AccessKeyID: "test", SecretAccessKey: "test", SessionToken: "tok"}
	signV4(req, []byte("x"), creds, "us-east-1", "s3", time.Unix(0, 0).UTC(), true)
	auth := req.Header.Get("Authorization")
	for _, h := range []string{"x-amz-content-sha256", "x-amz-security-token", "host", "x-amz-date"} {
		if !strings.Contains(auth, h) {
			t.Fatalf("%s not signed: %s", h, auth)
		}
	}
	if req.Header.Get("X-Amz-Security-Token") != "tok" {
		t.Fatal("session token header missing")
	}
}

func TestCanonicalQuery_SortsAndEncodes(t *testing.T) {
	got := canonicalQuery("b=2&a=hello world&a=1&c")
	if want := "a=1&a=hello%20world&b=2&c="; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}
