package rbac

import (
	"testing"

	core "github.com/SmartTarun/OpsReport.ai/core/pkg/rbac"
)

func TestCustomRolesOnTheCoreStore(t *testing.T) {
	st, err := core.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	st.Default = core.DeliveryLead
	ext, err := NewCustomRoles([]CustomRole{
		{Name: "release-manager", Actions: []core.Action{core.Approve, core.Rollback}, Subjects: []string{"group:release-managers"}, Environments: []string{"prod-*"}},
		{Name: "no-prod-for-contractors", Deny: true, Actions: []core.Action{core.Promote, core.Approve, core.Rollback}, Subjects: []string{"group:contractors"}, Environments: []string{"prod*"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	st.Ext = ext
	st.NoteGroups("rm", []string{"release-managers"})
	st.NoteGroups("cx", []string{"contractors"})
	if !st.Allowed("rm", core.Approve, core.Scope{Environment: "prod-eu"}) {
		t.Fatal("custom role")
	}
	if st.Allowed("cx", core.Promote, core.Scope{Environment: "prod"}) {
		t.Fatal("deny role")
	}
	if !st.Allowed("cx", core.Promote, core.Scope{Environment: "dev"}) {
		t.Fatal("built-in role should still apply where no custom role matches")
	}
	if _, err := NewCustomRoles([]CustomRole{{Name: "x", Actions: []core.Action{core.Approve}, Subjects: []string{"a"}, Repos: []string{"["}}}); err == nil {
		t.Fatal("bad pattern accepted")
	}
}
