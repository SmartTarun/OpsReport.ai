package approval

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"testing"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
)

func signer(t *testing.T) *dsse.Ed25519Signer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return dsse.NewEd25519Signer(priv)
}

func stmt(approver string, d Decision) Statement {
	return Statement{ReleaseID: "rel-1", Commit: "abc", ConfigDigest: "sha256:cfg", Environment: "prod",
		Approver: approver, Decision: d, At: time.Unix(1700000000, 0).UTC()}
}

func TestSignOpen_RoundTrip(t *testing.T) {
	s := signer(t)
	env, err := Sign(stmt("alice", Approve), s)
	if err != nil {
		t.Fatal(err)
	}
	got, err := Open(env, dsse.NewKeyring(s.Verifier()))
	if err != nil {
		t.Fatal(err)
	}
	if got.Approver != "alice" || got.Type != StatementType || got.Decision != Approve {
		t.Fatalf("%+v", got)
	}
}

func TestOpen_RejectsTamperedAndUntrusted(t *testing.T) {
	s, other := signer(t), signer(t)
	env, _ := Sign(stmt("alice", Approve), s)
	if _, err := Open(env, dsse.NewKeyring(other.Verifier())); err == nil {
		t.Fatal("accepted an approval signed by an untrusted key")
	}
	forged, _ := Sign(stmt("mallory", Approve), other)
	env.Payload = forged.Payload // swap payload, keep signature
	if _, err := Open(env, dsse.NewKeyring(s.Verifier())); err == nil {
		t.Fatal("accepted a payload the signature does not cover")
	}
}

func TestSign_RejectsIncompleteStatement(t *testing.T) {
	st := stmt("", Approve)
	if _, err := Sign(st, signer(t)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v", err)
	}
	st = stmt("bob", "maybe")
	if _, err := Sign(st, signer(t)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("err = %v", err)
	}
}

func req(n int) Requirement {
	return Requirement{ReleaseID: "rel-1", Commit: "abc", ConfigDigest: "sha256:cfg", Environment: "prod",
		Required: n, Forbidden: []string{"pusher"}}
}

func TestEvaluate_ThresholdCountsDistinctApprovers(t *testing.T) {
	s := signer(t)
	keys := dsse.NewKeyring(s.Verifier())
	a1, _ := Sign(stmt("alice", Approve), s)
	a2, _ := Sign(stmt("alice", Approve), s) // same person twice
	res := Evaluate([]dsse.Envelope{a1, a2}, keys, req(2))
	if res.Approved || len(res.Approvers) != 1 {
		t.Fatalf("one person approving twice met a 2-person rule: %+v", res)
	}
	b, _ := Sign(stmt("bob", Approve), s)
	res = Evaluate([]dsse.Envelope{a1, a2, b}, keys, req(2))
	if !res.Approved || res.Rejected || len(res.Approvers) != 2 {
		t.Fatalf("%+v", res)
	}
}

func TestEvaluate_IgnoresSelfApprovalWrongBindingAndBadSignatures(t *testing.T) {
	s, other := signer(t), signer(t)
	keys := dsse.NewKeyring(s.Verifier())
	self, _ := Sign(stmt("pusher", Approve), s)
	wrongEnv := stmt("carol", Approve)
	wrongEnv.Environment = "qa"
	we, _ := Sign(wrongEnv, s)
	wrongCfg := stmt("dave", Approve)
	wrongCfg.ConfigDigest = "sha256:other"
	wc, _ := Sign(wrongCfg, s)
	untrusted, _ := Sign(stmt("erin", Approve), other)
	broken, _ := Sign(stmt("frank", Approve), s)
	broken.Signatures[0].Sig = base64.StdEncoding.EncodeToString(make([]byte, 64))

	res := Evaluate([]dsse.Envelope{self, we, wc, untrusted, broken}, keys, req(1))
	if res.Approved || len(res.Approvers) != 0 || len(res.Invalid) != 5 {
		t.Fatalf("%+v", res)
	}
}

func TestEvaluate_AnyRejectionWins(t *testing.T) {
	s := signer(t)
	keys := dsse.NewKeyring(s.Verifier())
	a, _ := Sign(stmt("alice", Approve), s)
	b, _ := Sign(stmt("bob", Approve), s)
	r, _ := Sign(stmt("carol", Reject), s)
	res := Evaluate([]dsse.Envelope{a, b, r}, keys, req(2))
	if res.Approved || !res.Rejected || len(res.Rejecters) != 1 {
		t.Fatalf("%+v", res)
	}
}

func TestEvaluate_ZeroRequiredIsApproved(t *testing.T) {
	if res := Evaluate(nil, dsse.Keyring{}, req(0)); !res.Approved {
		t.Fatalf("%+v", res)
	}
}
