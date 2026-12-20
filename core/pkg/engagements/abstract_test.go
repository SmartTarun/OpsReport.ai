package engagements

import (
	"strings"
	"testing"
	"time"
)

const officeLease = `Office Lease - Harbour Point Tower, Suite 0401
Landlord: Harbourline Properties. Tenant: Northwind Analytics, Inc. (fictional)
1. Premises. Suite 0401, Harbour Point Tower, 18,500 rentable square feet.
2. Term. Commencing March 1, 2021 and expiring February 28, 2031.
3. Base Rent. $42.00 per rentable square foot per year, payable monthly.
4. Escalation. Base Rent increases by three percent (3%) on each anniversary of the Commencement Date.
5. Renewal Option. One option to renew for five (5) years, by written notice at least twelve (12) months
   before the Expiration Date.
6. Operating Expenses (CAM). Tenant pays its Proportionate Share (18,500 / 120,000 = 15.417%) of
   Common Area Maintenance costs. Controllable CAM may not increase by more than five percent (5%)
   over the prior calendar year.
7. Security Deposit. Three months of Base Rent.`

const retailLease = `Retail Lease - Bayline Commons, Unit B03
Landlord: Harbourline Properties. Tenant: Lumen Fitness Studios (fictional)
1. Premises. Unit B03, Bayline Commons, 8,500 square feet.
2. Term. November 1, 2021 to October 31, 2026.
3. Base Rent. $22.50 per square foot per year, increasing 2.5% each lease year.
4. Renewal. One five-year option on six (6) months written notice.
5. Holdover. If Tenant stays after expiry without a new lease, rent is 150% of the last Base Rent.
6. CAM. Pro-rata share of Bayline Commons CAM (18.889%). No cap.
First Amendment: the expansion is named Suite B03 although the floor plan shows Unit B04.`

func TestAbstractContractReadsTermsWithClauses(t *testing.T) {
	a := AbstractContract("northwind.pdf", officeLease)
	want := map[string]string{
		"tenant": "Northwind Analytics, Inc.", "premises": "Suite 0401", "area": "18,500 sq ft",
		"commencement": "March 1, 2021", "expiry": "February 28, 2031", "base_rent": "$42.00 per sq ft per year",
		"escalation": "3% a year", "renewal": "5 years", "notice": "12 months before expiry",
		"cam_share": "15.417% of the building's CAM", "cam_cap": "5% a year over the prior calendar year",
		"notice_deadline": "February 28, 2030",
	}
	for f, v := range want {
		got, ok := a.Get(f)
		if !ok || got.Value != v {
			t.Errorf("%s = %q, want %q", f, got.Value, v)
		}
	}
	capTerm, _ := a.Get("cam_cap")
	if !strings.Contains(capTerm.Clause, "may not increase by more than five percent (5%)") {
		t.Errorf("cap clause = %q", capTerm.Clause)
	}
	if len(a.Missing) != 0 {
		t.Errorf("missing = %v", a.Missing)
	}
}

func TestAbstractContractDeadlinesAndFlags(t *testing.T) {
	abstractNow = func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) } // before the notice deadline
	defer func() { abstractNow = time.Now }()
	a := AbstractContract("lumen.pdf", retailLease)
	for f, v := range map[string]string{"cam_cap": "none", "holdover": "150% of the last base rent", "notice": "6 months before expiry",
		"escalation": "2.5% a year", "notice_deadline": "April 30, 2026"} { // not May 1: six months before October 31
		if got, _ := a.Get(f); got.Value != v {
			t.Errorf("%s = %q, want %q", f, got.Value, v)
		}
	}
	if len(a.Flags) != 1 || !strings.Contains(a.Flags[0], "B03, B04") {
		t.Errorf("flags = %v, want the two-spaces flag", a.Flags)
	}
	noCap := AbstractContract("x.txt", strings.ReplaceAll(officeLease, "Controllable CAM may not increase by more than five percent (5%)", "CAM is"))
	if !strings.Contains(strings.Join(noCap.Flags, " "), "No CAM cap found") {
		t.Errorf("flags = %v, want the missing cap flag", noCap.Flags)
	}
}

func TestIsContract(t *testing.T) {
	if !IsContract(Document{Category: "sow"}, AbstractContract("n.pdf", officeLease)) {
		t.Error("a lease filed under another category is still a contract")
	}
	if IsContract(Document{Category: "sow"}, AbstractContract("sow.md", "# Scope\n- Build a rent roll for Suite 0401")) {
		t.Error("a statement of work is not a contract")
	}
	if !IsContract(Document{Category: "contract"}, Abstract{}) {
		t.Error("the contract category always counts")
	}
}

func TestMinusMonths(t *testing.T) {
	for _, c := range []struct {
		in, want string
		n        int
	}{
		{"2026-10-31", "2026-04-30", 6}, {"2031-02-28", "2030-02-28", 12}, {"2027-03-31", "2026-03-31", 12},
		{"2026-03-15", "2025-09-15", 6}, {"2025-08-31", "2024-02-29", 18},
	} {
		d, _ := timeParse(c.in)
		if got := minusMonths(d, c.n).Format("2006-01-02"); got != c.want {
			t.Errorf("%s - %d months = %s, want %s", c.in, c.n, got, c.want)
		}
	}
}

func timeParse(s string) (time.Time, error) { return time.Parse("2006-01-02", s) }
