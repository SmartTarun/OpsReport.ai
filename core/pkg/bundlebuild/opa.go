package bundlebuild

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

var ErrUndefined = errors.New("bundlebuild: policy query is undefined (fail closed)")

// Outcome is the decision of one policy query.
type Outcome struct {
	Allowed    bool
	Violations []string
}

// Evaluator evaluates one OPA query against an input document.
type Evaluator interface {
	Eval(ctx context.Context, policyDir, query string, input []byte) (Outcome, error)
}

// OPAEvaluator shells out to `opa eval`. It accepts two query shapes:
//   - a boolean (e.g. data.x.allow): true allows, false denies;
//   - a set/array of strings (e.g. data.x.deny): empty allows, otherwise
//     each string is a violation.
//
// An undefined result or any other shape is an error, which callers treat as
// a denial.
type OPAEvaluator struct {
	Bin    string // default "opa"
	Runner Runner // default ExecRunner
}

func (o OPAEvaluator) Eval(ctx context.Context, policyDir, query string, input []byte) (Outcome, error) {
	bin, r := o.Bin, o.Runner
	if bin == "" {
		bin = "opa"
	}
	if r == nil {
		r = ExecRunner{}
	}
	tmp, err := os.MkdirTemp("", "oprelease-opa-")
	if err != nil {
		return Outcome{}, err
	}
	defer os.RemoveAll(tmp)
	in := filepath.Join(tmp, "input.json")
	if err := os.WriteFile(in, input, 0o600); err != nil {
		return Outcome{}, err
	}
	out, err := r.Run(ctx, "", bin, "eval", "--format", "json", "--bundle", policyDir, "--input", in, query)
	if err != nil {
		return Outcome{}, err
	}
	return ParseOPAResult(out)
}

// ParseOPAResult interprets `opa eval --format json` output.
func ParseOPAResult(out []byte) (Outcome, error) {
	var doc struct {
		Result []struct {
			Expressions []struct {
				Value json.RawMessage `json:"value"`
			} `json:"expressions"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out, &doc); err != nil {
		return Outcome{}, fmt.Errorf("bundlebuild: opa output: %w", err)
	}
	if len(doc.Result) == 0 || len(doc.Result[0].Expressions) == 0 {
		return Outcome{}, ErrUndefined
	}
	v := doc.Result[0].Expressions[0].Value
	var b bool
	if json.Unmarshal(v, &b) == nil {
		if b {
			return Outcome{Allowed: true, Violations: []string{}}, nil
		}
		return Outcome{Allowed: false, Violations: []string{"policy query returned false"}}, nil
	}
	var vs []string
	if err := json.Unmarshal(v, &vs); err != nil || vs == nil {
		return Outcome{}, fmt.Errorf("bundlebuild: opa result must be a boolean or a list of strings, got %s", v)
	}
	sort.Strings(vs)
	return Outcome{Allowed: len(vs) == 0, Violations: vs}, nil
}
