package server

import (
	"net/http"
	"regexp"
	"slices"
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
}

// Customer reports whether login is a customer account.
func (r Roles) Customer(login string) bool { return slices.Contains(r.Customers, login) }

// Admin reports whether login may change server-wide settings.
func (r Roles) Admin(login string) bool {
	return !r.Customer(login) && (len(r.Admins) == 0 || slices.Contains(r.Admins, login))
}

// customerWrites are the only changes a customer account may make.
var customerWrites = regexp.MustCompile(`^/api/(engagements/[^/]+/(requirements/[^/]+/signoff|deliverables/[^/]+/signoff|chat)|graph/sync)$`)

// teamReads are delivery-team pages a customer account cannot open: code,
// modules, runs, access tokens and server settings.
var teamReads = regexp.MustCompile(`^/api/(repos|modules|runs|tokens|pipeline|ai/settings|ai/providers|fde/dashboard)(/|$)`)

// adminWrites change the server for everyone.
var adminWrites = regexp.MustCompile(`^/api/ai/settings$`)

// guard enforces Roles on API writes. It runs after authentication.
func (o Options) guard(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		who := login(r)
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
