// Package rbac is the open-core role-based access control of the server:
// built-in roles, the actions each role may take, FDE teams, and role
// assignments ("bindings") to a person or an identity-provider group, scoped
// to the whole organisation, one team, one engagement or one environment.
// Every change is recorded in a hash-chained audit journal.
//
// Custom roles, fine-grained policies and isolation between separate
// organisations are enterprise features; they plug in through Extension.
package rbac

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/journal"
)

// Role is a built-in role.
type Role string

// Built-in roles.
const (
	Admin        Role = "admin"         // the whole organisation: settings, teams, roles
	TeamAdmin    Role = "team-admin"    // one team: its members, roles and engagements
	DeliveryLead Role = "delivery-lead" // runs delivery: everything but settings and roles
	FDE          Role = "fde"           // engagements, code and promotions; no approvals
	Approver     Role = "approver"      // signs approvals (usually scoped to an environment)
	Viewer       Role = "viewer"        // reads everything in scope, changes nothing
	Customer     Role = "customer"      // a customer sponsor: their engagements, questions, sign-offs
)

// Action is something a person can do.
type Action string

// Actions checked by the server.
const (
	ManageSettings   Action = "settings.manage" // AI provider, Copilot policy
	ManageTeams      Action = "teams.manage"    // create and delete teams
	ManageRoles      Action = "roles.manage"    // assign roles
	CreateEngagement Action = "engagement.create"
	EditEngagement   Action = "engagement.edit"
	ViewEngagement   Action = "engagement.view"
	SignOff          Action = "engagement.signoff" // customer sign-offs
	AskAssistant     Action = "assistant.ask"
	WriteCode        Action = "code.write" // repos, commits, the coding agent
	ViewDelivery     Action = "delivery.view"
	Promote          Action = "release.promote"
	Approve          Action = "release.approve"
	Rollback         Action = "release.rollback"
	ManageTokens     Action = "tokens.manage"
	QueryData        Action = "data.query"  // browse and query customer databases, dashboards
	ManageData       Action = "data.manage" // add, change and remove database connections
)

// RoleInfo describes a role for the admin page.
type RoleInfo struct {
	Role        Role     `json:"role"`
	Label       string   `json:"label"`
	Description string   `json:"description"`
	Actions     []Action `json:"actions"`
}

var (
	team   = []Action{CreateEngagement, EditEngagement, ViewEngagement, AskAssistant, WriteCode, ViewDelivery, Promote, ManageTokens, QueryData}
	leader = append(slices.Clone(team), Approve, Rollback, ManageData)
)

// Builtin is the role catalogue, most powerful first.
var Builtin = []RoleInfo{
	{Admin, "Organisation admin", "Everything, in every team: settings, teams and roles.",
		append(slices.Clone(leader), ManageSettings, ManageTeams, ManageRoles)},
	{TeamAdmin, "Team admin", "Runs one FDE team: its members, their roles and its engagements.",
		append(slices.Clone(leader), ManageRoles)},
	{DeliveryLead, "Delivery lead", "Runs delivery: engagements, code, promotions, approvals and rollbacks.", leader},
	{FDE, "FDE", "Works on engagements and code and promotes releases. Cannot approve or roll back.", team},
	{Approver, "Approver", "Signs approvals, usually for one environment. Reads the delivery record.",
		[]Action{ViewEngagement, ViewDelivery, AskAssistant, Approve}},
	{Viewer, "Viewer", "Reads everything in scope and changes nothing.", []Action{ViewEngagement, ViewDelivery}},
	{Customer, "Customer sponsor", "Reads their engagements, asks the assistant and gives sign-offs.",
		[]Action{ViewEngagement, AskAssistant, SignOff}},
}

// Info returns a role's catalogue entry.
func Info(r Role) (RoleInfo, bool) {
	for _, i := range Builtin {
		if i.Role == r {
			return i, true
		}
	}
	return RoleInfo{}, false
}

// Grants reports whether r allows a.
func (r Role) Grants(a Action) bool {
	i, ok := Info(r)
	return ok && slices.Contains(i.Actions, a)
}

// Scope is where something happens. Empty fields mean "anywhere".
type Scope struct {
	Team        string `json:"team,omitempty"`
	Engagement  string `json:"engagement,omitempty"`
	Environment string `json:"environment,omitempty"`
	Repo        string `json:"repo,omitempty"`
}

// Team is an FDE team: its engagements and repositories.
type Team struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Engagements []string  `json:"engagements"`
	Repos       []string  `json:"repos"`
	CreatedBy   string    `json:"createdBy"`
	CreatedAt   time.Time `json:"createdAt"`
}

// Binding gives a subject a role within a scope. Subject is a login, or
// "group:<name>" for a group from the identity provider (OIDC).
type Binding struct {
	ID          string    `json:"id"`
	Subject     string    `json:"subject"`
	Role        Role      `json:"role"`
	Team        string    `json:"team,omitempty"`
	Engagement  string    `json:"engagement,omitempty"`
	Environment string    `json:"environment,omitempty"`
	Source      string    `json:"source"` // console | env
	By          string    `json:"by"`
	At          time.Time `json:"at"`
}

// GroupPrefix marks a binding's subject as a group.
const GroupPrefix = "group:"

// Extension lets an enterprise module decide first (custom roles,
// fine-grained policies). decided false leaves the decision to the
// built-in roles.
type Extension interface {
	Allowed(login string, groups []string, a Action, s Scope) (allow, decided bool)
}

// Errors.
var (
	ErrInvalid   = errors.New("rbac: invalid")
	ErrNotFound  = errors.New("rbac: not found")
	ErrForbidden = errors.New("rbac: not allowed")
)

type state struct {
	Teams    []Team    `json:"teams"`
	Bindings []Binding `json:"bindings"`
	Seq      int       `json:"seq"`
	// Names are people's display names by login, set on the Admin page when
	// someone is given a role, so a new customer contact needs no restart.
	Names map[string]string `json:"names,omitempty"`
}

// Store keeps teams and bindings in dir/rbac.json.
type Store struct {
	mu     sync.Mutex
	path   string
	audit  *journal.Journal
	d      state
	groups map[string][]string // groups last seen for each login (from sign-in)
	// Default is the role of a signed-in person with no binding ("" = none).
	// It keeps servers without any role set up working as before.
	Default Role
	Ext     Extension
	Now     func() time.Time
}

// Open opens (or creates) the store in dir.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := &Store{path: filepath.Join(dir, "rbac.json"), groups: map[string][]string{}}
	var err error
	if s.audit, err = journal.Open(filepath.Join(dir, "audit.jsonl")); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(s.path)
	switch {
	case err == nil:
		if err := json.Unmarshal(raw, &s.d); err != nil {
			return nil, fmt.Errorf("rbac: %s: %w", s.path, err)
		}
	case !errors.Is(err, os.ErrNotExist):
		return nil, err
	}
	return s, nil
}

func (s *Store) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now().UTC()
}

func (s *Store) saveLocked() error {
	raw, err := json.MarshalIndent(s.d, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func (s *Store) record(kind, actor string, detail map[string]string) {
	if detail == nil {
		detail = map[string]string{}
	}
	detail["actor"] = actor
	_, _ = s.audit.Append(journal.Entry{Kind: journal.Kind(kind), Time: s.now(), Detail: detail})
}

// Audit returns the most recent changes, newest first.
func (s *Store) Audit(n int) []journal.Entry {
	all, _ := journal.ReadAll(s.audit.Path())
	slices.Reverse(all)
	if n > 0 && len(all) > n {
		all = all[:n]
	}
	return all
}

// NoteGroups records the groups a login signed in with, so group bindings
// apply to it.
func (s *Store) NoteGroups(login string, groups []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if groups == nil {
		return
	}
	s.groups[login] = slices.Clone(groups)
}

// Groups returns the groups last seen for login.
func (s *Store) Groups(login string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.groups[login])
}

// ---- Teams -----------------------------------------------------------------

var slugRE = regexp.MustCompile(`[^a-z0-9]+`)

// Teams lists the teams by name.
func (s *Store) Teams() []Team {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := slices.Clone(s.d.Teams)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Team returns one team.
func (s *Store) Team(id string) (Team, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.teamLocked(id)
	if i < 0 {
		return Team{}, false
	}
	return s.d.Teams[i], true
}

func (s *Store) teamLocked(id string) int {
	return slices.IndexFunc(s.d.Teams, func(t Team) bool { return t.ID == id })
}

// CreateTeam makes a team.
func (s *Store) CreateTeam(name, actor string) (Team, error) {
	name = strings.TrimSpace(name)
	id := strings.Trim(slugRE.ReplaceAllString(strings.ToLower(name), "-"), "-")
	if id == "" || len(name) > 80 {
		return Team{}, fmt.Errorf("%w: a team needs a name", ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.teamLocked(id) >= 0 {
		return Team{}, fmt.Errorf("%w: a team called %q already exists", ErrInvalid, name)
	}
	t := Team{ID: id, Name: name, Engagements: []string{}, Repos: []string{}, CreatedBy: actor, CreatedAt: s.now()}
	s.d.Teams = append(s.d.Teams, t)
	if err := s.saveLocked(); err != nil {
		s.d.Teams = s.d.Teams[:len(s.d.Teams)-1]
		return Team{}, err
	}
	s.record("rbac.team.created", actor, map[string]string{"team": id, "name": name})
	return t, nil
}

// DeleteTeam removes a team and the bindings scoped to it.
func (s *Store) DeleteTeam(id, actor string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.teamLocked(id)
	if i < 0 {
		return ErrNotFound
	}
	old := s.d
	s.d.Teams = slices.Delete(slices.Clone(s.d.Teams), i, i+1)
	s.d.Bindings = slices.DeleteFunc(slices.Clone(s.d.Bindings), func(b Binding) bool { return b.Team == id })
	if err := s.saveLocked(); err != nil {
		s.d = old
		return err
	}
	s.record("rbac.team.deleted", actor, map[string]string{"team": id})
	return nil
}

// SetTeamItems sets a team's engagements and repositories. An engagement or
// repository belongs to one team at most: it moves out of any other.
func (s *Store) SetTeamItems(id string, engagements, repos []string, actor string) (Team, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.teamLocked(id)
	if i < 0 {
		return Team{}, ErrNotFound
	}
	clean := func(in []string) []string {
		out := []string{}
		for _, x := range in {
			if x = strings.TrimSpace(x); x != "" && !slices.Contains(out, x) {
				out = append(out, x)
			}
		}
		sort.Strings(out)
		return out
	}
	// Repositories are scoped as owner/name, the way releases name them once
	// the source prefix is off; "hosted:owner/name" (as a release shows it)
	// would otherwise never match and quietly leave the team without access.
	for k, r := range repos {
		repos[k] = strings.TrimPrefix(strings.TrimSpace(r), "hosted:")
	}
	engagements, repos = clean(engagements), clean(repos)
	old := s.d
	s.d.Teams = slices.Clone(s.d.Teams)
	for j := range s.d.Teams {
		if j == i {
			continue
		}
		t := &s.d.Teams[j]
		t.Engagements = slices.DeleteFunc(slices.Clone(t.Engagements), func(e string) bool { return slices.Contains(engagements, e) })
		t.Repos = slices.DeleteFunc(slices.Clone(t.Repos), func(r string) bool { return slices.Contains(repos, r) })
	}
	s.d.Teams[i].Engagements, s.d.Teams[i].Repos = engagements, repos
	if err := s.saveLocked(); err != nil {
		s.d = old
		return Team{}, err
	}
	s.record("rbac.team.items", actor, map[string]string{"team": id, "engagements": strings.Join(engagements, ","), "repos": strings.Join(repos, ",")})
	return s.d.Teams[i], nil
}

// AddToTeam puts one engagement into a team (for a team admin creating one).
func (s *Store) AddToTeam(id, engagement, actor string) error {
	t, ok := s.Team(id)
	if !ok {
		return ErrNotFound
	}
	_, err := s.SetTeamItems(id, append(t.Engagements, engagement), t.Repos, actor)
	return err
}

// TeamOf returns the team an engagement or repository belongs to ("" for none).
func (s *Store) TeamOf(sc Scope) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.teamOfLocked(sc)
}

func (s *Store) teamOfLocked(sc Scope) string {
	for _, t := range s.d.Teams {
		if (sc.Engagement != "" && slices.Contains(t.Engagements, sc.Engagement)) || (sc.Repo != "" && slices.Contains(t.Repos, sc.Repo)) {
			return t.ID
		}
	}
	return ""
}

// ---- Bindings --------------------------------------------------------------

// Bindings lists every binding.
func (s *Store) Bindings() []Binding {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.d.Bindings)
}

// SetName records a person's display name ("" removes it).
func (s *Store) SetName(login, name, actor string) error {
	login, name = strings.TrimSpace(login), strings.TrimSpace(name)
	if login == "" || strings.HasPrefix(login, GroupPrefix) || len(name) > 100 || strings.ContainsAny(name, "\n\r\t;=") {
		return fmt.Errorf("%w: a name is up to 100 characters, for a login", ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.d.Names == nil {
		s.d.Names = map[string]string{}
	}
	old := s.d.Names[login]
	if old == name {
		return nil
	}
	if name == "" {
		delete(s.d.Names, login)
	} else {
		s.d.Names[login] = name
	}
	if err := s.saveLocked(); err != nil {
		return err
	}
	s.record("rbac.person.named", actor, map[string]string{"subject": login, "name": name})
	return nil
}

// Names returns the display names set on the Admin page.
func (s *Store) Names() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]string, len(s.d.Names))
	for k, v := range s.d.Names {
		out[k] = v
	}
	return out
}

// Add saves a binding. The caller checks that actor may make it (MayGrant).
func (s *Store) Add(b Binding, actor string) (Binding, error) {
	b.Subject = strings.TrimSpace(b.Subject)
	if b.Subject == "" || b.Subject == GroupPrefix || strings.ContainsAny(b.Subject, " \t\n") {
		return Binding{}, fmt.Errorf("%w: a binding needs a login or group:<name>", ErrInvalid)
	}
	if _, ok := Info(b.Role); !ok {
		return Binding{}, fmt.Errorf("%w: unknown role %q", ErrInvalid, b.Role)
	}
	if b.Role == Admin && (b.Team != "" || b.Engagement != "" || b.Environment != "") {
		return Binding{}, fmt.Errorf("%w: organisation admin covers everything; give a team admin role for one team", ErrInvalid)
	}
	if b.Role == TeamAdmin && b.Team == "" {
		return Binding{}, fmt.Errorf("%w: a team admin needs a team", ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if b.Team != "" && s.teamLocked(b.Team) < 0 {
		return Binding{}, fmt.Errorf("%w: no team %q", ErrNotFound, b.Team)
	}
	for _, x := range s.d.Bindings {
		if x.Subject == b.Subject && x.Role == b.Role && x.Team == b.Team && x.Engagement == b.Engagement && x.Environment == b.Environment {
			return x, nil // idempotent
		}
	}
	s.d.Seq++
	b.ID = "rb-" + strconv.Itoa(s.d.Seq)
	if b.Source == "" {
		b.Source = "console"
	}
	b.By, b.At = actor, s.now()
	s.d.Bindings = append(s.d.Bindings, b)
	if err := s.saveLocked(); err != nil {
		s.d.Bindings = s.d.Bindings[:len(s.d.Bindings)-1]
		s.d.Seq--
		return Binding{}, err
	}
	s.record("rbac.role.granted", actor, map[string]string{"binding": b.ID, "subject": b.Subject, "role": string(b.Role),
		"team": b.Team, "engagement": b.Engagement, "environment": b.Environment})
	return b, nil
}

// Remove deletes a binding.
func (s *Store) Remove(id, actor string) (Binding, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.d.Bindings, func(b Binding) bool { return b.ID == id })
	if i < 0 {
		return Binding{}, ErrNotFound
	}
	b := s.d.Bindings[i]
	old := s.d.Bindings
	s.d.Bindings = slices.Delete(slices.Clone(s.d.Bindings), i, i+1)
	if err := s.saveLocked(); err != nil {
		s.d.Bindings = old
		return Binding{}, err
	}
	s.record("rbac.role.revoked", actor, map[string]string{"binding": b.ID, "subject": b.Subject, "role": string(b.Role),
		"team": b.Team, "engagement": b.Engagement, "environment": b.Environment})
	return b, nil
}

// Seed adds bindings from the server's settings (OPRELEASE_ADMINS, ...) that
// are not there yet. It never removes anything.
func (s *Store) Seed(bs []Binding) error {
	for _, b := range bs {
		b.Source = "env"
		if _, err := s.Add(b, "server settings"); err != nil {
			return err
		}
	}
	return nil
}

// ---- Decisions -------------------------------------------------------------

// matching returns the bindings that apply to login (directly or by group).
func (s *Store) matchingLocked(login string, groups []string) []Binding {
	if groups == nil {
		groups = s.groups[login]
	}
	var out []Binding
	for _, b := range s.d.Bindings {
		if b.Subject == login || (strings.HasPrefix(b.Subject, GroupPrefix) && slices.Contains(groups, strings.TrimPrefix(b.Subject, GroupPrefix))) {
			out = append(out, b)
		}
	}
	return out
}

// For returns the bindings that apply to login, with the default role when
// it has none.
func (s *Store) For(login string) []Binding {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.forLocked(login, nil)
}

func (s *Store) forLocked(login string, groups []string) []Binding {
	bs := s.matchingLocked(login, groups)
	if len(bs) == 0 && s.Default != "" && login != "" {
		bs = []Binding{{Subject: login, Role: s.Default, Source: "default"}}
	}
	return bs
}

// covers reports whether a binding's scope includes sc.
func (s *Store) coversLocked(b Binding, a Action, sc Scope) bool {
	// An environment limits release actions (promote, approve, roll back),
	// which always name one; other actions are not about an environment.
	if b.Environment != "" && sc.Environment != "" && b.Environment != sc.Environment {
		return false
	}
	if b.Environment != "" && sc.Environment == "" && (a == Promote || a == Approve || a == Rollback) {
		return false
	}
	if b.Engagement != "" && b.Engagement != sc.Engagement {
		return false
	}
	if b.Team != "" {
		t := sc.Team
		if t == "" {
			t = s.teamOfLocked(sc)
		}
		if t != b.Team {
			return false
		}
	}
	return true
}

func (s *Store) hasAdminLocked() bool {
	return slices.ContainsFunc(s.d.Bindings, func(b Binding) bool { return b.Role == Admin })
}

// Allowed reports whether login may take action a in scope sc.
func (s *Store) Allowed(login string, a Action, sc Scope) bool {
	return s.AllowedAs(login, nil, a, sc)
}

// AllowedAs is Allowed with the groups of the current sign-in (nil: the
// groups last seen for login).
func (s *Store) AllowedAs(login string, groups []string, a Action, sc Scope) bool {
	if login == "" {
		return false
	}
	if s.Ext != nil {
		g := groups
		if g == nil {
			g = s.Groups(login)
		}
		if allow, decided := s.Ext.Allowed(login, g, a, sc); decided {
			return allow
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	bs := s.forLocked(login, groups)
	// Until someone is made organisation admin, the delivery team runs the
	// server, as before roles existed; otherwise nobody could assign one.
	if !s.hasAdminLocked() && (a == ManageSettings || a == ManageTeams || a == ManageRoles) {
		return slices.ContainsFunc(bs, func(b Binding) bool { return b.Role != Customer && b.Role != Viewer && b.Role != Approver })
	}
	for _, b := range bs {
		if b.Role.Grants(a) && s.coversLocked(b, a, sc) {
			return true
		}
	}
	return false
}

// IsCustomer reports whether every role login has is the customer role.
func (s *Store) IsCustomer(login string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	bs := s.forLocked(login, nil)
	return len(bs) > 0 && !slices.ContainsFunc(bs, func(b Binding) bool { return b.Role != Customer })
}

// CustomerOn reports whether login has the customer role on engagement id
// itself (directly or through a group).
func (s *Store) CustomerOn(login, id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.ContainsFunc(s.matchingLocked(login, nil), func(b Binding) bool { return b.Role == Customer && b.Engagement == id })
}

// MayGrant reports whether actor may add or remove b: an organisation admin
// anything; a team admin roles inside their own team (team-scoped, or for an
// engagement of that team), never organisation admin.
func (s *Store) MayGrant(actor string, b Binding) bool {
	if s.Allowed(actor, ManageRoles, Scope{}) && s.orgWide(actor) {
		return true
	}
	if b.Role == Admin {
		return false
	}
	sc := Scope{Team: b.Team, Engagement: b.Engagement}
	if b.Team == "" && b.Engagement == "" {
		return false // org-wide roles need an organisation admin
	}
	if b.Team == "" {
		sc.Team = s.TeamOf(Scope{Engagement: b.Engagement})
		if sc.Team == "" {
			return false
		}
	}
	return s.Allowed(actor, ManageRoles, sc)
}

// orgWide reports whether actor holds ManageRoles without a scope.
func (s *Store) orgWide(actor string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.hasAdminLocked() {
		return true
	}
	for _, b := range s.forLocked(actor, nil) {
		if b.Role == Admin {
			return true
		}
	}
	return false
}

// OrgAdmin reports whether login is an organisation admin.
func (s *Store) OrgAdmin(login string) bool {
	return s.Allowed(login, ManageTeams, Scope{}) && s.orgWide(login)
}

// AdminOfTeams lists the teams login administers (all of them for an
// organisation admin).
func (s *Store) AdminOfTeams(login string) []string {
	var out []string
	for _, t := range s.Teams() {
		if s.Allowed(login, ManageRoles, Scope{Team: t.ID}) {
			out = append(out, t.ID)
		}
	}
	return out
}

func dirOf(s *Store) string { return filepath.Dir(s.path) }
