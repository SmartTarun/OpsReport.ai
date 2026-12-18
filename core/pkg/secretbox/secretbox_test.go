package secretbox

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func testBox(t *testing.T, b byte) *Box {
	t.Helper()
	box, err := New(bytes.Repeat([]byte{b}, KeySize))
	if err != nil {
		t.Fatal(err)
	}
	return box
}

func TestSealOpen(t *testing.T) {
	b := testBox(t, 1)
	s1, err := b.Seal("conn-1/password", "hunter2")
	if err != nil {
		t.Fatal(err)
	}
	s2, _ := b.Seal("conn-1/password", "hunter2")
	if s1 == s2 || bytes.Contains([]byte(s1), []byte("hunter2")) {
		t.Fatal("sealing must be randomised and must hide the value")
	}
	if got, err := b.Open("conn-1/password", s1); err != nil || got != "hunter2" {
		t.Fatalf("%q %v", got, err)
	}
}

func TestOpen_RefusesMovedTamperedOrForeignSecrets(t *testing.T) {
	b := testBox(t, 1)
	s, _ := b.Seal("conn-1/password", "hunter2")
	raw := []byte(s)
	raw[len(raw)-3] ^= 1
	for name, f := range map[string]func() (string, error){
		"moved to another record": func() (string, error) { return b.Open("conn-2/password", s) },
		"tampered":                func() (string, error) { return b.Open("conn-1/password", string(raw)) },
		"other key":               func() (string, error) { return testBox(t, 2).Open("conn-1/password", s) },
		"not sealed":              func() (string, error) { return b.Open("conn-1/password", "hunter2") },
		"short":                   func() (string, error) { return b.Open("conn-1/password", "v1.AAAA") },
	} {
		if got, err := f(); !errors.Is(err, ErrOpen) || got != "" {
			t.Errorf("%s: %q %v", name, got, err)
		}
	}
}

func TestLoadOrCreateKey_StableAndStrict(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "secrets.key")
	k1, err := LoadOrCreateKey(p)
	if err != nil || len(k1) != KeySize {
		t.Fatalf("%d %v", len(k1), err)
	}
	k2, err := LoadOrCreateKey(p)
	if err != nil || !bytes.Equal(k1, k2) {
		t.Fatalf("key changed between starts: %v", err)
	}
	// A damaged key must stop the server, never be silently replaced:
	// replacing it would make every stored secret unreadable.
	if err := os.WriteFile(p, []byte("oops"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateKey(p); err == nil {
		t.Fatal("damaged key accepted")
	}
	if _, err := ParseKey("abcd"); err == nil {
		t.Fatal("short key accepted")
	}
}
