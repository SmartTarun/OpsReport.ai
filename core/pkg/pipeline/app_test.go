package pipeline

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/approval"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/lifecycle"
)

// appYAML builds dist/app.txt from VERSION, tests that it is not empty, and
// deploys it by copying the package into $TARGET/<environment>/. A VERSION
// containing "baddeploy" makes the deploy fail.
const appYAML = `version: 1
kind: app
name: orders-api
variables:
  TARGET: %TARGET%
build:
  - name: unit tests
    run: test -s VERSION
  - name: build
    run: mkdir -p dist && cp VERSION dist/app.txt && echo built >> build.log
package:
  paths: [dist]
deploy:
  run: sh deploy.sh
  timeout: 1m
monitoring:
  window: 3s
  interval: 50ms
  consecutive: 2
  probes:
    - name: health
      type: http
      url: %URL%
`

const deploySh = `set -e
grep -q baddeploy "$OPRELEASE_PACKAGE_DIR/dist/app.txt" && { echo "deploy refused" >&2; exit 3; }
mkdir -p "$TARGET/$OPRELEASE_ENVIRONMENT"
cp "$OPRELEASE_PACKAGE_DIR/dist/app.txt" "$TARGET/$OPRELEASE_ENVIRONMENT/app.txt"
echo "$OPRELEASE_COMMIT $OPRELEASE_PACKAGE_DIGEST" > "$TARGET/$OPRELEASE_ENVIRONMENT/release"
if [ "$OPRELEASE_ROLLBACK" = true ]; then echo rollback > "$TARGET/$OPRELEASE_ENVIRONMENT/rollback"; fi
`

type appFixture struct {
	t       *testing.T
	e       *Engine
	repo    string
	target  string
	healthy atomic.Bool
	n       int
}

func newAppFixture(t *testing.T, c Config) *appFixture {
	t.Helper()
	f := &appFixture{t: t, target: filepath.ToSlash(t.TempDir())}
	f.healthy.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !f.healthy.Load() {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte("ok"))
	}))
	t.Cleanup(srv.Close)
	f.repo = t.TempDir()
	gitIn(t, f.repo, "init", "-q", "-b", "main")
	yml := strings.NewReplacer("%TARGET%", f.target, "%URL%", srv.URL+"/healthz").Replace(appYAML)
	writeFiles(t, f.repo, map[string]string{".oprelease.yml": yml, "deploy.sh": deploySh})
	c.RunScripts = c.RunScripts || !c.KeepWorkdirs // tests opt out of scripts with KeepWorkdirs
	c.KeepWorkdirs = false
	if c.BusyWait == 0 {
		c.BusyWait = 300 * time.Millisecond
	}
	f.e = newEngine(t, c)
	return f
}

// commit commits VERSION=v and returns the commit.
func (f *appFixture) commit(v string) string {
	writeFiles(f.t, f.repo, map[string]string{"VERSION": v + "\n"})
	gitIn(f.t, f.repo, "add", ".")
	gitIn(f.t, f.repo, "commit", "-qm", v)
	return gitIn(f.t, f.repo, "rev-parse", "HEAD")
}

// run processes one run of commit into env, synchronously.
func (f *appFixture) run(commit, env string) Run {
	f.t.Helper()
	f.n++
	r, _, err := f.e.store.create(Run{DeliveryID: "app-" + string(rune('a'+f.n)), Repo: "hosted:o/orders-api", CloneURL: f.repo,
		Branch: "main", Commit: commit, Pusher: "maya", Source: SourceHosted, Status: StatusQueued, Environment: env})
	if err != nil {
		f.t.Fatal(err)
	}
	f.e.process(context.Background(), r.ID)
	out, _ := f.e.store.Get(r.ID)
	return out
}

func (f *appFixture) deployed(env string) string {
	b, _ := os.ReadFile(filepath.Join(f.target, env, "app.txt"))
	return strings.TrimSpace(string(b))
}

func (f *appFixture) leaseFree(env string) {
	f.t.Helper()
	l, ok, err := f.e.lstore.Get(context.Background(), deployLockKey("hosted:o/orders-api", env))
	if err != nil {
		f.t.Fatal(err)
	}
	if ok && l.Holder != "" {
		f.t.Fatalf("deploy lock still held: %+v", l)
	}
}

func lockKinds(r Run) string {
	var k []string
	for _, l := range r.Locks {
		k = append(k, l.Kind)
	}
	return strings.Join(k, " ")
}

func TestApp_BuildTestPackageDeployVerify(t *testing.T) {
	f := newAppFixture(t, Config{})
	c := f.commit("v1")
	r := f.run(c, "dev")
	if r.Status != StatusSucceeded {
		t.Fatalf("%s: %s %v", r.Status, r.Reason, stepNames(f.e, r.ID))
	}
	if r.Kind != "app" || r.Pipeline != ".oprelease.yml" || f.deployed("dev") != "v1" {
		t.Fatalf("kind=%q pipeline=%q deployed=%q", r.Kind, r.Pipeline, f.deployed("dev"))
	}
	steps := strings.Join(stepNames(f.e, r.ID), ",")
	for _, s := range []string{"checkout", "pipeline.loaded", "build", "package.sealed", "build.attested", "deploy.started", "deploy.succeeded", "verify.healthy"} {
		if !strings.Contains(steps, s) {
			t.Errorf("missing step %s in %s", s, steps)
		}
	}
	// The package fingerprint is pinned as the release configuration.
	if r.Package == nil || !strings.HasPrefix(r.Package.Digest, "sha256:") || r.Package.Files != 1 || r.ConfigRoots["package"] != r.Package.Digest {
		t.Fatalf("package %+v roots %v", r.Package, r.ConfigRoots)
	}
	// The build attestation is a DSSE envelope signed by the server key,
	// stored immutably under its digest.
	raw, err := os.ReadFile(f.e.BundlePath(r.BundleDigest))
	if err != nil {
		t.Fatal(err)
	}
	var env dsse.Envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatal(err)
	}
	payload, _, err := dsse.Verify(env, BuildPayloadType, f.e.c.Trust, 1)
	if err != nil {
		t.Fatalf("attestation does not verify: %v", err)
	}
	if !strings.Contains(string(payload), r.Package.Digest[len("sha256:"):]) || !strings.Contains(string(payload), c) {
		t.Fatalf("attestation does not bind package and commit: %s", payload)
	}
	if got := lockKinds(r); got != "lease.acquired deploy.started deploy.succeeded lease.released" {
		t.Fatalf("lock events %q", got)
	}
	if r.Locks[0].Holder == "" || r.Locks[0].Token == 0 || r.Locks[0].ExpiresAt.IsZero() || r.Locks[0].Resource != deployLockKey("hosted:o/orders-api", "dev") {
		t.Fatalf("acquired event %+v", r.Locks[0])
	}
	f.leaseFree("dev")
	kg, ok := f.e.store.KnownGood("hosted:o/orders-api", "dev")
	if !ok || kg.Commit != c || kg.ConfigRootHashs["package"] != r.Package.Digest {
		t.Fatalf("known-good %+v", kg)
	}
}

func TestApp_FailedDeployRollsBackAndReleasesTheLock(t *testing.T) {
	f := newAppFixture(t, Config{})
	good := f.commit("v1")
	if r := f.run(good, "dev"); r.Status != StatusSucceeded {
		t.Fatalf("%s %s", r.Status, r.Reason)
	}
	r := f.run(f.commit("v2-baddeploy"), "dev")
	if r.Status != StatusRolledBack || !strings.Contains(r.Reason, "deploy") {
		t.Fatalf("%s: %s", r.Status, r.Reason)
	}
	if f.deployed("dev") != "v1" {
		t.Fatalf("deployed %q after rollback", f.deployed("dev"))
	}
	if r.Rollback == nil || r.Rollback.ToCommit != good || r.Rollback.Trigger != "deploy_failed" {
		t.Fatalf("rollback %+v", r.Rollback)
	}
	if got := lockKinds(r); got != "lease.acquired deploy.started deploy.failed rollback.started rollback.succeeded lease.released" {
		t.Fatalf("lock events %q", got)
	}
	f.leaseFree("dev")
}

func TestApp_FailedDeployWithoutKnownGoodFailsAndReleasesTheLock(t *testing.T) {
	f := newAppFixture(t, Config{})
	r := f.run(f.commit("v1-baddeploy"), "dev")
	if r.Status != StatusFailed || !strings.Contains(r.Reason, "deploy refused") {
		t.Fatalf("%s: %s", r.Status, r.Reason)
	}
	if got := lockKinds(r); !strings.HasSuffix(got, "deploy.failed lease.released") {
		t.Fatalf("lock events %q", got)
	}
	f.leaseFree("dev")
}

func TestApp_UnhealthyAfterDeployRollsBack(t *testing.T) {
	f := newAppFixture(t, Config{})
	if r := f.run(f.commit("v1"), "dev"); r.Status != StatusSucceeded {
		t.Fatalf("%s %s", r.Status, r.Reason)
	}
	f.healthy.Store(false)
	go func() { // the known-good version comes back healthy
		for f.deployed("dev") != "v1" || !strings.Contains(f.release("dev"), "rollback") {
			time.Sleep(20 * time.Millisecond)
		}
		f.healthy.Store(true)
	}()
	r := f.run(f.commit("v2"), "dev")
	if r.Status != StatusRolledBack || r.Rollback == nil || r.Rollback.Trigger != "verification_failed" {
		t.Fatalf("%s: %s %+v", r.Status, r.Reason, r.Rollback)
	}
	if f.deployed("dev") != "v1" {
		t.Fatalf("deployed %q", f.deployed("dev"))
	}
	// Verification runs after the deploy lock is released; the rollback
	// takes the lock again and releases it.
	if got := lockKinds(r); got != "lease.acquired deploy.started deploy.succeeded lease.released lease.acquired rollback.started rollback.succeeded lease.released" {
		t.Fatalf("lock events %q", got)
	}
	f.leaseFree("dev")
}

// release reads the marker the deploy script writes; a rollback deploy is
// told so through OPRELEASE_ROLLBACK.
func (f *appFixture) release(env string) string {
	b, _ := os.ReadFile(filepath.Join(f.target, env, "rollback"))
	return string(b)
}

func TestApp_TakesOverAnExpiredDeployLock(t *testing.T) {
	f := newAppFixture(t, Config{TakeoverGrace: 10 * time.Millisecond})
	if _, err := f.e.leases.Acquire(context.Background(), deployLockKey("hosted:o/orders-api", "dev"), "runner-dead", 50*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	time.Sleep(80 * time.Millisecond)
	r := f.run(f.commit("v1"), "dev")
	if r.Status != StatusSucceeded {
		t.Fatalf("%s: %s", r.Status, r.Reason)
	}
	if got := lockKinds(r); got != "lease.acquired recovery.lease_takeover deploy.started deploy.succeeded lease.released" {
		t.Fatalf("lock events %q", got)
	}
	if r.Locks[1].Detail["previousHolder"] != "runner-dead" {
		t.Fatalf("takeover %+v", r.Locks[1])
	}
	f.leaseFree("dev")
}

func TestApp_BusyDeployLockFailsWithoutDeploying(t *testing.T) {
	f := newAppFixture(t, Config{})
	other, err := f.e.leases.Acquire(context.Background(), deployLockKey("hosted:o/orders-api", "dev"), "runner-other", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	r := f.run(f.commit("v1"), "dev")
	if r.Status != StatusFailed || !strings.Contains(r.Reason, "runner-other") {
		t.Fatalf("%s: %s", r.Status, r.Reason)
	}
	if f.deployed("dev") != "" {
		t.Fatal("deployed while another runner held the lock")
	}
	cur, _, _ := f.e.lstore.Get(context.Background(), other.Key)
	if cur.Holder != "runner-other" || cur.Token != other.Token {
		t.Fatalf("the other runner's lock was touched: %+v", cur)
	}
}

func TestApp_NeedsScriptsAllowed(t *testing.T) {
	f := newAppFixture(t, Config{KeepWorkdirs: true}) // scripts off
	r := f.run(f.commit("v1"), "dev")
	if r.Status != StatusBlocked || !strings.Contains(r.Reason, "OPRELEASE_RUN_SCRIPTS") {
		t.Fatalf("%s: %s", r.Status, r.Reason)
	}
}

func TestApp_BuildFailureStopsBeforeDeploy(t *testing.T) {
	f := newAppFixture(t, Config{})
	writeFiles(t, f.repo, map[string]string{"VERSION": ""})
	gitIn(t, f.repo, "add", ".")
	gitIn(t, f.repo, "commit", "-qm", "empty")
	r := f.run(gitIn(t, f.repo, "rev-parse", "HEAD"), "dev")
	if r.Status != StatusFailed || !strings.Contains(r.Reason, "unit tests") || len(r.Locks) != 0 {
		t.Fatalf("%s: %s locks=%v", r.Status, r.Reason, r.Locks)
	}
}

// Promotion deploys the package that was built and tested in dev; it is not
// rebuilt.
func TestApp_PromotionReusesTheTestedPackage(t *testing.T) {
	cfg := lifecycle.Example()
	cfg.Environments[1].AutoPromote = false
	lc := lifecycleSvc(t, t.TempDir(), cfg)
	f := newAppFixture(t, Config{Lifecycle: lc})
	c := f.commit("v1")
	rel, dep, _, err := lc.CreateRelease(lifecycle.ReleaseInput{Repo: "hosted:o/orders-api", CloneURL: f.repo, Source: SourceHosted, Branch: "main", Commit: c, Pusher: "maya"})
	if err != nil {
		t.Fatal(err)
	}
	dev := f.waitRun(dep.ID)
	if dev.Status != StatusSucceeded {
		t.Fatalf("dev %s: %s", dev.Status, dev.Reason)
	}
	qa, _, err := lc.Promote(rel.ID, "qa", "maya")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lc.Decide(qa.ID, "sam", approval.Approve, ""); err != nil {
		t.Fatal(err)
	}
	q := f.waitRun(qa.ID)
	if q.Status != StatusSucceeded || f.deployed("qa") != "v1" {
		t.Fatalf("qa %s: %s", q.Status, q.Reason)
	}
	steps := strings.Join(stepNames(f.e, q.ID), ",")
	if !strings.Contains(steps, "package.reused") || strings.Contains(steps, "build,") {
		t.Fatalf("qa steps %s", steps)
	}
	if q.Package.Digest != dev.Package.Digest || !q.Package.Reused {
		t.Fatalf("qa package %+v dev %+v", q.Package, dev.Package)
	}
}

// waitRun processes the queued run of a lifecycle deployment.
func (f *appFixture) waitRun(depID string) Run {
	f.t.Helper()
	select {
	case id := <-f.e.queue:
		f.e.process(context.Background(), id)
		r, _ := f.e.store.Get(id)
		if r.DeploymentID != depID {
			f.t.Fatalf("ran %s, want deployment %s", r.DeploymentID, depID)
		}
		return r
	case <-time.After(5 * time.Second):
		f.t.Fatal("no run queued")
	}
	return Run{}
}

// An application that requires its infrastructure waits, without building
// or taking a lock, until that repository has a verified release in the
// same environment.
func TestApp_RequiresInfrastructureReleasedFirst(t *testing.T) {
	f := newAppFixture(t, Config{})
	yml, _ := os.ReadFile(filepath.Join(f.repo, ".oprelease.yml"))
	writeFiles(t, f.repo, map[string]string{".oprelease.yml": string(yml) + "requires:\n  - repo: o/orders-infra\n    why: the reports bucket\n"})
	r := f.run(f.commit("v1"), "dev")
	if r.Status != StatusBlocked || !strings.Contains(r.Reason, "waiting for o/orders-infra to be released in dev (the reports bucket)") ||
		len(r.Locks) != 0 || f.deployed("dev") != "" {
		t.Fatalf("%s: %s locks=%v deployed=%q", r.Status, r.Reason, r.Locks, f.deployed("dev"))
	}
	if err := f.e.store.SetKnownGood(KnownGood{Repo: "hosted:o/orders-infra", Environment: "dev", Commit: strings.Repeat("b", 40)}); err != nil {
		t.Fatal(err)
	}
	r = f.run(f.commit("v2"), "dev")
	if r.Status != StatusSucceeded || f.deployed("dev") != "v2" {
		t.Fatalf("%s: %s", r.Status, r.Reason)
	}
	found := false
	for _, s := range r.Steps {
		if s.Name == "requires" && s.Status == "ok" && strings.Contains(s.Detail, "o/orders-infra at bbbbbbb") {
			found = true
		}
	}
	if !found {
		t.Fatalf("steps = %+v", r.Steps)
	}
	// another environment still waits
	if r := f.run(f.commit("v3"), "qa"); r.Status != StatusBlocked {
		t.Fatalf("qa: %s %s", r.Status, r.Reason)
	}
}

func TestReadResultsKeepsFileOrder(t *testing.T) {
	p := filepath.Join(t.TempDir(), "summary.json")
	os.WriteFile(p, []byte(`{"version":"1.0.2","monthly_rent":470310.87,"exceptions":0,"nested":{"x":1},"alerts":5,"ok":true}`), 0o644)
	got := readResults(p)
	var s []string
	for _, r := range got {
		s = append(s, r.Key+"="+r.Value)
	}
	if strings.Join(s, " ") != "version=1.0.2 monthly_rent=470310.87 exceptions=0 alerts=5 ok=true" {
		t.Fatalf("%v", s)
	}
	os.WriteFile(p, []byte(`[1,2]`), 0o644)
	if readResults(p) != nil || readResults(p+".missing") != nil {
		t.Fatal("not an object")
	}
}
