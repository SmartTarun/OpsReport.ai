package intoto

import (
	"crypto/ed25519"
	"crypto/sha256"
	"errors"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/canonical"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
)

func key() *dsse.Ed25519Signer {
	seed := sha256.Sum256([]byte("intoto-test"))
	return dsse.NewEd25519Signer(ed25519.NewKeyFromSeed(seed[:]))
}

var subj = Subject{Name: "x", Digest: map[string]string{"sha256": "ab"}}

type pred struct {
	A string `json:"a"`
}

func TestStatement_RoundTrip(t *testing.T) {
	s := key()
	env, err := SignStatement(subj, "p/v1", pred{A: "1"}, s)
	if err != nil {
		t.Fatal(err)
	}
	var out pred
	if _, err := VerifyStatement(env, dsse.NewKeyring(s.Verifier()), 1, subj, "p/v1", &out); err != nil || out.A != "1" {
		t.Fatalf("%v %+v", err, out)
	}
}

func TestStatement_Rejections(t *testing.T) {
	s := key()
	keys := dsse.NewKeyring(s.Verifier())
	sign := func(st Statement) dsse.Envelope {
		b, _ := canonical.Marshal(st)
		e, _ := dsse.Sign(PayloadType, b, s)
		return e
	}
	good := Statement{Type: StatementType, Subject: []Subject{subj}, PredicateType: "p/v1", Predicate: []byte(`{"a":"1"}`)}
	cases := map[string]struct {
		mut  func(*Statement)
		want error
	}{
		"wrong _type":     {func(s *Statement) { s.Type = "https://in-toto.io/Statement/v0.1" }, ErrStatementType},
		"wrong predicate": {func(s *Statement) { s.PredicateType = "p/v2" }, ErrPredicateType},
		"other digest":    {func(s *Statement) { s.Subject = []Subject{{Name: "x", Digest: map[string]string{"sha256": "cd"}}} }, ErrSubject},
		"extra digest alg": {func(s *Statement) {
			s.Subject = []Subject{{Name: "x", Digest: map[string]string{"sha256": "ab", "md5": "00"}}}
		}, ErrSubject},
		"two subjects": {func(s *Statement) { s.Subject = append(s.Subject, subj) }, ErrSubject},
		"no subjects":  {func(s *Statement) { s.Subject = nil }, ErrSubject},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			st := good
			c.mut(&st)
			var out pred
			if _, err := VerifyStatement(sign(st), keys, 1, subj, "p/v1", &out); !errors.Is(err, c.want) {
				t.Fatalf("got %v want %v", err, c.want)
			}
		})
	}
	t.Run("unknown predicate field", func(t *testing.T) {
		st := good
		st.Predicate = []byte(`{"a":"1","admin":true}`)
		var out pred
		if _, err := VerifyStatement(sign(st), keys, 1, subj, "p/v1", &out); err == nil {
			t.Fatal("unknown predicate field accepted")
		}
	})
}
