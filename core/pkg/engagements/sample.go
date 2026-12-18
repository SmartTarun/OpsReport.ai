package engagements

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// A sample engagement lets a new user explore a filled-in workspace before
// creating their own. It is marked Sample and is the only kind of
// engagement that can be deleted; the audit trail keeps its history.

// ErrNotSample refuses to delete a real engagement.
var ErrNotSample = errors.New("engagements: only the sample engagement can be deleted")

const sampleCustomer, sampleName = "Acme Retail (sample)", "Online store on AWS"

const sampleSOW = `# Statement of work: Acme Retail online store (sample)

This is a sample document for exploring Ops-release.ai. The customer and figures are made up.

## Scope
Acme Retail moves its online store to AWS. We deliver the network, a container platform for the store,
a managed PostgreSQL database and a release pipeline with approvals for QA and production.

## Budget and timeline
The monthly cloud budget is 4,000 USD. Go-live is planned six weeks after kick-off.
A two-week hypercare period follows go-live.

## Requirements
1. The store runs in two availability zones and survives the loss of one.
2. Customer data is encrypted at rest and in transit.
3. Every production change is approved by the QA lead and the release manager.
4. Monthly cloud cost stays under budget, with an alert at 80 percent.

## Acceptance
The customer sponsor signs off each requirement once it is delivered and demonstrated.
`

// CreateSample adds the sample engagement for by, or returns the one that
// already exists.
func (s *Service) CreateSample(by string) (Engagement, error) {
	id := Slug(sampleCustomer + " " + sampleName)
	if e, ok := s.Get(id); ok {
		return e, nil
	}
	e, err := s.Create(Engagement{ID: id, Name: sampleName, Customer: sampleCustomer, Stage: "discovery", Sample: true,
		GoLive:       s.now().AddDate(0, 0, 42).Format("2006-01-02"),
		Summary:      "A sample engagement to explore: an online store moving to AWS, with a statement of work and scope to sign off.",
		Environments: []string{"dev", "qa", "prod"}}, by)
	if err != nil {
		return e, err
	}
	if _, err := s.AddDocument(id, "acme-sow-sample.md", "sow", []byte(sampleSOW), by); err != nil {
		return e, err
	}
	for _, r := range []Requirement{
		{Title: "Store survives the loss of one availability zone", Priority: "must", Status: "delivered",
			Acceptance: []string{"Store keeps serving with one zone switched off"}},
		{Title: "Customer data encrypted at rest and in transit", Priority: "must", Status: "in-progress",
			Acceptance: []string{"Database and backups encrypted", "Only TLS connections accepted"}},
		{Title: "Production changes approved by QA lead and release manager", Priority: "must", Status: "agreed",
			Acceptance: []string{"Two named approvers recorded for every production deployment"}},
		{Title: "Cost alert at 80 percent of the monthly budget", Priority: "should", Status: "proposed",
			Acceptance: []string{"Alert sent when spend passes 3,200 USD in a month"}},
	} {
		r.SourceDoc = "acme-sow-sample.md"
		if _, err := s.AddRequirement(id, r, by); err != nil {
			return e, err
		}
	}
	e, _ = s.Get(id)
	return e, nil
}

// DeleteSample removes the sample engagement and its files.
func (s *Service) DeleteSample(id, by string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.d.Engagements[id]
	if !ok {
		return ErrNotFound
	}
	if !e.Sample {
		return ErrNotSample
	}
	delete(s.d.Engagements, id)
	delete(s.d.Documents, id)
	delete(s.d.Requirements, id)
	delete(s.d.Deliverables, id)
	delete(s.d.Decks, id)
	if err := s.saveLocked(); err != nil {
		return err
	}
	if err := os.RemoveAll(filepath.Join(s.dir, id)); err != nil {
		return fmt.Errorf("engagements: removing sample files: %w", err)
	}
	s.record("engagement.sample_deleted", by, id, map[string]string{"customer": e.Customer})
	return nil
}
