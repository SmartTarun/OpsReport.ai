//go:build e2e

package e2e

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/awsapi"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/bundle"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/github"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/lease"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/monitor"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/pipeline"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/server"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/tfapply"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/webauth"
)

const (
	login         = "SmartTarun"
	webhookSecret = "e2e-webhook-secret"
	stateBucket   = "oprelease-e2e-tfstate"
	lockTable     = "oprelease-e2e-tflock"
)

// ---- fake GitHub: OAuth + /user + commit statuses -----------------------------

type fakeGitHub struct {
	*httptest.Server
	mu       sync.Mutex
	statuses map[string][]string // sha -> states in order
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	g := &fakeGitHub{statuses: map[string][]string{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /login/oauth/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		http.Redirect(w, r, q.Get("redirect_uri")+"?code=good&state="+url.QueryEscape(q.Get("state")), http.StatusFound)
	})
	mux.HandleFunc("POST /login/oauth/access_token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		if r.Form.Get("code") != "good" {
			io.WriteString(w, `{"error":"bad_verification_code"}`)
			return
		}
		io.WriteString(w, `{"access_token":"gho_user"}`)
	})
	mux.HandleFunc("GET /api/user", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"login":"`+login+`","id":46246264}`)
	})
	mux.HandleFunc("POST /api/repos/{owner}/{repo}/statuses/{sha}", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ghs_install" {
			w.WriteHeader(401)
			return
		}
		var body map[string]string
		_ = json.NewDecoder(r.Body).Decode(&body)
		g.mu.Lock()
		g.statuses[r.PathValue("sha")] = append(g.statuses[r.PathValue("sha")], body["state"])
		g.mu.Unlock()
		w.WriteHeader(201)
	})
	g.Server = httptest.NewServer(mux)
	t.Cleanup(g.Close)
	return g
}

func (g *fakeGitHub) states(sha string) []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.statuses[sha]...)
}

// ---- application repo (the "GitHub repository") --------------------------------

type appRepo struct {
	t    *testing.T
	dir  string
	name string // resource name prefix, unique per test run
}

func (a *appRepo) git(args ...string) string {
	a.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = a.dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Tarun", "GIT_AUTHOR_EMAIL=tarun@example.com",
		"GIT_COMMITTER_NAME=Tarun", "GIT_COMMITTER_EMAIL=tarun@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		a.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (a *appRepo) write(rel, content string) {
	a.t.Helper()
	content = strings.ReplaceAll(content, "oprelease-demo", a.name)
	if err := os.WriteFile(filepath.Join(a.dir, rel), []byte(content), 0o644); err != nil {
		a.t.Fatal(err)
	}
}

func (a *appRepo) read(rel string) string {
	b, err := os.ReadFile(filepath.Join(a.dir, rel))
	if err != nil {
		a.t.Fatal(err)
	}
	return string(b)
}

func (a *appRepo) commit(msg string) string {
	a.git("add", "-A")
	a.git("commit", "-qm", msg)
	return a.git("rev-parse", "HEAD")
}

func newAppRepo(t *testing.T, suffix string) *appRepo {
	src, err := filepath.Abs("../../examples/localstack-app")
	if err != nil {
		t.Fatal(err)
	}
	a := &appRepo{t: t, dir: t.TempDir(), name: "oprelease-e2e-" + suffix}
	err = filepath.Walk(src, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if info.IsDir() {
			if info.Name() == ".terraform" || info.Name() == ".oprelease" {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(a.dir, rel), 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		a.write(rel, string(b))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// Faster verification for the test; same contract.
	h := a.read("oprelease.health.json")
	a.write("oprelease.health.json", strings.Replace(h, `"window": "45s"`, `"window": "12s"`, 1))
	a.git("init", "-q", "-b", "main")
	return a
}

// ---- server under test -------------------------------------------------------

type harness struct {
	t      *testing.T
	srv    *httptest.Server
	user   *http.Client // signed-in browser
	gh     *fakeGitHub
	eng    *pipeline.Engine
	mon    *monitor.Monitor
	aws    *awsapi.Client
	trust  dsse.Keyring
	repo   *appRepo
	full   string // owner/repo
	nDeliv int
}

func newHarness(t *testing.T) *harness {
	endpoint := os.Getenv("OPRELEASE_E2E_LOCALSTACK")
	if endpoint == "" {
		t.Fatal("OPRELEASE_E2E_LOCALSTACK is not set; start LocalStack with `make localstack-up` and run `make e2e`")
	}
	for _, bin := range []string{"terraform", "opa", "git"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Fatalf("%s is required on PATH: %v", bin, err)
		}
	}
	rb := make([]byte, 3)
	_, _ = rand.Read(rb)
	suffix := hex.EncodeToString(rb)

	_, priv, _ := ed25519.GenerateKey(nil)
	signer := dsse.NewEd25519Signer(priv)
	aws := &awsapi.Client{Endpoint: endpoint, Creds: awsapi.Credentials{AccessKeyID: "test", SecretAccessKey: "test"}}
	gh := newFakeGitHub(t)
	metrics := monitor.NewRegistry()
	mon := &monitor.Monitor{Interval: 500 * time.Millisecond, Timeout: 5 * time.Second, Metrics: metrics}
	mon.SetProbes([]monitor.Probe{monitor.LocalStackHealth{ProbeName: "aws-services", Endpoint: endpoint, Services: []string{"s3", "sqs", "dynamodb"}}})

	var tfEnv []string
	if v := os.Getenv("TF_CLI_CONFIG_FILE"); v != "" {
		tfEnv = append(tfEnv, "TF_CLI_CONFIG_FILE="+v)
	}
	eng, err := pipeline.New(pipeline.Config{
		DataDir: t.TempDir(), Signer: signer, Trust: dsse.NewKeyring(signer.Verifier()), AWS: aws,
		Backend:      pipeline.Backend{Bucket: stateBucket, LockTable: lockTable},
		TerraformEnv: tfEnv,
		Tokens:       github.StaticToken("ghs_install"),
		Statuses:     &github.Statuses{APIURL: gh.URL + "/api", Tokens: github.StaticToken("ghs_install")},
		Metrics:      metrics, Monitor: mon,
		LeaseTTL: 6 * time.Second, TakeoverGrace: time.Second, BusyWait: 30 * time.Second,
		Log: testLog{t},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := eng.EnsureBackend(ctx); err != nil {
		t.Fatalf("bootstrap backend in LocalStack: %v", err)
	}
	go eng.Start(ctx)
	go mon.Run(ctx)

	auth := &webauth.Authenticator{
		OAuth:         github.OAuth{ClientID: "Iv1.e2e", ClientSecret: "s", BaseURL: gh.URL, APIURL: gh.URL + "/api"},
		AllowedLogins: []string{login}, SessionKey: []byte(strings.Repeat("e2e-session-key-", 3)),
	}
	srv := httptest.NewServer(server.Handler(server.Options{Auth: auth, WebhookSecret: []byte(webhookSecret), Engine: eng, Monitor: mon}))
	t.Cleanup(srv.Close)
	auth.RedirectURL = srv.URL + "/auth/callback"

	jar, _ := cookiejar.New(nil)
	return &harness{t: t, srv: srv, user: &http.Client{Jar: jar, Timeout: 30 * time.Second}, gh: gh, eng: eng, mon: mon,
		aws: aws, trust: dsse.NewKeyring(signer.Verifier()), repo: newAppRepo(t, suffix), full: "e2e/app-" + suffix}
}

type testLog struct{ t *testing.T }

func (l testLog) Write(p []byte) (int, error) {
	l.t.Log(strings.TrimRight(string(p), "\n"))
	return len(p), nil
}

func (h *harness) getJSON(path string, out any) int {
	h.t.Helper()
	resp, err := h.user.Get(h.srv.URL + path)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil {
		_ = json.NewDecoder(resp.Body).Decode(out)
	}
	return resp.StatusCode
}

// push sends a signed GitHub push webhook for sha and returns the response.
func (h *harness) push(sha, delivery string) (int, map[string]any) {
	h.t.Helper()
	body, _ := json.Marshal(map[string]any{
		"ref": "refs/heads/main", "after": sha,
		"repository": map[string]any{"full_name": h.full, "clone_url": "file://" + h.repo.dir, "default_branch": "main"},
		"pusher":     map[string]any{"name": login},
	})
	req, _ := http.NewRequest(http.MethodPost, h.srv.URL+"/webhooks/github", strings.NewReader(string(body)))
	req.Header.Set("X-GitHub-Event", "push")
	req.Header.Set("X-GitHub-Delivery", delivery)
	req.Header.Set("X-Hub-Signature-256", github.Sign([]byte(webhookSecret), body))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

// release pushes sha and waits for the run to finish (polling the API as the
// signed-in user, like the canvas does).
func (h *harness) release(sha string) pipeline.Run {
	h.t.Helper()
	h.nDeliv++
	code, out := h.push(sha, fmt.Sprintf("delivery-%d", h.nDeliv))
	if code != http.StatusAccepted {
		h.t.Fatalf("webhook: %d %v", code, out)
	}
	id, _ := out["runId"].(string)
	deadline := time.Now().Add(5 * time.Minute)
	for {
		var r pipeline.Run
		if c := h.getJSON("/api/runs/"+id, &r); c != 200 {
			h.t.Fatalf("GET run: %d", c)
		}
		if r.Status.Terminal() {
			h.t.Logf("run %s (%s): %s %s", id, sha[:12], r.Status, r.Reason)
			return r
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("run %s did not finish: %+v", id, r)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func (h *harness) mustExist(what string, err error) {
	h.t.Helper()
	if err != nil {
		h.t.Fatalf("%s: %v", what, err)
	}
}

func (h *harness) metric(name string, labels ...string) float64 {
	return h.eng.Metrics().Get(name, labels...)
}

// ---- the flow --------------------------------------------------------------------

func TestCommitToInfraFlow(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	name := h.repo.name
	ws := h.full + "/demo"

	t.Run("1 login with GitHub", func(t *testing.T) {
		if c := h.getJSON("/api/runs", nil); c != http.StatusUnauthorized {
			t.Fatalf("API open before login: %d", c)
		}
		resp, err := h.user.Get(h.srv.URL + "/auth/login")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		var me map[string]any
		if c := h.getJSON("/api/me", &me); c != 200 || me["login"] != login {
			t.Fatalf("after login: %d %v", c, me)
		}
	})

	t.Run("2 webhook rejects unsigned pushes", func(t *testing.T) {
		req, _ := http.NewRequest(http.MethodPost, h.srv.URL+"/webhooks/github", strings.NewReader(`{}`))
		req.Header.Set("X-GitHub-Event", "push")
		req.Header.Set("X-Hub-Signature-256", "sha256=deadbeef")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("forged webhook: %d", resp.StatusCode)
		}
	})

	v1 := h.repo.commit("v1: assets bucket, orders queue and table")
	resourcesV1 := h.repo.read("infra/resources.tf")

	t.Run("3 commit provisions infrastructure", func(t *testing.T) {
		r := h.release(v1)
		if r.Status != pipeline.StatusSucceeded {
			t.Fatalf("v1: %s %s\n%+v", r.Status, r.Reason, r.Steps)
		}
		for _, p := range r.Policies {
			if p.Decision != "allow" {
				t.Errorf("policy %s: %s %v", p.ID, p.Decision, p.Violations)
			}
		}
		if r.Preflight == nil || !r.Preflight.Ready {
			t.Fatalf("preflight: %+v", r.Preflight)
		}
		if len(r.Applies) != 1 || r.Applies[0].Status != "applied" || r.Applies[0].Workspace != ws {
			t.Fatalf("applies: %+v", r.Applies)
		}
		if r.Verification == nil || !r.Verification.Healthy {
			t.Fatalf("verification: %+v", r.Verification)
		}
		// The sealed bundle on disk verifies offline against the trusted key.
		var sb bundle.SealedBundle
		raw, err := os.ReadFile(h.eng.BundlePath(r.BundleDigest))
		h.mustExist("bundle file", err)
		h.mustExist("decode bundle", json.Unmarshal(raw, &sb))
		if _, err := bundle.Verify(sb, bundle.VerifyOptions{PolicyKeys: h.trust, Threshold: 1}); err != nil {
			t.Fatalf("bundle does not verify: %v", err)
		}
		if sb.Manifest.Metadata.CommitSHA != v1 {
			t.Fatalf("bundle pinned %s, want %s", sb.Manifest.Metadata.CommitSHA, v1)
		}
		// Infrastructure exists in LocalStack.
		h.mustExist("bucket", h.aws.HeadBucket(ctx, name+"-assets"))
		h.mustExist("healthz object", h.aws.HeadObject(ctx, name+"-assets", "healthz.json"))
		_, err = h.aws.GetQueueURL(ctx, name+"-orders")
		h.mustExist("queue", err)
		st, err := h.aws.TableStatus(ctx, name+"-orders")
		if err != nil || st != "ACTIVE" {
			t.Fatalf("table: %s %v", st, err)
		}
		if got := h.gh.states(v1); strings.Join(got, ",") != "pending,success" {
			t.Fatalf("commit statuses for v1: %v", got)
		}
		var kg map[string]any
		h.getJSON("/api/health", &kg)
		if !strings.Contains(fmt.Sprint(kg["knownGood"]), v1) {
			t.Fatalf("known-good not v1: %v", kg)
		}
	})

	t.Run("4 webhook redelivery is idempotent", func(t *testing.T) {
		code, out := h.push(v1, "delivery-1")
		if code != http.StatusOK || out["duplicate"] != true {
			t.Fatalf("redelivery: %d %v", code, out)
		}
	})

	t.Run("5 monitoring watches the released services", func(t *testing.T) {
		waitFor(t, 15*time.Second, "monitor healthy on v1 probes", func() bool {
			return h.mon.Healthy() && len(h.mon.Last()) == 5
		})
		var b strings.Builder
		_ = h.eng.Metrics().WritePrometheus(&b)
		for _, want := range []string{
			`oprelease_probe_up{probe="aws-services",type="localstack"} 1`,
			`oprelease_probe_up{probe="healthz-object",type="s3_object"} 1`,
			`oprelease_probe_up{probe="orders-queue",type="sqs_queue"} 1`,
			`oprelease_probe_up{probe="orders-table",type="dynamodb_table"} 1`,
			`oprelease_release_healthy 1`,
			`oprelease_runs_total{status="succeeded"} 1`,
		} {
			if !strings.Contains(b.String(), want) {
				t.Errorf("metrics missing %q", want)
			}
		}
	})

	t.Run("6 policy violation blocks the release", func(t *testing.T) {
		h.repo.write("infra/public.tf", `resource "aws_s3_bucket_acl" "public" {
  bucket = aws_s3_bucket.assets.id
  acl    = "public-read"
}
`)
		bad := h.repo.commit("make assets public")
		serialBefore := stateSerial(t, h, ws)
		r := h.release(bad)
		if r.Status != pipeline.StatusBlocked || !strings.Contains(r.Reason, "security.baseline") {
			t.Fatalf("public bucket: %s %s", r.Status, r.Reason)
		}
		if len(r.Applies) != 0 || stateSerial(t, h, ws) != serialBefore {
			t.Fatal("blocked release touched the state")
		}
		if got := h.gh.states(bad); got[len(got)-1] != "failure" {
			t.Fatalf("statuses %v", got)
		}
		h.repo.git("rm", "-q", "infra/public.tf")
	})

	var v2 string
	t.Run("7 unhealthy release rolls back to known-good", func(t *testing.T) {
		// The release drops the object the health contract requires.
		h.repo.write("infra/resources.tf", strings.Replace(resourcesV1,
			"resource \"aws_s3_object\" \"healthz\" {", "resource \"aws_s3_object\" \"readme\" {", 1))
		h.repo.write("infra/resources.tf", strings.Replace(h.repo.read("infra/resources.tf"),
			`key          = "healthz.json"`, `key          = "README.json"`, 1))
		v2 = h.repo.commit("rename healthz object (breaks health contract)")
		r := h.release(v2)
		if r.Status != pipeline.StatusRolledBack {
			t.Fatalf("v2: %s %s\n%+v", r.Status, r.Reason, r.Steps)
		}
		if r.Verification == nil || r.Verification.Healthy || !strings.Contains(r.Verification.Reason, "healthz-object") {
			t.Fatalf("verification: %+v", r.Verification)
		}
		rb := r.Rollback
		if rb == nil || rb.ToCommit != v1 || rb.Trigger != "verification_failed" || rb.Verification == nil || !rb.Verification.Healthy {
			t.Fatalf("rollback: %+v", rb)
		}
		h.mustExist("healthz restored", h.aws.HeadObject(ctx, name+"-assets", "healthz.json"))
		if err := h.aws.HeadObject(ctx, name+"-assets", "README.json"); !awsapi.IsNotFound(err) {
			t.Fatalf("v2 object should be gone after rollback, got %v", err)
		}
		var health map[string]any
		h.getJSON("/api/health", &health)
		if !strings.Contains(fmt.Sprint(health["knownGood"]), v1) {
			t.Fatal("known-good moved off v1")
		}
		if h.metric("oprelease_rollbacks_total", "repo", h.full, "trigger", "verification_failed") != 1 {
			t.Fatal("rollback not counted")
		}
		if got := h.gh.states(v2); got[len(got)-1] != "failure" {
			t.Fatalf("statuses %v", got)
		}
	})

	t.Run("8 crashed runner: stale lease and Terraform lock are recovered", func(t *testing.T) {
		h.repo.write("infra/resources.tf", strings.Replace(resourcesV1,
			"message_retention_seconds = 345600", "message_retention_seconds = 86400", 1))
		v3 := h.repo.commit("v3: shorter retention")

		// A runner took the lease and the Terraform lock, then died.
		m := lease.NewManager(h.eng.Leases())
		if _, err := m.Acquire(ctx, tfapply.LeaseKey(ws), "dead-runner/1", time.Second); err != nil {
			t.Fatal(err)
		}
		lockID := "e2e-stale-" + hex.EncodeToString([]byte{1, 2, 3, 4})
		path := stateBucket + "/" + ws + ".tfstate"
		info, _ := json.Marshal(map[string]string{"ID": lockID, "Operation": "OperationTypeApply", "Info": "",
			"Who": "dead-runner@ci", "Version": "1.9.8", "Created": time.Now().UTC().Format(time.RFC3339Nano), "Path": path})
		h.mustExist("plant terraform lock", h.aws.DynamoDB(ctx, "PutItem", map[string]any{"TableName": lockTable,
			"Item": map[string]any{"LockID": map[string]string{"S": path}, "Info": map[string]string{"S": string(info)}}}, nil))
		time.Sleep(1500 * time.Millisecond) // lease expires; the runner is gone

		r := h.release(v3)
		if r.Status != pipeline.StatusSucceeded {
			t.Fatalf("v3: %s %s\n%+v", r.Status, r.Reason, r.Steps)
		}
		if len(r.Applies) != 1 || strings.Join(r.Applies[0].Recovered, ",") != lockID {
			t.Fatalf("stale lock not recovered: %+v", r.Applies)
		}
		var item map[string]any
		h.mustExist("read lock table", h.aws.DynamoDB(ctx, "GetItem", map[string]any{"TableName": lockTable,
			"Key": map[string]any{"LockID": map[string]string{"S": path}}}, &item))
		if _, held := item["Item"]; held {
			t.Fatalf("terraform lock still present: %v", item)
		}
		l, ok, err := h.eng.Leases().Get(ctx, tfapply.LeaseKey(ws))
		if err != nil || (ok && l.Holder != "") {
			t.Fatalf("lease not released after run: %+v %v", l, err)
		}
	})

	t.Run("9 failed apply rolls back under the same lease", func(t *testing.T) {
		known, _ := h.eng.Store().KnownGood(h.full, "")
		// A migration step that fails during apply (plan is clean).
		h.repo.write("infra/migrate.tf", `resource "terraform_data" "migrate" {
  input = "schema-v2"
  provisioner "local-exec" {
    command = "echo migration failed >&2; exit 1"
  }
}
`)
		bad := h.repo.commit("v4: failing migration")
		r := h.release(bad)
		if r.Status != pipeline.StatusRolledBack {
			t.Fatalf("v4: %s %s\n%+v", r.Status, r.Reason, r.Steps)
		}
		if len(r.Applies) != 1 || r.Applies[0].Status != "rolled-back" {
			t.Fatalf("applies: %+v", r.Applies)
		}
		if rb := r.Rollback; rb == nil || rb.Trigger != "apply_failed" || rb.ToCommit != known.Commit || rb.Verification == nil || !rb.Verification.Healthy {
			t.Fatalf("rollback: %+v", r.Rollback)
		}
		// Known-good state again: the tainted migration resource is gone.
		raw, err := h.aws.GetObject(ctx, stateBucket, ws+".tfstate")
		h.mustExist("state", err)
		if strings.Contains(string(raw), "terraform_data") {
			t.Fatal("failed release's resources left in state after rollback")
		}
		l, ok, err := h.eng.Leases().Get(ctx, tfapply.LeaseKey(ws))
		if err != nil || (ok && l.Holder != "") {
			t.Fatalf("lease not released: %+v %v", l, err)
		}
		if h.metric("oprelease_rollbacks_total", "repo", h.full, "trigger", "apply_failed") != 1 {
			t.Fatal("rollback not counted")
		}
		h.repo.git("rm", "-q", "infra/migrate.tf")
	})

	t.Run("10 monitoring detects an out-of-band outage", func(t *testing.T) {
		qurl, err := h.aws.GetQueueURL(ctx, name+"-orders")
		h.mustExist("queue", err)
		_, err = h.aws.SQS(ctx, "DeleteQueue", url.Values{"QueueUrl": {qurl}})
		h.mustExist("delete queue", err)
		waitFor(t, 20*time.Second, "monitor reports the queue down", func() bool {
			return !h.mon.Healthy() && h.metric("oprelease_probe_up", "probe", "orders-queue", "type", "sqs_queue") == 0 &&
				h.metric("oprelease_release_healthy") == 0
		})
		var health struct {
			Healthy bool             `json:"healthy"`
			Probes  []monitor.Result `json:"probes"`
		}
		h.getJSON("/api/health", &health)
		if health.Healthy {
			t.Fatal("API reports healthy during outage")
		}
	})
}

func stateSerial(t *testing.T, h *harness, ws string) int64 {
	t.Helper()
	raw, err := h.aws.GetObject(context.Background(), stateBucket, ws+".tfstate")
	if err != nil {
		t.Fatal(err)
	}
	var st struct {
		Serial int64 `json:"serial"`
	}
	_ = json.Unmarshal(raw, &st)
	return st.Serial
}

func waitFor(t *testing.T, d time.Duration, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting: %s", what)
		}
		time.Sleep(250 * time.Millisecond)
	}
}
