package qeagent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const acme = "../../../examples/cloud-agent/acme-retail"

func acmeInput(t *testing.T) Input {
	t.Helper()
	var in Input
	rd := func(n string) []byte {
		b, err := os.ReadFile(filepath.Join(acme, n))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	if err := json.Unmarshal(rd("qe-runs.json"), &in.Runs); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(rd("defects.json"), &in.Defects); err != nil {
		t.Fatal(err)
	}
	in.Coverage = &Coverage{Data: string(rd("coverage.lcov"))}
	base := 78.0
	in.BaselineCoverage = &base
	return in
}

var now = func() time.Time { return time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC) }

func TestReviewAcme(t *testing.T) {
	rep, err := (&Agent{Now: now}).Review(context.Background(), acmeInput(t))
	if err != nil {
		t.Fatal(err)
	}
	m := rep.Metrics
	if m.Runs != 4 || m.Tests != 8 || m.Skipped != 1 || len(m.Flaky) != 1 || m.Flaky[0].Name != "checkout.CheckoutTest.applies voucher" {
		t.Fatalf("tests: %+v", m)
	}
	if len(m.FailedTests) != 1 || m.FailedTests[0].Name != "search.SearchTest.filters by price" || m.FailedTests[0].Message != "expected 12 results, got 0" {
		t.Fatalf("failed: %+v", m.FailedTests)
	}
	if m.PassRate != 83.3 { // 5 of 6 non-flaky, non-skipped tests passed
		t.Fatalf("pass rate %v", m.PassRate)
	}
	if *m.Coverage != 76 || *m.CoverageDelta != -2 {
		t.Fatalf("coverage %v delta %v", *m.Coverage, *m.CoverageDelta)
	}
	if m.OpenDefects["critical"] != 1 || m.OpenDefects["high"] != 1 || m.EscapeRate != 40 || m.MTTRHours != 60 || m.Hotspots[0] != "checkout (2 open)" {
		t.Fatalf("defects: %+v", m)
	}
	if rep.Pass || len(rep.Reasons) != 3 || len(m.SlowTests) != 1 {
		t.Fatalf("gate: %v slow %v", rep.Reasons, m.SlowTests)
	}
	if !strings.Contains(rep.Summary, "does not meet") || rep.Model != "" {
		t.Fatalf("summary: %s", rep.Summary)
	}
}

func TestGateCanBeTuned(t *testing.T) {
	in := acmeInput(t)
	in.Gate = Gate{MinPassRate: 80, MaxCoverageDrop: 5, MaxOpenCritical: 1}
	rep, _ := (&Agent{Now: now}).Review(context.Background(), in)
	if !rep.Pass {
		t.Fatalf("tuned gate should pass: %v", rep.Reasons)
	}
}

func TestCoverageFormats(t *testing.T) {
	cases := map[string]float64{
		`<?xml version="1.0"?><coverage line-rate="0.8125" branch-rate="0.5"></coverage>`: 81.3,
		"mode: set\na.go:1.1,2.2 3 1\na.go:3.1,4.2 1 0\n":                                 75,
		"SF:a\nLF:10\nLH:9\nend_of_record\n":                                              90,
	}
	for in, want := range cases {
		got, err := ParseCoverage(Coverage{Data: in})
		if err != nil || got != want {
			t.Errorf("%q: got %v %v want %v", in[:10], got, err, want)
		}
	}
	if _, err := ParseCoverage(Coverage{Data: "junk"}); !errors.Is(err, ErrInput) {
		t.Fatal("junk coverage")
	}
}

func TestJUnitSingleSuiteAndErrors(t *testing.T) {
	rs, err := ParseJUnit(`<testsuite name="s"><testcase name="a"/><testcase name="b"><error message="boom"/></testcase></testsuite>`)
	if err != nil || len(rs) != 2 || rs[0].Name != "s.a" || rs[1].Status != "failed" || rs[1].Message != "boom" {
		t.Fatalf("got %+v %v", rs, err)
	}
	if _, err := ParseJUnit("<oops"); !errors.Is(err, ErrInput) {
		t.Fatal("bad xml")
	}
	if _, err := (&Agent{}).Review(context.Background(), Input{}); !errors.Is(err, ErrInput) {
		t.Fatal("empty input")
	}
}
