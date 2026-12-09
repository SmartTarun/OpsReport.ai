// Command oprelease-apply applies a digest-pinned saved Terraform plan under a
// fenced lease. It always releases the Terraform state lock and the lease, on
// success, failure, SIGINT/SIGTERM or lease loss, and is safe to re-run.
//
// Exit codes: 0 applied or already applied, 1 apply failed, 2 usage,
// 3 interrupted, 4 busy (another live runner holds the state), 5 plan digest mismatch.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/journal"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/lease"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/tfapply"
)

func main() { os.Exit(run()) }

func run() int {
	var (
		workspace = flag.String("workspace", "", "terraform workspace / state identity (lease key)")
		dir       = flag.String("dir", ".", "terraform working directory (already initialised)")
		plan      = flag.String("plan", "", "saved plan file from `terraform plan -out`")
		digest    = flag.String("plan-digest", "", "sha256:<hex> of the plan, from the release bundle")
		stateDir  = flag.String("state-dir", ".oprelease", "directory for lease records and the apply journal")
		holder    = flag.String("holder", "", "unique runner id (default host/pid)")
		ttl       = flag.Duration("ttl", 60*time.Second, "lease TTL")
		grace     = flag.Duration("kill-grace", tfapply.DefaultKillGrace, "time terraform gets to stop after an interrupt")
		bin       = flag.String("terraform", "terraform", "terraform binary")
	)
	flag.Parse()
	if *workspace == "" || *plan == "" || *digest == "" {
		flag.Usage()
		return 2
	}
	if *holder == "" {
		h, _ := os.Hostname()
		*holder = fmt.Sprintf("%s/%d/%d", h, os.Getpid(), time.Now().UnixNano())
	}
	store, err := lease.NewFileStore(filepath.Join(*stateDir, "leases"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	j, err := journal.Open(filepath.Join(*stateDir, "journal.jsonl"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	x := tfapply.New(tfapply.Config{
		Leases: lease.NewManager(store), Journal: j, Holder: *holder, TTL: *ttl, Log: os.Stderr,
		Runner: tfapply.ExecRunner{Bin: *bin, KillGrace: *grace, Stdout: os.Stdout},
	})
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	res, err := x.Apply(ctx, tfapply.Request{Workspace: *workspace, Dir: *dir, PlanFile: *plan, PlanDigest: *digest})
	head, _ := journal.Head(j.Path())
	fmt.Fprintf(os.Stderr, "oprelease-apply: status=%s leaseToken=%d recovered=%v journalHead=%s\n", res.Status, res.LeaseToken, res.Recovered, head)
	switch {
	case err == nil:
		return 0
	case errors.Is(err, tfapply.ErrPlanDigestMismatch):
		fmt.Fprintln(os.Stderr, err)
		return 5
	case errors.Is(err, tfapply.ErrBusy):
		fmt.Fprintln(os.Stderr, err)
		return 4
	case errors.Is(err, tfapply.ErrInterrupted):
		fmt.Fprintln(os.Stderr, err)
		return 3
	default:
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
}
