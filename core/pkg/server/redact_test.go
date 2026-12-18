package server

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWriteRedacted_HidesServerPaths(t *testing.T) {
	in := map[string]string{
		"win":   `C:\Users\ADMIN\data\repos\acme\infra.git`,
		"unix":  "/data/repos/acme/infra.git",
		"quote": `failed in C:\x\y "quoted"`,
		"url":   "https://example.com/home/page",
	}
	rec := httptest.NewRecorder()
	writeRedacted(rec, 200, in)
	var out map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("redacted JSON does not parse: %v\n%s", err, rec.Body)
	}
	if out["win"] != hiddenPath || out["unix"] != hiddenPath {
		t.Fatalf("paths left: %+v", out)
	}
	if out["quote"] != `failed in `+hiddenPath+` "quoted"` {
		t.Fatalf("quote broken: %q", out["quote"])
	}
	if out["url"] != in["url"] {
		t.Fatalf("URL changed: %q", out["url"])
	}
}

func TestUserMessage(t *testing.T) {
	got := userMessage(`gitserver: that branch name is not valid: open C:\srv\x.git`)
	if strings.Contains(got, "gitserver") || strings.Contains(got, `C:\`) || got[0] != 'T' {
		t.Fatalf("got %q", got)
	}
}

func TestUserMessage_DropsInvalidPrefix(t *testing.T) {
	if got := userMessage("engagements: invalid: repository a/b does not exist"); got != "Repository a/b does not exist" {
		t.Fatalf("got %q", got)
	}
}
