package dsse

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"testing"
)

func testSigner(label string) *Ed25519Signer {
	seed := sha256.Sum256([]byte(label))
	return NewEd25519Signer(ed25519.NewKeyFromSeed(seed[:]))
}

func TestPAE_SpecVector(t *testing.T) {
	// Example from the DSSE v1 protocol specification.
	got := string(PAE("http://example.com/HelloWorld", []byte("hello world")))
	want := "DSSEv1 29 http://example.com/HelloWorld 11 hello world"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestSignVerify_RoundTrip(t *testing.T) {
	s := testSigner("a")
	env, err := Sign("application/test", []byte("payload"), s)
	if err != nil {
		t.Fatal(err)
	}
	got, ids, err := Verify(env, "application/test", NewKeyring(s.Verifier()), 1)
	if err != nil || string(got) != "payload" || len(ids) != 1 || ids[0] != s.KeyID() {
		t.Fatalf("verify failed: %v %q %v", err, got, ids)
	}
}

func TestSign_IsDeterministic(t *testing.T) {
	s := testSigner("a")
	a, _ := Sign("t", []byte("p"), s)
	b, _ := Sign("t", []byte("p"), s)
	if a.Signatures[0].Sig != b.Signatures[0].Sig {
		t.Fatal("ed25519 signatures must be deterministic for golden vectors")
	}
}

func TestVerify_Tamper(t *testing.T) {
	s := testSigner("a")
	keys := NewKeyring(s.Verifier())
	good, _ := Sign("application/test", []byte("payload"), s)

	tests := []struct {
		name   string
		mutate func(e *Envelope)
		want   error
	}{
		{"payload changed", func(e *Envelope) { e.Payload = base64.StdEncoding.EncodeToString([]byte("payloaD")) }, ErrThresholdNotMet},
		{"payloadType swapped", func(e *Envelope) { e.PayloadType = "application/other" }, ErrPayloadType},
		{"signature flipped", func(e *Envelope) {
			sig, _ := base64.StdEncoding.DecodeString(e.Signatures[0].Sig)
			sig[0] ^= 1
			e.Signatures[0].Sig = base64.StdEncoding.EncodeToString(sig)
		}, ErrThresholdNotMet},
		{"keyid relabelled to untrusted", func(e *Envelope) { e.Signatures[0].KeyID = "sha256:00" }, ErrThresholdNotMet},
		{"signatures stripped", func(e *Envelope) { e.Signatures = nil }, ErrNoSignatures},
		{"payload not base64", func(e *Envelope) { e.Payload = "!!" }, ErrMalformedPayload},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := good
			e.Signatures = append([]Signature(nil), good.Signatures...)
			tc.mutate(&e)
			wantType := "application/test"
			if _, _, err := Verify(e, wantType, keys, 1); !errors.Is(err, tc.want) {
				t.Fatalf("got %v want %v", err, tc.want)
			}
		})
	}
}

func TestVerify_UntrustedSignerRejected(t *testing.T) {
	attacker := testSigner("attacker")
	env, _ := Sign("t", []byte("p"), attacker)
	if _, _, err := Verify(env, "t", NewKeyring(testSigner("a").Verifier()), 1); !errors.Is(err, ErrThresholdNotMet) {
		t.Fatalf("got %v", err)
	}
}

func TestVerify_ThresholdCountsDistinctKeysOnly(t *testing.T) {
	a, b := testSigner("a"), testSigner("b")
	keys := NewKeyring(a.Verifier(), b.Verifier())
	env, _ := Sign("t", []byte("p"), a)
	env.Signatures = append(env.Signatures, env.Signatures[0]) // same key twice
	if _, _, err := Verify(env, "t", keys, 2); !errors.Is(err, ErrThresholdNotMet) {
		t.Fatalf("duplicate signature must not satisfy threshold 2: %v", err)
	}
	env2, _ := Sign("t", []byte("p"), a, b)
	if _, ids, err := Verify(env2, "t", keys, 2); err != nil || len(ids) != 2 {
		t.Fatalf("2-of-2 failed: %v %v", err, ids)
	}
}
