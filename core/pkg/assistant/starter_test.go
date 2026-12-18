package assistant

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const starterPipeline = `version: 1
name: payments
workspaces:
  - name: network
    dir: infra/network
  - name: app
    dir: infra/app
    dependsOn: [network]
policies:
  dir: policies
  rules:
    - id: security.baseline
      category: security
      query: data.oprelease.security.deny
    - id: security.encryption-at-rest
      category: security
      query: data.oprelease.encryption.deny
    - id: network.no-public-exposure
      category: network
      query: data.oprelease.network.deny
    - id: network.waf-in-front
      category: network
      query: data.oprelease.waf.deny
    - id: custom.rule
      category: security
      query: data.oprelease.custom.deny
monitoring:
  probes:
    - name: Service health
      type: http
      url: https://payments.example.com/healthz
`

func TestStarterFiles(t *testing.T) {
	none := func(string, string) bool { return false }
	st, err := StarterFiles(starterPipeline, none)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"infra/network/main.tf", "infra/app/main.tf", "policies/security.rego", "policies/encryption.rego",
		"policies/network.rego", "policies/waf.rego", "policies/custom.rego"} {
		if st[want] == "" {
			t.Errorf("missing starter %s (got %v)", want, keys(st))
		}
	}
	if !strings.Contains(st["policies/waf.rego"], "package oprelease.waf") || !strings.Contains(st["infra/app/main.tf"], `backend "s3" {}`) {
		t.Fatalf("starter content:\n%s\n%s", st["policies/waf.rego"], st["infra/app/main.tf"])
	}
	if n := StarterNote(st); !strings.Contains(n, "infra/app/main.tf") || !strings.Contains(n, "replace them") {
		t.Fatalf("note: %s", n)
	}

	// What the repository already has is left alone.
	st, _ = StarterFiles(starterPipeline, func(dir, suffix string) bool { return dir == "infra/app" || dir == "policies" })
	if len(st) != 1 || st["infra/network/main.tf"] == "" {
		t.Fatalf("with existing files: %v", keys(st))
	}
	if StarterNote(nil) != "" {
		t.Fatal("note for no starters")
	}

	// The policies parse and evaluate to no denials on an empty plan.
	opa, err := exec.LookPath("opa")
	if err != nil {
		t.Skip("opa not installed")
	}
	st, _ = StarterFiles(starterPipeline, none)
	dir := t.TempDir()
	for p, c := range st {
		if strings.HasSuffix(p, ".rego") {
			if err := os.WriteFile(filepath.Join(dir, filepath.Base(p)), []byte(c), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	in := filepath.Join(t.TempDir(), "input.json")
	os.WriteFile(in, []byte(`{"plans":{"app":{"resource_changes":[{"address":"aws_db_instance.db","type":"aws_db_instance","change":{"actions":["create"],"after":{"storage_encrypted":false,"publicly_accessible":true}}}]}}}`), 0o600)
	out, err := exec.Command(opa, "eval", "-f", "raw", "-b", dir, "-i", in, "count(data.oprelease.encryption.deny) + count(data.oprelease.network.deny) + count(data.oprelease.custom.deny)").CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "2" {
		t.Fatalf("opa eval: %v %s", err, out)
	}
}

func keys(m map[string]string) []string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	return ks
}

// The starter module is formatted and valid Terraform.
func TestStarterModuleIsValidTerraform(t *testing.T) {
	tf, err := exec.LookPath("terraform")
	if err != nil {
		t.Skip("terraform not installed")
	}
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "main.tf"), []byte(starterModule("payments", "app")), 0o600)
	for _, args := range [][]string{{"fmt", "-check"}, {"init", "-backend=false", "-input=false", "-no-color"}, {"validate", "-no-color"}} {
		cmd := exec.Command(tf, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "CHECKPOINT_DISABLE=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("terraform %v: %v\n%s", args, err, out)
		}
	}
}
