package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/connectors"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/connectors/ask"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/llm"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/rbac"
)

// stubDB is a connector without a database; the real one is tested in
// connectors/postgres.
type stubDB struct{}

func (stubDB) Kind() connectors.Kind {
	return connectors.Kind{ID: "stub", Title: "Stub", Language: "sql", Fields: []connectors.Field{
		{Name: "host", Label: "Host", Required: true}, {Name: "password", Label: "Password", Required: true, Secret: true}}}
}
func (stubDB) Validate(connectors.Settings) error { return nil }
func (stubDB) Open(_ context.Context, s connectors.Settings) (connectors.Session, error) {
	if s["host"] == "down" {
		return nil, errors.New("connection refused for " + s["password"])
	}
	return stubDB{}, nil
}
func (stubDB) Check(context.Context) (connectors.ServerInfo, error) {
	return connectors.ServerInfo{Version: "Stub 1"}, nil
}
func (stubDB) Schemas(context.Context) ([]connectors.Schema, error) { return nil, nil }
func (stubDB) Tables(_ context.Context, s string) ([]connectors.Table, error) {
	return []connectors.Table{{Schema: s, Name: "orders"}}, nil
}
func (stubDB) Columns(context.Context, string, string) ([]connectors.Column, error) {
	return nil, connectors.ErrNotFound
}
func (stubDB) Query(context.Context, string, int) (connectors.Result, error) {
	v := "1"
	return connectors.Result{Columns: []connectors.ResultColumn{{Name: "n"}}, Rows: [][]*string{{&v, nil}}}, nil
}
func (stubDB) Close() error { return nil }

func TestConnectionsAPI(t *testing.T) {
	c := setupConsole(t)
	var kinds []connectors.Kind
	if c.call("tarun", "GET", "/api/connectors", nil, &kinds); len(kinds) != 1 || !kinds[0].Fields[1].Secret {
		t.Fatalf("%+v", kinds)
	}
	body := func(host string) map[string]any {
		return map[string]any{"name": "Acme " + host, "kind": "stub", "settings": map[string]string{"host": host, "password": "s3cret-pw"}}
	}
	var raw json.RawMessage
	if code := c.call("tarun", "POST", "/api/connections", body("up"), &raw); code != 201 || bytes.Contains(raw, []byte("s3cret-pw")) {
		t.Fatalf("%d %s", code, raw)
	}
	var up, down connectors.Connection
	_ = json.Unmarshal(raw, &up)
	c.call("tarun", "POST", "/api/connections", body("down"), &down)
	if c.call("tarun", "GET", "/api/connections", nil, &raw); bytes.Contains(raw, []byte("s3cret-pw")) || bytes.Contains(raw, []byte("sealed")) {
		t.Fatalf("list leaks secrets: %s", raw)
	}

	var e map[string]string
	if code := c.call("tarun", "POST", "/api/connections/"+down.ID+"/test", map[string]string{}, &e); code != http.StatusBadGateway ||
		!strings.Contains(e["error"], "refused") || strings.Contains(e["error"], "s3cret-pw") {
		t.Fatalf("%d %v", code, e)
	}
	var tabs []connectors.Table
	if code := c.call("tarun", "GET", "/api/connections/"+up.ID+"/tables?schema=sales", nil, &tabs); code != 200 || tabs[0].Schema != "sales" {
		t.Fatalf("%d %+v", code, tabs)
	}
	var res connectors.Result
	if code := c.call("tarun", "POST", "/api/connections/"+up.ID+"/query", map[string]any{"query": "SELECT 1"}, &res); code != 200 || *res.Rows[0][0] != "1" || res.Rows[0][1] != nil {
		t.Fatalf("%d %+v", code, res)
	}

	for _, tc := range []struct {
		user, method, path string
		body               any
		want               int
	}{
		{"tarun", "POST", "/api/connections", map[string]any{"kind": "nope"}, 400},
		{"tarun", "POST", "/api/connections/test", body("up"), 200},
		{"tarun", "POST", "/api/connections/test", map[string]any{"id": up.ID, "settings": map[string]string{"host": "evil.example"}}, 400},
		{"tarun", "PUT", "/api/connections/" + up.ID, map[string]any{"name": "Renamed", "settings": map[string]string{"host": "up"}}, 200},
		{"tarun", "GET", "/api/connections/nope", nil, 404},
		{"tarun", "GET", "/api/connections/" + up.ID + "/columns?schema=a&table=b", nil, 404},
		{"mallory", "GET", "/api/connections", nil, 401},
		{"mallory", "POST", "/api/connections/" + up.ID + "/query", map[string]any{"query": "SELECT 1"}, 401},
		{"tarun", "DELETE", "/api/connections/" + up.ID, nil, 204},
		{"tarun", "POST", "/api/connections/" + up.ID + "/query", map[string]any{"query": "SELECT 1"}, 404},
	} {
		if got := c.call(tc.user, tc.method, tc.path, tc.body, nil); got != tc.want {
			t.Errorf("%s %s %s: %d, want %d", tc.user, tc.method, tc.path, got, tc.want)
		}
	}
}

// sqlModel always answers with the same query.
type sqlModel struct{}

func (sqlModel) Name() string                { return "test-model" }
func (sqlModel) Ready(context.Context) error { return nil }
func (sqlModel) Chat(context.Context, []llm.ChatMessage) (string, error) {
	return "```sql\nSELECT 1\n```", nil
}

func TestDataNotesTilesAndAssistantAPI(t *testing.T) {
	c := setupConsoleWith(t, func(o *Options) {
		o.DataAssistant = &ask.Assistant{Data: o.Connections, LLM: sqlModel{}}
	})
	var up connectors.Connection
	c.call("tarun", "POST", "/api/connections", map[string]any{"name": "Acme", "kind": "stub", "settings": map[string]string{"host": "up", "password": "pw"}}, &up)
	base := "/api/connections/" + up.ID

	if code := c.call("tarun", "PUT", base+"/notes", map[string]string{"notes": "Revenue is quantity times price."}, nil); code != 200 {
		t.Fatal(code)
	}
	var got connectors.Connection
	if c.call("tarun", "GET", base, nil, &got); got.Notes != "Revenue is quantity times price." {
		t.Fatalf("notes = %q", got.Notes)
	}

	var tile connectors.Tile
	if code := c.call("tarun", "POST", base+"/tiles", map[string]string{"title": "Orders", "query": "SELECT 1", "chart": "number"}, &tile); code != 201 || tile.ID == "" || tile.CreatedBy != "tarun" {
		t.Fatalf("%d %+v", code, tile)
	}
	if code := c.call("tarun", "POST", base+"/tiles", map[string]string{"title": "Pie", "query": "SELECT 1", "chart": "pie"}, nil); code != 400 {
		t.Fatalf("pie chart: %d", code)
	}
	var res connectors.Result
	if code := c.call("tarun", "POST", base+"/tiles/"+tile.ID+"/run", map[string]string{}, &res); code != 200 || *res.Rows[0][0] != "1" {
		t.Fatalf("%d %+v", code, res)
	}

	var a ask.Answer
	if code := c.call("tarun", "POST", base+"/ask", map[string]string{"question": "How many?"}, &a); code != 200 || a.SQL != "SELECT 1" || a.Result == nil || a.Model != "test-model" {
		t.Fatalf("%d %+v", code, a)
	}
	if a.Summary != "" || !strings.Contains(a.Note, "rows were not sent") {
		t.Fatalf("a model that is not local saw rows: %+v", a)
	}
	if code := c.call("tarun", "POST", base+"/ask", map[string]string{"question": ""}, nil); code != 400 {
		t.Fatalf("empty question: %d", code)
	}

	if code := c.call("tarun", "DELETE", base+"/tiles/"+tile.ID, nil, nil); code != 204 {
		t.Fatal(code)
	}
	if code := c.call("tarun", "POST", base+"/tiles/"+tile.ID+"/run", map[string]string{}, nil); code != 404 {
		t.Fatalf("removed tile ran: %d", code)
	}
}

func TestDataAssistantWithoutAModel(t *testing.T) {
	c := setupConsole(t)
	var up connectors.Connection
	c.call("tarun", "POST", "/api/connections", map[string]any{"name": "Acme", "kind": "stub", "settings": map[string]string{"host": "up", "password": "pw"}}, &up)
	var e map[string]string
	if code := c.call("tarun", "POST", "/api/connections/"+up.ID+"/ask", map[string]string{"question": "q?"}, &e); code != 503 || !strings.Contains(e["error"], "AI provider") {
		t.Fatalf("%d %v", code, e)
	}
}

// TestDataRoles: FDEs query and build dashboards, delivery leads manage
// connections, viewers and customers do neither.
func TestDataRoles(t *testing.T) {
	var st *rbac.Store
	c := setupConsoleWith(t, func(o *Options) {
		var err error
		if st, err = rbac.Open(t.TempDir()); err != nil {
			t.Fatal(err)
		}
		o.Roles.RBAC = st
		o.Auth.AllowedLogins = append(o.Auth.AllowedLogins, "lead", "maya", "vic", "dana")
	})
	if err := st.Seed([]rbac.Binding{
		{Subject: "lead", Role: rbac.DeliveryLead},
		{Subject: "maya", Role: rbac.FDE},
		{Subject: "vic", Role: rbac.Viewer},
		{Subject: "dana", Role: rbac.Customer, Engagement: "e1"},
	}); err != nil {
		t.Fatal(err)
	}
	conn := map[string]any{"name": "Acme", "kind": "stub", "settings": map[string]string{"host": "up", "password": "pw"}}
	var up connectors.Connection
	if code := c.call("lead", "POST", "/api/connections", conn, &up); code != 201 {
		t.Fatalf("lead create: %d", code)
	}
	q := map[string]any{"query": "SELECT 1"}
	for _, tc := range []struct {
		user, method, path string
		body               any
		want               int
	}{
		{"maya", "GET", "/api/connections", nil, 200},
		{"maya", "POST", "/api/connections/" + up.ID + "/query", q, 200},
		{"maya", "PUT", "/api/connections/" + up.ID + "/notes", map[string]string{"notes": "n"}, 200},
		{"maya", "POST", "/api/connections", conn, 403},
		{"maya", "DELETE", "/api/connections/" + up.ID, nil, 403},
		{"vic", "GET", "/api/connections", nil, 403},
		{"vic", "POST", "/api/connections/" + up.ID + "/query", q, 403},
		{"dana", "GET", "/api/connections", nil, 403},
		{"dana", "POST", "/api/connections/" + up.ID + "/ask", map[string]string{"question": "q?"}, 403},
		{"lead", "DELETE", "/api/connections/" + up.ID, nil, 204},
	} {
		if got := c.call(tc.user, tc.method, tc.path, tc.body, nil); got != tc.want {
			t.Errorf("%s %s %s: %d, want %d", tc.user, tc.method, tc.path, got, tc.want)
		}
	}
}
