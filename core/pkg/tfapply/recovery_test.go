//go:build linux && lockrecovery

package tfapply_test

// Process-level recovery tests. They build a fake terraform, run the apply
// wrapper in a separate runner process (this test binary re-executed), and
// SIGKILL / SIGTERM it mid-apply.

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/journal"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/lease"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/tfapply"
)

var fakeTF string

func TestMain(m *testing.M) {
	if os.Getenv("OPR_HELPER_RUNNER") == "1" {
		os.Exit(helperRunner())
	}
	dir, err := os.MkdirTemp("", "faketf")
	if err != nil {
		panic(err)
	}
	fakeTF = filepath.Join(dir, "terraform")
	out, err := exec.Command("go", "build", "-o", fakeTF, "github.com/SmartTarun/OpsReport.ai/core/internal/faketf").CombinedOutput()
	if err != nil {
		panic(fmt.Sprintf("build faketf: %v\n%s", err, out))
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

type workdir struct {
	dir, plan, digest, leases, journal string
}

func newWorkdir(t *testing.T) workdir {
	t.Helper()
	d := t.TempDir()
	plan := filepath.Join(d, "tfplan")
	body := []byte("plan-" + t.Name())
	os.WriteFile(plan, body, 0o600)
	sum := sha256.Sum256(body)
	return workdir{dir: d, plan: plan, digest: "sha256:" + hex.EncodeToString(sum[:]),
		leases: filepath.Join(d, "leases"), journal: filepath.Join(d, "journal.jsonl")}
}

func (w workdir) executor(t *testing.T, holder string, ttl time.Duration, r tfapply.ExecRunner) *tfapply.Executor {
	t.Helper()
	s, err := lease.NewFileStore(w.leases)
	if err != nil {
		t.Fatal(err)
	}
	j, err := journal.Open(w.journal)
	if err != nil {
		t.Fatal(err)
	}
	r.Bin = fakeTF
	return tfapply.New(tfapply.Config{Leases: lease.NewManager(s), Journal: j, Runner: r, Holder: holder,
		TTL: ttl, Heartbeat: ttl / 5, TakeoverGrace: 200 * time.Millisecond, CleanupTimeout: 10 * time.Second})
}

func (w workdir) req() tfapply.Request {
	return tfapply.Request{Workspace: "prod", Dir: w.dir, PlanFile: w.plan, PlanDigest: w.digest}
}

func (w workdir) tfLocked() bool {
	_, err := os.Stat(filepath.Join(w.dir, ".faketf.lock"))
	return err == nil
}

func (w workdir) applies() int {
	b, _ := os.ReadFile(filepath.Join(w.dir, "applies.log"))
	return strings.Count(string(b), "\n")
}

func (w workdir) leaseHolder(t *testing.T) string {
	s, _ := lease.NewFileStore(w.leases)
	l, ok, err := s.Get(context.Background(), tfapply.LeaseKey("prod"))
	if err != nil {
		t.Fatal(err)
	}
	if !ok || !l.ExpiresAt.After(time.Now()) {
		return ""
	}
	return l.Holder
}

func (w workdir) journalKinds(t *testing.T) []journal.Kind {
	t.Helper()
	if err := journal.Verify(w.journal); err != nil {
		t.Fatal(err)
	}
	all, _ := journal.ReadAll(w.journal)
	var ks []journal.Kind
	for _, e := range all {
		ks = append(ks, e.Kind)
	}
	return ks
}

// startRunner launches a separate runner process that applies w's plan.
func startRunner(t *testing.T, w workdir, holder string, ttl time.Duration, extraEnv ...string) (*exec.Cmd, *bufio.Scanner) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), "OPR_HELPER_RUNNER=1", "OPR_DIR="+w.dir, "OPR_PLAN="+w.plan,
		"OPR_DIGEST="+w.digest, "OPR_LEASES="+w.leases, "OPR_JOURNAL="+w.journal,
		"OPR_HOLDER="+holder, "OPR_TTL="+ttl.String(), "OPR_FAKETF="+fakeTF)
	cmd.Env = append(cmd.Env, extraEnv...)
	out, _ := cmd.StdoutPipe()
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	return cmd, bufio.NewScanner(out)
}

func helperRunner() int {
	ttl, _ := time.ParseDuration(os.Getenv("OPR_TTL"))
	s, err := lease.NewFileStore(os.Getenv("OPR_LEASES"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 3
	}
	j, err := journal.Open(os.Getenv("OPR_JOURNAL"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 3
	}
	x := tfapply.New(tfapply.Config{Leases: lease.NewManager(s), Journal: j,
		Runner: tfapply.ExecRunner{Bin: os.Getenv("OPR_FAKETF"), KillGrace: 2 * time.Second},
		Holder: os.Getenv("OPR_HOLDER"), TTL: ttl, Heartbeat: ttl / 5, CleanupTimeout: 10 * time.Second})
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	res, err := x.Apply(ctx, tfapply.Request{Workspace: "prod", Dir: os.Getenv("OPR_DIR"),
		PlanFile: os.Getenv("OPR_PLAN"), PlanDigest: os.Getenv("OPR_DIGEST")})
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	json.NewEncoder(os.Stdout).Encode(map[string]string{"status": string(res.Status), "err": msg,
		"busy": strconv.FormatBool(errors.Is(err, tfapply.ErrBusy))})
	return 0
}

func waitFor(t *testing.T, what string, d time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func applyPID(t *testing.T, w workdir) int {
	t.Helper()
	var pid int
	waitFor(t, "terraform apply to start", 10*time.Second, func() bool {
		b, err := os.ReadFile(filepath.Join(w.dir, ".faketf.apply.pid"))
		if err != nil {
			return false
		}
		pid, _ = strconv.Atoi(string(b))
		return pid > 0 && w.tfLocked()
	})
	return pid
}

func alive(pid int) bool {
	// A zombie still answers kill(0); check /proc state too.
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false
	}
	f := strings.Fields(string(b))
	return len(f) > 2 && f[2] != "Z"
}

// The headline scenario: the CI runner is SIGKILLed mid-apply.
func TestRecovery_KillRunnerMidApply(t *testing.T) {
	w := newWorkdir(t)
	const ttl = 1500 * time.Millisecond
	runner, _ := startRunner(t, w, "runner-a", ttl, "FAKETF_APPLY_SECONDS=60")
	tfPID := applyPID(t, w)

	if err := runner.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	runner.Wait()

	// 1. terraform must not survive its runner (Pdeathsig), or a later
	//    force-unlock would race a live writer.
	waitFor(t, "orphaned terraform to die", 3*time.Second, func() bool { return !alive(tfPID) })

	// 2. The backend lock is stale and the lease is still held until TTL.
	if !w.tfLocked() {
		t.Fatal("expected a stale terraform lock after SIGKILL")
	}
	if h := w.leaseHolder(t); h != "runner-a" {
		t.Fatalf("lease holder = %q, want runner-a until TTL", h)
	}

	// 3. A new runner inside the TTL is refused and touches nothing.
	b := w.executor(t, "runner-b", ttl, tfapply.ExecRunner{})
	if _, err := b.Apply(context.Background(), w.req()); !errors.Is(err, tfapply.ErrBusy) {
		t.Fatalf("want ErrBusy inside TTL, got %v", err)
	}
	if !w.tfLocked() {
		t.Fatal("lock must not be broken while the old lease is live")
	}

	// 4. After TTL, runner-b takes over, clears the stale lock, and applies once.
	waitFor(t, "lease expiry", 3*ttl, func() bool { return w.leaseHolder(t) == "" })
	res, err := b.Apply(context.Background(), w.req())
	if err != nil || res.Status != tfapply.StatusApplied {
		t.Fatalf("takeover apply: %+v %v", res, err)
	}
	if len(res.Recovered) != 1 {
		t.Fatalf("recovered = %v", res.Recovered)
	}
	if w.tfLocked() || w.leaseHolder(t) != "" {
		t.Fatal("lock or lease left behind after recovery")
	}
	if n := w.applies(); n != 1 {
		t.Fatalf("applies = %d, want exactly 1", n)
	}
	ks := w.journalKinds(t)
	for _, k := range []journal.Kind{journal.KindApplyStarted, journal.KindLeaseTakeover, journal.KindLockForceUnlock, journal.KindApplySucceeded, journal.KindLeaseReleased} {
		if !has(ks, k) {
			t.Fatalf("journal missing %s: %v", k, ks)
		}
	}

	// 5. Re-running the same bundle is a no-op.
	res, err = b.Apply(context.Background(), w.req())
	if err != nil || res.Status != tfapply.StatusSkipped || w.applies() != 1 {
		t.Fatalf("re-run: %+v %v applies=%d", res, err, w.applies())
	}
}

func TestRecovery_SIGTERMRunnerReleasesEverything(t *testing.T) {
	w := newWorkdir(t)
	runner, out := startRunner(t, w, "runner-a", 5*time.Second, "FAKETF_APPLY_SECONDS=60")
	applyPID(t, w)
	runner.Process.Signal(syscall.SIGTERM)
	if !out.Scan() {
		t.Fatal("runner produced no result")
	}
	var r map[string]string
	json.Unmarshal(out.Bytes(), &r)
	if r["status"] != string(tfapply.StatusInterrupted) {
		t.Fatalf("result = %v", r)
	}
	runner.Wait()
	if w.tfLocked() {
		t.Fatal("terraform lock left after SIGTERM")
	}
	if h := w.leaseHolder(t); h != "" {
		t.Fatalf("lease left held by %q after SIGTERM", h)
	}
	if !has(w.journalKinds(t), journal.KindApplyInterrupted) || w.applies() != 0 {
		t.Fatal("interrupt not journaled or apply recorded")
	}
	// Immediately retryable: no TTL wait needed after a clean interrupt.
	res, err := w.executor(t, "runner-b", 5*time.Second, tfapply.ExecRunner{}).Apply(context.Background(), w.req())
	if err != nil || res.Status != tfapply.StatusApplied {
		t.Fatalf("retry: %+v %v", res, err)
	}
}

func TestRecovery_HungTerraformIsKilledAndUnlocked(t *testing.T) {
	w := newWorkdir(t)
	x := w.executor(t, "runner-a", 5*time.Second, tfapply.ExecRunner{KillGrace: 300 * time.Millisecond,
		Env: []string{"FAKETF_APPLY_SECONDS=60", "FAKETF_IGNORE_TERM=1"}})
	ctx, cancel := context.WithCancel(context.Background())
	go func() { applyPID(t, w); cancel() }()
	start := time.Now()
	res, err := x.Apply(ctx, w.req())
	if res.Status != tfapply.StatusInterrupted || !errors.Is(err, tfapply.ErrInterrupted) {
		t.Fatalf("%+v %v", res, err)
	}
	if time.Since(start) > 8*time.Second {
		t.Fatal("kill grace not enforced")
	}
	if w.tfLocked() || w.leaseHolder(t) != "" || len(res.Recovered) != 1 {
		t.Fatalf("not cleaned up: locked=%v holder=%q recovered=%v", w.tfLocked(), w.leaseHolder(t), res.Recovered)
	}
}

func TestRecovery_FailedApplyReleases(t *testing.T) {
	w := newWorkdir(t)
	x := w.executor(t, "runner-a", 5*time.Second, tfapply.ExecRunner{Env: []string{"FAKETF_FAIL=1"}})
	res, err := x.Apply(context.Background(), w.req())
	if res.Status != tfapply.StatusFailed || !errors.Is(err, tfapply.ErrApplyFailed) {
		t.Fatalf("%+v %v", res, err)
	}
	if w.tfLocked() || w.leaseHolder(t) != "" {
		t.Fatal("lock or lease left after failure")
	}
}

func TestRecovery_ConcurrentRunnersApplyOnce(t *testing.T) {
	w := newWorkdir(t)
	var outs []*bufio.Scanner
	var cmds []*exec.Cmd
	for _, h := range []string{"runner-a", "runner-b", "runner-c"} {
		c, o := startRunner(t, w, h, 5*time.Second, "FAKETF_APPLY_SECONDS=0.5")
		cmds, outs = append(cmds, c), append(outs, o)
	}
	applied, other := 0, 0
	for i, o := range outs {
		if !o.Scan() {
			t.Fatal("no result")
		}
		var r map[string]string
		json.Unmarshal(o.Bytes(), &r)
		switch {
		case r["status"] == string(tfapply.StatusApplied):
			applied++
		case r["busy"] == "true" || r["status"] == string(tfapply.StatusSkipped):
			other++
		default:
			t.Fatalf("unexpected result %v", r)
		}
		cmds[i].Wait()
	}
	if applied != 1 || other != 2 || w.applies() != 1 {
		t.Fatalf("applied=%d other=%d applies.log=%d", applied, other, w.applies())
	}
	if w.tfLocked() || w.leaseHolder(t) != "" {
		t.Fatal("lock or lease left behind")
	}
}
