package engagements

import (
	"errors"
	"testing"
)

func TestSummary_StoriesAndAgreements(t *testing.T) {
	s, _ := open(t)
	e, err := s.Create(Engagement{Name: "Orders platform", Customer: "Acme Retail"}, "maya")
	if err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	// A new engagement has empty lists, not nulls, and every status counted.
	sum, err := s.Summary(e.ID)
	must(err)
	if sum.Stories == nil || sum.Agreements == nil || len(sum.StoryCounts) != len(reqStatus) || len(sum.AgreementCounts) != 5 {
		t.Fatalf("empty summary %+v", sum)
	}
	if _, err := s.Summary("nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing engagement: %v", err)
	}

	sow, err := s.AddDocument(e.ID, "sow.md", "sow", []byte("# SOW"), "maya")
	must(err)
	_, err = s.AddDocument(e.ID, "notes.md", "meeting-notes", []byte("notes"), "maya")
	must(err)
	story := func(title, status string) Requirement {
		t.Helper()
		r, err := s.AddRequirement(e.ID, Requirement{Title: title, Priority: "must", Status: status}, "maya")
		must(err)
		return r
	}
	story("proposed", "proposed")
	story("building", "in-progress")
	waiting := story("waiting", "delivered")
	signed := story("signed", "delivered")
	rejected := story("rejected", "delivered")
	forged := story("forged", "delivered")
	for id, decision := range map[string]string{signed.ID: "approve", forged.ID: "approve", rejected.ID: "reject"} {
		_, err := s.SignOffRequirement(e.ID, id, "acme-sponsor", decision, "")
		must(err)
	}
	draft, err := s.AddDeliverable(Deliverable{EngagementID: e.ID, Kind: "golive-plan", Title: "Go-live plan", Content: "plan"}, "maya")
	must(err)

	// Someone edits the store behind the service's back.
	s.mu.Lock()
	r, _ := s.reqLocked(e.ID, forged.ID)
	r.Title = "forged: wording changed after signing"
	s.mu.Unlock()

	sum, err = s.Summary(e.ID)
	must(err)
	if len(sum.Stories) != 6 || sum.StoryCounts["proposed"] != 1 || sum.StoryCounts["in-progress"] != 2 || sum.StoryCounts["delivered"] != 1 || sum.StoryCounts["signed-off"] != 2 {
		t.Fatalf("stories %+v", sum.StoryCounts)
	}
	got := map[string]Agreement{}
	for _, a := range sum.Agreements {
		got[a.ID] = a
	}
	for id, want := range map[string]string{sow.ID: "on-file", waiting.ID: "waiting", draft.ID: "waiting", signed.ID: "signed", rejected.ID: "rejected", forged.ID: "invalid"} {
		if got[id].State != want {
			t.Errorf("%s: state %q, want %q", id, got[id].State, want)
		}
		if n := sum.AgreementCounts[want]; n == 0 {
			t.Errorf("no %s counted", want)
		}
	}
	if len(got) != 6 { // notes and unfinished stories are not agreements
		t.Errorf("agreements %+v", got)
	}
	if a := got[signed.ID]; a.By != "acme-sponsor" || a.At.IsZero() {
		t.Errorf("signer %+v", a)
	}
	if sum.Agreements[0].State != "invalid" || sum.Agreements[1].State != "waiting" {
		t.Errorf("what needs attention comes first: %+v", sum.Agreements)
	}

	// Sent-back work that is delivered again waits for a new decision.
	rejected.Status = "delivered"
	_, err = s.UpdateRequirement(e.ID, rejected.ID, rejected, "maya")
	must(err)
	sum, _ = s.Summary(e.ID)
	for _, a := range sum.Agreements {
		if a.ID == rejected.ID && a.State != "waiting" {
			t.Errorf("redelivered: %+v", a)
		}
	}
}
