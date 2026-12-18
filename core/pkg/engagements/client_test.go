package engagements

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/deck"
)

func TestClientDeck_BrandSignOffRequestAndScopeReview(t *testing.T) {
	s, _ := open(t)
	e, err := s.CreateSample("maya")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetBrand(e.ID, "red", "", false, "maya"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("named colour accepted: %v", err)
	}
	if _, err := s.SetBrand(e.ID, "#c8102e", "#FFB81C", false, "maya"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetLogo(e.ID, []byte("GIF89a"), "maya"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("gif logo accepted: %v", err)
	}
	png := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 64)...)
	if f := os.Getenv("DECK_LOGO"); f != "" { // a real image, to open the deck by hand
		if b, err := os.ReadFile(f); err == nil {
			png = b
		}
	}
	if _, err := s.SetLogo(e.ID, png, "maya"); err != nil {
		t.Fatal(err)
	}
	if _, typ, err := s.Logo(e.ID); err != nil || typ != "png" {
		t.Fatalf("logo %q %v", typ, err)
	}

	// One sample requirement is delivered and the scope is not agreed yet:
	// two things wait for the customer.
	if got, n, err := s.RequestSignOff(e.ID, "maya"); err != nil || n != 2 || got.SignOffRequestedAt == nil {
		t.Fatalf("request %d %v", n, err)
	}
	empty, _ := s.Create(Engagement{Name: "Empty", Customer: "Nobody"}, "maya")
	if _, _, err := s.RequestSignOff(empty.ID, "maya"); !errors.Is(err, ErrState) {
		t.Fatalf("request with nothing delivered: %v", err)
	}

	if _, err := s.MakeDeck(e.ID, "board-pack", "maya", DeckInput{}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown deck kind: %v", err)
	}
	rec, err := s.MakeDeck(e.ID, "scope-review", "maya", DeckInput{Notes: []string{"", "My own note for slide two."}})
	if err != nil {
		t.Fatal(err)
	}
	if rec.Slides != 4 || !strings.HasSuffix(rec.FileName, ".pptx") || !strings.HasPrefix(rec.Digest, "sha256:") {
		t.Fatalf("record %+v", rec)
	}
	got, raw, err := s.DeckFile(e.ID, rec.ID)
	if err != nil || got.ID != rec.ID || len(raw) != rec.Size {
		t.Fatalf("deck file %v", err)
	}
	z, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	text := ""
	for _, f := range z.File {
		if strings.HasPrefix(f.Name, "ppt/slides/slide") || strings.HasPrefix(f.Name, "ppt/notesSlides/notesSlide") || f.Name == "ppt/media/image1.png" {
			rc, _ := f.Open()
			b, _ := io.ReadAll(rc)
			rc.Close()
			text += f.Name + "\n" + string(b)
		}
	}
	for _, want := range []string{"My own note for slide two.", "Scope review", "Acme Retail (sample)", "Waiting for your sign-off", "C8102E", "ppt/media/image1.png", "Prepared with Ops-release.ai"} {
		if !strings.Contains(text, want) {
			t.Fatalf("deck is missing %q", want)
		}
	}
	for _, leak := range []string{"req-", s.dir} {
		if strings.Contains(text, leak) {
			t.Fatalf("deck leaks %q", leak)
		}
	}
	// The other two decks, with delivery facts and the evidence pack.
	facts := []DeliveryFact{{Repo: "acme/store", Environment: "prod", Version: "abc1234", Status: "live", At: time.Now()}}
	for _, kind := range []string{"golive-readiness", "handover"} {
		out, err := s.DeckOutline(e.ID, kind, DeckInput{Delivery: facts}, "maya")
		if err != nil || len(out) < 4 || out[1].Notes == "" {
			t.Fatalf("%s outline %v %+v", kind, err, out)
		}
		if _, err := s.MakeDeck(e.ID, kind, "maya", DeckInput{Delivery: facts}); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
	}
	// The customer's own template sets the colours and the font.
	tpl, _ := (deck.Deck{Font: "Georgia", Slides: []deck.Slide{{}}}).Write()
	if got, err := s.SetTemplate(e.ID, "acme.potx", tpl, "maya"); err != nil || got.Brand.Font != "Segoe UI" || got.Brand.Template != "acme.potx" {
		t.Fatalf("template %+v %v", got.Brand, err)
	}
	if _, err := s.SetTemplate(e.ID, "x.pptx", []byte("nope"), "maya"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad template: %v", err)
	}
	if len(s.Decks(e.ID)) != 3 {
		t.Fatal("deck not listed")
	}
	if err := s.VerifyAudit(); err != nil {
		t.Fatal(err)
	}
	if out := os.Getenv("DECK_OUT"); out != "" {
		_ = os.WriteFile(out, raw, 0o644)
	}
}

func TestIDs_CountPerKind(t *testing.T) {
	s, _ := open(t)
	e, _ := s.Create(Engagement{Name: "N", Customer: "C"}, "maya")
	if _, err := s.AddDocument(e.ID, "a.md", "other", []byte("# a\n"), "maya"); err != nil {
		t.Fatal(err)
	}
	r1, _ := s.AddRequirement(e.ID, Requirement{Title: "one", Priority: "must"}, "maya")
	r2, _ := s.AddRequirement(e.ID, Requirement{Title: "two", Priority: "must"}, "maya")
	if r1.ID != "req-0001" || r2.ID != "req-0002" {
		t.Fatalf("ids %s %s", r1.ID, r2.ID)
	}
}

// The readiness deck's cut-over slide takes the steps from the plan's
// cut-over section, without Markdown marks.
func TestPlanSection(t *testing.T) {
	plan := "# Go-live plan\n\n**Customer:** Northbank  \n\n## Cutover steps\n\n1. Promote to **qa**; gates re-checked.\n2. Promote to **prod**.\n\n## Rollback\n\nRestore the last known-good release.\n"
	got := planSection(plan, "cut-?over|cutover")
	if len(got) != 2 || got[0] != "Promote to qa; gates re-checked." || got[1] != "Promote to prod." {
		t.Fatalf("%q", got)
	}
	if rb := planSection(plan, "rollback"); len(rb) != 1 || rb[0] != "Restore the last known-good release." {
		t.Fatalf("%q", rb)
	}
}
