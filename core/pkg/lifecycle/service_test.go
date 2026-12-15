package lifecycle

import (
	"crypto/ed25519"
	"encoding/json"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
)

// A fresh install has nothing to approve: lists must encode as [], not null,
// because the console iterates them.
func TestEmptyListsEncodeAsArrays(t *testing.T) {
	_, priv, _ := ed25519.GenerateKey(nil)
	sg := dsse.NewEd25519Signer(priv)
	s, err := Open(t.TempDir(), Example(), sg, dsse.NewKeyring(sg.Verifier()))
	if err != nil {
		t.Fatal(err)
	}
	for name, v := range map[string]any{"inbox": s.Inbox("alice"), "deployments": s.Deployments(nil), "releases": s.Releases(), "overview": s.Overview()} {
		if b, _ := json.Marshal(v); string(b) != "[]" {
			t.Errorf("%s encodes as %s", name, b)
		}
	}
}
