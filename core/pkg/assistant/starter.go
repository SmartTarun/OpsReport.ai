package assistant

import (
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/pipelinefile"
)

// StarterFiles returns the files a drafted .oprelease.yml needs before its
// first release can run: a Terraform root module for every workspace whose
// directory has no .tf file yet, and a policy for every rule whose package
// has no .rego file yet. has reports whether the repository already holds
// files with the given suffix in a directory.
//
// The starters create nothing: each workspace plans no resources, and each
// policy denies only clearly unsafe changes. The team replaces them with the
// real infrastructure; until then the first release proves the pipeline,
// the policy gates and the signed bundle end to end.
func StarterFiles(content string, has func(dir, suffix string) bool) (map[string]string, error) {
	f, err := pipelinefile.Parse([]byte(content))
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, w := range f.Workspaces {
		dir := strings.Trim(path.Clean(w.Dir), "/")
		if dir == "" || dir == "." || has(dir, ".tf") {
			continue
		}
		out[dir+"/main.tf"] = starterModule(f.Name, w.Name)
	}
	pol := f.Policies.Dir
	if pol == "" {
		pol = "policies"
	}
	if len(f.Policies.Rules) > 0 && !has(pol, ".rego") {
		for _, r := range f.Policies.Rules {
			pkg := strings.TrimSuffix(strings.TrimPrefix(r.Query, "data."), ".deny")
			if !strings.HasPrefix(pkg, "oprelease.") || strings.Contains(pkg, " ") {
				continue
			}
			name := strings.TrimPrefix(pkg, "oprelease.")
			out[pol+"/"+strings.ReplaceAll(name, ".", "_")+".rego"] = starterPolicy(pkg, name)
		}
	}
	return out, nil
}

// StarterNote lists the starter files for the draft's checks.
func StarterNote(files map[string]string) string {
	if len(files) == 0 {
		return ""
	}
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	return "Not in the repository yet, so starter files come with the commit: " + strings.Join(names, ", ") +
		". They create nothing; replace them with the real Terraform and policies."
}

func starterModule(app, ws string) string {
	return fmt.Sprintf(`# Starter root module for the %q workspace of %s, added by the Ops-release.ai
# assistant with the drafted .oprelease.yml. It plans no resources, so the
# first release proves the pipeline, the policy gates and the signed bundle.
# Replace it with the real infrastructure. A provider needs a committed
# .terraform.lock.hcl (run terraform init locally and commit it).
terraform {
  required_version = ">= 1.6.0"
  # Bucket, key, region, lock table and endpoints are passed by the
  # Ops-release.ai runner with -backend-config.
  backend "s3" {}
}

variable "region" {
  type    = string
  default = "us-east-1"
}

variable "tags" {
  type    = map(string)
  default = {}
}

variable "environment" {
  type    = string
  default = "dev"
}

variable "aws_endpoint" {
  description = "LocalStack endpoint for local runs; empty means real AWS."
  type        = string
  default     = ""
}

output "workspace" {
  value = "%s in ${var.environment} (${var.region})"
}
`, ws, app, ws)
}

var starterRules = map[string]string{
	"security": `deny contains msg if {
	some rc in changes
	rc.type == "aws_s3_bucket_acl"
	startswith(object.get(rc.change.after, "acl", ""), "public")
	msg := sprintf("%s: S3 ACL %q makes the bucket public", [rc.address, rc.change.after.acl])
}

deny contains msg if {
	some rc in changes
	rc.type == "aws_iam_policy"
	contains(object.get(rc.change.after, "policy", ""), "\"Action\":\"*\"")
	msg := sprintf("%s: IAM policy allows every action", [rc.address])
}
`,
	"encryption": `deny contains msg if {
	some rc in changes
	rc.type in {"aws_db_instance", "aws_rds_cluster"}
	not rc.change.after.storage_encrypted
	msg := sprintf("%s: database storage must be encrypted", [rc.address])
}

deny contains msg if {
	some rc in changes
	rc.type == "aws_ebs_volume"
	not rc.change.after.encrypted
	msg := sprintf("%s: volume must be encrypted", [rc.address])
}
`,
	"network": `deny contains msg if {
	some rc in changes
	rc.type == "aws_security_group_rule"
	rc.change.after.type == "ingress"
	"0.0.0.0/0" in object.get(rc.change.after, "cidr_blocks", [])
	msg := sprintf("%s: public ingress from 0.0.0.0/0", [rc.address])
}

deny contains msg if {
	some rc in changes
	rc.type == "aws_db_instance"
	rc.change.after.publicly_accessible
	msg := sprintf("%s: database must not be publicly accessible", [rc.address])
}
`,
	"waf": `deny contains msg if {
	some rc in changes
	rc.type == "aws_lb"
	not rc.change.after.internal
	not waf_associated
	msg := sprintf("%s: an internet-facing load balancer needs a WAF web ACL", [rc.address])
}

waf_associated if {
	some rc in changes
	rc.type == "aws_wafv2_web_acl_association"
}
`,
}

func starterPolicy(pkg, name string) string {
	rules, ok := starterRules[name]
	if !ok {
		rules = "# Add deny rules here: each message fails the release and is sealed in\n# the signed attestation.\ndeny contains msg if {\n\tfalse\n\tmsg := \"\"\n}\n"
	}
	return fmt.Sprintf(`# Starter policy added by the Ops-release.ai assistant with the drafted
# .oprelease.yml. Every message in deny fails the release; the result is
# sealed as a signed attestation in the bundle. Extend it for the customer.
package %s

import rego.v1

changes contains rc if {
	some ws
	some rc in input.plans[ws].resource_changes
	not "delete" in rc.change.actions
}

%s`, pkg, rules)
}
