package rbac

import (
	"fmt"
	"path"
	"slices"
	"strings"

	core "github.com/SmartTarun/OpsReport.ai/core/pkg/rbac"
)

// CustomRole is an Enterprise role beyond the open core's built-in ones:
// any set of core actions, granted to logins or identity-provider groups,
// limited to environments, engagements and repositories by path.Match globs
// ("prod-*", "acme-*", "payments/*"). Deny roles take precedence, which the
// built-in roles cannot express ("contractors never touch prod").
type CustomRole struct {
	Name         string
	Actions      []core.Action
	Subjects     []string // logins, or "group:<name>"
	Environments []string // globs; empty = any
	Engagements  []string
	Repos        []string
	Deny         bool
}

// CustomRoles plugs into core/pkg/rbac as its Extension: it decides when a
// custom role matches, and otherwise leaves the decision to the built-in
// roles.
type CustomRoles struct{ roles []CustomRole }

// NewCustomRoles checks the patterns and returns the extension.
func NewCustomRoles(roles []CustomRole) (*CustomRoles, error) {
	for _, r := range roles {
		if r.Name == "" || len(r.Actions) == 0 || len(r.Subjects) == 0 {
			return nil, fmt.Errorf("custom role %q needs a name, actions and subjects", r.Name)
		}
		for _, p := range slices.Concat(r.Environments, r.Engagements, r.Repos) {
			if _, err := path.Match(p, ""); err != nil {
				return nil, fmt.Errorf("custom role %q: bad pattern %q: %w", r.Name, p, err)
			}
		}
	}
	return &CustomRoles{roles: slices.Clone(roles)}, nil
}

func globs(pats []string, v string) bool {
	if len(pats) == 0 {
		return true
	}
	if v == "" {
		return false
	}
	for _, p := range pats {
		if ok, _ := path.Match(p, v); ok {
			return true
		}
	}
	return false
}

func (r CustomRole) applies(login string, groups []string, a core.Action, s core.Scope) bool {
	who := slices.ContainsFunc(r.Subjects, func(sub string) bool {
		g, isGroup := strings.CutPrefix(sub, core.GroupPrefix)
		return (!isGroup && sub == login) || (isGroup && slices.Contains(groups, g))
	})
	return who && slices.Contains(r.Actions, a) && globs(r.Environments, s.Environment) &&
		globs(r.Engagements, s.Engagement) && globs(r.Repos, s.Repo)
}

// Allowed implements core/pkg/rbac.Extension.
func (c *CustomRoles) Allowed(login string, groups []string, a core.Action, s core.Scope) (allow, decided bool) {
	for _, r := range c.roles {
		if r.Deny && r.applies(login, groups, a, s) {
			return false, true
		}
	}
	for _, r := range c.roles {
		if !r.Deny && r.applies(login, groups, a, s) {
			return true, true
		}
	}
	return false, false
}

var _ core.Extension = (*CustomRoles)(nil)
