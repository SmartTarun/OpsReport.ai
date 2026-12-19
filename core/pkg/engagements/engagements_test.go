package engagements

import (
	"archive/zip"
	"bytes"
	"compress/zlib"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
)

func open(t *testing.T) (*Service, string) {
	t.Helper()
	_, priv, _ := ed25519.GenerateKey(nil)
	s := dsse.NewEd25519Signer(priv)
	dir := t.TempDir()
	svc, err := Open(dir, s, dsse.NewKeyring(s.Verifier()))
	if err != nil {
		t.Fatal(err)
	}
	return svc, dir
}

func TestEngagementLifecycle(t *testing.T) {
	s, dir := open(t)
	e, err := s.Create(Engagement{Name: "Payments platform", Customer: "Acme Bank", GoLive: "2027-02-01", Repos: []string{"acme/payments-infra"},
		Environments: []string{"dev", "qa", "prod"}}, "tarun")
	if err != nil {
		t.Fatal(err)
	}
	if e.ID != "acme-bank-payments-platform" || e.Stage != "discovery" || e.Team[0] != "tarun" {
		t.Fatalf("%+v", e)
	}
	if _, err := s.Create(Engagement{Name: "Payments platform", Customer: "Acme Bank"}, "x"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("duplicate: %v", err)
	}
	for _, bad := range []Engagement{{Name: "", Customer: "c"}, {Name: "n", Customer: "c", GoLive: "2027-13-40"},
		{Name: "n", Customer: "c", Repos: []string{"no-slash"}}, {Name: "n", Customer: "c", Stage: "party"}} {
		if _, err := s.Create(bad, "x"); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v accepted", bad)
		}
	}
	e.Stage = "build"
	if _, err := s.Update(e.ID, e, "tarun"); err != nil {
		t.Fatal(err)
	}
	// reopen: persisted, audit chain intact
	s2, err := Open(dir, s.signer, s.keys)
	if err != nil {
		t.Fatal(err)
	}
	if g, ok := s2.Get(e.ID); !ok || g.Stage != "build" {
		t.Fatalf("%+v", g)
	}
	if err := s2.VerifyAudit(); err != nil {
		t.Fatal(err)
	}
	a, _ := s2.Audit(e.ID)
	if len(a) != 2 || a[1].Kind != "engagement.stage_changed" {
		t.Fatalf("%+v", a)
	}
}

func TestRequirementSignOffIsBoundToWording(t *testing.T) {
	s, _ := open(t)
	e, _ := s.Create(Engagement{Name: "Edge", Customer: "Globex"}, "tarun")
	r, err := s.AddRequirement(e.ID, Requirement{Title: "99.9% availability", Priority: "must", Acceptance: []string{"error rate < 1%", " "}}, "tarun")
	if err != nil || len(r.Acceptance) != 1 {
		t.Fatalf("%+v %v", r, err)
	}
	if _, err := s.SignOffRequirement(e.ID, r.ID, "cfo", "approve", ""); !errors.Is(err, ErrState) {
		t.Fatalf("sign-off before delivery: %v", err)
	}
	r.Status = "delivered"
	r, _ = s.UpdateRequirement(e.ID, r.ID, r, "tarun")
	r, err = s.SignOffRequirement(e.ID, r.ID, "cfo", "approve", "meets SLA")
	if err != nil || r.Status != "signed-off" {
		t.Fatalf("%+v %v", r, err)
	}
	if err := s.VerifySignOff(r.SignOff, "requirement", r.ID, e.ID, reqDigest(r)); err != nil {
		t.Fatal(err)
	}
	// Changing the wording voids the signature.
	r.Title = "99.5% availability"
	r, _ = s.UpdateRequirement(e.ID, r.ID, r, "tarun")
	if r.SignOff != nil || r.Status != "delivered" {
		t.Fatalf("sign-off survived a wording change: %+v", r)
	}
	// Status edits alone cannot forge a sign-off.
	r.Status = "signed-off"
	if r, _ = s.UpdateRequirement(e.ID, r.ID, r, "tarun"); r.Status == "signed-off" {
		t.Fatal("status set to signed-off without a signature")
	}
}

func TestDeliverableSignOffAndApply(t *testing.T) {
	s, _ := open(t)
	e, _ := s.Create(Engagement{Name: "Edge", Customer: "Globex"}, "tarun")
	bad, _ := s.AddDeliverable(Deliverable{EngagementID: e.ID, Kind: "pipeline", Content: "x", Problems: []string{"line 1: bad"}}, "tarun")
	if _, err := s.SignOffDeliverable(e.ID, bad.ID, "reviewer", "approve", ""); !errors.Is(err, ErrState) {
		t.Fatalf("invalid draft approved: %v", err)
	}
	d, _ := s.AddDeliverable(Deliverable{EngagementID: e.ID, Kind: "pipeline", Title: "Pipeline", Content: "version: 1\n", GeneratedBy: "rules"}, "tarun")
	called := 0
	apply := func(Deliverable) (string, string, error) { called++; return "assistant/" + d.ID, "abc", nil }
	if _, err := s.Apply(e.ID, d.ID, "tarun", apply); !errors.Is(err, ErrState) || called != 0 {
		t.Fatalf("applied without sign-off: %v", err)
	}
	if _, err := s.SignOffDeliverable(e.ID, d.ID, "reviewer", "maybe", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad decision: %v", err)
	}
	d, err := s.SignOffDeliverable(e.ID, d.ID, "reviewer", "approve", "ok")
	if err != nil || d.Status != "signed-off" {
		t.Fatalf("%+v %v", d, err)
	}
	// Tampering with the stored content after sign-off blocks apply.
	s.mu.Lock()
	s.d.Deliverables[e.ID][1].Content = "version: 1\nevil: true\n"
	s.mu.Unlock()
	if _, err := s.Apply(e.ID, d.ID, "tarun", apply); err == nil || called != 0 {
		t.Fatal("tampered deliverable applied")
	}
	s.mu.Lock()
	s.d.Deliverables[e.ID][1].Content = "version: 1\n"
	s.mu.Unlock()
	d, err = s.Apply(e.ID, d.ID, "tarun", apply)
	if err != nil || d.Status != "applied" || d.AppliedCommit != "abc" || called != 1 {
		t.Fatalf("%+v %v", d, err)
	}
	if _, err := s.Apply(e.ID, d.ID, "tarun", apply); !errors.Is(err, ErrState) || called != 1 {
		t.Fatal("applied twice")
	}
}

// Four-eyes: the delivery team cannot sign off its own requirements, and
// nobody signs off a deliverable they asked the assistant to draft.
func TestSelfSignOffRefused(t *testing.T) {
	s, _ := open(t)
	e, _ := s.Create(Engagement{Name: "Edge", Customer: "Globex", Team: []string{"maya"}}, "tarun")
	r, _ := s.AddRequirement(e.ID, Requirement{Title: "Nightly report", Priority: "must"}, "maya")
	r.Status = "delivered"
	r, _ = s.UpdateRequirement(e.ID, r.ID, r, "maya")
	for _, who := range []string{"maya", "tarun"} { // author, and creator of the engagement (team)
		if _, err := s.SignOffRequirement(e.ID, r.ID, who, "approve", ""); !errors.Is(err, ErrSelfSignOff) {
			t.Fatalf("%s signed off the team's own requirement: %v", who, err)
		}
	}
	// A customer outside the team may reject, and sign off after redelivery.
	r, err := s.SignOffRequirement(e.ID, r.ID, "cfo", "reject", "not yet")
	if err != nil || r.Status != "in-progress" {
		t.Fatalf("%+v %v", r, err)
	}
	r.Status = "delivered"
	r, _ = s.UpdateRequirement(e.ID, r.ID, r, "maya")
	if r.SignOff != nil {
		t.Fatalf("redelivery kept the old rejection: %+v", r.SignOff)
	}
	if r, err := s.SignOffRequirement(e.ID, r.ID, "cfo", "approve", ""); err != nil || r.Status != "signed-off" {
		t.Fatalf("%+v %v", r, err)
	}

	// When customer sign-off is restricted, only listed customers may sign.
	s.CustomerSignOff = func(login string) bool { return login == "acme-sponsor" }
	r2, _ := s.AddRequirement(e.ID, Requirement{Title: "Audit export", Priority: "should"}, "maya")
	r2.Status = "delivered"
	r2, _ = s.UpdateRequirement(e.ID, r2.ID, r2, "maya")
	if _, err := s.SignOffRequirement(e.ID, r2.ID, "qa-lead", "approve", ""); !errors.Is(err, ErrSelfSignOff) {
		t.Fatalf("non-customer signed the customer sign-off: %v", err)
	}
	// A customer account signs only engagements that invite it.
	if _, err := s.SignOffRequirement(e.ID, r2.ID, "acme-sponsor", "approve", ""); !errors.Is(err, ErrSelfSignOff) {
		t.Fatalf("uninvited customer signed off: %v", err)
	}
	e.Sponsors = []string{"acme-sponsor"}
	if _, err := s.Update(e.ID, e, "maya"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SignOffRequirement(e.ID, r2.ID, "acme-sponsor", "approve", ""); err != nil {
		t.Fatal(err)
	}

	d, _ := s.AddDeliverable(Deliverable{EngagementID: e.ID, Kind: "golive-plan", Title: "Plan", Content: "# plan\n"}, "maya")
	if _, err := s.SignOffDeliverable(e.ID, d.ID, "maya", "approve", ""); !errors.Is(err, ErrSelfSignOff) {
		t.Fatalf("requester signed off own draft: %v", err)
	}
	if d, err := s.SignOffDeliverable(e.ID, d.ID, "qa-lead", "approve", ""); err != nil || d.Status != "signed-off" {
		t.Fatalf("%+v %v", d, err)
	}
}

func docx(text string) []byte {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	w, _ := z.Create("word/document.xml")
	fmt.Fprintf(w, `<?xml version="1.0"?><w:document xmlns:w="x"><w:body>`)
	for _, p := range strings.Split(text, "\n") {
		fmt.Fprintf(w, `<w:p><w:r><w:t>%s</w:t></w:r></w:p>`, p)
	}
	fmt.Fprintf(w, `</w:body></w:document>`)
	z.Close()
	return b.Bytes()
}

func pdf(text string) []byte {
	var content bytes.Buffer
	zw := zlib.NewWriter(&content)
	fmt.Fprintf(zw, "BT /F1 12 Tf 72 720 Td (%s) Tj T* [(Second) -250 ( line)] TJ ET", text)
	zw.Close()
	return []byte(fmt.Sprintf("%%PDF-1.4\n4 0 obj\n<< /Length %d /Filter /FlateDecode >>\nstream\n%s\nendstream\nendobj\n%%%%EOF", content.Len(), content.String()))
}

func TestDocumentsExtractAndSearch(t *testing.T) {
	s, _ := open(t)
	e, _ := s.Create(Engagement{Name: "Edge", Customer: "Globex"}, "tarun")
	if _, err := s.AddDocument(e.ID, "sow.docx", "sow", docx("Statement of work\nThe monthly cloud budget is 4,000 USD.\nGo-live is 1 March."), "tarun"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddDocument(e.ID, "security.pdf", "requirements", pdf("All data must be encrypted at rest (AES-256)."), "tarun"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddDocument(e.ID, "notes.md", "meeting-notes", []byte("# Kickoff\n\nCustomer wants a WAF in front of the API.\n\nLatency target p95 under 300 ms."), "tarun"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddDocument(e.ID, "photo.png", "other", []byte{0x89, 'P', 'N', 'G'}, "tarun"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("png: %v", err)
	}
	s.AddRequirement(e.ID, Requirement{Title: "Protect the public API", Detail: "Rate limit abusive clients", Priority: "must"}, "tarun")
	_, txt, _ := s.DocumentText(e.ID, s.Documents(e.ID)[1].ID)
	if !strings.Contains(txt, "encrypted at rest") || !strings.Contains(txt, "Second line") {
		t.Fatalf("pdf text %q", txt)
	}
	for q, want := range map[string]string{"what is the budget": "sow.docx", "encryption at rest": "security.pdf",
		"latency target": "notes.md", "rate limit the API": "Protect the public API (must, proposed)"} {
		h := s.Search(e.ID, q, 3)
		if len(h) == 0 || h[0].Title != want {
			t.Errorf("%q: got %+v", q, h)
		}
	}
	if h := s.Search(e.ID, "the and of", 3); len(h) != 0 {
		t.Errorf("stopwords matched: %+v", h)
	}
}

func TestChat(t *testing.T) {
	s, _ := open(t)
	e, _ := s.Create(Engagement{Name: "Edge", Customer: "Globex"}, "tarun")
	for i := 0; i < 3; i++ {
		s.AppendMessage(e.ID, Message{Role: "user", Author: "tarun", Text: fmt.Sprint(i)})
	}
	if m := s.Messages(e.ID, 2); len(m) != 2 || m[1].Text != "2" {
		t.Fatalf("%+v", m)
	}
}

func TestEvidencePack(t *testing.T) {
	s, _ := open(t)
	e, _ := s.Create(Engagement{Name: "Edge", Customer: "Globex"}, "tarun")
	r1, _ := s.AddRequirement(e.ID, Requirement{Title: "SSO", Priority: "must", Status: "delivered"}, "tarun")
	s.AddRequirement(e.ID, Requirement{Title: "Reports", Priority: "could"}, "tarun")
	if _, err := s.SignOffRequirement(e.ID, r1.ID, "cfo", "approve", "ok"); err != nil {
		t.Fatal(err)
	}
	ev, err := s.Evidence(e.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(ev.SignOffs) != 1 || !ev.SignOffs[0].Verified || len(ev.Outstanding) != 1 || !ev.AuditIntact || len(ev.Audit) < 3 {
		t.Fatalf("%+v", ev)
	}
	// A forged sign-off (signature for other content) is reported, not trusted.
	s.mu.Lock()
	s.d.Requirements[e.ID][0].Title = "SSO and SCIM"
	s.mu.Unlock()
	ev, _ = s.Evidence(e.ID)
	if ev.SignOffs[0].Verified || ev.SignOffs[0].Problem == "" || len(ev.Outstanding) != 2 {
		t.Fatalf("%+v", ev.SignOffs)
	}
}

func TestSearchWithNoMatchIsEmptyArray(t *testing.T) {
	s, _ := open(t)
	e, _ := s.Create(Engagement{Name: "Edge", Customer: "Globex"}, "tarun")
	s.AddDocument(e.ID, "a.md", "other", []byte("hello world"), "tarun")
	if b, _ := json.Marshal(s.Search(e.ID, "kubernetes", 5)); string(b) != "[]" {
		t.Fatalf("%s", b)
	}
}

func TestCreate_UnknownRepoRefused(t *testing.T) {
	s, _ := open(t)
	s.RepoKnown = func(full string) bool { return full == "acme/infra" }
	if _, err := s.Create(Engagement{Name: "X", Customer: "Acme", Repos: []string{"acme/nope"}}, "maya"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown repo accepted: %v", err)
	}
	e, err := s.Create(Engagement{Name: "X", Customer: "Acme", Repos: []string{"acme/infra"}}, "maya")
	if err != nil {
		t.Fatal(err)
	}
	// A repository already listed stays even if it is gone now.
	s.RepoKnown = func(string) bool { return false }
	e.Summary = "changed"
	if _, err := s.Update(e.ID, e, "maya"); err != nil {
		t.Fatalf("existing repo refused on update: %v", err)
	}
}

// Sponsors: kept when a client leaves them out, refused when they are on the
// team, and every change is on the audit trail.
func TestSponsors(t *testing.T) {
	s, _ := open(t)
	e, err := s.Create(Engagement{Name: "Edge", Customer: "Globex", Sponsors: []string{"cfo"}}, "maya")
	if err != nil || !e.Invited("cfo") || e.Invited("cto") {
		t.Fatalf("%+v %v", e, err)
	}
	in := e
	in.Sponsors = nil
	if e, _ = s.Update(e.ID, in, "maya"); len(e.Sponsors) != 1 {
		t.Fatalf("update without sponsors dropped them: %v", e.Sponsors)
	}
	in.Sponsors = []string{"maya"}
	if _, err := s.Update(e.ID, in, "maya"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("team member accepted as sponsor: %v", err)
	}
	in.Sponsors = []string{"cfo", "cto"}
	if _, err := s.Update(e.ID, in, "maya"); err != nil {
		t.Fatal(err)
	}
	es, _ := s.Audit(e.ID)
	if es[len(es)-1].Kind != "engagement.sponsors_changed" || es[len(es)-1].Detail["sponsors"] != "cfo,cto" {
		t.Fatalf("last audit entry %+v", es[len(es)-1])
	}
	if !(Engagement{Sample: true}).Invited("anyone") {
		t.Fatal("the sample is for everyone")
	}
}

// The customer agrees the whole scope in one signed decision. It marks the
// proposed requirements agreed, goes out of date when the scope changes, and
// shows in the evidence pack, re-verified.
func TestScopeAgreement(t *testing.T) {
	s, _ := open(t)
	s.CustomerSignOff = func(l string) bool { return l == "cfo" || l == "other" }
	e, _ := s.Create(Engagement{Name: "Edge", Customer: "Globex", Sponsors: []string{"cfo"}}, "maya")
	if _, err := s.SignOffScope(e.ID, "cfo", "approve", ""); !errors.Is(err, ErrState) {
		t.Fatalf("agreed an empty scope: %v", err)
	}
	r1, _ := s.AddRequirement(e.ID, Requirement{Title: "Nightly import", Priority: "must"}, "maya")
	s.AddRequirement(e.ID, Requirement{Title: "Alerts", Priority: "should"}, "maya")
	if st := s.Scope(e.ID); !st.Pending || st.Agreed {
		t.Fatalf("new scope %+v", st)
	}
	if _, n, err := s.RequestSignOff(e.ID, "maya"); err != nil || n != 1 {
		t.Fatalf("asking for scope agreement: %d %v", n, err)
	}
	for _, who := range []string{"maya", "other"} { // team member; customer not invited
		if _, err := s.SignOffScope(e.ID, who, "approve", ""); !errors.Is(err, ErrSelfSignOff) {
			t.Fatalf("%s agreed the scope: %v", who, err)
		}
	}
	if _, err := s.SignOffScope(e.ID, "cfo", "reject", "alerts are a must"); err != nil {
		t.Fatal(err)
	}
	if st := s.Scope(e.ID); !st.Pending || st.SignOff.Comment != "alerts are a must" {
		t.Fatalf("after rejection %+v", st)
	}
	if _, err := s.SignOffScope(e.ID, "cfo", "approve", ""); err != nil {
		t.Fatal(err)
	}
	for _, r := range s.Requirements(e.ID) {
		if r.Status != "agreed" {
			t.Fatalf("%s is %s after agreement", r.ID, r.Status)
		}
	}
	// Delivering work keeps the agreement.
	r1.Status = "delivered"
	s.UpdateRequirement(e.ID, r1.ID, r1, "maya")
	if st := s.Scope(e.ID); !st.Agreed || st.Pending {
		t.Fatalf("delivery undid the agreement: %+v", st)
	}
	ev, _ := s.Evidence(e.ID)
	if ev.SignOffs[0].Kind != "scope" || !ev.SignOffs[0].Verified {
		t.Fatalf("evidence %+v", ev.SignOffs[0])
	}
	// A new requirement puts the scope out of date.
	s.AddRequirement(e.ID, Requirement{Title: "Export", Priority: "could"}, "maya")
	if st := s.Scope(e.ID); st.Agreed || !st.Changed || !st.Pending {
		t.Fatalf("changed scope %+v", st)
	}
	if ev, _ = s.Evidence(e.ID); ev.SignOffs[0].Verified || ev.SignOffs[0].Problem == "" {
		t.Fatalf("stale scope verified in evidence: %+v", ev.SignOffs[0])
	}
	es, _ := s.Audit(e.ID)
	n := 0
	for _, a := range es {
		if a.Kind == "scope.signoff" {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("%d scope sign-offs on the audit trail", n)
	}
}

// Acronyms find the words a statement of work spells out.
func TestSearchExpandsAcronyms(t *testing.T) {
	chunks := []Chunk{
		{Kind: "doc", Ref: "D1", Title: "sow.md", Text: "Budget: 12,500 USD a month."},
		{Kind: "doc", Ref: "D2", Title: "sow.md", Text: "Recovery point objective 5 minutes, recovery time objective 30 minutes."},
	}
	for _, q := range []string{"What are the RPO and RTO?", "rto"} {
		if h := rank(chunks, q, 3); len(h) == 0 || h[0].Ref != "D2" {
			t.Fatalf("%q found %+v", q, h)
		}
	}
	if h := rank(chunks, "monthly budget", 3); len(h) == 0 || h[0].Ref != "D1" {
		t.Fatalf("budget found %+v", h)
	}
}

func TestDeliveryLinksAndMarkDelivered(t *testing.T) {
	s, e := newDeliverySvc(t)
	r, err := s.AddRequirement(e.ID, Requirement{Title: "Rent roll to the cent", Priority: "must",
		Delivery: []DeliveryLink{{Kind: "release", Ref: "rel-000013", Status: "client-sent status is dropped"}, {Kind: "test", Ref: "test.sh: HPT-0401 48.69"}, {Kind: "repo", Ref: " "}}}, "maya")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Delivery) != 2 || r.Delivery[0].Status != "" {
		t.Fatalf("links = %+v", r.Delivery)
	}
	for _, bad := range []DeliveryLink{{Kind: "ticket", Ref: "X-1"}, {Kind: "url", Ref: "ftp://x"}} {
		if _, err := s.AddRequirement(e.ID, Requirement{Title: "x", Delivery: []DeliveryLink{bad}}, "maya"); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	// proposed: the scope is not agreed, so a release does not deliver it
	if got := s.MarkDelivered("rel-000013", "live in prod"); len(got) != 0 {
		t.Fatalf("proposed requirement delivered: %+v", got)
	}
	r.Status = "agreed"
	if _, err := s.UpdateRequirement(e.ID, r.ID, r, "maya"); err != nil {
		t.Fatal(err)
	}
	if got := s.MarkDelivered("rel-000099", "live in prod"); len(got) != 0 {
		t.Fatal("another release delivered it")
	}
	got := s.MarkDelivered("rel-000013", "live in prod")
	if len(got) != 1 || got[0].Status != "delivered" {
		t.Fatalf("%+v", got)
	}
	if _, err := s.SignOffRequirement(e.ID, r.ID, "sponsor", "approve", "matches finance"); err != nil {
		t.Fatal(err)
	}
	if got := s.MarkDelivered("rel-000013", "again"); len(got) != 0 {
		t.Fatal("a signed-off requirement went back to delivered")
	}
	log, _ := s.Audit(e.ID)
	found := false
	for _, en := range log {
		if en.Kind == "requirement.updated" && en.Detail["actor"] == "oprelease" && en.Detail["release"] == "rel-000013" {
			found = true
		}
	}
	if !found {
		t.Fatal("automatic delivery is not in the audit trail")
	}
}

func TestSignOffBeforeDeliveryExplainsTheScopeSignOff(t *testing.T) {
	s, e := newDeliverySvc(t)
	r, _ := s.AddRequirement(e.ID, Requirement{Title: "Alerts", Priority: "must"}, "maya")
	_, err := s.SignOffRequirement(e.ID, r.ID, "sponsor", "approve", "")
	if err == nil || !strings.Contains(err.Error(), "use the scope sign-off") {
		t.Fatalf("err = %v", err)
	}
}

func TestHandoverAndContractCategory(t *testing.T) {
	s, e := newDeliverySvc(t)
	in := e
	in.Handover = &Handover{Hypercare: " 4 weeks, weekdays 8-18 ", Owners: []string{"Lease engine: Finance systems", " "}}
	out, err := s.Update(e.ID, in, "maya")
	if err != nil || out.Handover == nil || out.Handover.Hypercare != "4 weeks, weekdays 8-18" || len(out.Handover.Owners) != 1 {
		t.Fatalf("%+v %v", out.Handover, err)
	}
	in.Handover = nil // a client that does not send it keeps it
	if out, _ = s.Update(e.ID, in, "maya"); out.Handover == nil {
		t.Fatal("hand-over details lost")
	}
	if _, err := s.AddDocument(e.ID, "lease.txt", "contract", []byte("Tenant: Northwind. Base Rent $42.00 per square foot."), "maya"); err != nil {
		t.Fatal(err)
	}
}

func newDeliverySvc(t *testing.T) (*Service, Engagement) {
	t.Helper()
	s, _ := open(t)
	e, err := s.Create(Engagement{Name: "Lease operations", Customer: "Harbourline Properties", Environments: []string{"dev", "prod"},
		Sponsors: []string{"sponsor"}}, "maya")
	if err != nil {
		t.Fatal(err)
	}
	return s, e
}
