package bundlebuild

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// DirDigest returns a deterministic "sha256:<hex>" over the files under dir
// that include accepts (nil = all). Hidden directories (.git, .terraform, ...)
// are skipped, symlinks are rejected rather than followed, and CRLF is
// normalised to LF so a Windows checkout hashes the same as Linux CI.
//
// Encoding: for each file in byte order of its slash path,
// "<relpath>\x00<sha256hex(content)>\n"; the digest is sha256 of that list.
func DirDigest(dir string, include func(rel string) bool) (string, error) {
	type entry struct{ rel, sum string }
	var entries []entry
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == dir {
			return nil
		}
		if d.IsDir() {
			// Hidden directories (.terraform, .git) are tooling, except
			// .modules: catalog modules vendored by the pipeline are part
			// of the configuration and must be pinned by the hash.
			if strings.HasPrefix(d.Name(), ".") && d.Name() != VendorDir {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if include != nil && !include(rel) {
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("bundlebuild: %s is a symlink; refusing to hash", rel)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		s := sha256.Sum256(bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n")))
		entries = append(entries, entry{rel, hex.EncodeToString(s[:])})
		return nil
	})
	if err != nil {
		return "", err
	}
	if len(entries) == 0 {
		return "", fmt.Errorf("bundlebuild: no files to hash under %s", dir)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].rel < entries[j].rel })
	h := sha256.New()
	for _, e := range entries {
		fmt.Fprintf(h, "%s\x00%s\n", e.rel, e.sum)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

// VendorDir is where pipelines vendor catalog modules inside a workspace.
const VendorDir = ".modules"

// IsTerraformConfig selects the files that define a Terraform root module:
// *.tf, *.tf.json, *.tfvars, *.tfvars.json and .terraform.lock.hcl.
func IsTerraformConfig(rel string) bool {
	base := rel[strings.LastIndex(rel, "/")+1:]
	if base == ".terraform.lock.hcl" {
		return true
	}
	for _, ext := range []string{".tf", ".tf.json", ".tfvars", ".tfvars.json"} {
		if strings.HasSuffix(base, ext) {
			return true
		}
	}
	return false
}

// ConfigRootHash is DirDigest restricted to Terraform configuration files.
func ConfigRootHash(dir string) (string, error) { return DirDigest(dir, IsTerraformConfig) }

// FileDigest is sha256 of the exact bytes of path (no normalisation), the same
// digest tfapply.VerifyPlanDigest checks at apply time.
func FileDigest(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return digestBytes(b), nil
}

func digestBytes(b []byte) string {
	s := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(s[:])
}
