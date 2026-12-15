package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/internal/fixtures"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/bundle"
)

func cli(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := run(context.Background(), args, &out, &errb)
	return code, out.String(), errb.String()
}

func TestUsage(t *testing.T) {
	for _, args := range [][]string{nil, {"nope"}, {"bundle"}, {"bundle", "create"}, {"keygen"}} {
		if code, _, _ := cli(t, args...); code != exitUsage {
			t.Fatalf("%v: exit %d", args, code)
		}
	}
}

func TestKeygenWritesPrivateKeyOnceWithTightPerms(t *testing.T) {
	prefix := filepath.Join(t.TempDir(), "policy")
	if code, out, errs := cli(t, "keygen", "--out", prefix); code != 0 {
		t.Fatalf("exit %d %s %s", code, out, errs)
	}
	if _, err := loadSigner(prefix + ".key"); err != nil {
		t.Fatal(err)
	}
	if _, err := loadKeyring([]string{prefix + ".pub"}); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		fi, _ := os.Stat(prefix + ".key")
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("key mode %v", fi.Mode().Perm())
		}
	}
	if code, _, _ := cli(t, "keygen", "--out", prefix); code != exitErr {
		t.Fatal("keygen must refuse to overwrite an existing key")
	}
}

// writeFixtureBundle seals fixtures.Manifest with the given decisions and
// writes it plus the trusted public key.
func writeFixtureBundle(t *testing.T, deny string) (bundlePath, pubPath string) {
	t.Helper()
	dir := t.TempDir()
	m := fixtures.Manifest()
	d, _ := m.Digest()
	sb := bundle.SealedBundle{Manifest: m}
	for _, p := range m.Policies {
		r := fixtures.AllowResult(p)
		if p.ID == deny {
			r.Decision, r.Violations = bundle.DecisionDeny, []string{"nope"}
		}
		env, err := bundle.AttestPolicy(d, r, fixtures.Signer("policy"))
		if err != nil {
			t.Fatal(err)
		}
		sb.PolicyAttestations = append(sb.PolicyAttestations, env)
	}
	enc, _ := sb.Encode()
	bundlePath, pubPath = filepath.Join(dir, "bundle.json"), filepath.Join(dir, "policy.pub")
	os.WriteFile(bundlePath, enc, 0o644)
	os.WriteFile(pubPath, []byte(fixtures.Signer("policy").PublicKeyHex()+"\n"), 0o644)
	return
}

func TestVerify(t *testing.T) {
	b, pub := writeFixtureBundle(t, "")
	code, out, _ := cli(t, "bundle", "verify", "--bundle", b, "--trust", pub, "--json")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	var v View
	if err := json.Unmarshal([]byte(out), &v); err != nil || !v.Verified || len(v.Policies) != 3 || v.Schema != "oprelease.ai/bundle-view/v1" {
		t.Fatalf("view %+v err %v", v, err)
	}
	if len(v.Policies[0].Signers) != 1 {
		t.Fatal("signers missing from view")
	}

	other := filepath.Join(t.TempDir(), "other.pub")
	os.WriteFile(other, []byte(fixtures.Signer("other").PublicKeyHex()), 0o644)
	if code, _, _ := cli(t, "bundle", "verify", "--bundle", b, "--trust", other); code != exitUnverify {
		t.Fatalf("untrusted key: exit %d", code)
	}
	if code, _, _ := cli(t, "bundle", "verify", "--bundle", b); code != exitUsage {
		t.Fatalf("no --trust: exit %d", code)
	}
}

func TestVerifyViewShowsDenialsForTheUI(t *testing.T) {
	b, pub := writeFixtureBundle(t, "network.no-public-ingress")
	code, out, _ := cli(t, "bundle", "verify", "--bundle", b, "--trust", pub, "--json")
	if code != exitUnverify {
		t.Fatalf("denied bundle must not verify, exit %d", code)
	}
	var v View
	json.Unmarshal([]byte(out), &v)
	found := false
	for _, p := range v.Policies {
		if p.PolicyID == "network.no-public-ingress" && p.Decision == bundle.DecisionDeny && p.Violations[0] == "nope" && p.Error == "" {
			found = true
		}
	}
	if v.Verified || !found {
		t.Fatalf("view must carry the signed deny: %+v", v)
	}
}

func TestVerifyTamperedFile(t *testing.T) {
	b, pub := writeFixtureBundle(t, "")
	raw, _ := os.ReadFile(b)
	raw = bytes.Replace(raw, []byte("release-bot@oprelease.ai"), []byte("mallory@oprelease.ai"), 1)
	os.WriteFile(b, raw, 0o644)
	if code, _, _ := cli(t, "bundle", "verify", "--bundle", b, "--trust", pub); code != exitUnverify {
		t.Fatalf("tampered bundle: exit %d", code)
	}
}
