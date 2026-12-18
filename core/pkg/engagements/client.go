package engagements

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/deck"
)

// Brand is the customer's look on client decks.
type Brand struct {
	Primary string `json:"primary,omitempty"` // hex, e.g. 1F3A93
	Accent  string `json:"accent,omitempty"`  // hex
	Logo    string `json:"logo,omitempty"`    // "png" or "jpeg" when a logo is stored
	// HideCredit drops the small "Prepared with Ops-release.ai" line.
	HideCredit bool   `json:"hideCredit,omitempty"`
	Font       string `json:"font,omitempty"`     // from the customer's template
	Template   string `json:"template,omitempty"` // file name of the template the look came from
}

// MaxLogoBytes bounds an uploaded logo.
const MaxLogoBytes = 1 << 20

// SetBrand stores the customer's colours (hex) and the credit-line choice.
func (s *Service) SetBrand(eid, primary, accent string, hideCredit bool, by string) (Engagement, error) {
	p, ok1 := deck.Hex(primary)
	a, ok2 := deck.Hex(accent)
	if (primary != "" && !ok1) || (accent != "" && !ok2) {
		return Engagement{}, fmt.Errorf("%w: brand colours must be hex, like #1F3A93", ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.d.Engagements[eid]
	if !ok {
		return Engagement{}, ErrNotFound
	}
	b := Brand{}
	if e.Brand != nil {
		b = *e.Brand
	}
	b.Primary, b.Accent, b.HideCredit = p, a, hideCredit
	e.Brand, e.UpdatedAt = &b, s.now().UTC()
	if err := s.saveLocked(); err != nil {
		return *e, err
	}
	s.record("engagement.brand_set", by, eid, map[string]string{"primary": p, "accent": a})
	return *e, nil
}

// SetLogo stores the customer's logo (PNG or JPEG, up to 1 MB).
func (s *Service) SetLogo(eid string, raw []byte, by string) (Engagement, error) {
	ext := ""
	switch {
	case bytes.HasPrefix(raw, []byte("\x89PNG\r\n\x1a\n")):
		ext = "png"
	case bytes.HasPrefix(raw, []byte{0xFF, 0xD8, 0xFF}):
		ext = "jpeg"
	default:
		return Engagement{}, fmt.Errorf("%w: the logo must be a PNG or JPEG image", ErrInvalid)
	}
	if len(raw) > MaxLogoBytes {
		return Engagement{}, fmt.Errorf("%w: the logo is limited to 1 MB", ErrInvalid)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.d.Engagements[eid]
	if !ok {
		return Engagement{}, ErrNotFound
	}
	if err := os.MkdirAll(filepath.Join(s.dir, eid), 0o755); err != nil {
		return *e, err
	}
	if err := os.WriteFile(filepath.Join(s.dir, eid, "logo"), raw, 0o600); err != nil {
		return *e, err
	}
	b := Brand{}
	if e.Brand != nil {
		b = *e.Brand
	}
	b.Logo = ext
	e.Brand, e.UpdatedAt = &b, s.now().UTC()
	if err := s.saveLocked(); err != nil {
		return *e, err
	}
	sum := sha256.Sum256(raw)
	s.record("engagement.logo_set", by, eid, map[string]string{"digest": "sha256:" + hex.EncodeToString(sum[:])})
	return *e, nil
}

// Logo returns the stored logo and its type ("png" or "jpeg").
func (s *Service) Logo(eid string) ([]byte, string, error) {
	e, ok := s.Get(eid)
	if !ok {
		return nil, "", ErrNotFound
	}
	if e.Brand == nil || e.Brand.Logo == "" {
		return nil, "", ErrNotFound
	}
	raw, err := os.ReadFile(filepath.Join(s.dir, eid, "logo"))
	return raw, e.Brand.Logo, err
}

// AwaitingCustomer lists delivered requirements that have no sign-off yet.
func AwaitingCustomer(reqs []Requirement) []Requirement {
	out := []Requirement{}
	for _, r := range reqs {
		if r.Status == "delivered" && (r.SignOff == nil || r.SignOff.Decision != "approve") {
			out = append(out, r)
		}
	}
	return out
}

// RequestSignOff records that the team asked the customer to agree the
// scope or sign off delivered work. The customer sees it on their Home; nothing is sent
// outside the server.
func (s *Service) RequestSignOff(eid, by string) (Engagement, int, error) {
	waiting := len(AwaitingCustomer(s.Requirements(eid)))
	if s.Scope(eid).Pending {
		waiting++ // the scope itself waits for the customer's agreement
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.d.Engagements[eid]
	if !ok {
		return Engagement{}, 0, ErrNotFound
	}
	if waiting == 0 {
		return *e, 0, fmt.Errorf("%w: nothing is waiting for the customer: add the scope, or set a requirement to delivered", ErrState)
	}
	now := s.now().UTC()
	e.SignOffRequestedAt = &now
	if err := s.saveLocked(); err != nil {
		return *e, 0, err
	}
	s.record("signoff.requested", by, eid, map[string]string{"requirements": strconv.Itoa(waiting)})
	return *e, waiting, nil
}

// DeckRecord is a client deck the server generated and kept.
type DeckRecord struct {
	ID           string    `json:"id"`
	EngagementID string    `json:"engagementId"`
	Kind         string    `json:"kind"` // scope-review
	Title        string    `json:"title"`
	FileName     string    `json:"fileName"`
	Size         int       `json:"size"`
	Digest       string    `json:"digest"`     // of the .pptx
	DataDigest   string    `json:"dataDigest"` // of the engagement data it was built from
	Slides       int       `json:"slides"`
	CreatedBy    string    `json:"createdBy"`
	CreatedAt    time.Time `json:"createdAt"`
}

// SetTemplate takes the colours and typeface of the customer's own
// PowerPoint template. Only its theme is read; the file is not kept.
func (s *Service) SetTemplate(eid, name string, raw []byte, by string) (Engagement, error) {
	look, err := deck.LookFromTemplate(raw)
	if err != nil {
		return Engagement{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.d.Engagements[eid]
	if !ok {
		return Engagement{}, ErrNotFound
	}
	b := Brand{}
	if e.Brand != nil {
		b = *e.Brand
	}
	if look.Primary != "" {
		b.Primary = look.Primary
	}
	if look.Accent != "" {
		b.Accent = look.Accent
	}
	b.Font, b.Template = look.Font, clip(name, 120)
	e.Brand, e.UpdatedAt = &b, s.now().UTC()
	if err := s.saveLocked(); err != nil {
		return *e, err
	}
	sum := sha256.Sum256(raw)
	s.record("engagement.template_set", by, eid, map[string]string{"template": b.Template, "digest": "sha256:" + hex.EncodeToString(sum[:])})
	return *e, nil
}

// DeckOutline is the deck's slides with their drafted speaker notes, for
// the FDE to edit before the deck is made.
func (s *Service) DeckOutline(eid, kind string, in DeckInput, by string) ([]SlideOutline, error) {
	e, ok := s.Get(eid)
	if !ok {
		return nil, ErrNotFound
	}
	_, out, err := BuildDeck(kind, e, s.Requirements(eid), s.Deliverables(eid), s.Documents(eid), in, by, s.now())
	return out, err
}

// MakeDeck builds a client deck from the engagement as it stands, keeps the
// file on the engagement and records it in the audit trail, so a later
// question about what the customer was shown has an answer.
func (s *Service) MakeDeck(eid, kind, by string, in DeckInput) (DeckRecord, error) {
	title, ok := DeckKinds[kind]
	if !ok {
		return DeckRecord{}, fmt.Errorf("%w: deck kind must be one of scope-review, golive-readiness, handover", ErrInvalid)
	}
	e, ok := s.Get(eid)
	if !ok {
		return DeckRecord{}, ErrNotFound
	}
	if kind == "handover" && in.Evidence == nil {
		if ev, err := s.Evidence(eid); err == nil {
			in.Evidence = &ev
		}
	}
	reqs := s.Requirements(eid)
	logo, ext, _ := s.Logo(eid)
	now := s.now()
	author := by
	if in.Author != "" {
		author = in.Author
	}
	d, _, err := BuildDeck(kind, e, reqs, s.Deliverables(eid), s.Documents(eid), in, author, now)
	if err != nil {
		return DeckRecord{}, err
	}
	d.Image, d.ImageExt = logo, ext
	raw, err := d.Write()
	if err != nil {
		return DeckRecord{}, err
	}
	snap, _ := json.Marshal(struct {
		E Engagement
		R []Requirement
		D []DeliveryFact
	}{e, reqs, in.Delivery})
	sum, dsum := sha256.Sum256(raw), sha256.Sum256(snap)

	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.d.Engagements[eid]; !ok {
		return DeckRecord{}, ErrNotFound
	}
	rec := DeckRecord{ID: s.nextLocked("deck"), EngagementID: eid, Kind: kind, Title: title + ": " + e.Name,
		Size: len(raw), Digest: "sha256:" + hex.EncodeToString(sum[:]), DataDigest: "sha256:" + hex.EncodeToString(dsum[:]),
		Slides: len(d.Slides), CreatedBy: by, CreatedAt: now.UTC()}
	rec.FileName = fileSafe(e.Customer+" "+title+" "+now.Format("2006-01-02")) + ".pptx"
	dir := filepath.Join(s.dir, eid, "decks")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return rec, err
	}
	if err := os.WriteFile(filepath.Join(dir, rec.ID+".pptx"), raw, 0o600); err != nil {
		return rec, err
	}
	if s.d.Decks == nil {
		s.d.Decks = map[string][]*DeckRecord{}
	}
	s.d.Decks[eid] = append(s.d.Decks[eid], &rec)
	if err := s.saveLocked(); err != nil {
		return rec, err
	}
	s.record("deck.generated", by, eid, map[string]string{"deck": rec.ID, "kind": kind, "digest": rec.Digest, "data": rec.DataDigest})
	return rec, nil
}

// Decks lists an engagement's generated decks, newest first.
func (s *Service) Decks(eid string) []DeckRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []DeckRecord{}
	list := s.d.Decks[eid]
	for i := len(list) - 1; i >= 0; i-- {
		out = append(out, *list[i])
	}
	return out
}

// DeckFile returns a generated deck's bytes.
func (s *Service) DeckFile(eid, id string) (DeckRecord, []byte, error) {
	for _, d := range s.Decks(eid) {
		if d.ID == id {
			raw, err := os.ReadFile(filepath.Join(s.dir, eid, "decks", d.ID+".pptx"))
			return d, raw, err
		}
	}
	return DeckRecord{}, nil, ErrNotFound
}

func fileSafe(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		case r == ' ' || r == '.':
			b.WriteRune('-')
		}
	}
	return strings.Trim(b.String(), "-")
}
