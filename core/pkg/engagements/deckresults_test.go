package engagements

import (
	"strings"
	"testing"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/deck"
)

func deckText(d deck.Deck) string {
	var b strings.Builder
	for _, s := range d.Slides {
		for _, el := range s.Elements {
			if el.Text != nil {
				for _, p := range el.Text.Paras {
					b.WriteString(p.Text + "\n")
				}
			}
			if el.Table != nil {
				for _, r := range el.Table.Rows {
					b.WriteString(strings.Join(r, " | ") + "\n")
				}
			}
		}
		b.WriteString(s.Notes + "\n")
	}
	return b.String()
}

// The hand-over deck says who people are, what the system delivered and
// the agreed hypercare, not login names and placeholders.
func TestHandoverDeckUsesNamesResultsAndHandover(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	e := Engagement{ID: "e1", Name: "Lease operations", Customer: "Harbourline", Stage: "hypercare", Team: []string{"maya"}, Sponsors: []string{"harbour-sponsor"},
		Environments: []string{"dev", "prod"}, Handover: &Handover{Hypercare: "4 weeks, weekdays 8-18, leasing-support@example.test", Owners: []string{"Lease engine: Finance systems"}}}
	at := now.Add(-time.Hour)
	reqs := []Requirement{{ID: "req-1", Title: "Rent roll", Priority: "must", Status: "signed-off", SignOff: &SignOff{Decision: "approve", By: "harbour-sponsor", At: at}}}
	in := DeckInput{Names: map[string]string{"harbour-sponsor": "Jordan Hale", "maya": "Maya Patel"},
		Results: []DeckResult{{Label: "Monthly rent", Value: "470,310.87", Source: "acme/lease-engine rel-1 in prod"}, {Label: "Security score (prod)", Value: "92/100"}}}
	d, _, err := BuildDeck("handover", e, reqs, nil, nil, in, "maya", now)
	if err != nil {
		t.Fatal(err)
	}
	txt := deckText(d)
	for _, want := range []string{"Signed by Jordan Hale", "470,310.87", "Monthly rent", "4 weeks, weekdays 8-18", "Lease engine: Finance systems", "Sponsor: Jordan Hale", "acme/lease-engine rel-1"} {
		if !strings.Contains(txt, want) {
			t.Errorf("deck lacks %q", want)
		}
	}
	for _, bad := range []string{"Signed by harbour-sponsor", "Hypercare: how to reach us, and for how long."} {
		if strings.Contains(txt, bad) {
			t.Errorf("deck still says %q", bad)
		}
	}
	// Without hand-over details the slide asks for them instead of
	// pretending.
	e.Handover = nil
	d, _, _ = BuildDeck("handover", e, reqs, nil, nil, DeckInput{}, "maya", now)
	if txt := deckText(d); !strings.Contains(txt, "add it to the engagement") {
		t.Error("missing hand-over details are not called out")
	}
}
