package engagements

import (
	"strings"
	"testing"
	"time"
)

const polarText = `Refrigerated Carrier Agreement - Polar Freight Inc.
Shipper: Northfield Fresh Distribution. Carrier: Polar Freight Inc. (fictional)
1. Term. January 1, 2025 to December 31, 2027. Renews for one year at a time unless either party
   gives written notice of non-renewal at least ninety (90) days before the end of the term.
2. Rates. USD 2.85 per loaded mile plus the published fuel surcharge.
3. Late Delivery. A grace period of sixty (60) minutes applies after the delivery window. For each
   full hour late after the grace period, Carrier credits 1.5% of the load value, up to a maximum of
   ten percent (10%) of the load value per load.
4. Temperature. Carrier keeps the set point. If a load is out of range for more than thirty (30)
   consecutive minutes, Carrier is liable for the load value, capped at USD 40,000 per load.
5. Records. Carrier provides 15-minute temperature readings for every load.`

const coldlineText = `Transportation Services Agreement - Coldline Haulage LLC
Shipper: Northfield Fresh Distribution. Carrier: Coldline Haulage LLC (fictional)
1. Term. March 1, 2024 to February 28, 2027. Either party may end it on sixty (60) days notice.
2. Rates. USD 2.60 per loaded mile; detention USD 75 per hour after two hours.
3. Late Delivery. After a two (2) hour grace period, a flat USD 150 for each full hour late,
   not to exceed USD 1,200 per load.
4. Cargo Liability. For a temperature excursion over thirty (30) minutes, Carrier is liable for
   the value of the goods, limited to USD 25,000 per load.`

const brightwayText = `Supply Agreement - Brightway Markets
Supplier: Northfield Fresh Distribution. Customer: Brightway Markets (fictional grocery chain)
1. Term. July 1, 2025 to June 30, 2028, with two optional one-year extensions on 120 days notice.
2. Service Level. At least ninety-seven percent (97%) of deliveries arrive within the delivery window
   each month.
3. Service Credit. For each percentage point below the service level, Supplier credits 2% of that
   month's invoice, up to a maximum of 10% of the monthly invoice.`

func terms(a Abstract) map[string]string {
	m := map[string]string{}
	for _, t := range a.Terms {
		m[t.Field] = t.Value
	}
	return m
}

// Carrier and supply agreements are read for their own terms, not as
// leases with everything missing.
func TestAgreementTerms(t *testing.T) {
	abstractNow = func() time.Time { return time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC) }
	defer func() { abstractNow = time.Now }()
	p := AbstractContract("polar.pdf", polarText)
	want := map[string]string{"parties": "Shipper: Northfield Fresh Distribution; Carrier: Polar Freight Inc", "expiry": "December 31, 2027",
		"notice_days": "90 days before the end of the term", "notice_deadline": "October 2, 2027", "rate": "USD 2.85 per loaded mile",
		"grace": "60 minutes", "late_penalty": "1.5% of the load value per full hour late", "penalty_cap": "10% of the load value",
		"liability_cap": "USD 40,000", "auto_renewal": "Renews for one year at a time"}
	got := terms(p)
	for k, v := range want {
		if got[k] != v {
			t.Errorf("polar %s = %q, want %q", k, got[k], v)
		}
	}
	if p.Kind != "agreement" || len(p.Missing) != 0 || len(p.Flags) != 0 {
		t.Errorf("polar kind %q missing %v flags %v", p.Kind, p.Missing, p.Flags)
	}
	if cl := AbstractContract("coldline.pdf", coldlineText); len(cl.Flags) != 1 || !strings.Contains(cl.Flags[0], "due in 10 days") {
		t.Errorf("coldline soon flag: %v", cl.Flags)
	}
	if false {
		t.Errorf("polar kind %q missing %v flags %v", p.Kind, p.Missing, p.Flags)
	}
	c := terms(AbstractContract("coldline.pdf", coldlineText))
	for k, v := range map[string]string{"grace": "2 hours", "late_penalty": "USD 150 per full hour late", "penalty_cap": "USD 1,200",
		"liability_cap": "USD 25,000", "notice_deadline": "December 30, 2026", "rate": "USD 2.60 per loaded mile"} {
		if c[k] != v {
			t.Errorf("coldline %s = %q, want %q", k, c[k], v)
		}
	}
	b := AbstractContract("brightway.pdf", brightwayText)
	bt := terms(b)
	for k, v := range map[string]string{"service_level": "97% of deliveries", "notice_deadline": "March 2, 2028",
		"service_credit": "2% of that month's invoice for each percentage point below the service level, up to 10% of the monthly invoice"} {
		if bt[k] != v {
			t.Errorf("brightway %s = %q, want %q", k, bt[k], v)
		}
	}
	// a passed notice deadline is flagged
	old := AbstractContract("old.pdf", strings.Replace(coldlineText, "February 28, 2027", "February 28, 2026", 1))
	if len(old.Flags) == 0 || !strings.Contains(old.Flags[0], "has passed") {
		t.Errorf("passed deadline not flagged: %v", old.Flags)
	}
}
