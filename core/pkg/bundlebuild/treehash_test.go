package bundlebuild_test

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/bundlebuild"
)

func TestDirDigestDeterministicAndCRLFInvariant(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	write(t, filepath.Join(a, "main.tf"), "x = 1\ny = 2\n")
	write(t, filepath.Join(a, "mod/vars.tf"), "v\n")
	write(t, filepath.Join(b, "mod/vars.tf"), "v\r\n")
	write(t, filepath.Join(b, "main.tf"), "x = 1\r\ny = 2\r\n")
	da, err := bundlebuild.DirDigest(a, nil)
	if err != nil {
		t.Fatal(err)
	}
	db, _ := bundlebuild.DirDigest(b, nil)
	if da != db {
		t.Fatalf("CRLF changed digest: %s vs %s", da, db)
	}
	write(t, filepath.Join(b, "main.tf"), "x = 2\n")
	if dc, _ := bundlebuild.DirDigest(b, nil); dc == da {
		t.Fatal("content change did not change digest")
	}
}

func TestDirDigestPathIsPartOfDigest(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	write(t, filepath.Join(a, "a.tf"), "same")
	write(t, filepath.Join(b, "b.tf"), "same")
	da, _ := bundlebuild.DirDigest(a, nil)
	db, _ := bundlebuild.DirDigest(b, nil)
	if da == db {
		t.Fatal("renaming a file must change the digest")
	}
}

func TestConfigRootHashIgnoresNonConfigAndHiddenDirs(t *testing.T) {
	d := t.TempDir()
	write(t, filepath.Join(d, "main.tf"), "a")
	before, err := bundlebuild.ConfigRootHash(d)
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(d, "plan.bin"), "binary plan")
	write(t, filepath.Join(d, "README.md"), "docs")
	write(t, filepath.Join(d, ".terraform/modules/x/main.tf"), "provider cache")
	if after, _ := bundlebuild.ConfigRootHash(d); after != before {
		t.Fatal("non-config files or .terraform changed the config root hash")
	}
	write(t, filepath.Join(d, ".terraform.lock.hcl"), "providers")
	if after, _ := bundlebuild.ConfigRootHash(d); after == before {
		t.Fatal(".terraform.lock.hcl must be part of the config root hash")
	}
}

func TestDirDigestEmptyAndSymlink(t *testing.T) {
	if _, err := bundlebuild.DirDigest(t.TempDir(), nil); err == nil {
		t.Fatal("empty dir must be an error")
	}
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	d := t.TempDir()
	write(t, filepath.Join(d, "real.tf"), "a")
	if err := os.Symlink(filepath.Join(d, "real.tf"), filepath.Join(d, "link.tf")); err != nil {
		t.Fatal(err)
	}
	if _, err := bundlebuild.DirDigest(d, nil); err == nil {
		t.Fatal("symlink must be rejected")
	}
}

func TestConfigRootHashCoversVendoredModules(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, ".modules", "vpc"), 0o755)
	os.MkdirAll(filepath.Join(dir, ".terraform"), 0o755)
	os.WriteFile(filepath.Join(dir, "main.tf"), []byte("module \"vpc\" { source = \"./.modules/vpc\" }\n"), 0o644)
	os.WriteFile(filepath.Join(dir, ".modules", "vpc", "main.tf"), []byte("# v1\n"), 0o644)
	os.WriteFile(filepath.Join(dir, ".terraform", "x.tf"), []byte("# tooling\n"), 0o644)
	a, _ := bundlebuild.ConfigRootHash(dir)
	os.WriteFile(filepath.Join(dir, ".terraform", "x.tf"), []byte("# changed tooling\n"), 0o644)
	if b, _ := bundlebuild.ConfigRootHash(dir); a != b {
		t.Fatal(".terraform changed the hash")
	}
	os.WriteFile(filepath.Join(dir, ".modules", "vpc", "main.tf"), []byte("# v2\n"), 0o644)
	if c, _ := bundlebuild.ConfigRootHash(dir); a == c {
		t.Fatal("vendored module change not covered by the config root hash")
	}
}
