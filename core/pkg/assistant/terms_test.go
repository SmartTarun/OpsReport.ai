package assistant

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
)

const leaseText = `Office Lease - Harbour Point Tower, Suite 0401
Landlord: Harbourline Properties. Tenant: Northwind Analytics, Inc. (fictional)
1. Premises. Suite 0401, Harbour Point Tower, 18,500 rentable square feet.
2. Term. Commencing March 1, 2021 and expiring February 28, 2031.
3. Base Rent. $42.00 per rentable square foot per year, payable monthly.
5. Renewal Option. One option to renew for five (5) years, by written notice at least twelve (12) months before the Expiration Date.
6. Operating Expenses (CAM). Tenant pays its Proportionate Share (18,500 / 120,000 = 15.417%) of Common Area Maintenance costs. Controllable CAM may not increase by more than five percent (5%) over the prior calendar year.`

const brdText = `Harbourline Properties - Business Requirements
Goals
BR-2 Rent roll: a monthly rent roll with escalations applied (fixed percentage, fixed step per square foot, or CPI). Figures must match the lease to the cent.
BR-4 Critical dates: renewal notice deadlines and expiries with alerts at 12 and 6 months. No renewal option may lapse unnoticed again.
NFR-2 Availability 99.5% per month. RTO of 8 hours and RPO of 1 hour.`

const sowText = "# SOW\n\n## Scope\n1. Build the lease engine: rent roll with escalations.\n\n## Acceptance\n- The rent roll matches the hand-checked figures for at least 5 sample leases to the cent.\n- Production changes need two approvals, never the author.\n"

func TestWrongCAMFigureIsCorrectedFromTheClause(t *testing.T) {
	a, e := setup(t)
	a.Eng.AddDocument(e.ID, "lease-northwind.txt", "contract", []byte(leaseText), "tarun")
	// the mistake from the leasing trial: the share given as the cap
	f := &fakeOllama{replies: []string{"Northwind's CAM cap is 15.417% [D1].", "Northwind's CAM cap is 15.417% [D1]."}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	a.LLM = Ollama{URL: srv.URL, Model: "llama3.1:8b"}
	m, err := a.Ask(context.Background(), e.ID, "maya", "What is the CAM cap for Northwind?")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(m.Text, "Checked against the contract: CAM cap for Northwind Analytics, Inc.: 5% a year") ||
		!strings.Contains(m.Text, "may not increase by more than five percent (5%)") {
		t.Fatalf("answer not corrected:\n%s", m.Text)
	}
	sys := f.got[0][0].Content
	for _, want := range []string{"CONTRACT TERMS", "lease-northwind.txt, CAM cap: 5% a year", "lease-northwind.txt, CAM share: 15.417%", "never give one for the other"} {
		if !strings.Contains(sys, want) {
			t.Errorf("context lacks %q", want)
		}
	}
	var labels []string
	for _, s := range m.Sources {
		labels = append(labels, s.Label)
	}
	if !strings.Contains(strings.Join(labels, ","), "C1") {
		t.Errorf("contract terms are not listed as sources: %v", labels)
	}
	// a right answer is left alone
	f.replies = []string{"Northwind's controllable CAM may rise at most 5% a year [C9]."}
	m, _ = a.Ask(context.Background(), e.ID, "maya", "What is the CAM cap for Northwind?")
	if strings.Contains(m.Text, "Checked against the contract") {
		t.Fatalf("a correct answer got a correction:\n%s", m.Text)
	}
	// the deadline is worked out, not left to the model
	f.replies = []string{"Northwind must give notice 12 months before expiry."}
	m, _ = a.Ask(context.Background(), e.ID, "maya", "By when must Northwind send its renewal notice?")
	if !strings.Contains(m.Text, "February 28, 2030") {
		t.Fatalf("deadline missing:\n%s", m.Text)
	}
}

func TestOfflineAnswerGivesTheContractTerm(t *testing.T) {
	a, e := setup(t)
	a.Eng.AddDocument(e.ID, "lease-northwind.txt", "contract", []byte(leaseText), "tarun")
	m, _ := a.Ask(context.Background(), e.ID, "maya", "What is the CAM cap for Northwind?")
	if m.Mode != "offline" || !strings.Contains(m.Text, "CAM cap: 5% a year") {
		t.Fatalf("%s: %s", m.Mode, m.Text)
	}
}

func TestSuggestionsReadTheBRDWithAcceptance(t *testing.T) {
	a, e := setup(t)
	if _, err := a.Eng.AddDocument(e.ID, "harbourline-sow.md", "sow", []byte(sowText), "tarun"); err != nil {
		t.Fatal(err)
	}
	a.Eng.AddDocument(e.ID, "brd.docx.txt", "requirements", []byte(brdText), "tarun")
	a.Eng.AddDocument(e.ID, "lease-northwind.txt", "contract", []byte(leaseText), "tarun")
	s, by, err := a.SuggestRequirements(context.Background(), e.ID)
	if err != nil || by != "rules" {
		t.Fatal(err, by)
	}
	got := map[string]Suggestion{}
	for _, x := range s {
		got[x.Title] = x
		if x.Source == "lease-northwind.txt" {
			t.Errorf("a lease is not a source of requirements: %+v", x)
		}
		if reqID(x.Title) != "" && len(x.Acceptance) == 0 {
			t.Errorf("%q has no acceptance criteria", x.Title)
		}
	}
	rr, ok := got["BR-2 Rent roll"]
	if !ok || rr.Source != "brd.docx.txt" || !strings.Contains(strings.Join(rr.Acceptance, "|"), "Figures must match the lease to the cent") ||
		!strings.Contains(strings.Join(rr.Acceptance, "|"), "at least 5 sample leases") {
		t.Fatalf("BR-2 = %+v (all: %v)", rr, s)
	}
	if bd := got["BR-4 Critical dates"]; !strings.Contains(strings.Join(bd.Acceptance, "|"), "No renewal option may lapse unnoticed again") {
		t.Errorf("BR-4 = %+v", bd)
	}
	if nf, ok := got["NFR-2 Availability 99.5% per month"]; !ok || !strings.Contains(strings.Join(nf.Acceptance, "|"), "RTO of 8 hours") {
		t.Fatalf("NFR-2 = %+v (all: %v)", nf, s)
	}
	if s[0].Source != "brd.docx.txt" {
		t.Errorf("requirements documents come first, got %s", s[0].Source)
	}
	// a model that reads only the SOW: the numbered BRD items are added back
	f := &fakeOllama{replies: []string{`[{"title":"Build the lease engine","priority":"must","acceptance":[],"source":"harbourline-sow.md"}]`}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	a.LLM = Ollama{URL: srv.URL, Model: "llama3.1:8b"}
	s, by, _ = a.SuggestRequirements(context.Background(), e.ID)
	titles := []string{}
	for _, x := range s {
		titles = append(titles, x.Title)
	}
	j := strings.Join(titles, "|")
	if by != "llama3.1:8b" || !strings.Contains(j, "BR-2 Rent roll") || !strings.Contains(j, "BR-4 Critical dates") || !strings.Contains(j, "NFR-2") {
		t.Fatalf("%s %v", by, titles)
	}
	if !strings.Contains(f.got[0][1].Content, "Read every document") || strings.Contains(f.got[0][1].Content, "Northwind") {
		t.Errorf("prompt should cover every document and leave out contracts")
	}
}
