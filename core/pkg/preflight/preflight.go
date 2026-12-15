// Package preflight is the dry run before promotion (FDE step 2). It proves,
// without changing anything, that a sealed bundle can be applied now:
//
//   - the bundle verifies (signatures, digest binding, every policy allowed);
//   - each workspace's config, saved plan and Terraform state still match the
//     values pinned in the bundle (drift detection);
//   - no live runner holds the workspace lease (an expired lease is reported
//     as recoverable: oprelease-apply takes it over and clears the stale lock);
//   - every promotion gate allows (enterprise RBAC plugs in as a policy.Gate).
//
// Preflight never acquires, renews or releases a lease and never runs a
// mutating Terraform command, so it cannot leave a lock behind.
package preflight

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/bundle"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/bundlebuild"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/lease"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/policy"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/tfapply"
)

const (
	Pass = "pass"
	Warn = "warn"
	Fail = "fail"
)

// Check is one line of the preflight report.
type Check struct {
	Name      string `json:"name"`
	Workspace string `json:"workspace,omitempty"`
	Status    string `json:"status"`
	Detail    string `json:"detail"`
}

// Report is the machine-readable preflight result (also consumed by the UI).
type Report struct {
	BundleDigest string  `json:"bundleDigest"`
	Ready        bool    `json:"ready"`
	Busy         bool    `json:"busy"` // a live runner holds at least one workspace lease
	Checks       []Check `json:"checks"`
}

func (r *Report) add(c Check) {
	r.Checks = append(r.Checks, c)
	if c.Status == Fail {
		r.Ready = false
	}
}

type Options struct {
	Verify       bundle.VerifyOptions
	Spec         bundlebuild.Spec   // where the workspaces live locally
	Runner       bundlebuild.Runner // for terraform state pull; default ExecRunner
	TerraformBin string
	Leases       lease.Store // nil = no lease store yet, every lease is free
	Now          func() time.Time
	Gates        policy.Chain
	Subject      policy.Subject // Action and Target are filled per workspace
}

// Run performs the dry run. The error is non-nil only when the preflight
// itself could not run; a "not ready" outcome is reported in Report.
func Run(ctx context.Context, sb bundle.SealedBundle, o Options) (Report, error) {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Runner == nil {
		o.Runner = bundlebuild.ExecRunner{}
	}
	if o.TerraformBin == "" {
		o.TerraformBin = "terraform"
	}
	rep := Report{Ready: true, Checks: []Check{}}
	digest, err := sb.Manifest.Digest()
	if err != nil {
		rep.add(Check{Name: "bundle.manifest", Status: Fail, Detail: err.Error()})
		return rep, nil
	}
	rep.BundleDigest = digest
	if _, err := bundle.Verify(sb, o.Verify); err != nil {
		rep.add(Check{Name: "bundle.attestations", Status: Fail, Detail: err.Error()})
	} else {
		rep.add(Check{Name: "bundle.attestations", Status: Pass, Detail: fmt.Sprintf("%d policy attestations verified", len(sb.PolicyAttestations))})
	}

	for _, pinned := range sb.Manifest.StateBindings {
		ws := pinned.Workspace
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		local, ok := o.Spec.Workspace(ws)
		if !ok {
			rep.add(Check{Name: "workspace.spec", Workspace: ws, Status: Fail, Detail: "workspace is not in the release spec"})
			continue
		}
		cur, err := bundlebuild.CaptureWorkspace(ctx, o.Runner, o.TerraformBin, local)
		if err != nil {
			rep.add(Check{Name: "workspace.capture", Workspace: ws, Status: Fail, Detail: err.Error()})
		} else {
			rep.add(compare(ws, "drift.config", pinned.ConfigRootHash, cur.ConfigRootHash))
			rep.add(compare(ws, "drift.plan", pinned.PlanDigest, cur.PlanDigest))
			st := compare(ws, "drift.state", pinned.StateChecksum, cur.StateChecksum)
			if pinned.StateSerial != cur.StateSerial {
				st = Check{Name: "drift.state", Workspace: ws, Status: Fail,
					Detail: fmt.Sprintf("state serial is %d, bundle was planned at %d", cur.StateSerial, pinned.StateSerial)}
			}
			rep.add(st)
		}
		c, busy, err := leaseCheck(ctx, o, ws)
		if err != nil {
			return rep, err
		}
		rep.Busy = rep.Busy || busy
		rep.add(c)
		rep.add(gateCheck(ctx, o, ws))
	}
	return rep, nil
}

func compare(ws, name, want, got string) Check {
	if want == got {
		return Check{Name: name, Workspace: ws, Status: Pass, Detail: got}
	}
	return Check{Name: name, Workspace: ws, Status: Fail, Detail: fmt.Sprintf("is %s, bundle pinned %s", got, want)}
}

func leaseCheck(ctx context.Context, o Options, ws string) (Check, bool, error) {
	c := Check{Name: "lock.lease", Workspace: ws}
	if o.Leases == nil {
		c.Status, c.Detail = Pass, "free (no lease store yet)"
		return c, false, nil
	}
	l, ok, err := o.Leases.Get(ctx, tfapply.LeaseKey(ws))
	if err != nil {
		return c, false, fmt.Errorf("preflight: read lease %s: %w", ws, err)
	}
	now := o.Now()
	switch {
	case !ok || l.Holder == "":
		c.Status, c.Detail = Pass, "free"
		return c, false, nil
	case l.Free(now):
		c.Status = Warn
		c.Detail = fmt.Sprintf("stale lease from %s (token %d) expired at %s; apply will take it over and clear the stale Terraform lock",
			l.Holder, l.Token, l.ExpiresAt.UTC().Format(time.RFC3339))
		return c, false, nil
	default:
		c.Status = Fail
		c.Detail = fmt.Sprintf("held by %s (token %d) until %s", l.Holder, l.Token, l.ExpiresAt.UTC().Format(time.RFC3339))
		return c, true, nil
	}
}

func gateCheck(ctx context.Context, o Options, ws string) Check {
	c := Check{Name: "gate.promote", Workspace: ws}
	if len(o.Gates) == 0 {
		c.Status, c.Detail = Pass, "no promotion gates configured"
		return c
	}
	s := o.Subject
	s.Action, s.Target = "promote", ws
	ds, err := o.Gates.Evaluate(ctx, s)
	if err != nil {
		c.Status, c.Detail = Fail, err.Error()
		if !errors.Is(err, policy.ErrDenied) {
			c.Detail = "gate error: " + err.Error()
		}
		return c
	}
	c.Status, c.Detail = Pass, fmt.Sprintf("%d gates allowed", len(ds))
	return c
}
