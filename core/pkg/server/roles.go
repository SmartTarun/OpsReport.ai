package server

import (
	"github.com/SmartTarun/OpsReport.ai/core/pkg/llm"

	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/engagements"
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
func (r Roles) Customer(login string) bool { return slices.Contains(r.Customers, login) }

// Admin reports whether login may change server-wide settings.
func (r Roles) Admin(login string) bool {
	return !r.Customer(login) && (len(r.Admins) == 0 || slices.Contains(r.Admins, login))
}

// customerWrites are the only changes a customer account may make.
var customerWrites = regexp.MustCompile(`^/api/(engagements/[^/]+/(requirements/[^/]+/signoff|deliverables/[^/]+/signoff|scope/signoff|chat)|graph/sync)$`)

// teamReads are delivery-team pages a customer account cannot open: code,
// modules, runs, access tokens and server settings.
var teamReads = regexp.MustCompile(`^/api/(repos|modules|runs|tokens|pipeline|ai/settings|ai/providers|fde/dashboard|releases|environments|overview|deployments|graph/(schema|objects|object|events|verify))(/|$)`)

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
		// A customer account reaches only the engagements it is invited to.
		// Others answer as if they did not exist.
		if m := engagementPath.FindStringSubmatch(r.URL.Path); m != nil && m[1] != "sample" && o.Roles.Customer(who) && o.Engagements != nil {
			if e, ok := o.Engagements.Get(m[1]); !ok || !e.Invited(who) {
				writeJSON(w, http.StatusNotFound, errBody("no such engagement"))
				return
			}
		}
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			if o.Roles.Customer(who) && teamReads.MatchString(r.URL.Path) {
				writeJSON(w, http.StatusForbidden, errBody("this page is for the delivery team"))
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
		}
		h.ServeHTTP(w, r)
	})
}

// sees reports whether login may see engagement e: everyone on the
// delivery team sees every engagement, a customer only those it is invited to.
func (o Options) sees(login string, e engagements.Engagement) bool {
	return !o.Roles.Customer(login) || e.Invited(login)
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
