package server

import (
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/engagements"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/rbac"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/webauth"
)

// What GET returns can be sent back on PUT: the counts are ignored, the
// hand-over details are saved, and a misspelt field is still refused.
func TestEngagementUpdateTakesWhatGetReturns(t *testing.T) {
	c := setupConsole(t)
	var e engagements.Engagement
	c.call("tarun", "POST", "/api/engagements", map[string]any{"name": "Leasing", "customer": "Harbourline", "goLive": "2027-02-01"}, &e)
	var card map[string]any
	c.call("tarun", "GET", "/api/engagements/"+e.ID, nil, &card)
	if _, ok := card["daysToGoLive"]; !ok {
		t.Fatalf("no daysToGoLive on GET: %v", card)
	}
	card["handover"] = map[string]any{"hypercare": "4 weeks", "owners": []string{"Lease engine: Finance"}}
	var got engagements.Engagement
	if code := c.call("tarun", "PUT", "/api/engagements/"+e.ID, card, &got); code != 200 || got.Handover == nil || got.Handover.Hypercare != "4 weeks" {
		t.Fatalf("round trip %d %+v", code, got.Handover)
	}
	card["goLiveDate"] = "2027-03-01"
	if code := c.call("tarun", "PUT", "/api/engagements/"+e.ID, card, nil); code != 400 {
		t.Fatalf("misspelt field accepted: %d", code)
	}
	var abs []engagements.Abstract
	if code := c.call("tarun", "GET", "/api/engagements/"+e.ID+"/abstracts", nil, &abs); code != 200 {
		t.Fatalf("abstracts %d", code)
	}
}

// An admin gives a new customer contact a role and a name: they can sign in
// and appear by name, with no server setting and no restart.
func TestNewPersonJoinsFromTheAdminPage(t *testing.T) {
	var st *rbac.Store
	c := setupConsoleWith(t, func(o *Options) {
		var err error
		if st, err = rbac.Open(t.TempDir()); err != nil {
			t.Fatal(err)
		}
		o.Roles.RBAC = st
	})
	c.auth.Known = func(l string) bool {
		for _, b := range st.Bindings() {
			if b.Subject == l {
				return true
			}
		}
		return false
	}
	st.Default = rbac.DeliveryLead
	c.call("tarun", "POST", "/api/rbac/bindings", rbac.Binding{Subject: "tarun", Role: rbac.Admin}, nil)
	st.Default = ""
	var e engagements.Engagement
	c.call("tarun", "POST", "/api/engagements", map[string]any{"name": "Leasing", "customer": "Harbourline"}, &e)

	v, _ := c.auth.Issue(webauth.Identity{Login: "jordan", Via: "github"})
	if _, err := c.auth.Parse(v); err == nil {
		if code := c.call("jordan", "GET", "/api/engagements", nil, nil); code != 401 && code != 403 {
			t.Fatalf("unknown person got in: %d", code)
		}
	}
	if code := c.call("tarun", "POST", "/api/rbac/bindings", map[string]any{"subject": "jordan", "role": "customer", "engagement": e.ID, "name": "Jordan Hale"}, nil); code != 201 {
		t.Fatalf("grant %d", code)
	}
	if code := c.call("jordan", "GET", "/api/engagements/"+e.ID, nil, nil); code != 200 {
		t.Fatalf("new customer cannot open their engagement: %d", code)
	}
	var people struct {
		Names     map[string]string `json:"names"`
		Customers []string          `json:"customers"`
	}
	c.call("tarun", "GET", "/api/people", nil, &people)
	if people.Names["jordan"] != "Jordan Hale" || len(people.Customers) != 1 || people.Customers[0] != "jordan" {
		t.Fatalf("people %+v", people)
	}
	if got := (Roles{RBAC: st}).Name("jordan"); got != "Jordan Hale" {
		t.Fatalf("name %q", got)
	}
}

func TestDeckFigureLabels(t *testing.T) {
	for in, want := range map[string]string{"cam_balance": "CAM balance", "asof": "Figures as of", "monthly_rent": "Monthly rent", "alerts": "Alerts"} {
		if got := humanKey(in); got != want {
			t.Errorf("humanKey(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[[2]string]string{{"monthly_rent", "470310.87"}: "470,310.87", {"leases", "12"}: "12", {"version", "1.0.3"}: "1.0.3", {"x", "-5160"}: "-5,160", {"asof", "2026-12-31"}: "2026-12-31"} {
		if got := figure(in[0], in[1]); got != want {
			t.Errorf("figure(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestMoneyKeysTakeTheCurrency(t *testing.T) {
	for k, want := range map[string]bool{"spoiled_value": true, "carrier_liability": true, "late_penalties": true, "service_credits": true, "shipments": false, "on_time_pct": false} {
		if moneyKeyRE.MatchString(k) != want {
			t.Errorf("%s money = %v", k, !want)
		}
	}
}
