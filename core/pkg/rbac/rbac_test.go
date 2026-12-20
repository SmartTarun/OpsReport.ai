package rbac

import (
	"errors"
	"testing"
)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestBuiltinRoles(t *testing.T) {
	cases := []struct {
		r    Role
		a    Action
		want bool
	}{
		{Admin, ManageSettings, true}, {TeamAdmin, ManageSettings, false}, {TeamAdmin, ManageRoles, true},
		{DeliveryLead, Approve, true}, {DeliveryLead, ManageRoles, false}, {FDE, Promote, true}, {FDE, Approve, false},
		{FDE, Rollback, false}, {Approver, Approve, true}, {Approver, WriteCode, false}, {Viewer, ViewDelivery, true},
		{Viewer, EditEngagement, false}, {Customer, SignOff, true}, {Customer, ViewDelivery, false},
	}
	for _, c := range cases {
		if got := c.r.Grants(c.a); got != c.want {
			t.Errorf("%s %s: %v", c.r, c.a, got)
		}
	}
}

func TestScopesTeamsAndGroups(t *testing.T) {
	s := open(t)
	s.Default = DeliveryLead
	// Before any admin exists, the delivery team may set roles up.
	if !s.Allowed("anyone", ManageRoles, Scope{}) {
		t.Fatal("bootstrap")
	}
	must := func(b Binding) Binding {
		t.Helper()
		out, err := s.Add(b, "root")
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	must(Binding{Subject: "root", Role: Admin})
	if s.Allowed("anyone", ManageRoles, Scope{}) {
		t.Fatal("bootstrap after an admin exists")
	}
	pay, _ := s.CreateTeam("Payments FDEs", "root")
	ret, _ := s.CreateTeam("Retail FDEs", "root")
	if pay.ID != "payments-fdes" {
		t.Fatal(pay.ID)
	}
	if _, err := s.SetTeamItems(pay.ID, []string{"northbank"}, []string{"maya/payments-gateway"}, "root"); err != nil {
		t.Fatal(err)
	}
	s.SetTeamItems(ret.ID, []string{"greenleaf", "northbank"}, nil, "root")                  // northbank moves to retail...
	s.SetTeamItems(pay.ID, []string{"northbank"}, []string{"maya/payments-gateway"}, "root") // ...and back
	if tm, _ := s.SetTeamItems(pay.ID, []string{"northbank"}, []string{"hosted:maya/payments-gateway"}, "root"); len(tm.Repos) != 1 || tm.Repos[0] != "maya/payments-gateway" {
		t.Fatalf("a repository given as a release names it is stored as owner/name: %v", tm.Repos)
	}
	if s.TeamOf(Scope{Engagement: "northbank"}) != pay.ID || s.TeamOf(Scope{Repo: "maya/payments-gateway"}) != pay.ID {
		t.Fatal("team of")
	}
	must(Binding{Subject: "priya", Role: TeamAdmin, Team: pay.ID})
	must(Binding{Subject: "maya", Role: FDE, Team: pay.ID})
	must(Binding{Subject: "sam", Role: Approver, Environment: "prod"})
	must(Binding{Subject: "group:qa-leads", Role: Approver, Environment: "qa"})
	must(Binding{Subject: "dana", Role: Customer, Engagement: "northbank"})

	for _, c := range []struct {
		who  string
		a    Action
		sc   Scope
		want bool
	}{
		{"maya", EditEngagement, Scope{Engagement: "northbank"}, true},
		{"maya", EditEngagement, Scope{Engagement: "greenleaf"}, false}, // other team
		{"maya", WriteCode, Scope{Repo: "maya/payments-gateway"}, true},
		{"maya", Approve, Scope{Engagement: "northbank", Environment: "qa"}, false},
		{"sam", Approve, Scope{Environment: "prod"}, true},
		{"sam", Approve, Scope{Environment: "qa"}, false},
		{"sam", Approve, Scope{}, false},
		{"sam", ViewEngagement, Scope{Engagement: "greenleaf"}, true}, // an environment limits release actions only
		{"priya", ManageRoles, Scope{Team: pay.ID}, true},
		{"priya", ManageRoles, Scope{Team: ret.ID}, false},
		{"priya", ManageSettings, Scope{}, false},
		{"dana", SignOff, Scope{Engagement: "northbank"}, true},
		{"dana", ViewEngagement, Scope{Engagement: "greenleaf"}, false},
		{"stranger", Promote, Scope{Environment: "dev"}, true}, // default role
	} {
		if got := s.Allowed(c.who, c.a, c.sc); got != c.want {
			t.Errorf("%s %s %+v: %v", c.who, c.a, c.sc, got)
		}
	}
	// Groups from the identity provider.
	if s.AllowedAs("lee", []string{"qa-leads"}, Approve, Scope{Environment: "qa"}) != true {
		t.Fatal("group binding")
	}
	if s.AllowedAs("lee", []string{"qa-leads"}, Promote, Scope{Environment: "qa"}) {
		t.Fatal("a group binding replaces the default role")
	}
	s.NoteGroups("lee", []string{"qa-leads"})
	if !s.Allowed("lee", Approve, Scope{Environment: "qa"}) {
		t.Fatal("noted groups")
	}
	if !s.IsCustomer("dana") || s.IsCustomer("maya") {
		t.Fatal("customer")
	}

	// Who may grant what.
	if !s.MayGrant("priya", Binding{Subject: "new", Role: FDE, Team: pay.ID}) || !s.MayGrant("priya", Binding{Subject: "new", Role: Viewer, Engagement: "northbank"}) {
		t.Fatal("team admin in own team")
	}
	if s.MayGrant("priya", Binding{Subject: "new", Role: FDE, Team: ret.ID}) || s.MayGrant("priya", Binding{Subject: "new", Role: FDE}) || s.MayGrant("priya", Binding{Subject: "x", Role: Admin}) {
		t.Fatal("team admin outside own team")
	}
	if !s.OrgAdmin("root") || s.OrgAdmin("priya") || len(s.AdminOfTeams("priya")) != 1 || len(s.AdminOfTeams("root")) != 2 {
		t.Fatal("admin of")
	}

	// Validation and persistence.
	if _, err := s.Add(Binding{Subject: "x", Role: "owner"}, "root"); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := s.Add(Binding{Subject: "x", Role: TeamAdmin}, "root"); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := s.Add(Binding{Subject: "x", Role: Admin, Team: pay.ID}, "root"); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	n := len(s.Bindings())
	must(Binding{Subject: "maya", Role: FDE, Team: pay.ID}) // again: no duplicate
	if len(s.Bindings()) != n {
		t.Fatal("duplicate")
	}
	s2, _ := Open(dirOf(s))
	if len(s2.Bindings()) != n || len(s2.Teams()) != 2 {
		t.Fatal("reopen")
	}
	b := s.Bindings()[1]
	if _, err := s.Remove(b.ID, "root"); err != nil {
		t.Fatal(err)
	}
	s.DeleteTeam(ret.ID, "root")
	kinds := map[string]bool{}
	for _, e := range s.Audit(0) {
		kinds[string(e.Kind)] = true
		if e.Detail["actor"] == "" {
			t.Fatalf("audit without actor: %+v", e)
		}
	}
	for _, k := range []string{"rbac.role.granted", "rbac.role.revoked", "rbac.team.created", "rbac.team.items", "rbac.team.deleted"} {
		if !kinds[k] {
			t.Errorf("no %s in the audit", k)
		}
	}
}

type denyAll struct{}

func (denyAll) Allowed(string, []string, Action, Scope) (bool, bool) { return false, true }

func TestExtensionDecidesFirst(t *testing.T) {
	s := open(t)
	s.Default = Admin
	s.Ext = denyAll{}
	if s.Allowed("root", ViewDelivery, Scope{}) {
		t.Fatal("extension ignored")
	}
}

func TestNamesAreKeptAndValidated(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetName("jordan", "Jordan Hale", "tarun"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetName("jordan", "bad;name", "tarun"); err == nil {
		t.Fatal("a name with ; was accepted")
	}
	if err := s.SetName("group:x", "X", "tarun"); err == nil {
		t.Fatal("a group was named")
	}
	s2, _ := Open(dir)
	if s2.Names()["jordan"] != "Jordan Hale" {
		t.Fatalf("not kept: %v", s2.Names())
	}
	_ = s2.SetName("jordan", "", "tarun")
	if _, ok := s2.Names()["jordan"]; ok {
		t.Fatal("not removed")
	}
}
