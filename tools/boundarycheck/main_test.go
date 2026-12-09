package main

import (
	"strings"
	"testing"
)

func TestBoundary(t *testing.T) {
	cases := []struct {
		dir  string
		want string // substring of the single expected violation; "" = clean
	}{
		{"testdata/good", ""},
		{"testdata/core_imports_ent", "core must not import enterprise"},
		{"testdata/ent_imports_internal", "enterprise may only import core/pkg"},
		{"testdata/core_requires_ent", "core/go.mod must not require enterprise"},
	}
	for _, c := range cases {
		t.Run(c.dir, func(t *testing.T) {
			v, err := Check(c.dir)
			if err != nil {
				t.Fatal(err)
			}
			if c.want == "" {
				if len(v) != 0 {
					t.Fatalf("unexpected violations: %v", v)
				}
				return
			}
			if len(v) != 1 || !strings.Contains(v[0], c.want) {
				t.Fatalf("want one violation containing %q, got %v", c.want, v)
			}
		})
	}
}
