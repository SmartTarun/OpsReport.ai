package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/gitserver"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/rbac"
)

// rbacCode maps rbac errors to HTTP codes.
func rbacCode(err error) int {
	switch {
	case errors.Is(err, rbac.ErrInvalid):
		return http.StatusBadRequest
	case errors.Is(err, rbac.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, rbac.ErrForbidden):
		return http.StatusForbidden
	}
	return http.StatusInternalServerError
}

// registerRBAC serves the Admin pages: the organisation view of all teams,
// and each team admin's view of their own team. An organisation admin
// creates teams and assigns any role; a team admin manages members, roles
// and engagements inside their team only. Every change is audited.
func (o Options) registerRBAC(mux *http.ServeMux) {
	st := o.Roles.RBAC
	if st == nil {
		return
	}
	api := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, o.Auth.Require(o.guard(jsonOnly(h)))) }
	forbid := func(w http.ResponseWriter, msg string) { writeJSON(w, http.StatusForbidden, errBody(msg)) }

	api("GET /api/rbac", func(w http.ResponseWriter, r *http.Request) {
		who := login(r)
		org := st.OrgAdmin(who)
		adminOf := st.AdminOfTeams(who)
		visible := func(team string) bool { return org || slices.Contains(adminOf, team) }
		teams := []rbac.Team{}
		for _, t := range st.Teams() {
			mine := slices.ContainsFunc(st.For(who), func(b rbac.Binding) bool { return b.Team == t.ID })
			if visible(t.ID) || mine {
				teams = append(teams, t)
			}
		}
		bindings := []rbac.Binding{}
		for _, b := range st.Bindings() {
			team := b.Team
			if team == "" && b.Engagement != "" {
				team = st.TeamOf(rbac.Scope{Engagement: b.Engagement})
			}
			if org || (team != "" && visible(team)) || b.Subject == who {
				bindings = append(bindings, b)
			}
		}
		people := map[string]bool{}
		for _, l := range o.Auth.AllowedLogins {
			people[l] = true
		}
		for l := range o.Roles.AllNames() {
			people[l] = true
		}
		for _, b := range st.Bindings() {
			people[b.Subject] = true
		}
		list := make([]string, 0, len(people))
		for p := range people {
			list = append(list, p)
		}
		sort.Strings(list)
		engs := []map[string]string{}
		if o.Engagements != nil {
			for _, e := range o.Engagements.List() {
				engs = append(engs, map[string]string{"id": e.ID, "name": e.Customer + ": " + e.Name, "team": st.TeamOf(rbac.Scope{Engagement: e.ID})})
			}
		}
		envs := []string{}
		if o.Lifecycle != nil {
			for _, e := range o.Lifecycle.Config().Environments {
				envs = append(envs, e.Name)
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"roles": rbac.Builtin, "teams": teams, "bindings": bindings,
			"me":     map[string]any{"orgAdmin": org, "adminOf": adminOf, "roles": st.For(who)},
			"people": list, "engagements": engs, "environments": envs, "default": st.Default})
	})
	api("POST /api/rbac/teams", func(w http.ResponseWriter, r *http.Request) {
		if !st.OrgAdmin(login(r)) {
			forbid(w, "only an organisation admin can create teams")
			return
		}
		var in struct {
			Name string `json:"name"`
		}
		if !decode(w, r, &in) {
			return
		}
		t, err := st.CreateTeam(in.Name, login(r))
		if err != nil {
			writeJSON(w, rbacCode(err), errBody(err.Error()))
			return
		}
		writeJSON(w, http.StatusCreated, t)
	})
	api("DELETE /api/rbac/teams/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !st.OrgAdmin(login(r)) {
			forbid(w, "only an organisation admin can delete teams")
			return
		}
		if err := st.DeleteTeam(r.PathValue("id"), login(r)); err != nil {
			writeJSON(w, rbacCode(err), errBody(err.Error()))
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})
	// A team's engagements and repositories. A team admin may add only
	// engagements and repositories that no other team has.
	api("PUT /api/rbac/teams/{id}", func(w http.ResponseWriter, r *http.Request) {
		who, id := login(r), r.PathValue("id")
		org := st.OrgAdmin(who)
		if !org && !slices.Contains(st.AdminOfTeams(who), id) {
			forbid(w, "only this team's admin or an organisation admin can change the team")
			return
		}
		var in struct {
			Engagements []string `json:"engagements"`
			Repos       []string `json:"repos"`
			// The rest of what GET returns, so a client can send the team
			// back as it read it; these are not changed here.
			ID        string          `json:"id"`
			Name      string          `json:"name"`
			CreatedBy string          `json:"createdBy"`
			CreatedAt json.RawMessage `json:"createdAt"`
		}
		if !decode(w, r, &in) {
			return
		}
		if in.ID != "" && in.ID != id {
			writeJSON(w, http.StatusBadRequest, errBody("id in the body does not match the team in the path"))
			return
		}
		if !org {
			for _, e := range in.Engagements {
				if t := st.TeamOf(rbac.Scope{Engagement: e}); t != "" && t != id {
					forbid(w, e+" belongs to team "+t+"; an organisation admin can move it")
					return
				}
			}
			for _, rp := range in.Repos {
				if t := st.TeamOf(rbac.Scope{Repo: rp}); t != "" && t != id {
					forbid(w, rp+" belongs to team "+t+"; an organisation admin can move it")
					return
				}
			}
		}
		t, err := st.SetTeamItems(id, in.Engagements, in.Repos, who)
		if err != nil {
			writeJSON(w, rbacCode(err), errBody(err.Error()))
			return
		}
		writeJSON(w, http.StatusOK, t)
	})
	api("POST /api/rbac/bindings", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			rbac.Binding
			// Name is the person's display name ("Jordan Hale"): giving a
			// role is how a new person, a customer contact too, gets in,
			// with no server setting or restart.
			Name string `json:"name,omitempty"`
		}
		if !decode(w, r, &body) {
			return
		}
		in := body.Binding
		in.ID, in.Source = "", ""
		if !st.MayGrant(login(r), in) {
			forbid(w, "you can assign roles only inside the teams you administer")
			return
		}
		b, err := st.Add(in, login(r))
		if err != nil {
			writeJSON(w, rbacCode(err), errBody(err.Error()))
			return
		}
		if body.Name != "" && !strings.HasPrefix(b.Subject, rbac.GroupPrefix) {
			if err := st.SetName(b.Subject, body.Name, login(r)); err != nil {
				writeJSON(w, rbacCode(err), errBody(err.Error()))
				return
			}
		}
		writeJSON(w, http.StatusCreated, b)
	})
	api("DELETE /api/rbac/bindings/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		i := slices.IndexFunc(st.Bindings(), func(b rbac.Binding) bool { return b.ID == id })
		if i < 0 {
			writeJSON(w, http.StatusNotFound, errBody("no such role assignment"))
			return
		}
		b := st.Bindings()[i]
		if !st.MayGrant(login(r), b) {
			forbid(w, "you can remove roles only inside the teams you administer")
			return
		}
		if b.Role == rbac.Admin && b.Subject == login(r) && countAdmins(st) == 1 {
			writeJSON(w, http.StatusBadRequest, errBody("you are the last organisation admin; make someone else admin first"))
			return
		}
		if _, err := st.Remove(id, login(r)); err != nil {
			writeJSON(w, rbacCode(err), errBody(err.Error()))
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})
	api("GET /api/rbac/audit", func(w http.ResponseWriter, r *http.Request) {
		who := login(r)
		org, adminOf := st.OrgAdmin(who), st.AdminOfTeams(who)
		out := []any{}
		for _, e := range st.Audit(500) {
			if org || slices.Contains(adminOf, e.Detail["team"]) {
				out = append(out, e)
			}
			if len(out) == 200 {
				break
			}
		}
		writeJSON(w, http.StatusOK, out)
	})
}

// registerPermissions serves GET /api/permissions: what the signed-in person
// may do, by environment and repository, and by engagement, so the console
// shows only the buttons they can use. The server checks every action anyway.
func (o Options) registerPermissions(mux *http.ServeMux) {
	mux.Handle("GET /api/permissions", o.Auth.Require(o.guard(jsonOnly(func(w http.ResponseWriter, r *http.Request) {
		who := login(r)
		repos := map[string]bool{}
		var envs []string
		if o.Lifecycle != nil {
			for _, e := range o.Lifecycle.Config().Environments {
				envs = append(envs, e.Name)
			}
			for _, rel := range o.Lifecycle.Releases() {
				repos[strings.TrimPrefix(rel.Repo, gitserver.SourcePrefix)] = true
			}
		}
		if o.Repos != nil {
			if list, err := o.Repos.List(r.Context()); err == nil {
				for _, rp := range list {
					repos[rp.FullName] = true
				}
			}
		}
		release := map[string]map[string][]rbac.Action{} // repo -> env -> actions
		code := map[string]bool{}
		for rp := range repos {
			release[rp] = map[string][]rbac.Action{}
			for _, env := range envs {
				acts := []rbac.Action{}
				for _, a := range []rbac.Action{rbac.Promote, rbac.Approve, rbac.Rollback} {
					if o.Roles.Can(who, a, rbac.Scope{Environment: env, Repo: rp}) {
						acts = append(acts, a)
					}
				}
				release[rp][env] = acts
			}
			code[rp] = !o.Roles.Customer(who) && o.Roles.Can(who, rbac.WriteCode, rbac.Scope{Repo: rp})
		}
		engs := map[string][]rbac.Action{}
		if o.Engagements != nil {
			for _, e := range o.Engagements.List() {
				if !o.sees(who, e) {
					continue
				}
				acts := []rbac.Action{}
				for _, a := range []rbac.Action{rbac.EditEngagement, rbac.SignOff, rbac.AskAssistant} {
					if o.Roles.Customer(who) {
						if rbac.Customer.Grants(a) {
							acts = append(acts, a)
						}
					} else if o.Roles.Can(who, a, rbac.Scope{Engagement: e.ID}) {
						acts = append(acts, a)
					}
				}
				engs[e.ID] = acts
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"release": release, "code": code, "engagements": engs,
			"createEngagement": o.Roles.CanSomewhere(who, rbac.CreateEngagement), "createRepo": !o.Roles.Customer(who) && o.Roles.CanSomewhere(who, rbac.WriteCode),
			"tokens": !o.Roles.Customer(who) && o.Roles.CanSomewhere(who, rbac.ManageTokens)})
	}))))
}

func countAdmins(st *rbac.Store) int {
	n := 0
	for _, b := range st.Bindings() {
		if b.Role == rbac.Admin {
			n++
		}
	}
	return n
}

// placeNewEngagement puts an engagement made by a team member into their
// team, so the team's roles cover it: the team asked for, else the only team
// in which the creator may create engagements.
func (o Options) placeNewEngagement(who, id, team string) {
	st := o.Roles.RBAC
	if st == nil {
		return
	}
	if team != "" {
		if st.Allowed(who, rbac.CreateEngagement, rbac.Scope{Team: team}) {
			_ = st.AddToTeam(team, id, who)
		}
		return
	}
	if st.Allowed(who, rbac.CreateEngagement, rbac.Scope{}) {
		return // org-wide: no team needed
	}
	var teams []string
	for _, b := range st.For(who) {
		if b.Team != "" && b.Role.Grants(rbac.CreateEngagement) && !slices.Contains(teams, b.Team) {
			teams = append(teams, b.Team)
		}
	}
	if len(teams) == 1 {
		_ = st.AddToTeam(teams[0], id, who)
	}
}
