package bundlebuild_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/bundlebuild"
)

func TestParseOPAResult(t *testing.T) {
	wrap := func(v string) []byte {
		return []byte(`{"result":[{"expressions":[{"value":` + v + `,"text":"q","location":{"row":1,"col":1}}]}]}`)
	}
	cases := []struct {
		name string
		out  []byte
		want bundlebuild.Outcome
		err  bool
	}{
		{"allow bool", wrap("true"), bundlebuild.Outcome{Allowed: true, Violations: []string{}}, false},
		{"deny bool", wrap("false"), bundlebuild.Outcome{Allowed: false, Violations: []string{"policy query returned false"}}, false},
		{"empty deny set", wrap("[]"), bundlebuild.Outcome{Allowed: true, Violations: []string{}}, false},
		{"violations sorted", wrap(`["z","a"]`), bundlebuild.Outcome{Allowed: false, Violations: []string{"a", "z"}}, false},
		{"undefined", []byte(`{}`), bundlebuild.Outcome{}, true},
		{"number", wrap("3"), bundlebuild.Outcome{}, true},
		{"object", wrap(`{"allow":true}`), bundlebuild.Outcome{}, true},
		{"garbage", []byte("not json"), bundlebuild.Outcome{}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := bundlebuild.ParseOPAResult(c.out)
			if (err != nil) != c.err {
				t.Fatalf("err = %v", err)
			}
			if !c.err && !reflect.DeepEqual(got, c.want) {
				t.Fatalf("got %+v want %+v", got, c.want)
			}
		})
	}
	if _, err := bundlebuild.ParseOPAResult([]byte(`{"result":[]}`)); !errors.Is(err, bundlebuild.ErrUndefined) {
		t.Fatalf("undefined must be ErrUndefined, got %v", err)
	}
}

type recRunner struct{ args []string }

func (r *recRunner) Run(_ context.Context, _, name string, args ...string) ([]byte, error) {
	r.args = append([]string{name}, args...)
	return []byte(`{"result":[{"expressions":[{"value":[]}]}]}`), nil
}

func TestOPAEvaluatorInvocation(t *testing.T) {
	r := &recRunner{}
	out, err := bundlebuild.OPAEvaluator{Runner: r}.Eval(context.Background(), "/p", "data.x.deny", []byte(`{}`))
	if err != nil || !out.Allowed {
		t.Fatalf("out=%+v err=%v", out, err)
	}
	got := strings.Join(r.args, " ")
	if !strings.HasPrefix(got, "opa eval --format json --bundle /p --input ") || !strings.HasSuffix(got, " data.x.deny") {
		t.Fatalf("unexpected invocation %q", got)
	}
}
