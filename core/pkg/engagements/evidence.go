package engagements

import (
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/journal"
)

// EvidenceItem is one signed business decision, re-verified.
type EvidenceItem struct {
	Kind     string    `json:"kind"` // scope | requirement | deliverable
	ID       string    `json:"id"`
	Title    string    `json:"title"`
	Status   string    `json:"status"`
	Decision string    `json:"decision,omitempty"`
	By       string    `json:"by,omitempty"`
	At       time.Time `json:"at,omitzero"`
	Digest   string    `json:"digest,omitempty"`
	Verified bool      `json:"verified"`
	Problem  string    `json:"problem,omitempty"`
	SignOff  *SignOff  `json:"signOff,omitempty"`
}

// Evidence is an engagement's compliance evidence pack: every sign-off with
// its signature re-verified against the current content, and the
// engagement's audit trail with the hash chain checked.
type Evidence struct {
	Engagement   Engagement      `json:"engagement"`
	GeneratedAt  time.Time       `json:"generatedAt"`
	SignOffs     []EvidenceItem  `json:"signOffs"`
	Outstanding  []EvidenceItem  `json:"outstanding"` // requirements without a valid sign-off
	Audit        []journal.Entry `json:"audit"`
	AuditIntact  bool            `json:"auditIntact"`
	AuditProblem string          `json:"auditProblem,omitempty"`
}

// Evidence builds the evidence pack for one engagement.
func (s *Service) Evidence(eid string) (Evidence, error) {
	e, ok := s.Get(eid)
	if !ok {
		return Evidence{}, ErrNotFound
	}
	ev := Evidence{Engagement: e, GeneratedAt: s.now().UTC(), SignOffs: []EvidenceItem{}, Outstanding: []EvidenceItem{}}
	item := func(kind, id, title, status, contentDigest string, so *SignOff) EvidenceItem {
		it := EvidenceItem{Kind: kind, ID: id, Title: title, Status: status, SignOff: so}
		if so == nil {
			return it
		}
		it.Decision, it.By, it.At, it.Digest = so.Decision, so.By, so.At, so.Digest
		if err := s.VerifySignOff(so, kind, id, eid, contentDigest); err != nil {
			it.Problem = err.Error()
		} else {
			it.Verified = true
		}
		return it
	}
	reqs := s.Requirements(eid)
	if e.ScopeSignOff != nil {
		ev.SignOffs = append(ev.SignOffs, s.scopeEvidence(eid, reqs, e.ScopeSignOff))
	}
	for _, r := range reqs {
		it := item("requirement", r.ID, r.Title, r.Status, reqDigest(r), r.SignOff)
		if r.SignOff != nil {
			ev.SignOffs = append(ev.SignOffs, it)
		}
		if !it.Verified || it.Decision != "approve" {
			ev.Outstanding = append(ev.Outstanding, it)
		}
	}
	for _, d := range s.Deliverables(eid) {
		if d.SignOff != nil {
			ev.SignOffs = append(ev.SignOffs, item("deliverable", d.ID, d.Title, d.Status, digest([]byte(d.Content)), d.SignOff))
		}
	}
	a, err := s.Audit(eid)
	if err != nil {
		return ev, err
	}
	ev.Audit = a
	if err := s.VerifyAudit(); err != nil {
		ev.AuditProblem = err.Error()
	} else {
		ev.AuditIntact = true
	}
	return ev, nil
}
