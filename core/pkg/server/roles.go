package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/engagements"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/gitserver"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/llm"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/rbac"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/webauth"
)

// Roles says what each signed-in login may do. Everyone not listed is on
// the delivery team.
type Roles struct {
	// Customers are customer sponsors: they read their engagements, ask the
	// assistant and give sign-offs, and change nothing else.
	Customers []string
	// Admins may change server-wide settings such as the AI provider.
	// Empty: anyone on the delivery team.
	Admins []string
	// Names are display names by login ("maya" -> "Maya Patel"), shown in
	// place of logins. A login without one shows as itself.
	Names map[string]string
	// RBAC, when set, holds roles, teams and scoped assignments (managed on
	// the Admin pages). Customers and Admins above are then only seeds.
	RBAC *rbac.Store
}

// Name is a person's display name: set on the Admin page, else from the
// server's settings, else the login itself.
func (r Roles) Name(login string) string {
	if r.RBAC != nil {
		if n := r.RBAC.Names()[login]; n != "" {
			return n
		}
	}
	if n := r.Names[login]; n != "" {
		return n
	}
	return login
}

// AllNames merges the server's names with those set on the Admin page.
func (r Roles) AllNames() map[string]string {
	out := map[string]string{}
	for k, v := range r.Names {
		out[k] = v
	}
	if r.RBAC != nil {
		for k, v := range r.RBAC.Names() {
			out[k] = v
		}
	}
	return out
}

// ParseNames reads "maya=Maya Patel;qa-lead=Marcus Lee".
func ParseNames(s string) map[string]string {
	out := map[string]string{}
	for _, part := range strings.Split(s, ";") {
		k, v, ok := strings.Cut(part, "=")
		if k, v = strings.TrimSpace(k), strings.TrimSpace(v); ok && k != "" && v != "" {
			out[k] = v
		}
	}
	return out
}

// Customer reports whether login is a customer account.
func (r Roles) Customer(login string) bool {
	return slices.Contains(r.Customers, login) || (r.RBAC != nil && r.RBAC.IsCustomer(login))
}

// Admin reports whether login may change server-wide settings.
func (r Roles) Admin(login string) bool {
	if r.RBAC != nil {
		return !r.Customer(login) && r.RBAC.Allowed(login, rbac.ManageSettings, rbac.Scope{})
	}
	return !r.Customer(login) && (len(r.Admins) == 0 || slices.Contains(r.Admins, login))
}

// Can reports whether login may take action a in scope sc. Without RBAC the
// delivery team may do everything but admin settings, as before roles.
func (r Roles) Can(login string, a rbac.Action, sc rbac.Scope) bool {
	if r.RBAC != nil {
		return r.RBAC.Allowed(login, a, sc)
	}
	switch a {
	case rbac.ManageSettings, rbac.ManageRoles, rbac.ManageTeams:
		return r.Admin(login)
	}
	if r.Customer(login) {
		return rbac.Customer.Grants(a)
	}
	return true
}

// CanSomewhere reports whether login may take action a in some scope (for
// actions such as creating an engagement, which has no scope yet).
func (r Roles) CanSomewhere(login string, a rbac.Action) bool {
	if r.RBAC == nil {
		return r.Can(login, a, rbac.Scope{})
	}
	for _, b := range r.RBAC.For(login) {
		if b.Role.Grants(a) {
			return true
		}
	}
	return false
}

// roleNames lists login's roles for messages ("FDE in Payments FDEs").
func (r Roles) roleNames(login string) string {
	if r.RBAC == nil {
		return "your account"
	}
	var out []string
	for _, b := range r.RBAC.For(login) {
		i, _ := rbac.Info(b.Role)
		n := i.Label
		switch {
		case b.Team != "":
			n += " in team " + b.Team
		case b.Engagement != "":
			n += " on " + b.Engagement
		}
		if b.Environment != "" {
			n += " for " + b.Environment
		}
		out = append(out, n)
	}
	if len(out) == 0 {
		return "no role"
	}
	return strings.Join(out, ", ")
}

// customerWrites are the only changes a customer account may make.
var customerWrites = regexp.MustCompile(`^/api/(engagements/[^/]+/(requirements/[^/]+/signoff|deliverables/[^/]+/signoff|scope/signoff|chat)|graph/sync)$`)

// teamReads are delivery-team pages a customer account cannot open: code,
// modules, runs, access tokens and server settings.
// consoleOnly are the writes a personal access token may not make.
var consoleOnly = regexp.MustCompile(`^/api/(tokens|rbac|ai/settings|ai/copilot)(/|$)|^/api/connections(/[^/]+)?$`)

var teamReads = regexp.MustCompile(`^/api/(repos|modules|runs|tokens|pipeline|ai/settings|ai/providers|rbac|fde/dashboard|releases|environments|overview|deployments|graph/(schema|objects|object|events|verify)|connectors|connections)(/|$)`)

// engagementPath picks the engagement id out of /api/engagements/{id}/...
var engagementPath = regexp.MustCompile(`^/api/engagements/([^/]+)`)

// adminWrites change the server for everyone.
var adminWrites = regexp.MustCompile(`^/api/(ai/settings|engagements/[^/]+/copilot)$`)

// guard enforces Roles on API writes. It runs after authentication.
func (o Options) guard(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		who := login(r)
		// Who is asking, and about which engagement, for AI providers that
		// act as the person (GitHub Copilot) and per-engagement AI policy.
		c := llm.Caller{Login: who}
		if m := engagementPath.FindStringSubmatch(r.URL.Path); m != nil {
			c.Engagement = m[1]
		} else if q := r.URL.Query().Get("engagement"); q != "" {
			c.Engagement = q // e.g. the assistant status shown on an engagement page
		}
		r = r.WithContext(llm.WithCaller(r.Context(), c))
		// A personal access token drives releases from the command line. It
		// may not mint more tokens or change who can do what: a stolen token
		// must not outlive its own revocation or grant itself more power.
		if id, ok := webauth.IdentityFrom(r.Context()); ok && id.Via == "token" && r.Method != http.MethodGet && r.Method != http.MethodHead && consoleOnly.MatchString(r.URL.Path) {
			writeJSON(w, http.StatusForbidden, errBody("an access token cannot change tokens, roles, AI settings or database connections: sign in to the console for that"))
			return
		}
		if id, ok := webauth.IdentityFrom(r.Context()); ok && o.Roles.RBAC != nil && id.Groups != nil {
			o.Roles.RBAC.NoteGroups(who, id.Groups) // groups from the identity provider map to roles
		}
		// A customer account reaches only the engagements it is invited to,
		// and a team member only the engagements their roles cover. Others
		// answer as if they did not exist.
		if m := engagementPath.FindStringSubmatch(r.URL.Path); m != nil && m[1] != "sample" && o.Engagements != nil {
			if e, ok := o.Engagements.Get(m[1]); ok && !o.sees(who, e) {
				writeJSON(w, http.StatusNotFound, errBody("no such engagement"))
				return
			} else if !ok && o.Roles.Customer(who) {
				writeJSON(w, http.StatusNotFound, errBody("no such engagement"))
				return
			}
		}
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			if o.Roles.Customer(who) && teamReads.MatchString(r.URL.Path) {
				writeJSON(w, http.StatusForbidden, errBody("this page is for the delivery team"))
				return
			}
			if o.Roles.RBAC != nil && !o.Roles.Customer(who) && teamReads.MatchString(r.URL.Path) && !o.Roles.CanSomewhere(who, rbac.ViewDelivery) {
				writeJSON(w, http.StatusForbidden, errBody("your role ("+o.Roles.roleNames(who)+") does not show the delivery record"))
				return
			}
			h.ServeHTTP(w, r)
			return
		}
		switch {
		case o.Roles.Customer(who) && !customerWrites.MatchString(r.URL.Path):
			writeJSON(w, http.StatusForbidden, errBody("customer accounts can view engagements, ask the assistant and give sign-offs; this change is for the delivery team"))
			return
		case adminWrites.MatchString(r.URL.Path) && !o.Roles.Admin(who):
			writeJSON(w, http.StatusForbidden, errBody("only an administrator can change this setting"))
			return
		case !o.Roles.Customer(who):
			if a, sc, anywhere, ok := o.routeAction(r); ok {
				allowed := false
				if anywhere {
					allowed = o.Roles.CanSomewhere(who, a)
				} else {
					allowed = o.Roles.Can(who, a, sc)
				}
				if !allowed {
					i := strings.ReplaceAll(string(a), ".", " ")
					writeJSON(w, http.StatusForbidden, errBody("your role ("+o.Roles.roleNames(who)+") does not allow "+i+" here"))
					return
				}
			}
		}
		h.ServeHTTP(w, r)
	})
}

// sees reports whether login may see engagement e: a customer only those it
// is invited to (or given a role on), a team member those their roles cover
// (everything without RBAC).
func (o Options) sees(login string, e engagements.Engagement) bool {
	if o.Roles.Customer(login) {
		// Only an invitation or a customer role on this very engagement:
		// a customer role without one does not open every engagement.
		return e.Invited(login) || (o.Roles.RBAC != nil && o.Roles.RBAC.CustomerOn(login, e.ID))
	}
	return o.Roles.Can(login, rbac.ViewEngagement, rbac.Scope{Engagement: e.ID})
}

var (
	repoPath      = regexp.MustCompile(`^/api/repos/([^/]+)/([^/]+)/`)
	decisionPath  = regexp.MustCompile(`^/api/deployments/([^/]+)/decision$`)
	promotePath   = regexp.MustCompile(`^/api/releases/([^/]+)/promote$`)
	rollbackPath  = regexp.MustCompile(`^/api/environments/([^/]+)/rollback$`)
	personalPaths = regexp.MustCompile(`^/api/(ai/copilot(/|$)|rbac/|graph/sync$|pipeline/validate$|ai/settings/test$)`)
)

// peekJSON decodes a request body without consuming it.
func peekJSON(r *http.Request, v any) {
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	r.Body = io.NopCloser(bytes.NewReader(raw))
	_ = json.Unmarshal(raw, v)
}

// routeAction maps a write to the RBAC action and scope it needs. anywhere
// means the action has no scope yet (creating something). ok is false for
// writes checked elsewhere (personal settings, role management).
func (o Options) routeAction(r *http.Request) (a rbac.Action, sc rbac.Scope, anywhere, ok bool) {
	p := r.URL.Path
	repoOf := func(key string) string { return strings.TrimPrefix(key, gitserver.SourcePrefix) }
	switch {
	case personalPaths.MatchString(p):
		return "", sc, false, false
	case p == "/api/ai/settings":
		return rbac.ManageSettings, sc, false, true
	case decisionPath.MatchString(p):
		if o.Lifecycle != nil {
			if d, found := o.Lifecycle.Deployment(decisionPath.FindStringSubmatch(p)[1]); found {
				return rbac.Approve, rbac.Scope{Environment: d.Environment, Repo: repoOf(d.Repo)}, false, true
			}
		}
		return "", sc, false, false // the handler answers 404
	case promotePath.MatchString(p):
		var in struct {
			Environment string `json:"environment"`
		}
		peekJSON(r, &in)
		sc.Environment = in.Environment
		if o.Lifecycle != nil {
			if rel, found := o.Lifecycle.Release(promotePath.FindStringSubmatch(p)[1]); found {
				sc.Repo = repoOf(rel.Repo)
			}
		}
		return rbac.Promote, sc, false, true
	case rollbackPath.MatchString(p):
		var in struct {
			Repo string `json:"repo"`
		}
		peekJSON(r, &in)
		return rbac.Rollback, rbac.Scope{Environment: rollbackPath.FindStringSubmatch(p)[1], Repo: repoOf(in.Repo)}, false, true
	case repoPath.MatchString(p):
		m := repoPath.FindStringSubmatch(p)
		return rbac.WriteCode, rbac.Scope{Repo: m[1] + "/" + m[2]}, false, true
	case p == "/api/repos" || strings.HasPrefix(p, "/api/modules"):
		return rbac.WriteCode, sc, true, true
	case strings.HasPrefix(p, "/api/tokens"):
		return rbac.ManageTokens, sc, true, true
	case p == "/api/engagements" || p == "/api/engagements/sample":
		return rbac.CreateEngagement, sc, true, true
	}
	if m := engagementPath.FindStringSubmatch(p); m != nil {
		sc.Engagement = m[1]
		switch {
		case strings.HasSuffix(p, "/copilot"):
			return rbac.ManageSettings, sc, false, true
		case strings.HasSuffix(p, "/chat"):
			return rbac.AskAssistant, sc, false, true
		}
		return rbac.EditEngagement, sc, false, true
	}
	return rbac.EditEngagement, sc, true, true
}

// checkSponsors refuses sponsors that are not customer accounts, when the
// server lists its customer accounts.
func (o Options) checkSponsors(sponsors []string) error {
	if len(o.Roles.Customers) == 0 {
		return nil
	}
	for _, s := range sponsors {
		if !o.Roles.Customer(s) {
			return fmt.Errorf("%w: %s is not a customer account on this server", engagements.ErrInvalid, s)
		}
	}
	return nil
}
