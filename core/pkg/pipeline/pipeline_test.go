package pipeline

import (
	"crypto/ed25519"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/awsapi"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/github"
)

func newEngine(t *testing.T, c Config) *Engine {
	t.Helper()
	_, priv, _ := ed25519.GenerateKey(nil)
	s := dsse.NewEd25519Signer(priv)
	c.DataDir = t.TempDir()
	c.Signer, c.Trust = s, dsse.NewKeyring(s.Verifier())
	if c.AWS == nil {
		c.AWS = &awsapi.Client{Endpoint: "http://localstack:4566", Creds: awsapi.Credentials{AccessKeyID: "test", SecretAccessKey: "test"}}
	}
	c.Backend = Backend{Bucket: "state", LockTable: "locks"}
	e, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func push(branch, sha string) github.PushEvent {
	var ev github.PushEvent
	ev.Ref, ev.After = "refs/heads/"+branch, sha
	ev.Repo.FullName, ev.Repo.CloneURL, ev.Repo.DefaultBranch = "o/app", "https://github.com/o/app.git", "main"
	ev.Pusher.Name = "tarun"
	return ev
}

var sha1 = strings.Repeat("a", 40)

func TestNew_RequiresKeysAWSAndBackend(t *testing.T) {
	if _, err := New(Config{DataDir: t.TempDir()}); err == nil {
		t.Fatal("accepted empty config")
	}
}

func TestSubmit_QueuesDefaultBranchAndDedupsDeliveries(t *testing.T) {
	e := newEngine(t, Config{})
	r, created, err := e.Submit("d-1", push("main", sha1))
	if err != nil || !created || r.Status != StatusQueued || r.Commit != sha1 || r.Pusher != "tarun" {
		t.Fatalf("%+v %v %v", r, created, err)
	}
	again, created, err := e.Submit("d-1", push("main", sha1))
	if err != nil || created || again.ID != r.ID {
		t.Fatalf("redelivery created a new run: %+v %v", again, created)
	}
	if n := len(e.queue); n != 1 {
		t.Fatalf("queued %d runs, want 1", n)
	}
}

func TestSubmit_IgnoresNonReleasePushes(t *testing.T) {
	e := newEngine(t, Config{})
	feature, _, _ := e.Submit("d-1", push("feature/x", sha1))
	del := push("main", strings.Repeat("0", 40))
	del.Deleted = true
	deleted, _, _ := e.Submit("d-2", del)
	tag := push("main", sha1)
	tag.Ref = "refs/tags/v1"
	tagged, _, _ := e.Submit("d-3", tag)
	for _, r := range []Run{feature, deleted, tagged} {
		if r.Status != StatusIgnored || r.Reason == "" {
			t.Errorf("%s: %+v", r.Branch, r)
		}
	}
	if len(e.queue) != 0 {
		t.Fatal("ignored pushes were queued")
	}
	if e.Metrics().Get("oprelease_runs_total", "status", "ignored") != 3 {
		t.Fatal("ignored runs not counted")
	}
}

func TestSubmit_ConfiguredReleaseBranches(t *testing.T) {
	e := newEngine(t, Config{Branches: []string{"release"}})
	if r, _, _ := e.Submit("a", push("main", sha1)); r.Status != StatusIgnored {
		t.Fatal("default branch released although not configured")
	}
	if r, _, _ := e.Submit("b", push("release", sha1)); r.Status != StatusQueued {
		t.Fatal("configured branch not released")
	}
}

func TestStore_PersistsAndResumesUnfinishedRuns(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenStore(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	r, _, _ := s.create(Run{DeliveryID: "d", Repo: "o/app", Status: StatusQueued})
	done, _, _ := s.create(Run{DeliveryID: "e", Repo: "o/app", Status: StatusQueued})
	_, _ = s.Update(done.ID, func(x *Run) { x.Status = StatusSucceeded })
	_ = s.SetKnownGood(KnownGood{Repo: "o/app", Commit: sha1})

	s2, err := OpenStore(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if got := s2.unfinished(); len(got) != 1 || got[0] != r.ID {
		t.Fatalf("unfinished %v", got)
	}
	if kg, ok := s2.KnownGood("o/app", ""); !ok || kg.Commit != sha1 {
		t.Fatal("known-good not persisted")
	}
	if _, created, _ := s2.create(Run{DeliveryID: "d"}); created {
		t.Fatal("delivery dedup lost across restart")
	}
	if l := s2.List(); len(l) != 2 || l[0].ID < l[1].ID {
		t.Fatalf("list not newest-first: %+v", l)
	}
}

func TestBackendConfig_LocalStackAndAWS(t *testing.T) {
	e := newEngine(t, Config{})
	p := filepath.Join(t.TempDir(), "b.hcl")
	if err := e.backendConfig(p, "o/app/demo"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	for _, want := range []string{`bucket = "state"`, `key = "o/app/demo.tfstate"`, `dynamodb_table = "locks"`,
		`s3 = "http://localstack:4566"`, "use_path_style = true", "skip_credentials_validation = true"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("missing %q in\n%s", want, b)
		}
	}
	aws := newEngine(t, Config{AWS: &awsapi.Client{}})
	_ = aws.backendConfig(p, "o/app/demo")
	b, _ = os.ReadFile(p)
	if strings.Contains(string(b), "endpoints") || strings.Contains(string(b), "skip_") {
		t.Fatalf("real-AWS backend config must not skip validation:\n%s", b)
	}
}

func TestEnv_PassesCredentialsAndEndpointNotInArgs(t *testing.T) {
	e := newEngine(t, Config{TerraformEnv: []string{"TF_CLI_CONFIG_FILE=/x"}})
	env := strings.Join(e.env(), "\n")
	for _, want := range []string{"AWS_ACCESS_KEY_ID=test", "TF_VAR_aws_endpoint=http://localstack:4566", "TF_CLI_CONFIG_FILE=/x", "TF_PLUGIN_CACHE_DIR="} {
		if !strings.Contains(env, want) {
			t.Errorf("env missing %q", want)
		}
	}
}

func TestKeptPlansCanBeScannedLater(t *testing.T) {
	e := newEngine(t, Config{})
	e.keepPlan("run-000007", "maya/leasing-infra/infra", []byte(`{"format_version":"1.2"}`))
	got, err := e.Plans("run-000007")
	if err != nil || string(got["maya/leasing-infra/infra"]) != `{"format_version":"1.2"}` {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := e.Plans("run-000008"); err == nil || !strings.Contains(err.Error(), "kept no Terraform plan") {
		t.Fatalf("err = %v", err)
	}
	if _, err := e.Plans("../../etc"); err == nil {
		t.Fatal("a path outside the plans folder was read")
	}
}
