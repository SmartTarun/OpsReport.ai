package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/codeagent"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/gitserver"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/llm"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/webauth"
)

// fakeModel is a scripted provider; with no replies left it is "down".
type fakeModel struct{ replies []string }

func (f *fakeModel) Name() string     { return "fake-model" }
func (f *fakeModel) Describe() string { return "Runs in the test." }
func (f *fakeModel) Ready(context.Context) error {
	if len(f.replies) == 0 {
		return errors.New("model is down")
	}
	return nil
}
func (f *fakeModel) Chat(context.Context, []llm.ChatMessage) (string, error) {
	r := f.replies[0]
	f.replies = f.replies[1:]
	return r, nil
}

// raw does an authenticated request and returns the exact response body.
func (c *console) raw(method, path, body string, hdr map[string]string) (int, string) {
	c.t.Helper()
	req, _ := http.NewRequest(method, c.srv.URL+path, strings.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	v, _ := c.auth.Issue(webauth.Identity{Login: "tarun"})
	req.AddCookie(&http.Cookie{Name: webauth.SessionCookie, Value: v})
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

var writeHdr = map[string]string{"Content-Type": "application/json", "X-Requested-With": "oprelease"}

func TestAISettingsAPI_KeyIsNeverReturned(t *testing.T) {
	c := setupConsole(t)
	const key = "sk-test-do-not-echo-9876"
	var sawKey string
	vendor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("the connection test made a billable call: %s %s", r.Method, r.URL.Path)
		}
		sawKey = r.Header.Get("Authorization")
		if sawKey != "Bearer "+key {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"m1"}]}`))
	}))
	defer vendor.Close()

	if code, body := c.raw("GET", "/api/ai/providers", "", nil); code != 200 || !strings.Contains(body, `"bedrock"`) {
		t.Fatalf("providers %d %s", code, body)
	}
	if code, body := c.raw("GET", "/api/ai/settings", "", nil); code != 200 || !strings.Contains(body, `"setting": null`) || !strings.Contains(body, `"model": "server-model"`) {
		t.Fatalf("defaults %d %s", code, body)
	}
	cfg := `"config":{"kind":"openai-compatible","model":"m1","baseURL":"` + vendor.URL + `"}`
	// Test an unsaved form, then save it.
	code, body := c.raw("POST", "/api/ai/settings/test", `{`+cfg+`,"apiKey":"`+key+`"}`, writeHdr)
	if code != 200 || !strings.Contains(body, `"ok": true`) || strings.Contains(body, key) || sawKey == "" {
		t.Fatalf("test %d %s", code, body)
	}
	if len(c.ai.List()) != 0 {
		t.Fatal("testing a connection saved it")
	}
	for _, step := range []struct{ method, path, body string }{
		{"PUT", "/api/ai/settings", `{` + cfg + `,"apiKey":"` + key + `"}`},
		{"GET", "/api/ai/settings", ""},
		{"PUT", "/api/ai/settings", `{` + cfg + `,"keepKey":true}`},
		{"POST", "/api/ai/settings/test", `{}`}, // the saved setting
	} {
		code, body := c.raw(step.method, step.path, step.body, writeHdr)
		if code != 200 || strings.Contains(body, key) || strings.Contains(body, "sealed") {
			t.Fatalf("%s %s: %d %s", step.method, step.path, code, body)
		}
		if step.path == "/api/ai/settings" && (!strings.Contains(body, `"keySet": true`) || !strings.Contains(body, `"keyHint": "9876"`)) {
			t.Fatalf("%s: %s", step.method, body)
		}
	}
	// A wrong key is reported without repeating it; bad input is a 400.
	if code, body := c.raw("POST", "/api/ai/settings/test", `{`+cfg+`,"apiKey":"sk-wrong-key-value"}`, writeHdr); code != 200 ||
		!strings.Contains(body, `"ok": false`) || strings.Contains(body, "sk-wrong") {
		t.Fatalf("wrong key %d %s", code, body)
	}
	if code, _ := c.raw("PUT", "/api/ai/settings", `{"config":{"kind":"anthropic"}}`, writeHdr); code != 400 {
		t.Fatalf("cloud provider without a key: %d", code)
	}
	if code, _ := c.raw("DELETE", "/api/ai/settings", "", writeHdr); code != 200 || len(c.ai.List()) != 0 {
		t.Fatalf("delete %d", code)
	}
}

func TestAIAndAgentAPI_WritesNeedCSRFHeaderAndJSON(t *testing.T) {
	c := setupConsole(t)
	base := "/api/repos/tarun/infra/agent/"
	for _, p := range []struct{ method, path string }{{"PUT", "/api/ai/settings"}, {"DELETE", "/api/ai/settings"}, {"POST", "/api/ai/settings/test"},
		{"POST", base + "ask"}, {"POST", base + "complete"}, {"POST", base + "edit"}, {"POST", base + "generate"}, {"POST", base + "proposals"},
		{"POST", base + "proposals/prop-0001/signoff"}, {"POST", base + "proposals/prop-0001/apply"}} {
		if code, _ := c.raw(p.method, p.path, `{}`, map[string]string{"Content-Type": "application/json"}); code != http.StatusForbidden {
			t.Errorf("%s %s without X-Requested-With: %d", p.method, p.path, code)
		}
		if code, _ := c.raw(p.method, p.path, `{}`, map[string]string{"Content-Type": "text/plain", "X-Requested-With": "oprelease"}); code != http.StatusUnsupportedMediaType {
			t.Errorf("%s %s as text/plain: %d", p.method, p.path, code)
		}
	}
	res, err := http.Get(c.srv.URL + "/api/ai/settings")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("signed out: %d", res.StatusCode)
	}
}

func agentRepo(t *testing.T) (*console, string) {
	c := setupConsole(t)
	if _, err := c.repos.Create(context.Background(), "tarun", "infra", "main"); err != nil {
		t.Fatal(err)
	}
	sha, err := c.repos.Commit(context.Background(), gitserver.CommitRequest{Owner: "tarun", Name: "infra", Branch: "main", Author: "tarun", Message: "init",
		Writes: map[string]string{"infra/app/main.tf": "variable \"name\" {}\n", "infra/network/main.tf": "# net\n"}})
	if err != nil {
		t.Fatal(err)
	}
	return c, sha
}

func TestAgentAPI_AskCompleteEditGenerate(t *testing.T) {
	c, _ := agentRepo(t)
	base := "/api/repos/tarun/infra/agent/"
	file := map[string]string{"path": "infra/app/main.tf", "ref": "main", "content": "variable \"name\" {}\n"}

	// No model: an outline, no completion, and a clear refusal to edit.
	var st codeagent.Status
	if c.call("tarun", "GET", base+"status", nil, &st); st.Mode != "offline" {
		t.Fatalf("%+v", st)
	}
	var a codeagent.Answer
	if code := c.call("tarun", "POST", base+"ask", map[string]any{"file": file, "question": "explain"}, &a); code != 200 || a.Mode != "offline" || !strings.Contains(a.Text, "`name`") {
		t.Fatalf("%d %+v", code, a)
	}
	edit := map[string]any{"file": file, "instruction": "add a type"}
	if code := c.call("tarun", "POST", base+"edit", edit, nil); code != http.StatusServiceUnavailable {
		t.Fatalf("offline edit %d", code)
	}
	var g codeagent.Generated
	if code := c.call("tarun", "POST", base+"generate", map[string]string{"kind": "pipeline", "ref": "main"}, &g); code != 200 || len(g.Problems) != 0 ||
		!strings.Contains(g.Files[".oprelease.yml"], "dependsOn: [network]") {
		t.Fatalf("%d %+v", code, g)
	}
	// The folder's files come from the repository; unsaved editor text wins.
	if code := c.call("tarun", "POST", base+"generate", map[string]any{"kind": "terraform-test", "ref": "main", "dir": "infra/app"}, &g); code != 200 ||
		!strings.Contains(g.Files["infra/app/tests/app.tftest.hcl"], `name = "test-name"`) {
		t.Fatalf("%d %+v", code, g)
	}
	if code := c.call("tarun", "POST", base+"generate", map[string]any{"kind": "terraform-test", "ref": "main", "dir": "infra/app",
		"files": map[string]string{"infra/app/main.tf": "variable \"renamed\" {}\n"}}, &g); code != 200 || !strings.Contains(g.Files["infra/app/tests/app.tftest.hcl"], "renamed") {
		t.Fatalf("%d %+v", code, g)
	}

	c.model.replies = []string{"It declares a variable.", "type = string", "```hcl\nvariable \"name\" {\n  type = string\n}\n```", "spare"}
	if c.call("tarun", "GET", base+"status", nil, &st); st.Mode != "model" || st.Model != "fake-model" || st.Detail != "Runs in the test." {
		t.Fatalf("%+v", st)
	}
	if c.call("tarun", "POST", base+"ask", map[string]any{"file": file, "question": "explain"}, &a); a.Text != "It declares a variable." || a.Model != "fake-model" {
		t.Fatalf("%+v", a)
	}
	var comp struct{ Text string }
	if c.call("tarun", "POST", base+"complete", map[string]string{"path": "main.tf", "prefix": "variable \"name\" {\n  "}, &comp); comp.Text != "type = string" {
		t.Fatalf("%+v", comp)
	}
	var ed codeagent.Edit
	if code := c.call("tarun", "POST", base+"edit", edit, &ed); code != 200 || !strings.Contains(ed.Content, "type = string") || ed.Original != file["content"] {
		t.Fatalf("%d %+v", code, ed)
	}
	if code := c.call("tarun", "POST", "/api/repos/tarun/nope/agent/ask", map[string]any{"file": file, "question": "x"}, nil); code != 404 {
		t.Fatalf("unknown repository %d", code)
	}
	if code := c.call("tarun", "POST", base+"ask", map[string]any{"file": file}, nil); code != 400 {
		t.Fatalf("empty question %d", code)
	}
}

func TestAgentAPI_ProposalSignedThenCommittedToReviewBranch(t *testing.T) {
	c, head := agentRepo(t)
	ctx := context.Background()
	base := "/api/repos/tarun/infra/agent/proposals"
	in := map[string]any{"baseRef": "main", "head": head, "title": "Type the name\nvariable", "instruction": "add a type", "generatedBy": "model",
		"files": map[string]string{"infra/app/main.tf": "variable \"name\" {\n  type = string\n}\n"}}
	var p proposalView
	if code := c.call("tarun", "POST", base, in, &p); code != 201 || p.ID != "prop-0001" || p.BaseCommit != head || p.GeneratedBy != "fake-model" || p.Status != "draft" {
		t.Fatalf("%d %+v", code, p)
	}
	one := base + "/" + p.ID
	if code := c.call("tarun", "POST", one+"/apply", map[string]string{}, nil); code != 409 {
		t.Fatalf("apply before sign-off %d", code)
	}
	if code := c.call("alice", "POST", one+"/signoff", map[string]string{"decision": "maybe"}, nil); code != 400 {
		t.Fatalf("bad decision %d", code)
	}
	if code := c.call("alice", "POST", one+"/signoff", map[string]string{"decision": "approve", "comment": "ok"}, &p); code != 200 || p.SignOff == nil || p.SignOff.By != "alice" || !p.Verified {
		t.Fatalf("%d %+v", code, p)
	}
	// Another repository cannot reach this proposal.
	if _, err := c.repos.Create(ctx, "tarun", "other", "main"); err != nil {
		t.Fatal(err)
	}
	if code := c.call("tarun", "POST", "/api/repos/tarun/other/agent/proposals/"+p.ID+"/apply", map[string]string{}, nil); code != 404 {
		t.Fatalf("cross-repository apply %d", code)
	}
	// main moving on does not matter: the review branch starts at the base.
	if _, err := c.repos.Commit(ctx, gitserver.CommitRequest{Owner: "tarun", Name: "infra", Branch: "main", Parent: head, Author: "bob", Message: "next",
		Writes: map[string]string{"x.txt": "x"}}); err != nil {
		t.Fatal(err)
	}
	if code := c.call("tarun", "POST", one+"/apply", map[string]string{}, &p); code != 200 || p.Status != "applied" || p.AppliedBranch != "agent/prop-0001" {
		t.Fatalf("%d %+v", code, p)
	}
	d, err := c.repos.Show(ctx, "tarun", "infra", "agent/prop-0001")
	if err != nil || d.SHA != p.AppliedCommit || d.Parent != head || len(d.Files) != 1 {
		t.Fatalf("%+v %v", d, err)
	}
	for _, want := range []string{"Type the name variable\n", "fake-model", "signed off by alice", p.Digest} {
		if !strings.Contains(d.Message, want) {
			t.Errorf("commit message lacks %q:\n%s", want, d.Message)
		}
	}
	first := p.AppliedCommit
	if code := c.call("tarun", "POST", one+"/apply", map[string]string{}, &p); code != 200 || p.AppliedCommit != first {
		t.Fatalf("second apply %d %+v", code, p)
	}
	var list []proposalView
	if c.call("bob", "GET", base, nil, &list); len(list) != 1 || !list[0].Verified {
		t.Fatalf("%+v", list)
	}
	// The change was made on a head that has moved: refused, not lost.
	if code := c.call("tarun", "POST", base, in, nil); code != 409 {
		t.Fatalf("stale head %d", code)
	}
}

// A crash between the commit and saving the proposal leaves the branch
// behind. Applying again must adopt exactly that commit and nothing else.
func TestAgentAPI_ApplyRecoversAfterCrash(t *testing.T) {
	for name, tc := range map[string]struct {
		writes map[string]string
		code   int
	}{
		"same change":    {map[string]string{"a.tf": "# a\n"}, 200},
		"other content":  {map[string]string{"a.tf": "# tampered\n"}, 409},
		"an extra file":  {map[string]string{"a.tf": "# a\n", "b.tf": "# b\n"}, 409},
		"different file": {map[string]string{"b.tf": "# b\n"}, 409},
	} {
		t.Run(name, func(t *testing.T) {
			c, head := agentRepo(t)
			base := "/api/repos/tarun/infra/agent/proposals"
			var p proposalView
			c.call("tarun", "POST", base, map[string]any{"baseRef": "main", "generatedBy": "rules", "files": map[string]string{"a.tf": "# a\n"}}, &p)
			c.call("alice", "POST", base+"/"+p.ID+"/signoff", map[string]string{"decision": "approve"}, &p)
			sha, err := c.repos.Commit(context.Background(), gitserver.CommitRequest{Owner: "tarun", Name: "infra", Branch: codeagent.Branch(p.ID), Parent: head,
				Author: "tarun", Message: "left by a crash", Writes: tc.writes})
			if err != nil {
				t.Fatal(err)
			}
			code := c.call("tarun", "POST", base+"/"+p.ID+"/apply", map[string]string{}, &p)
			if code != tc.code || (code == 200 && p.AppliedCommit != sha) {
				t.Fatalf("%d %+v", code, p)
			}
		})
	}
}
