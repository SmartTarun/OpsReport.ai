//go:build integration

package main

import "testing"

// The real repository must be clean.
func TestRepositoryBoundary(t *testing.T) {
	v, err := Check("../..")
	if err != nil {
		t.Fatal(err)
	}
	if len(v) > 0 {
		t.Fatalf("boundary violations: %v", v)
	}
}
