package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/gitserver"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/rbac"
)

// A personal access token works for releases but cannot mint more tokens or
// change roles, AI settings or database connections.
func TestAccessTokenCannotEscalate(t *testing.T) {
	var tk *gitserver.Tokens
	c := setupConsoleWith(t, func(o *Options) {
		tk = o.Tokens
		o.Auth.Bearer = o.Tokens.Check
		st, err := rbac.Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		st.Default = rbac.DeliveryLead
		st.Add(rbac.Binding{Subject: "tarun", Role: rbac.Admin}, "test")
		o.Roles.RBAC = st
	})
	tok, _, _ := tk.Issue("tarun", "laptop")
	do := func(method, path string, body any) int {
		raw, _ := json.Marshal(body)
		req, _ := http.NewRequest(method, c.srv.URL+path, bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+tok)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Requested-With", "oprelease")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	if code := do("GET", "/api/releases", nil); code != 200 {
		t.Fatalf("token read %d", code)
	}
	for _, w := range []struct{ method, path string }{
		{"POST", "/api/tokens"}, {"DELETE", "/api/tokens/x"}, {"POST", "/api/rbac/bindings"}, {"PUT", "/api/rbac/teams/x"},
		{"PUT", "/api/ai/settings"}, {"POST", "/api/connections"}, {"PUT", "/api/connections/c1"}, {"DELETE", "/api/connections/c1"},
	} {
		if code := do(w.method, w.path, map[string]string{"Label": "x"}); code != http.StatusForbidden {
			t.Errorf("%s %s with a token: %d, want 403", w.method, w.path, code)
		}
	}
	if code := c.call("tarun", "POST", "/api/tokens", map[string]string{"Label": "x"}, nil); code != http.StatusCreated {
		t.Fatalf("console session mints a token: %d", code)
	}
}
