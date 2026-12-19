package engagements

import (
	"slices"
	"time"
)

// Story is a business requirement as the dashboard lists it.
type Story struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Priority string `json:"priority"`
	Status   string `json:"status"`
}

// agreementStates in the order the dashboard lists them: what needs
// attention first.
var agreementStates = []string{"invalid", "waiting", "rejected", "on-file", "signed"}

// Agreement is something the customer agrees to: a statement of work, a
// delivered requirement or a drafted deliverable.
type Agreement struct {
	Kind  string `json:"kind"` // sow | requirement | deliverable
	ID    string `json:"id"`
	Title string `json:"title"`
	// State is waiting (needs a sign-off), signed (signature verified against
	// the current content), rejected, invalid (recorded as signed, but the
	// signature does not cover the current content) or on-file (a statement
	// of work: it is stored here, but not signed in Ops-release.ai).
	State string    `json:"state"`
	By    string    `json:"by,omitempty"`
	At    time.Time `json:"at,omitzero"`
}

// Summary is an engagement's stories and agreements for the dashboard. It is
// a read model: nothing decides on it.
type Summary struct {
	Stories         []Story        `json:"stories"`
	StoryCounts     map[string]int `json:"storyCounts"` // by status, every status present
	Agreements      []Agreement    `json:"agreements"`
	AgreementCounts map[string]int `json:"agreementCounts"` // by state, every state present
}

// Summary builds the dashboard summary of one engagement.
func (s *Service) Summary(eid string) (Summary, error) {
	if _, ok := s.Get(eid); !ok {
		return Summary{}, ErrNotFound
	}
	out := Summary{Stories: []Story{}, StoryCounts: map[string]int{}, Agreements: []Agreement{}, AgreementCounts: map[string]int{}}
	for _, st := range reqStatus {
		out.StoryCounts[st] = 0
	}
	for _, st := range agreementStates {
		out.AgreementCounts[st] = 0
	}
	add := func(a Agreement, so *SignOff) {
		if so != nil && a.State != "waiting" {
			a.By, a.At = so.By, so.At
		}
		out.Agreements = append(out.Agreements, a)
		out.AgreementCounts[a.State]++
	}
	verified := func(so *SignOff, kind, id, contentDigest string) string {
		if s.VerifySignOff(so, kind, id, eid, contentDigest) != nil {
			return "invalid"
		}
		return "signed"
	}
	for _, d := range s.Documents(eid) {
		if d.Category == "sow" {
			add(Agreement{Kind: "sow", ID: d.ID, Title: d.Name, State: "on-file", At: d.UploadedAt}, nil)
		}
	}
	for _, r := range s.Requirements(eid) {
		out.Stories = append(out.Stories, Story{ID: r.ID, Title: r.Title, Priority: r.Priority, Status: r.Status})
		out.StoryCounts[r.Status]++
		a := Agreement{Kind: "requirement", ID: r.ID, Title: r.Title}
		switch {
		case r.Status == "signed-off":
			a.State = verified(r.SignOff, "requirement", r.ID, reqDigest(r))
		case r.Status == "delivered":
			a.State = "waiting"
		case r.SignOff != nil && r.SignOff.Decision == "reject":
			a.State = "rejected"
		default:
			continue // not delivered yet: nothing to agree to
		}
		add(a, r.SignOff)
	}
	for _, d := range s.Deliverables(eid) {
		a := Agreement{Kind: "deliverable", ID: d.ID, Title: d.Title}
		switch d.Status {
		case "draft":
			a.State = "waiting"
		case "rejected":
			a.State = "rejected"
		default: // signed-off, applied
			a.State = verified(d.SignOff, "deliverable", d.ID, digest([]byte(d.Content)))
		}
		add(a, d.SignOff)
	}
	slices.SortStableFunc(out.Agreements, func(a, b Agreement) int {
		return slices.Index(agreementStates, a.State) - slices.Index(agreementStates, b.State)
	})
	return out, nil
}
