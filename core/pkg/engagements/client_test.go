package engagements

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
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

	// One sample requirement is delivered: the customer is waiting.
	if got, n, err := s.RequestSignOff(e.ID, "maya"); err != nil || n != 1 || got.SignOffRequestedAt == nil {
		t.Fatalf("request %d %v", n, err)
	}
	empty, _ := s.Create(Engagement{Name: "Empty", Customer: "Nobody"}, "maya")
	if _, _, err := s.RequestSignOff(empty.ID, "maya"); !errors.Is(err, ErrState) {
		t.Fatalf("request with nothing delivered: %v", err)
	}

	if _, err := s.MakeDeck(e.ID, "board-pack", "maya"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown deck kind: %v", err)
	}
	rec, err := s.MakeDeck(e.ID, "scope-review", "maya")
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
		if strings.HasPrefix(f.Name, "ppt/slides/slide") || f.Name == "ppt/media/image1.png" {
			rc, _ := f.Open()
			b, _ := io.ReadAll(rc)
			rc.Close()
			text += f.Name + "\n" + string(b)
		}
	}
	for _, want := range []string{"Scope review", "Acme Retail (sample)", "Waiting for your sign-off", "C8102E", "ppt/media/image1.png", "Prepared with Ops-release.ai"} {
		if !strings.Contains(text, want) {
			t.Fatalf("deck is missing %q", want)
		}
	}
	for _, leak := range []string{"req-", s.dir} {
		if strings.Contains(text, leak) {
			t.Fatalf("deck leaks %q", leak)
		}
	}
	if len(s.Decks(e.ID)) != 1 {
		t.Fatal("deck not listed")
	}
	if err := s.VerifyAudit(); err != nil {
		t.Fatal(err)
	}
	if out := os.Getenv("DECK_OUT"); out != "" {
		_ = os.WriteFile(out, raw, 0o644)
	}
}
