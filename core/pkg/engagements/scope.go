package engagements

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strconv"
)

// The customer agrees the scope before the build starts: one signed decision
// over every requirement's wording and priority. The agreement covers the
// scope as it was when signed; adding or rewording a requirement later
// leaves it out of date until the customer agrees again.

// scopeDigest covers what the customer agrees to: each requirement's id,
// title, detail, priority and acceptance criteria, in id order. Status is
// left out, so delivering work does not undo the agreement.
func scopeDigest(reqs []Requirement) string {
	type item struct {
		ID, Title, Detail, Priority string
		Acceptance                  []string
	}
	items := make([]item, 0, len(reqs))
	for _, r := range reqs {
		items = append(items, item{r.ID, r.Title, r.Detail, r.Priority, r.Acceptance})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	raw, _ := json.Marshal(items)
	return digest(raw)
}

// ScopeState says where the customer's agreement to the scope stands.
type ScopeState struct {
	Agreed  bool     `json:"agreed"`  // approved, and the scope has not changed since
	Changed bool     `json:"changed"` // approved once, but the scope changed after
	Pending bool     `json:"pending"` // there is scope and no current agreement
	SignOff *SignOff `json:"signOff,omitempty"`
}

// Scope reports the scope agreement of an engagement.
func (s *Service) Scope(eid string) ScopeState {
	reqs := s.Requirements(eid)
	e, _ := s.Get(eid)
	st := ScopeState{SignOff: e.ScopeSignOff}
	if len(reqs) == 0 {
		return st
	}
	if so := e.ScopeSignOff; so != nil && so.Decision == "approve" {
		if so.Digest == scopeDigest(reqs) {
			st.Agreed = true
			return st
		}
		st.Changed = true
	}
	st.Pending = true
	return st
}

// SignOffScope records the customer's signed decision on the whole scope.
// Approving marks every proposed requirement agreed; rejecting keeps them
// proposed, with the customer's comment.
func (s *Service) SignOffScope(eid, by, decision, comment string) (Engagement, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.d.Engagements[eid]
	if !ok {
		return Engagement{}, ErrNotFound
	}
	reqs := []Requirement{}
	for _, r := range s.d.Requirements[eid] {
		reqs = append(reqs, *r)
	}
	if len(reqs) == 0 {
		return *e, fmt.Errorf("%w: there is no scope to agree yet: add the requirements first", ErrState)
	}
	if slices.Contains(e.Team, by) {
		return *e, fmt.Errorf("%w: %s is on the delivery team; the customer agrees the scope", ErrSelfSignOff, by)
	}
	if s.CustomerSignOff != nil && (!s.CustomerSignOff(by) || !e.Invited(by)) {
		return *e, fmt.Errorf("%w: only the customer's invited sponsors can agree the scope", ErrSelfSignOff)
	}
	d := scopeDigest(reqs)
	so, err := s.sign("scope", "scope", eid, d, by, decision, comment)
	if err != nil {
		return *e, err
	}
	e.ScopeSignOff = so
	agreed := 0
	if decision == "approve" {
		for _, r := range s.d.Requirements[eid] {
			if r.Status == "proposed" {
				r.Status, r.UpdatedAt = "agreed", s.now().UTC()
				agreed++
			}
		}
	}
	if err := s.saveLocked(); err != nil {
		return *e, err
	}
	s.record("scope.signoff", by, eid, map[string]string{"decision": decision, "requirements": strconv.Itoa(len(reqs)), "agreed": strconv.Itoa(agreed), "digest": d})
	return *e, nil
}

// scopeEvidence is the scope agreement as an evidence item, re-verified
// against the scope as it is now.
func (s *Service) scopeEvidence(eid string, reqs []Requirement, so *SignOff) EvidenceItem {
	it := EvidenceItem{Kind: "scope", ID: "scope", Title: "Scope: " + strconv.Itoa(len(reqs)) + " requirements", Status: "agreed", SignOff: so,
		Decision: so.Decision, By: so.By, At: so.At, Digest: so.Digest}
	if so.Decision != "approve" {
		it.Status = "sent back"
	}
	if err := s.VerifySignOff(so, "scope", "scope", eid, so.Digest); err != nil {
		it.Problem = err.Error()
		return it
	}
	if so.Digest != scopeDigest(reqs) {
		it.Status, it.Problem = "changed since", "the scope changed after the customer agreed it"
		return it
	}
	it.Verified = true
	return it
}
