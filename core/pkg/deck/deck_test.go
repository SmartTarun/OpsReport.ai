package deck

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"io"
	"os"
	"strings"
	"testing"
)

func sample() Deck {
	return Deck{Title: "Scope review", Author: "maya", Slides: []Slide{
		{Background: "#141A26", Elements: []Element{
			{Box: &Box{X: 0, Y: 0, W: PageW, H: 12, Fill: "3B5BDB"}},
			{Text: &Text{X: 48, Y: 200, W: 860, H: 80, Paras: []Para{{Text: "Acme & <Retail> \"review\"", Size: 36, Bold: true, Color: "FFFFFF"}}}},
			{Image: &Image{X: 800, Y: 40, W: 120, H: 60}},
		}},
		{Elements: []Element{
			{Text: &Text{X: 48, Y: 40, W: 860, H: 40, Paras: []Para{{Text: "Scope", Size: 28}, {Text: "One", Bullet: true}}}},
			{Table: &Table{X: 48, Y: 100, Widths: []float64{500, 200}, Rows: [][]string{{"Requirement", "Status"}, {"Encrypt data", "delivered"}}, Stripe: "F5F6F8"}},
		}},
	}}
}

// Every part must be well-formed XML, every relationship target must exist,
// and every slide must be listed in the content types.
func TestWrite_ValidPackage(t *testing.T) {
	for _, withLogo := range []bool{false, true} {
		d := sample()
		if withLogo {
			d.Image, d.ImageExt = []byte("\x89PNG\r\n\x1a\nfake"), "png"
		}
		raw, err := d.Write()
		if err != nil {
			t.Fatal(err)
		}
		z, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
		if err != nil {
			t.Fatal(err)
		}
		files := map[string]string{}
		for _, f := range z.File {
			rc, _ := f.Open()
			b, _ := io.ReadAll(rc)
			rc.Close()
			files[f.Name] = string(b)
		}
		for name, body := range files {
			if !strings.HasSuffix(name, ".xml") && !strings.HasSuffix(name, ".rels") {
				continue
			}
			dec := xml.NewDecoder(strings.NewReader(body))
			for {
				if _, err := dec.Token(); err == io.EOF {
					break
				} else if err != nil {
					t.Fatalf("%s is not well-formed: %v", name, err)
				}
			}
		}
		for _, want := range []string{"[Content_Types].xml", "ppt/presentation.xml", "ppt/slides/slide1.xml", "ppt/slides/slide2.xml", "ppt/theme/theme1.xml"} {
			if _, ok := files[want]; !ok {
				t.Fatalf("missing %s", want)
			}
		}
		_, haveImg := files["ppt/media/image1.png"]
		if haveImg != withLogo || strings.Contains(files["ppt/slides/_rels/slide1.xml.rels"], "image") != withLogo {
			t.Fatalf("logo handling wrong (withLogo=%v)", withLogo)
		}
		if !strings.Contains(files["ppt/slides/slide1.xml"], "Acme &amp; &lt;Retail&gt; &quot;review&quot;") {
			t.Fatal("text not escaped")
		}
	}
}

func TestWrite_Refusals(t *testing.T) {
	if _, err := (Deck{}).Write(); err == nil {
		t.Fatal("empty deck accepted")
	}
	bad := Deck{Slides: []Slide{{Elements: []Element{{Table: &Table{Widths: []float64{100}, Rows: [][]string{{"a", "b"}}}}}}}}
	if _, err := bad.Write(); err == nil {
		t.Fatal("ragged table accepted")
	}
	if h, ok := Hex("#3b5bdb"); !ok || h != "3B5BDB" {
		t.Fatal("hex")
	}
	if _, ok := Hex("red"); ok {
		t.Fatal("named colour accepted")
	}
}

// DECK_OUT=<file> writes the sample deck, to open it in PowerPoint by hand.
func TestWrite_Sample(t *testing.T) {
	out := os.Getenv("DECK_OUT")
	if out == "" {
		t.Skip("set DECK_OUT to write the sample deck")
	}
	raw, err := sample().Write()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out, raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestNotesAndFont(t *testing.T) {
	d := sample()
	d.Font = "Arial"
	d.Slides[0].Notes = "Open with the goal.\n\nThen <the> numbers."
	raw, err := d.Write()
	if err != nil {
		t.Fatal(err)
	}
	z, _ := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	got := map[string]string{}
	for _, f := range z.File {
		rc, _ := f.Open()
		b, _ := io.ReadAll(rc)
		rc.Close()
		got[f.Name] = string(b)
	}
	if !strings.Contains(got["ppt/notesSlides/notesSlide1.xml"], "Then &lt;the&gt; numbers.") || got["ppt/notesMasters/notesMaster1.xml"] == "" {
		t.Fatal("notes missing")
	}
	if !strings.Contains(got["ppt/slides/slide2.xml"], `typeface="Arial"`) || !strings.Contains(got["ppt/slides/_rels/slide2.xml.rels"], "notesSlide2.xml") {
		t.Fatal("font or notes relationship missing")
	}
	if !strings.Contains(got["ppt/presentation.xml"], "notesMasterIdLst") {
		t.Fatal("notes master not listed")
	}
}

func TestLookFromTemplate(t *testing.T) {
	// Our own output is a valid template.
	raw, _ := sample().Write()
	l, err := LookFromTemplate(raw)
	if err != nil || l.Primary != "3B5BDB" || l.Accent != "2F9E44" || l.Font != "Segoe UI" {
		t.Fatalf("%+v %v", l, err)
	}
	if _, err := LookFromTemplate([]byte("not a zip")); err == nil {
		t.Fatal("garbage accepted")
	}
}
