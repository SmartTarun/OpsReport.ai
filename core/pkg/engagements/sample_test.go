package engagements

import (
	"errors"
	"testing"
)

func TestSample_CreateExploreDelete(t *testing.T) {
	s, _ := open(t)
	e, err := s.CreateSample("maya")
	if err != nil {
		t.Fatal(err)
	}
	if !e.Sample || len(s.Documents(e.ID)) != 1 || len(s.Requirements(e.ID)) != 4 {
		t.Fatalf("sample not filled: %+v docs=%d reqs=%d", e, len(s.Documents(e.ID)), len(s.Requirements(e.ID)))
	}
	again, err := s.CreateSample("maya")
	if err != nil || again.ID != e.ID || len(s.Requirements(e.ID)) != 4 {
		t.Fatalf("second call should return the same sample: %v", err)
	}
	real, err := s.Create(Engagement{Name: "Real", Customer: "Bank"}, "maya")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteSample(real.ID, "maya"); !errors.Is(err, ErrNotSample) {
		t.Fatalf("real engagement deleted: %v", err)
	}
	if err := s.DeleteSample(e.ID, "maya"); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Get(e.ID); ok || len(s.Requirements(e.ID)) != 0 {
		t.Fatal("sample still there")
	}
	if err := s.VerifyAudit(); err != nil {
		t.Fatalf("audit chain broken after delete: %v", err)
	}
}
