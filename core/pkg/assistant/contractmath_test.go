package assistant

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/engagements"
)

const (
	polarDoc = `Refrigerated Carrier Agreement - Polar Freight Inc.
Shipper: Northfield Fresh Distribution. Carrier: Polar Freight Inc. (fictional)
1. Term. January 1, 2025 to December 31, 2027. Renews for one year at a time unless either party gives written notice of non-renewal at least ninety (90) days before the end of the term.
2. Rates. USD 2.85 per loaded mile plus the published fuel surcharge.
3. Late Delivery. A grace period of sixty (60) minutes applies after the delivery window. For each full hour late after the grace period, Carrier credits 1.5% of the load value, up to a maximum of ten percent (10%) of the load value per load.
4. Temperature. If a load is out of range for more than thirty (30) consecutive minutes, Carrier is liable for the load value, capped at USD 40,000 per load.`
	coldlineDoc = `Transportation Services Agreement - Coldline Haulage LLC
Shipper: Northfield Fresh Distribution. Carrier: Coldline Haulage LLC (fictional)
1. Term. March 1, 2024 to February 28, 2027. Either party may end it on sixty (60) days notice.
3. Late Delivery. After a two (2) hour grace period, a flat USD 150 for each full hour late, not to exceed USD 1,200 per load.
4. Cargo Liability. For a temperature excursion over thirty (30) minutes, Carrier is liable for the value of the goods, limited to USD 25,000 per load.`
	brightwayDoc = `Supply Agreement - Brightway Markets
Supplier: Northfield Fresh Distribution. Customer: Brightway Markets (fictional grocery chain)
1. Term. July 1, 2025 to June 30, 2028, with two optional one-year extensions on 120 days notice.
2. Service Level. At least ninety-seven percent (97%) of deliveries arrive within the delivery window each month.
3. Service Credit. For each percentage point below the service level, Supplier credits 2% of that month's invoice, up to a maximum of 10% of the monthly invoice.`
)

func coldAbstracts() []engagements.Abstract {
	return []engagements.Abstract{engagements.AbstractContract("carrier-agreement-polar-freight.pdf", polarDoc),
		engagements.AbstractContract("carrier-agreement-coldline-haulage.pdf", coldlineDoc),
		engagements.AbstractContract("customer-contract-brightway-markets.pdf", brightwayDoc)}
}

// The sums the cold-chain trial's assistant would not do.
func TestContractMath(t *testing.T) {
	abs := coldAbstracts()
	for q, want := range map[string]string{
		"By what date must we give notice if we do not want the Polar Freight agreement to renew?":                  "October 2, 2027",
		"What service credit do we owe Brightway if on-time delivery is 95% in a month with a USD 250,000 invoice?": "USD 10,000.00",
		"What credit do we owe Brightway at 80% on-time on a $250,000 invoice?":                                     "capped at 10%",
		"What is the late penalty for a Polar load worth USD 30,000 delivered 3.5 hours late?":                      "USD 900.00",
		"How much late penalty does Coldline owe for a load 370 minutes late?":                                      "USD 600.00",
		"How much can we claim from Polar for a spoiled load worth USD 60,000?":                                     "USD 40,000.00",
		"What is the Polar late penalty for a USD 60,000 load 1000 minutes late?":                                   "capped at USD 6,000.00",
	} {
		if got := contractMath(q, abs); !strings.Contains(got, want) {
			t.Errorf("%s\n got %q\nwant %q", q, got, want)
		}
	}
	if got := contractMath("What does the SOW say about acceptance?", abs); got != "" {
		t.Errorf("worked a sum for a question that asks none: %q", got)
	}
}

// A model that refuses the sum still gets it in the context, and the
// answer always carries the working.
func TestAssistantShowsWorkedFigure(t *testing.T) {
	a, e := setup(t)
	a.Eng.AddDocument(e.ID, "customer-contract-brightway-markets.txt", "contract", []byte(brightwayDoc), "tarun")
	f := &fakeOllama{replies: []string{"The documents do not state the exact figure.", "The documents do not state the exact figure."}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	a.LLM = Ollama{URL: srv.URL, Model: "llama3.1:8b"}
	m, err := a.Ask(context.Background(), e.ID, "maya", "What service credit do we owe Brightway if on-time delivery is 95% in a month with a USD 250,000 invoice?")
	if err != nil {
		t.Fatal(err)
	}
	if len(f.got) != 0 || m.Mode != "worked from the contract" || !strings.Contains(m.Text, "USD 10,000.00") || !strings.Contains(m.Text, "For each percentage point below") {
		t.Fatalf("worked answer: model calls %d, mode %q\n%s", len(f.got), m.Mode, m.Text)
	}
	// a question with no sum still goes to the model, with the worked
	// section absent
	f.replies = []string{"Brightway's service level is 97% [C1]."}
	m, _ = a.Ask(context.Background(), e.ID, "maya", "What is the Brightway service level?")
	if len(f.got) != 1 || strings.Contains(f.got[0][0].Content, "WORKED OUT FROM") {
		t.Fatalf("model calls %d", len(f.got))
	}
}

func TestTidyAnswer(t *testing.T) {
	if got := tidyAnswer("The cap is USD 10% of the load value per load.", false); got != "The cap is 10% of the load value per load." {
		t.Errorf("got %q", got)
	}
	in := "I apologize for the mistake. According to the CONTEXT, the documents do not state the exact figure. The formula is 1.5% per hour."
	if got := tidyAnswer(in, true); got != "The formula is 1.5% per hour." {
		t.Errorf("got %q", got)
	}
	if got := tidyAnswer(in, false); got != strings.TrimPrefix(in, "I apologize for the mistake. ") {
		t.Errorf("changed an answer with no worked figure: %q", got)
	}
}

func TestDeadlinesSoonestFirst(t *testing.T) {
	got := contractMath("Which carrier contract needs a decision soonest, and by when?", coldAbstracts())
	if !strings.HasPrefix(got, "Notice deadlines from the contracts, soonest first:\n1. Coldline Haulage LLC: notice by December 30, 2026") ||
		!strings.Contains(got, "2. Polar Freight Inc: notice by October 2, 2027") {
		t.Fatalf("%s", got)
	}
}

func TestFigureCheckReadsDecimals(t *testing.T) {
	if bad := ungrounded("The cap is USD 40,000.00 per load.", "capped at USD 40,000 per load"); len(bad) != 0 {
		t.Fatalf("flagged %v", bad)
	}
}

func TestPlanSummaryMayNotOverclaim(t *testing.T) {
	reqs := []engagements.Requirement{{Title: "BR-1 Agreement register", Priority: "must", Status: "agreed"}, {Title: "BR-2", Priority: "must", Status: "signed-off"}}
	if !overclaims("Our team has delivered all must-have requirements.", reqs) || overclaims("One must-have is still open.", reqs) {
		t.Fatal("overclaim check")
	}
	if got := cleanSummary("Here is a three-sentence executive summary:\n\nWe are on track."); got != "We are on track." {
		t.Fatalf("%q", got)
	}
	if got := planFacts(reqs); got != "1 of 2 must-have requirements are delivered and 1 of 2 requirements are signed off by the customer. Still open before go-live: BR-1 Agreement register." {
		t.Fatalf("%q", got)
	}
}

func TestSeveralTermsAnsweredFromTheContract(t *testing.T) {
	got := termAnswer("What is Polar Freight's late delivery penalty, its cap, and its liability cap for a temperature excursion?", coldAbstracts())
	for _, want := range []string{"From the Polar Freight Inc contract:", "Late penalty: 1.5% of the load value per full hour late", "Late grace period: 60 minutes", "Late penalty cap: 10% of the load value", "Liability cap: USD 40,000"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if termAnswer("What is the Polar liability cap?", coldAbstracts()) != "" {
		t.Error("a one-term question is left to the model")
	}
}

func TestPlanUsesTheAgreedHypercare(t *testing.T) {
	a, e := setup(t)
	e.Handover = &engagements.Handover{Hypercare: "3 weeks after go-live, 6:00-20:00 ET", Owners: []string{"Engine: Quality systems"}}
	if _, err := a.Eng.Update(e.ID, e, "tarun"); err != nil {
		t.Fatal(err)
	}
	d, err := a.DraftGoLivePlan(context.Background(), e.ID, "tarun")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(d.Content, "## Hypercare\n\n3 weeks after go-live, 6:00-20:00 ET.") || strings.Contains(d.Content, "Two weeks") || !strings.Contains(d.Content, "- Engine: Quality systems") {
		t.Fatalf("%s", d.Content)
	}
}
