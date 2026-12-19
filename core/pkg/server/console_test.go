package server

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/assistant"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/awsapi"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/codeagent"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/connectors"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/engagements"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/github"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/gitserver"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/graph"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/graphsync"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/lifecycle"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/llm"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/modules"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/pipeline"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/secretbox"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/webauth"
)

type console struct {
	t     *testing.T
	srv   *httptest.Server
	auth  *webauth.Authenticator
	lc    *lifecycle.Service
	eng   *pipeline.Engine
	repos *gitserver.Server
	graph *graphsync.Syncer
	es    *engagements.Service
	ai    *llm.Store
	model *fakeModel
}

func setupConsole(t *testing.T) *console { t.Helper(); return setupConsoleWith(t, nil) }

// setupConsoleWith is setupConsole with a hook to adjust the Options.
func setupConsoleWith(t *testing.T, adjust func(*Options)) *console {
	t.Helper()
	_, priv, _ := ed25519.GenerateKey(nil)
	s := dsse.NewEd25519Signer(priv)
	keys := dsse.NewKeyring(s.Verifier())
	dir := t.TempDir()
	lc, err := lifecycle.Open(filepath.Join(dir, "lifecycle"), lifecycle.Example(), s, keys)
	if err != nil {
		t.Fatal(err)
	}
	eng, err := pipeline.New(pipeline.Config{DataDir: dir, Signer: s, Trust: keys, Lifecycle: lc,
		AWS: &awsapi.Client{Endpoint: "http://127.0.0.1:1"}, Backend: pipeline.Backend{Bucket: "b", LockTable: "l"}})
	if err != nil {
		t.Fatal(err)
	}
	tk, _ := gitserver.OpenTokens(filepath.Join(dir, "tokens.json"))
	repos := &gitserver.Server{Root: filepath.Join(dir, "repos")}
	repos.OnPush = PushToPipeline(eng, repos)
	a := &webauth.Authenticator{AllowedLogins: []string{"tarun", "alice", "bob"}, SessionKey: []byte(strings.Repeat("k", 32))}
	g, err := graph.Open(filepath.Join(dir, "graph.db"), graph.ReleaseSchema())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { g.Close() })
	es, err := engagements.Open(filepath.Join(dir, "engagements"), s, keys)
	if err != nil {
		t.Fatal(err)
	}
	gs := &graphsync.Syncer{G: g, Src: graphsync.Sources{Lifecycle: lc, Runs: eng.Store(), Repos: repos, Keys: keys, Engagements: es}}
	cat := &modules.Catalog{Repo: filepath.Join(dir, "repos", "platform", "modules.git")}
	as := &assistant.Assistant{Eng: es, Facts: assistant.FactSource{Lifecycle: lc, Runs: eng.Store()}, Modules: cat.List}
	box, _ := secretbox.New(make([]byte, secretbox.KeySize))
	conns, err := connectors.Open(filepath.Join(dir, "connections"), box, stubDB{})
	if err != nil {
		t.Fatal(err)
	}
	ai, err := llm.OpenStore(filepath.Join(dir, "ai"), nil)
	if err != nil {
		t.Fatal(err)
	}
	props, err := codeagent.OpenStore(filepath.Join(dir, "agent"), s, keys)
	if err != nil {
		t.Fatal(err)
	}
	model := &fakeModel{} // down until a test gives it replies
	agent := &codeagent.Engine{LLM: &llm.Switch{Store: ai, Default: model}}
	opts := Options{Auth: a, WebhookSecret: secret, Engine: eng, Lifecycle: lc, Repos: repos, Tokens: tk, Graph: g, GraphSync: gs,
		Modules: cat, ModulesRepo: "platform/modules", Engagements: es, Assistant: as,
		AISettings: ai, AIDefault: &llm.Config{Kind: llm.KindOllama, Model: "server-model"}, Agent: agent, Proposals: props, Connections: conns}
	if adjust != nil {
		adjust(&opts)
	}
	srv := httptest.NewServer(Handler(opts))
	t.Cleanup(srv.Close)
	repos.BaseURL = srv.URL
	return &console{t: t, srv: srv, auth: a, lc: lc, eng: eng, repos: repos, graph: gs, es: es, ai: ai, model: model}
}

// call does an authenticated API request as user and decodes the reply.
func (c *console) call(user, method, path string, body any, out any) int {
	c.t.Helper()
	var rd *bytes.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rd = bytes.NewReader(raw)
	} else {
		rd = bytes.NewReader(nil)
	}
	req, _ := http.NewRequest(method, c.srv.URL+path, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if method != http.MethodGet {
		req.Header.Set("X-Requested-With", "oprelease")
	}
	v, _ := c.auth.Issue(webauth.Identity{Login: user})
	req.AddCookie(&http.Cookie{Name: webauth.SessionCookie, Value: v})
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	if out != nil {
		_ = json.NewDecoder(res.Body).Decode(out)
	}
	return res.StatusCode
}

var mainPush = []byte(`{"ref":"refs/heads/main","after":"` + strings.Repeat("b", 40) +
	`","repository":{"full_name":"o/app","clone_url":"https://x/o/app.git","default_branch":"main"},"pusher":{"name":"tarun"}}`)

func TestConsole_PromotionWithSignedApprovals(t *testing.T) {
	c := setupConsole(t)
	code, out := post(t, c.srv.URL, "push", "d1", mainPush, github.Sign(secret, mainPush))
	if code != 202 || out["status"] != "queued" {
		t.Fatalf("push %d %v", code, out)
	}
	rels := c.lc.Releases()
	if len(rels) != 1 {
		t.Fatalf("%+v", rels)
	}
	rel := rels[0]
	// The engine would run dev here; simulate a verified success.
	dev := c.lc.Deployments(nil)[0]
	c.lc.Start(dev.ID, "run-dev")
	c.lc.Finish(dev.ID, lifecycle.Outcome{Succeeded: true, ConfigRootHashes: map[string]string{"net": "sha256:1"}})

	// qa was auto-requested and waits for one approval; tarun pushed it.
	var inbox []lifecycle.InboxItem
	c.call("tarun", "GET", "/api/approvals", nil, &inbox)
	if len(inbox) != 1 || inbox[0].CanDecide {
		t.Fatalf("%+v", inbox)
	}
	qa := inbox[0].Deployment
	var e map[string]string
	if code := c.call("tarun", "POST", "/api/deployments/"+qa.ID+"/decision", map[string]string{"decision": "approve"}, &e); code != 403 {
		t.Fatalf("self-approval: %d %v", code, e)
	}
	var d lifecycle.Deployment
	if code := c.call("alice", "POST", "/api/deployments/"+qa.ID+"/decision", map[string]string{"decision": "approve", "comment": "ok"}, &d); code != 200 || d.Status != lifecycle.Queued {
		t.Fatalf("%d %+v", code, d)
	}
	// Approval started a run for qa.
	var found bool
	for _, r := range c.eng.Store().List() {
		found = found || (r.DeploymentID == qa.ID && r.Environment == "qa")
	}
	if !found {
		t.Fatal("approved deployment has no run")
	}
	var v struct {
		Valid  bool `json:"valid"`
		Result struct{ Approvers []string }
	}
	c.call("bob", "GET", "/api/deployments/"+qa.ID+"/approvals", nil, &v)
	if !v.Valid || len(v.Result.Approvers) != 1 || v.Result.Approvers[0] != "alice" {
		t.Fatalf("%+v", v)
	}
	// prod is out of order until qa succeeds.
	if code := c.call("bob", "POST", "/api/releases/"+rel.ID+"/promote", map[string]string{"environment": "prod"}, &e); code != 409 {
		t.Fatalf("out-of-order promotion: %d %v", code, e)
	}
	var audit struct{ Releases auditTrail }
	c.call("bob", "GET", "/api/audit", nil, &audit)
	if !audit.Releases.Verified || len(audit.Releases.Entries) < 4 {
		t.Fatalf("%+v", audit)
	}
}

func TestConsole_CSRFAndSessionGuards(t *testing.T) {
	c := setupConsole(t)
	v, _ := c.auth.Issue(webauth.Identity{Login: "alice"})
	try := func(ct, xrw string) int {
		req, _ := http.NewRequest("POST", c.srv.URL+"/api/repos", strings.NewReader(`{"Name":"x"}`))
		if ct != "" {
			req.Header.Set("Content-Type", ct)
		}
		if xrw != "" {
			req.Header.Set("X-Requested-With", xrw)
		}
		req.AddCookie(&http.Cookie{Name: webauth.SessionCookie, Value: v})
		res, _ := http.DefaultClient.Do(req)
		res.Body.Close()
		return res.StatusCode
	}
	if code := try("application/x-www-form-urlencoded", "oprelease"); code != 415 {
		t.Fatalf("form post: %d", code)
	}
	if code := try("application/json", ""); code != 403 {
		t.Fatalf("missing header: %d", code)
	}
	if code := try("application/json", "oprelease"); code != 201 {
		t.Fatalf("valid: %d", code)
	}
	for _, p := range []string{"/api/approvals", "/api/releases", "/api/repos", "/api/tokens", "/api/audit"} {
		res, _ := http.Get(c.srv.URL + p)
		res.Body.Close()
		if res.StatusCode != 401 {
			t.Errorf("%s without session: %d", p, res.StatusCode)
		}
	}
}

func TestConsole_HostedRepoPushStartsRelease(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	c := setupConsole(t)
	var repo gitserver.Repo
	if code := c.call("tarun", "POST", "/api/repos", map[string]string{"Name": "infra"}, &repo); code != 201 || repo.FullName != "tarun/infra" {
		t.Fatalf("%d %+v", code, repo)
	}
	var e map[string]string
	if code := c.call("alice", "POST", "/api/repos", map[string]string{"Owner": "tarun", "Name": "evil"}, &e); code != 403 {
		t.Fatalf("created a repo in another user's namespace: %d", code)
	}
	var tok struct{ Token string }
	c.call("tarun", "POST", "/api/tokens", map[string]string{"Label": "laptop"}, &tok)
	if !strings.HasPrefix(tok.Token, "opr_") {
		t.Fatalf("%+v", tok)
	}

	w := t.TempDir()
	git := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = w
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@x", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@x", "HOME="+w, "GIT_TERMINAL_PROMPT=0")
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v %s", args, err, b)
		}
		return strings.TrimSpace(string(b))
	}
	git("init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(w, "main.tf"), []byte("# infra\n"), 0o644)
	os.WriteFile(filepath.Join(w, ".oprelease.yml"), []byte("version: 1\n"), 0o644) // a pipeline file: there is something to release
	git("add", ".")
	git("commit", "-qm", "init")
	sha := git("rev-parse", "HEAD")
	u, _ := url.Parse(repo.CloneURL)
	u.User = url.UserPassword("tarun", tok.Token)
	git("push", "-q", u.String(), "main")

	rels := c.lc.Releases()
	if len(rels) != 1 || rels[0].Repo != "hosted:tarun/infra" || rels[0].Commit != sha || rels[0].Source != "hosted" || rels[0].Pusher != "tarun" {
		t.Fatalf("hosted push did not create a release: %+v", rels)
	}
	runs := c.eng.Store().List()
	if len(runs) != 1 || runs[0].Source != pipeline.SourceHosted || runs[0].Environment != "dev" || !strings.HasSuffix(runs[0].CloneURL, "infra.git") {
		t.Fatalf("%+v", runs)
	}
	var detail struct {
		Commits []gitserver.Commit
	}
	c.call("alice", "GET", "/api/repos/tarun/infra", nil, &detail)
	if len(detail.Commits) != 1 || detail.Commits[0].SHA != sha {
		t.Fatalf("%+v", detail)
	}
	var blob map[string]any
	c.call("alice", "GET", "/api/repos/tarun/infra/blob?ref=main&path=main.tf", nil, &blob)
	if blob["content"] != "# infra\n" {
		t.Fatalf("%+v", blob)
	}
}

func TestConsole_UIServed(t *testing.T) {
	c := setupConsole(t)
	for p, want := range map[string]string{"/console/": "Ops-release.ai console", "/console/app.js": "textContent", "/console/code.js": "/branches`, { method: \"POST\"", "/console/explorer.js": "viewExplorer", "/console/pipelines.js": "pipelinesView", "/console/fde.js": "viewEngagement", "/console/dashboard.js": "viewDashboard", "/console/chat.js": "mountChat", "/console/databases.js": "viewDatabases", "/console/datadash.js": "viewDataDash", "/console/agent.js": "codeAgent", "/console/agent.css": ".agentside",
		"/console/vendor/monaco/monaco.js": "MonacoEnvironment", "/console/vendor/monaco/editor.worker.js": "", "/console/vendor/monaco/monaco.css": ".monaco-editor"} {
		res, err := http.Get(c.srv.URL + p)
		if err != nil || res.StatusCode != 200 {
			t.Fatalf("%s: %v %d", p, err, res.StatusCode)
		}
		var b bytes.Buffer
		b.ReadFrom(res.Body)
		res.Body.Close()
		if !strings.Contains(b.String(), want) {
			t.Errorf("%s missing %q", p, want)
		}
	}
}

func TestConsole_WebEditorCommitStartsRelease(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	c := setupConsole(t)
	c.call("tarun", "POST", "/api/repos", map[string]string{"Name": "infra"}, nil)
	var res map[string]string
	if code := c.call("tarun", "POST", "/api/repos/tarun/infra/commits", map[string]any{"branch": "main", "message": "Add main.tf",
		"writes": map[string]string{"main.tf": "# hi\n", ".oprelease.yml": "version: 1\n"}}, &res); code != 201 || len(res["sha"]) != 40 {
		t.Fatalf("%d %v", code, res)
	}
	first := res["sha"]
	if code := c.call("alice", "POST", "/api/repos/tarun/infra/commits", map[string]any{"branch": "main", "parent": first, "message": "edit",
		"writes": map[string]string{"main.tf": "# v2\n"}}, &res); code != 201 {
		t.Fatalf("%d %v", code, res)
	}
	// A stale editor (still on the first commit) gets 409, not a lost update.
	if code := c.call("bob", "POST", "/api/repos/tarun/infra/commits", map[string]any{"branch": "main", "parent": first, "message": "stale",
		"writes": map[string]string{"main.tf": "# v3\n"}}, &res); code != 409 {
		t.Fatalf("stale commit: %d %v", code, res)
	}
	rels := c.lc.Releases()
	if len(rels) != 2 || rels[0].Pusher != "alice" || rels[0].Source != "hosted" {
		t.Fatalf("web commits did not start releases: %+v", rels)
	}
	var detail gitserver.CommitDetail
	c.call("bob", "GET", "/api/repos/tarun/infra/commits/"+rels[0].Commit, nil, &detail)
	if detail.Parent != first || len(detail.Files) != 1 || detail.Files[0].Status != "modified" {
		t.Fatalf("%+v", detail)
	}
	var pushes []gitserver.PushRecord
	c.call("bob", "GET", "/api/repos/tarun/infra/pushes", nil, &pushes)
	if len(pushes) != 2 || pushes[0].Via != "web editor" {
		t.Fatalf("%+v", pushes)
	}
}

func TestConsole_CreateBranch(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	c := setupConsole(t)
	c.call("tarun", "POST", "/api/repos", map[string]string{"Name": "infra"}, nil)
	var res map[string]any
	// An empty repository explains what to do first.
	if code := c.call("tarun", "POST", "/api/repos/tarun/infra/branches", map[string]string{"name": "dev", "from": "main"}, &res); code != 409 ||
		!strings.Contains(res["error"].(string), "first file") {
		t.Fatalf("empty repo: %d %v", code, res)
	}
	var cm map[string]string
	c.call("tarun", "POST", "/api/repos/tarun/infra/commits", map[string]any{"branch": "main", "message": "Add README", "writes": map[string]string{"README.md": "# hi\n"}}, &cm)
	if code := c.call("alice", "POST", "/api/repos/tarun/infra/branches", map[string]string{"name": "feature/vpc", "from": "main"}, &res); code != 201 ||
		res["name"] != "feature/vpc" || res["commit"] != cm["sha"] {
		t.Fatalf("%d %v", code, res)
	}
	if code := c.call("alice", "POST", "/api/repos/tarun/infra/branches", map[string]string{"name": "feature/vpc", "from": "main"}, &res); code != 409 {
		t.Fatalf("duplicate: %d %v", code, res)
	}
	if code := c.call("alice", "POST", "/api/repos/tarun/infra/branches", map[string]string{"name": "bad name", "from": "main"}, &res); code != 400 {
		t.Fatalf("bad name: %d %v", code, res)
	}
	var info struct{ Branches []gitserver.Branch }
	c.call("bob", "GET", "/api/repos/tarun/infra", nil, &info)
	if len(info.Branches) != 2 {
		t.Fatalf("%+v", info)
	}
}
