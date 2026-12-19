package cloudagent

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/cost"
)

func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }

// Usage is observed utilisation for a resource, keyed by Terraform address.
// It comes from monitoring (CloudWatch, Azure Monitor, Cloud Monitoring or
// the built-in Prometheus probes) and lets the agent spot idle resources.
type Usage struct {
	CPUAvg   float64 `json:"cpuAvg"`             // average CPU percent over the window
	CPUP95   float64 `json:"cpuP95"`             // 95th percentile CPU percent
	MemP95   float64 `json:"memP95"`             // optional
	Days     int     `json:"days"`               // window length
	Attached *bool   `json:"attached,omitempty"` // volumes/IPs: attached to something?
}

// Env says how an environment should be treated.
type Env struct {
	Name       string `json:"name"`       // dev | test | staging | prod
	Production bool   `json:"production"` // prod rules: keep HA
}

// gen maps previous-generation instance families to current ones at the same
// or lower price, with better price/performance.
var nextGen = map[string]string{"m4": "m6i", "m5": "m7g", "c4": "c6i", "c5": "c7g", "r4": "r6i", "r5": "r7g", "t2": "t3", "t3": "t4g"}

// downsize maps an instance size to the next size down.
var downsize = map[string]string{"16xlarge": "8xlarge", "8xlarge": "4xlarge", "4xlarge": "2xlarge", "2xlarge": "xlarge", "xlarge": "large", "large": "medium", "medium": "small", "small": "micro"}

func splitType(t string) (family, size string) {
	if i := strings.Index(t, "."); i > 0 {
		return t[:i], t[i+1:]
	}
	return t, ""
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }

// priceOf prices one resource with the cost table (0 if unknown).
func priceOf(t *cost.Table, r Resource) float64 {
	plan, _ := json.Marshal(map[string]any{"resource_changes": []any{map[string]any{
		"address": r.Address, "mode": "managed", "type": r.Type,
		"change": map[string]any{"actions": []string{"create"}, "after": r.Attrs},
	}}})
	rep, err := t.Estimate(map[string]json.RawMessage{"x": plan})
	if err != nil {
		return 0
	}
	return rep.After
}

func with(r Resource, k string, v any) Resource {
	a := make(map[string]any, len(r.Attrs)+1)
	for kk, vv := range r.Attrs {
		a[kk] = vv
	}
	a[k] = v
	r.Attrs = a
	return r
}

// ScanCost finds savings. usage may be nil; prices default to the built-in table.
func ScanCost(inv Inventory, t *cost.Table, env Env, usage map[string]Usage) []Finding {
	if t == nil {
		t = cost.Default()
	}
	cur := t.Currency
	out := []Finding{}
	add := func(f Finding, saving float64) {
		f.MonthlySaving = round2(saving)
		if f.MonthlySaving > 0 || f.Severity != "" {
			out = append(out, f)
		}
	}
	natCount := 0
	for _, r := range inv.Resources {
		if r.Type == "aws_nat_gateway" {
			natCount++
		}
	}
	for _, r := range inv.Resources {
		u, hasUsage := usage[r.Address]
		switch r.Type {
		case "aws_instance":
			it := r.s("instance_type")
			fam, size := splitType(it)
			now := priceOf(t, r)
			// idle or oversized from utilisation
			if hasUsage && u.Days >= 7 {
				switch {
				case u.CPUP95 < 5 && u.CPUAvg < 2:
					add(newFinding("COST-IDLE-INSTANCE", Cost, Medium, r, "Instance looks idle", fmt.Sprintf("CPU averaged %.1f%% (p95 %.1f%%) over %d days.", u.CPUAvg, u.CPUP95, u.Days), "Stop it outside working hours with an instance scheduler, or remove it if nothing depends on it."), now*0.65)
					continue
				case u.CPUP95 < 40 && downsize[size] != "":
					smaller := fam + "." + downsize[size]
					if p := priceOf(t, with(r, "instance_type", smaller)); p > 0 && p < now {
						add(newFinding("COST-RIGHTSIZE", Cost, Low, r, "Instance is bigger than it needs to be", fmt.Sprintf("CPU p95 was %.1f%% over %d days on %s.", u.CPUP95, u.Days, it), "Move to "+smaller+"."), now-p)
						continue
					}
				}
			}
			if ng, ok := nextGen[fam]; ok && size != "" {
				newer := ng + "." + size
				p := priceOf(t, with(r, "instance_type", newer))
				switch {
				case p > 0 && now == 0:
					add(newFinding("COST-PREVIOUS-GEN", Cost, Info, r, "Older instance generation", it+" is a previous generation and is not in the price table.", "Change instance_type to "+newer+" for better price and performance."), 0)
				case p > 0 && p < now:
					add(newFinding("COST-PREVIOUS-GEN", Cost, Low, r, "Older instance generation", it+" costs more than "+newer+" for the same or better performance.", "Change instance_type to "+newer+" (Graviton types need arm64 images)."), now-p)
				}
			}
		case "aws_ebs_volume":
			if r.s("type") == "gp2" {
				gb, _ := r.n("size")
				// gp3 is about 20% cheaper per GB than gp2 at list price.
				saving := priceOf(t, r) - priceOf(t, with(r, "type", "gp3"))
				if saving <= 0 {
					saving = gb * 0.02
				}
				add(newFinding("COST-GP2-TO-GP3", Cost, Low, r, "gp2 volume can move to gp3", fmt.Sprintf("%.0f GB on gp2.", gb), "Change type to gp3: cheaper per GB with 3,000 IOPS included. No downtime."), saving)
			}
			if hasUsage && u.Attached != nil && !*u.Attached {
				add(newFinding("COST-UNATTACHED-VOLUME", Cost, Medium, r, "Volume is not attached to anything", "No instance has used this volume during the window.", "Snapshot it and delete the volume."), priceOf(t, r))
			}
		case "aws_eip":
			if hasUsage && u.Attached != nil && !*u.Attached {
				add(newFinding("COST-UNUSED-EIP", Cost, Low, r, "Elastic IP is not in use", "AWS charges for every public IPv4 address.", "Release the address."), math.Max(priceOf(t, r), 3.6))
			}
		case "aws_nat_gateway":
			if !env.Production && natCount > 1 {
				p := priceOf(t, r)
				add(newFinding("COST-NAT-PER-AZ", Cost, Low, r, "One NAT gateway per zone outside production", fmt.Sprintf("%d NAT gateways in a %s environment.", natCount, env.label()), "Share one NAT gateway (or use VPC endpoints for S3/DynamoDB) in non-production."), p*float64(natCount-1)/float64(natCount))
			}
		case "aws_db_instance":
			if v, _ := r.b("multi_az"); v && !env.Production {
				p := priceOf(t, r)
				add(newFinding("COST-MULTIAZ-NONPROD", Cost, Low, r, "Multi-AZ database outside production", "multi_az doubles the instance price.", "Set multi_az = false in "+env.label()+"."), p/2)
			}
			if fam, size := splitType(strings.TrimPrefix(r.s("instance_class"), "db.")); nextGen[fam] != "" && size != "" {
				add(newFinding("COST-PREVIOUS-GEN-DB", Cost, Info, r, "Older database instance generation", r.s("instance_class")+" is a previous generation.", "Move to db."+nextGen[fam]+"."+size+" at the next maintenance window."), 0)
			}
		case "aws_cloudwatch_log_group":
			if d, ok := r.n("retention_in_days"); !ok || d == 0 {
				add(newFinding("COST-LOG-RETENTION", Cost, Info, r, "Logs are kept forever", "retention_in_days is not set.", "Set retention_in_days (for example 30 or 90) and archive to S3 if you need more."), 0)
			}
		case "aws_s3_bucket":
			// lifecycle rules are a separate resource in AWS provider v4+
			if !hasLifecycle(inv, r) {
				add(newFinding("COST-S3-LIFECYCLE", Cost, Info, r, "Bucket has no lifecycle rules", "Objects stay in S3 Standard forever.", "Add aws_s3_bucket_lifecycle_configuration to move old objects to Intelligent-Tiering or Glacier."), 0)
			}
		case "azurerm_linux_virtual_machine", "azurerm_windows_virtual_machine":
			if hasUsage && u.Days >= 7 && u.CPUP95 < 5 {
				add(newFinding("COST-IDLE-INSTANCE", Cost, Medium, r, "VM looks idle", fmt.Sprintf("CPU p95 %.1f%% over %d days.", u.CPUP95, u.Days), "Deallocate outside working hours with an auto-shutdown schedule, or remove it."), 0)
			}
		case "azurerm_managed_disk":
			if hasUsage && u.Attached != nil && !*u.Attached {
				add(newFinding("COST-UNATTACHED-VOLUME", Cost, Medium, r, "Disk is not attached", "Unattached managed disks are still billed.", "Snapshot and delete it."), 0)
			}
		case "google_compute_instance":
			if hasUsage && u.Days >= 7 && u.CPUP95 < 5 {
				add(newFinding("COST-IDLE-INSTANCE", Cost, Medium, r, "VM looks idle", fmt.Sprintf("CPU p95 %.1f%% over %d days.", u.CPUP95, u.Days), "Stop it on a schedule or remove it; Compute Engine's idle VM recommender will agree."), 0)
			}
			if !env.Production {
				for _, s := range list(r.Attrs["scheduling"]) {
					if v, ok := s["preemptible"].(bool); ok && !v && str(s["provisioning_model"]) != "SPOT" {
						add(newFinding("COST-SPOT-NONPROD", Cost, Info, r, "Non-production VM could run as Spot", "Spot VMs are 60-91% cheaper and fine for interruptible work.", "Set scheduling.provisioning_model = \"SPOT\" in "+env.label()+"."), 0)
					}
				}
			}
		}
	}
	_ = cur
	return out
}

func (e Env) label() string {
	if e.Name == "" {
		return "non-production"
	}
	return e.Name
}

func hasLifecycle(inv Inventory, b Resource) bool {
	if len(list(b.Attrs["lifecycle_rule"])) > 0 {
		return true
	}
	name := b.s("bucket")
	for _, r := range inv.Resources {
		if r.Type != "aws_s3_bucket_lifecycle_configuration" {
			continue
		}
		if (name != "" && r.s("bucket") == name) || strings.TrimPrefix(r.Address, "aws_s3_bucket_lifecycle_configuration.") == strings.TrimPrefix(b.Address, "aws_s3_bucket.") {
			return true
		}
	}
	return false
}
