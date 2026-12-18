// Package deck writes PowerPoint (.pptx) files with the standard library
// only: a .pptx is a zip of XML parts (Office Open XML, ECMA-376). It is
// used for the client decks an FDE presents, built from engagement data,
// so no paid library or outside service is involved.
//
// A slide is a list of placed elements (boxes, text, tables, an image) on a
// 16:9 page measured in points (960 x 540). Nothing is laid out for the
// caller: the engagement code decides where each element goes.
package deck

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Page size in points (16:9). One point is 12700 EMU.
const (
	PageW = 960
	PageH = 540
	emu   = 12700
)

// Deck is a whole presentation.
type Deck struct {
	Title   string // document title (file properties)
	Author  string
	Created time.Time
	Slides  []Slide
	// Image is an optional picture (the customer's logo) that slides may
	// place with an Image element. PNG or JPEG.
	Image    []byte
	ImageExt string // "png" or "jpeg"
	// Font is the typeface for all text ("" = Segoe UI).
	Font string
}

// Slide is one page. Background is a hex colour ("" = white).
type Slide struct {
	Background string
	Elements   []Element
	Notes      string // speaker notes; paragraphs split on blank lines
}

// Element is something placed on a slide; exactly one of the fields set.
type Element struct {
	Box   *Box
	Text  *Text
	Table *Table
	Image *Image
}

// Box is a filled rectangle.
type Box struct {
	X, Y, W, H float64
	Fill       string // hex
	LogoFrame  bool   // drawn only when the deck has a logo
}

// Text is a text box.
type Text struct {
	X, Y, W, H float64
	Paras      []Para
	Anchor     string // t (default), ctr, b
}

// Para is one paragraph of a single style.
type Para struct {
	Text   string
	Size   float64 // points
	Bold   bool
	Color  string // hex, "" = dark grey
	Align  string // l (default), ctr, r
	Bullet bool
}

// Table is a grid of text cells; the first row is the header.
type Table struct {
	X, Y   float64
	Widths []float64 // column widths in points
	RowH   float64
	Rows   [][]string
	Size   float64 // text size, points
	Header string  // header fill, hex
	Stripe string  // fill of every other body row, hex ("" = none)
}

// Image places Deck.Image.
type Image struct {
	X, Y, W, H float64
}

var hexRE = regexp.MustCompile(`^[0-9A-Fa-f]{6}$`)

// Hex normalises "#1a2b3c" or "1A2B3C" to "1A2B3C"; ok is false otherwise.
func Hex(s string) (string, bool) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "#")
	if !hexRE.MatchString(s) {
		return "", false
	}
	return strings.ToUpper(s), true
}

// Write returns the .pptx bytes.
func (d Deck) Write() ([]byte, error) {
	if len(d.Slides) == 0 {
		return nil, errors.New("deck: no slides")
	}
	if d.Image != nil && d.ImageExt != "png" && d.ImageExt != "jpeg" {
		return nil, errors.New("deck: image must be png or jpeg")
	}
	if d.Created.IsZero() {
		d.Created = time.Now()
	}
	font := strings.TrimSpace(d.Font)
	if font == "" {
		font = "Segoe UI"
	}
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	put := func(name, body string) error {
		w, err := z.Create(name)
		if err != nil {
			return err
		}
		_, err = w.Write([]byte(body))
		return err
	}
	n := len(d.Slides)
	parts := []struct{ name, body string }{
		{"[Content_Types].xml", contentTypes(n)},
		{"_rels/.rels", rootRels},
		{"docProps/core.xml", coreProps(d)},
		{"docProps/app.xml", appProps(n)},
		{"ppt/presentation.xml", presentation(n)},
		{"ppt/_rels/presentation.xml.rels", presentationRels(n)},
		{"ppt/slideMasters/slideMaster1.xml", slideMaster},
		{"ppt/slideMasters/_rels/slideMaster1.xml.rels", slideMasterRels},
		{"ppt/slideLayouts/slideLayout1.xml", slideLayout},
		{"ppt/slideLayouts/_rels/slideLayout1.xml.rels", slideLayoutRels},
		{"ppt/theme/theme1.xml", theme},
		{"ppt/theme/theme2.xml", theme},
		{"ppt/notesMasters/notesMaster1.xml", notesMaster},
		{"ppt/notesMasters/_rels/notesMaster1.xml.rels", notesMasterRels},
	}
	for _, p := range parts {
		if err := put(p.name, p.body); err != nil {
			return nil, err
		}
	}
	for i, s := range d.Slides {
		body, usesImage, err := slideXML(s, d.Image != nil, font)
		if err != nil {
			return nil, fmt.Errorf("deck: slide %d: %w", i+1, err)
		}
		if err := put(fmt.Sprintf("ppt/slides/slide%d.xml", i+1), body); err != nil {
			return nil, err
		}
		if err := put(fmt.Sprintf("ppt/slides/_rels/slide%d.xml.rels", i+1), slideRels(i+1, usesImage, d.ImageExt)); err != nil {
			return nil, err
		}
		if err := put(fmt.Sprintf("ppt/notesSlides/notesSlide%d.xml", i+1), notesSlide(s.Notes, font)); err != nil {
			return nil, err
		}
		if err := put(fmt.Sprintf("ppt/notesSlides/_rels/notesSlide%d.xml.rels", i+1), notesSlideRels(i+1)); err != nil {
			return nil, err
		}
	}
	if d.Image != nil {
		w, err := z.Create("ppt/media/image1." + d.ImageExt)
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(d.Image); err != nil {
			return nil, err
		}
	}
	if err := z.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// esc escapes text for XML, dropping characters XML 1.0 forbids.
func esc(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '&':
			b.WriteString("&amp;")
		case r == '<':
			b.WriteString("&lt;")
		case r == '>':
			b.WriteString("&gt;")
		case r == '"':
			b.WriteString("&quot;")
		case r == '\t' || r == '\n' || r == '\r' || (r >= 0x20 && r != 0xFFFE && r != 0xFFFF):
			b.WriteRune(r)
		}
	}
	return b.String()
}

func e(v float64) int64 { return int64(v * emu) }

func colour(c, fallback string) string {
	if h, ok := Hex(c); ok {
		return h
	}
	return fallback
}

func slideXML(s Slide, haveImage bool, font string) (string, bool, error) {
	var b strings.Builder
	usesImage := false
	b.WriteString(xmlHead + `<p:sld ` + ns + `><p:cSld>`)
	if bg, ok := Hex(s.Background); ok {
		fmt.Fprintf(&b, `<p:bg><p:bgPr><a:solidFill><a:srgbClr val="%s"/></a:solidFill><a:effectLst/></p:bgPr></p:bg>`, bg)
	}
	b.WriteString(`<p:spTree><p:nvGrpSpPr><p:cNvPr id="1" name=""/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr><p:grpSpPr><a:xfrm><a:off x="0" y="0"/><a:ext cx="0" cy="0"/><a:chOff x="0" y="0"/><a:chExt cx="0" cy="0"/></a:xfrm></p:grpSpPr>`)
	id := 2
	for _, el := range s.Elements {
		switch {
		case el.Box != nil:
			x := el.Box
			if x.LogoFrame && !haveImage {
				continue
			}
			fmt.Fprintf(&b, `<p:sp><p:nvSpPr><p:cNvPr id="%d" name="Box %d"/><p:cNvSpPr/><p:nvPr/></p:nvSpPr><p:spPr><a:xfrm><a:off x="%d" y="%d"/><a:ext cx="%d" cy="%d"/></a:xfrm><a:prstGeom prst="rect"><a:avLst/></a:prstGeom><a:solidFill><a:srgbClr val="%s"/></a:solidFill><a:ln><a:noFill/></a:ln></p:spPr></p:sp>`,
				id, id, e(x.X), e(x.Y), e(x.W), e(x.H), colour(x.Fill, "DDDDDD"))
		case el.Text != nil:
			t := el.Text
			anchor := t.Anchor
			if anchor != "ctr" && anchor != "b" {
				anchor = "t"
			}
			fmt.Fprintf(&b, `<p:sp><p:nvSpPr><p:cNvPr id="%d" name="Text %d"/><p:cNvSpPr txBox="1"/><p:nvPr/></p:nvSpPr><p:spPr><a:xfrm><a:off x="%d" y="%d"/><a:ext cx="%d" cy="%d"/></a:xfrm><a:prstGeom prst="rect"><a:avLst/></a:prstGeom><a:noFill/></p:spPr><p:txBody><a:bodyPr wrap="square" lIns="0" tIns="0" rIns="0" bIns="0" anchor="%s"><a:normAutofit/></a:bodyPr><a:lstStyle/>`,
				id, id, e(t.X), e(t.Y), e(t.W), e(t.H), anchor)
			if len(t.Paras) == 0 {
				b.WriteString(`<a:p><a:endParaRPr lang="en-US"/></a:p>`)
			}
			for _, p := range t.Paras {
				b.WriteString(para(p, font))
			}
			b.WriteString(`</p:txBody></p:sp>`)
		case el.Table != nil:
			if err := table(&b, id, el.Table, font); err != nil {
				return "", false, err
			}
		case el.Image != nil:
			if !haveImage {
				continue // no logo uploaded: leave the space empty
			}
			usesImage = true
			im := el.Image
			fmt.Fprintf(&b, `<p:pic><p:nvPicPr><p:cNvPr id="%d" name="Logo"/><p:cNvPicPr><a:picLocks noChangeAspect="1"/></p:cNvPicPr><p:nvPr/></p:nvPicPr><p:blipFill><a:blip r:embed="rId2"/><a:stretch><a:fillRect/></a:stretch></p:blipFill><p:spPr><a:xfrm><a:off x="%d" y="%d"/><a:ext cx="%d" cy="%d"/></a:xfrm><a:prstGeom prst="rect"><a:avLst/></a:prstGeom></p:spPr></p:pic>`,
				id, e(im.X), e(im.Y), e(im.W), e(im.H))
		default:
			return "", false, errors.New("empty element")
		}
		id++
	}
	b.WriteString(`</p:spTree></p:cSld><p:clrMapOvr><a:masterClrMapping/></p:clrMapOvr></p:sld>`)
	return b.String(), usesImage, nil
}

func para(p Para, font string) string {
	size := p.Size
	if size <= 0 {
		size = 16
	}
	align := p.Align
	if align != "ctr" && align != "r" {
		align = "l"
	}
	var b strings.Builder
	b.WriteString(`<a:p><a:pPr algn="` + align + `"`)
	if p.Bullet {
		b.WriteString(` marL="228600" indent="-228600"><a:buFont typeface="Arial"/><a:buChar char="&#8226;"/></a:pPr>`)
	} else {
		b.WriteString(`><a:buNone/></a:pPr>`)
	}
	bold := 0
	if p.Bold {
		bold = 1
	}
	fmt.Fprintf(&b, `<a:r><a:rPr lang="en-US" sz="%d" b="%d" dirty="0"><a:solidFill><a:srgbClr val="%s"/></a:solidFill><a:latin typeface="%s"/></a:rPr><a:t>%s</a:t></a:r></a:p>`,
		int(size*100), bold, colour(p.Color, "1F2933"), esc(font), esc(p.Text))
	return b.String()
}

func table(b *strings.Builder, id int, t *Table, font string) error {
	if len(t.Rows) == 0 || len(t.Widths) == 0 {
		return errors.New("table needs rows and column widths")
	}
	for _, r := range t.Rows {
		if len(r) != len(t.Widths) {
			return errors.New("every table row needs one cell per column")
		}
	}
	rowH, size := t.RowH, t.Size
	if rowH <= 0 {
		rowH = 26
	}
	if size <= 0 {
		size = 12
	}
	w := 0.0
	for _, c := range t.Widths {
		w += c
	}
	fmt.Fprintf(b, `<p:graphicFrame><p:nvGraphicFramePr><p:cNvPr id="%d" name="Table %d"/><p:cNvGraphicFramePr><a:graphicFrameLocks noGrp="1"/></p:cNvGraphicFramePr><p:nvPr/></p:nvGraphicFramePr><p:xfrm><a:off x="%d" y="%d"/><a:ext cx="%d" cy="%d"/></p:xfrm><a:graphic><a:graphicData uri="http://schemas.openxmlformats.org/drawingml/2006/table"><a:tbl><a:tblPr firstRow="1"/><a:tblGrid>`,
		id, id, e(t.X), e(t.Y), e(w), e(rowH*float64(len(t.Rows))))
	for _, c := range t.Widths {
		fmt.Fprintf(b, `<a:gridCol w="%d"/>`, e(c))
	}
	b.WriteString(`</a:tblGrid>`)
	header, stripe := colour(t.Header, "1F2933"), ""
	if s, ok := Hex(t.Stripe); ok {
		stripe = s
	}
	line := `<a:ln%s w="6350"><a:solidFill><a:srgbClr val="D5DAE2"/></a:solidFill></a:ln%s>`
	for ri, row := range t.Rows {
		fmt.Fprintf(b, `<a:tr h="%d">`, e(rowH))
		for _, cell := range row {
			fill, ink, bold := "FFFFFF", "1F2933", 0
			if ri == 0 {
				fill, ink, bold = header, "FFFFFF", 1
			} else if stripe != "" && ri%2 == 0 {
				fill = stripe
			}
			fmt.Fprintf(b, `<a:tc><a:txBody><a:bodyPr/><a:lstStyle/><a:p><a:r><a:rPr lang="en-US" sz="%d" b="%d" dirty="0"><a:solidFill><a:srgbClr val="%s"/></a:solidFill><a:latin typeface="%s"/></a:rPr><a:t>%s</a:t></a:r></a:p></a:txBody><a:tcPr marL="72000" marR="72000" marT="36000" marB="36000" anchor="ctr">`,
				int(size*100), bold, ink, esc(font), esc(cell))
			for _, side := range []string{"L", "R", "T", "B"} {
				fmt.Fprintf(b, line, side, side)
			}
			fmt.Fprintf(b, `<a:solidFill><a:srgbClr val="%s"/></a:solidFill></a:tcPr></a:tc>`, fill)
		}
		b.WriteString(`</a:tr>`)
	}
	b.WriteString(`</a:tbl></a:graphicData></a:graphic></p:graphicFrame>`)
	return nil
}

const xmlHead = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n"

const ns = `xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"`

const relNS = `http://schemas.openxmlformats.org/officeDocument/2006/relationships`

func contentTypes(n int) string {
	var b strings.Builder
	b.WriteString(xmlHead + `<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">` +
		`<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>` +
		`<Default Extension="xml" ContentType="application/xml"/>` +
		`<Default Extension="png" ContentType="image/png"/>` +
		`<Default Extension="jpeg" ContentType="image/jpeg"/>` +
		`<Override PartName="/ppt/presentation.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.presentation.main+xml"/>` +
		`<Override PartName="/ppt/slideMasters/slideMaster1.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.slideMaster+xml"/>` +
		`<Override PartName="/ppt/slideLayouts/slideLayout1.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.slideLayout+xml"/>` +
		`<Override PartName="/ppt/theme/theme1.xml" ContentType="application/vnd.openxmlformats-officedocument.theme+xml"/>` +
		`<Override PartName="/ppt/theme/theme2.xml" ContentType="application/vnd.openxmlformats-officedocument.theme+xml"/>` +
		`<Override PartName="/ppt/notesMasters/notesMaster1.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.notesMaster+xml"/>` +
		`<Override PartName="/docProps/core.xml" ContentType="application/vnd.openxmlformats-package.core-properties+xml"/>` +
		`<Override PartName="/docProps/app.xml" ContentType="application/vnd.openxmlformats-officedocument.extended-properties+xml"/>`)
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, `<Override PartName="/ppt/slides/slide%d.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.slide+xml"/>`, i)
		fmt.Fprintf(&b, `<Override PartName="/ppt/notesSlides/notesSlide%d.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.notesSlide+xml"/>`, i)
	}
	b.WriteString(`</Types>`)
	return b.String()
}

const rootRels = xmlHead + `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
	`<Relationship Id="rId1" Type="` + relNS + `/officeDocument" Target="ppt/presentation.xml"/>` +
	`<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/package/2006/relationships/metadata/core-properties" Target="docProps/core.xml"/>` +
	`<Relationship Id="rId3" Type="` + relNS + `/extended-properties" Target="docProps/app.xml"/>` +
	`</Relationships>`

func coreProps(d Deck) string {
	ts := d.Created.UTC().Format("2006-01-02T15:04:05Z")
	return xmlHead + `<cp:coreProperties xmlns:cp="http://schemas.openxmlformats.org/package/2006/metadata/core-properties" xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:dcterms="http://purl.org/dc/terms/" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">` +
		`<dc:title>` + esc(d.Title) + `</dc:title><dc:creator>` + esc(d.Author) + `</dc:creator>` +
		`<dcterms:created xsi:type="dcterms:W3CDTF">` + ts + `</dcterms:created><dcterms:modified xsi:type="dcterms:W3CDTF">` + ts + `</dcterms:modified></cp:coreProperties>`
}

func appProps(n int) string {
	return xmlHead + fmt.Sprintf(`<Properties xmlns="http://schemas.openxmlformats.org/officeDocument/2006/extended-properties"><Application>Ops-release.ai</Application><Slides>%d</Slides></Properties>`, n)
}

func presentation(n int) string {
	var b strings.Builder
	b.WriteString(xmlHead + `<p:presentation ` + ns + ` saveSubsetFonts="1"><p:sldMasterIdLst><p:sldMasterId id="2147483648" r:id="rId1"/></p:sldMasterIdLst>`)
	fmt.Fprintf(&b, `<p:notesMasterIdLst><p:notesMasterId r:id="rId%d"/></p:notesMasterIdLst><p:sldIdLst>`, n+3)
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, `<p:sldId id="%d" r:id="rId%d"/>`, 255+i, i+2)
	}
	fmt.Fprintf(&b, `</p:sldIdLst><p:sldSz cx="%d" cy="%d"/><p:notesSz cx="6858000" cy="9144000"/></p:presentation>`, e(PageW), e(PageH))
	return b.String()
}

func presentationRels(n int) string {
	var b strings.Builder
	b.WriteString(xmlHead + `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
		`<Relationship Id="rId1" Type="` + relNS + `/slideMaster" Target="slideMasters/slideMaster1.xml"/>` +
		`<Relationship Id="rId2" Type="` + relNS + `/theme" Target="theme/theme1.xml"/>`)
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, `<Relationship Id="rId%d" Type="%s/slide" Target="slides/slide%d.xml"/>`, i+2, relNS, i)
	}
	fmt.Fprintf(&b, `<Relationship Id="rId%d" Type="%s/notesMaster" Target="notesMasters/notesMaster1.xml"/>`, n+3, relNS)
	b.WriteString(`</Relationships>`)
	return b.String()
}

func slideRels(n int, image bool, ext string) string {
	s := xmlHead + `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
		`<Relationship Id="rId1" Type="` + relNS + `/slideLayout" Target="../slideLayouts/slideLayout1.xml"/>` +
		fmt.Sprintf(`<Relationship Id="rId3" Type="%s/notesSlide" Target="../notesSlides/notesSlide%d.xml"/>`, relNS, n)
	if image {
		s += `<Relationship Id="rId2" Type="` + relNS + `/image" Target="../media/image1.` + ext + `"/>`
	}
	return s + `</Relationships>`
}

const emptyTree = `<p:spTree><p:nvGrpSpPr><p:cNvPr id="1" name=""/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr><p:grpSpPr><a:xfrm><a:off x="0" y="0"/><a:ext cx="0" cy="0"/><a:chOff x="0" y="0"/><a:chExt cx="0" cy="0"/></a:xfrm></p:grpSpPr></p:spTree>`

const slideMaster = xmlHead + `<p:sldMaster ` + ns + `><p:cSld><p:bg><p:bgRef idx="1001"><a:schemeClr val="bg1"/></p:bgRef></p:bg>` + emptyTree + `</p:cSld>` +
	`<p:clrMap bg1="lt1" tx1="dk1" bg2="lt2" tx2="dk2" accent1="accent1" accent2="accent2" accent3="accent3" accent4="accent4" accent5="accent5" accent6="accent6" hlink="hlink" folHlink="folHlink"/>` +
	`<p:sldLayoutIdLst><p:sldLayoutId id="2147483649" r:id="rId1"/></p:sldLayoutIdLst>` +
	`<p:txStyles><p:titleStyle><a:lvl1pPr><a:defRPr sz="3200"/></a:lvl1pPr></p:titleStyle><p:bodyStyle><a:lvl1pPr><a:defRPr sz="1800"/></a:lvl1pPr></p:bodyStyle><p:otherStyle><a:lvl1pPr><a:defRPr sz="1800"/></a:lvl1pPr></p:otherStyle></p:txStyles></p:sldMaster>`

const slideMasterRels = xmlHead + `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
	`<Relationship Id="rId1" Type="` + relNS + `/slideLayout" Target="../slideLayouts/slideLayout1.xml"/>` +
	`<Relationship Id="rId2" Type="` + relNS + `/theme" Target="../theme/theme1.xml"/></Relationships>`

const slideLayout = xmlHead + `<p:sldLayout ` + ns + ` type="blank" preserve="1"><p:cSld name="Blank">` + emptyTree + `</p:cSld><p:clrMapOvr><a:masterClrMapping/></p:clrMapOvr></p:sldLayout>`

const slideLayoutRels = xmlHead + `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
	`<Relationship Id="rId1" Type="` + relNS + `/slideMaster" Target="../slideMasters/slideMaster1.xml"/></Relationships>`

const solid = `<a:solidFill><a:schemeClr val="phClr"/></a:solidFill>`

const theme = xmlHead + `<a:theme xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" name="Ops-release.ai"><a:themeElements>` +
	`<a:clrScheme name="Ops-release.ai"><a:dk1><a:srgbClr val="1F2933"/></a:dk1><a:lt1><a:srgbClr val="FFFFFF"/></a:lt1><a:dk2><a:srgbClr val="141A26"/></a:dk2><a:lt2><a:srgbClr val="F5F6F8"/></a:lt2>` +
	`<a:accent1><a:srgbClr val="3B5BDB"/></a:accent1><a:accent2><a:srgbClr val="2F9E44"/></a:accent2><a:accent3><a:srgbClr val="F08C00"/></a:accent3><a:accent4><a:srgbClr val="C92A2A"/></a:accent4><a:accent5><a:srgbClr val="1098AD"/></a:accent5><a:accent6><a:srgbClr val="7048E8"/></a:accent6>` +
	`<a:hlink><a:srgbClr val="3B5BDB"/></a:hlink><a:folHlink><a:srgbClr val="7048E8"/></a:folHlink></a:clrScheme>` +
	`<a:fontScheme name="Ops-release.ai"><a:majorFont><a:latin typeface="Segoe UI"/><a:ea typeface=""/><a:cs typeface=""/></a:majorFont><a:minorFont><a:latin typeface="Segoe UI"/><a:ea typeface=""/><a:cs typeface=""/></a:minorFont></a:fontScheme>` +
	`<a:fmtScheme name="Ops-release.ai"><a:fillStyleLst>` + solid + solid + solid + `</a:fillStyleLst>` +
	`<a:lnStyleLst><a:ln w="6350">` + solid + `</a:ln><a:ln w="12700">` + solid + `</a:ln><a:ln w="19050">` + solid + `</a:ln></a:lnStyleLst>` +
	`<a:effectStyleLst><a:effectStyle><a:effectLst/></a:effectStyle><a:effectStyle><a:effectLst/></a:effectStyle><a:effectStyle><a:effectLst/></a:effectStyle></a:effectStyleLst>` +
	`<a:bgFillStyleLst>` + solid + solid + solid + `</a:bgFillStyleLst></a:fmtScheme></a:themeElements><a:objectDefaults/><a:extraClrSchemeLst/></a:theme>`

// Speaker notes. The notes page is portrait (7.5 x 10 in); the slide picture
// sits on top and the notes below it.
const (
	notesImg  = `<a:xfrm><a:off x="685800" y="1143000"/><a:ext cx="5486400" cy="3086100"/></a:xfrm>`
	notesBody = `<a:xfrm><a:off x="685800" y="4400550"/><a:ext cx="5486400" cy="3600450"/></a:xfrm>`
)

const notesTree = `<p:spTree><p:nvGrpSpPr><p:cNvPr id="1" name=""/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr><p:grpSpPr><a:xfrm><a:off x="0" y="0"/><a:ext cx="0" cy="0"/><a:chOff x="0" y="0"/><a:chExt cx="0" cy="0"/></a:xfrm></p:grpSpPr>` +
	`<p:sp><p:nvSpPr><p:cNvPr id="2" name="Slide Image Placeholder 1"/><p:cNvSpPr><a:spLocks noGrp="1" noRot="1" noChangeAspect="1"/></p:cNvSpPr><p:nvPr><p:ph type="sldImg" idx="2"/></p:nvPr></p:nvSpPr><p:spPr>` + notesImg + `<a:prstGeom prst="rect"><a:avLst/></a:prstGeom><a:noFill/><a:ln w="12700"><a:solidFill><a:prstClr val="black"/></a:solidFill></a:ln></p:spPr></p:sp>` +
	`<p:sp><p:nvSpPr><p:cNvPr id="3" name="Notes Placeholder 2"/><p:cNvSpPr><a:spLocks noGrp="1"/></p:cNvSpPr><p:nvPr><p:ph type="body" sz="quarter" idx="3"/></p:nvPr></p:nvSpPr><p:spPr>` + notesBody + `<a:prstGeom prst="rect"><a:avLst/></a:prstGeom></p:spPr><p:txBody><a:bodyPr vert="horz" lIns="91440" tIns="45720" rIns="91440" bIns="45720" rtlCol="0"/><a:lstStyle/><a:p><a:pPr lvl="0"/><a:r><a:rPr lang="en-US"/><a:t>Notes</a:t></a:r></a:p></p:txBody></p:sp></p:spTree>`

const notesMaster = xmlHead + `<p:notesMaster ` + ns + `><p:cSld><p:bg><p:bgRef idx="1001"><a:schemeClr val="bg1"/></p:bgRef></p:bg>` + notesTree + `</p:cSld>` +
	`<p:clrMap bg1="lt1" tx1="dk1" bg2="lt2" tx2="dk2" accent1="accent1" accent2="accent2" accent3="accent3" accent4="accent4" accent5="accent5" accent6="accent6" hlink="hlink" folHlink="folHlink"/>` +
	`<p:notesStyle><a:lvl1pPr marL="0" algn="l" defTabSz="914400" rtl="0" eaLnBrk="1" latinLnBrk="0" hangingPunct="1"><a:defRPr sz="1200" kern="1200"><a:solidFill><a:schemeClr val="tx1"/></a:solidFill><a:latin typeface="+mn-lt"/><a:ea typeface="+mn-ea"/><a:cs typeface="+mn-cs"/></a:defRPr></a:lvl1pPr></p:notesStyle></p:notesMaster>`

const notesMasterRels = xmlHead + `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
	`<Relationship Id="rId1" Type="` + relNS + `/theme" Target="../theme/theme2.xml"/></Relationships>`

func notesSlide(text, font string) string {
	var b strings.Builder
	b.WriteString(xmlHead + `<p:notes ` + ns + `><p:cSld><p:spTree><p:nvGrpSpPr><p:cNvPr id="1" name=""/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr><p:grpSpPr><a:xfrm><a:off x="0" y="0"/><a:ext cx="0" cy="0"/><a:chOff x="0" y="0"/><a:chExt cx="0" cy="0"/></a:xfrm></p:grpSpPr>`)
	b.WriteString(`<p:sp><p:nvSpPr><p:cNvPr id="2" name="Slide Image Placeholder 1"/><p:cNvSpPr><a:spLocks noGrp="1" noRot="1" noChangeAspect="1"/></p:cNvSpPr><p:nvPr><p:ph type="sldImg"/></p:nvPr></p:nvSpPr><p:spPr>` + notesImg + `</p:spPr></p:sp>`)
	b.WriteString(`<p:sp><p:nvSpPr><p:cNvPr id="3" name="Notes Placeholder 2"/><p:cNvSpPr><a:spLocks noGrp="1"/></p:cNvSpPr><p:nvPr><p:ph type="body" idx="1"/></p:nvPr></p:nvSpPr><p:spPr>` + notesBody + `</p:spPr><p:txBody><a:bodyPr/><a:lstStyle/>`)
	paras := strings.Split(strings.ReplaceAll(strings.TrimSpace(text), "\r\n", "\n"), "\n")
	for _, p := range paras {
		if strings.TrimSpace(p) == "" {
			b.WriteString(`<a:p><a:endParaRPr lang="en-US"/></a:p>`)
			continue
		}
		fmt.Fprintf(&b, `<a:p><a:r><a:rPr lang="en-US" sz="1200" dirty="0"><a:latin typeface="%s"/></a:rPr><a:t>%s</a:t></a:r></a:p>`, esc(font), esc(p))
	}
	b.WriteString(`</p:txBody></p:sp></p:spTree></p:cSld><p:clrMapOvr><a:masterClrMapping/></p:clrMapOvr></p:notes>`)
	return b.String()
}

func notesSlideRels(n int) string {
	return xmlHead + `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` +
		`<Relationship Id="rId1" Type="` + relNS + `/notesMaster" Target="../notesMasters/notesMaster1.xml"/>` +
		fmt.Sprintf(`<Relationship Id="rId2" Type="%s/slide" Target="../slides/slide%d.xml"/>`, relNS, n) + `</Relationships>`
}
