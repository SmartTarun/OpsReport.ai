package modules

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=p", "GIT_AUTHOR_EMAIL=p@x", "GIT_COMMITTER_NAME=p", "GIT_COMMITTER_EMAIL=p@x")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}

func catalog(t *testing.T) Catalog {
	t.Helper()
	w := t.TempDir()
	gitRun(t, w, "init", "-q", "-b", "main")
	write := func(p, s string) {
		os.MkdirAll(filepath.Join(w, filepath.Dir(p)), 0o755)
		os.WriteFile(filepath.Join(w, p), []byte(s), 0o644)
	}
	write("vpc/README.md", "# VPC\n\nA VPC with public and private subnets.\n")
	write("vpc/variables.tf", `variable "name" {
  type        = string
  description = "Name prefix"
}

variable "cidr" {
  type    = string
  default = "10.0.0.0/16"
  validation {
    condition     = can(cidrhost(var.cidr, 0))
    error_message = "must be a CIDR"
  }
}

variable "azs" {
  type = list(string)
  default = [
    "a",
    "b",
  ]
}
`)
	write("vpc/outputs.tf", "output \"vpc_id\" { value = \"x\" }\n")
	gitRun(t, w, "add", ".")
	gitRun(t, w, "commit", "-qm", "vpc 1.0.0")
	gitRun(t, w, "tag", "-a", "vpc/v1.0.0", "-m", "vpc 1.0.0")
	write("vpc/main.tf", "# v1.1\n")
	write("bucket/main.tf", "variable \"name\" {}\n")
	gitRun(t, w, "add", ".")
	gitRun(t, w, "commit", "-qm", "more")
	gitRun(t, w, "tag", "vpc/v1.10.0")
	gitRun(t, w, "tag", "vpc/v1.2.0")
	gitRun(t, w, "tag", "bucket/v0.1.0")
	gitRun(t, w, "tag", "not-a-module-tag")
	return Catalog{Repo: w}
}

func TestListDescribesModules(t *testing.T) {
	c := catalog(t)
	ctx := context.Background()
	ms, err := c.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 2 || ms[1].Name != "vpc" {
		t.Fatalf("%+v", ms)
	}
	vpc := ms[1]
	if vpc.Latest != "1.10.0" || len(vpc.Versions) != 3 || vpc.Versions[2].Version != "1.0.0" {
		t.Fatalf("versions %+v", vpc.Versions)
	}
	if vpc.Description != "A VPC with public and private subnets." {
		t.Fatalf("description %q", vpc.Description)
	}
	if len(vpc.Inputs) != 3 || vpc.Inputs[0].Name != "name" || !vpc.Inputs[0].Required || vpc.Inputs[0].Description != "Name prefix" {
		t.Fatalf("inputs %+v", vpc.Inputs)
	}
	for _, in := range vpc.Inputs[1:] {
		if in.Required {
			t.Errorf("%s should be optional: %+v", in.Name, in)
		}
	}
	if len(vpc.Outputs) != 1 || vpc.Outputs[0] != "vpc_id" {
		t.Fatalf("outputs %v", vpc.Outputs)
	}
	if empty, err := (Catalog{Repo: filepath.Join(t.TempDir(), "none")}).List(ctx); err != nil || len(empty) != 0 {
		t.Fatalf("missing catalog: %v %v", empty, err)
	}
}

func TestVendorPinsExactVersion(t *testing.T) {
	c := catalog(t)
	ctx := context.Background()
	dest := filepath.Join(t.TempDir(), "ws", ".modules", "vpc")
	os.MkdirAll(dest, 0o755)
	os.WriteFile(filepath.Join(dest, "stale.tf"), []byte("x"), 0o644)
	v, err := c.Vendor(ctx, "vpc", "1.0.0", dest)
	if err != nil {
		t.Fatal(err)
	}
	if v.Tag != "vpc/v1.0.0" || len(v.Commit) != 40 {
		t.Fatalf("%+v", v)
	}
	if _, err := os.Stat(filepath.Join(dest, "variables.tf")); err != nil {
		t.Fatal(err)
	}
	for _, gone := range []string{"main.tf", "stale.tf"} { // main.tf only exists from 1.2.0
		if _, err := os.Stat(filepath.Join(dest, gone)); err == nil {
			t.Errorf("%s should not be vendored", gone)
		}
	}
	if _, err := c.Vendor(ctx, "vpc", "9.9.9", dest); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing version: %v", err)
	}
	for _, bad := range [][2]string{{"vpc", "latest"}, {"vpc", "^1.0"}, {"../x", "1.0.0"}} {
		if _, err := c.Resolve(ctx, bad[0], bad[1]); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}
