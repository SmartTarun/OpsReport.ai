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
	if !strings.Contains(f.got[0][0].Content, "WORKED OUT FROM THE CONTRACT TERMS") || !strings.Contains(m.Text, "USD 10,000.00") {
		t.Fatalf("worked figure missing:\ncontext has it: %v\n%s", strings.Contains(f.got[0][0].Content, "USD 10,000.00"), m.Text)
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
	if got := tidyAnswer(in, false); got != in {
		t.Errorf("changed an answer with no worked figure: %q", got)
	}
}
