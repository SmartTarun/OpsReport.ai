package server

import (
	"net/http"
	"testing"
)

// Testing a new AI endpoint makes the server fetch any URL, so only an
// admin may; others may still test the saved setting.
func TestAIEndpointTestIsForAdmins(t *testing.T) {
	c := setupConsoleWith(t, func(o *Options) { o.Roles.Admins = []string{"tarun"} })
	body := map[string]any{"config": map[string]string{"kind": "openai-compatible", "baseURL": "http://169.254.169.254/", "model": "x"}}
	if code := c.call("alice", "POST", "/api/ai/settings/test", body, nil); code != http.StatusForbidden {
		t.Fatalf("non-admin tested a new endpoint: %d", code)
	}
	if code := c.call("alice", "POST", "/api/ai/settings/test", map[string]any{}, nil); code == http.StatusForbidden {
		t.Fatalf("non-admin cannot test the saved setting: %d", code)
	}
	if code := c.call("tarun", "POST", "/api/ai/settings/test", body, nil); code == http.StatusForbidden {
		t.Fatalf("admin refused: %d", code)
	}
}
