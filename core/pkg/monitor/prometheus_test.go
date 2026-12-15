package monitor

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPromThreshold(t *testing.T) {
	val := "0.004"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/query" || r.URL.Query().Get("query") != "err_rate" {
			http.Error(w, "bad", 400)
			return
		}
		w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":[1,"` + val + `"]}]}}`))
	}))
	defer srv.Close()
	max := 0.01
	p := PromThreshold{ProbeName: "errors", URL: srv.URL, Query: "err_rate", Max: &max}
	if err := p.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	val = "0.05"
	if err := p.Check(context.Background()); err == nil || !strings.Contains(err.Error(), "above the maximum") {
		t.Fatalf("err=%v", err)
	}
	val = "NaN?"
	if err := p.Check(context.Background()); err == nil {
		t.Fatal("bad value accepted")
	}
	// spec validation and wiring
	s := HealthSpec{Probes: []ProbeSpec{{Name: "p", Type: "prometheus", URL: srv.URL, Query: "q"}}}.WithDefaults()
	if err := s.Validate(); err == nil {
		t.Fatal("prometheus probe without bounds accepted")
	}
	s.Probes[0].Max = &max
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	if ps := s.Build(Env{}); len(ps) != 1 || ps[0].Type() != "prometheus" {
		t.Fatalf("%+v", ps)
	}
}
