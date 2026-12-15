package engagements

import (
	"archive/zip"
	"bytes"
	"compress/zlib"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"
)

// MaxDocBytes caps an uploaded document.
const MaxDocBytes = 10 << 20

var textExt = map[string]bool{".md": true, ".markdown": true, ".txt": true, ".csv": true, ".json": true, ".yaml": true,
	".yml": true, ".tf": true, ".hcl": true, ".rego": true, ".sql": true, ".log": true, ".xml": true, ".html": true}

// Supported lists the extensions documents may have.
func Supported() []string {
	out := []string{".pdf", ".docx"}
	for e := range textExt {
		out = append(out, e)
	}
	return out
}

// ErrUnsupported is returned for file types that cannot be read as text.
var ErrUnsupported = errors.New("engagements: unsupported document type")

// ExtractText returns the readable text of a document. Everything runs
// locally; nothing is sent anywhere.
func ExtractText(name string, raw []byte) (string, error) {
	ext := strings.ToLower(filepath.Ext(name))
	switch {
	case textExt[ext]:
		if !utf8.Valid(raw) {
			return "", fmt.Errorf("%w: %s is not UTF-8 text", ErrUnsupported, name)
		}
		return string(raw), nil
	case ext == ".docx":
		return docxText(raw)
	case ext == ".pdf":
		return pdfText(raw)
	}
	return "", fmt.Errorf("%w: %s (use %s)", ErrUnsupported, ext, "pdf, docx, md, txt, csv, json, yaml, tf")
}

// docxText reads word/document.xml: one line per paragraph, tabs and
// breaks preserved.
func docxText(raw []byte) (string, error) {
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return "", fmt.Errorf("%w: not a .docx file", ErrUnsupported)
	}
	for _, f := range zr.File {
		if f.Name != "word/document.xml" {
			continue
		}
		if f.UncompressedSize64 > 50<<20 {
			return "", fmt.Errorf("%w: document.xml too large", ErrUnsupported)
		}
		rc, err := f.Open()
		if err != nil {
			return "", err
		}
		defer rc.Close()
		dec := xml.NewDecoder(io.LimitReader(rc, 50<<20))
		var b strings.Builder
		inText := false
		for {
			tok, err := dec.Token()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return "", fmt.Errorf("%w: %v", ErrUnsupported, err)
			}
			switch t := tok.(type) {
			case xml.StartElement:
				switch t.Name.Local {
				case "t":
					inText = true
				case "tab":
					b.WriteByte('\t')
				case "br":
					b.WriteByte('\n')
				}
			case xml.EndElement:
				switch t.Name.Local {
				case "t":
					inText = false
				case "p":
					b.WriteByte('\n')
				}
			case xml.CharData:
				if inText {
					b.Write(t)
				}
			}
		}
		return strings.TrimSpace(b.String()), nil
	}
	return "", fmt.Errorf("%w: .docx without word/document.xml", ErrUnsupported)
}

var (
	pdfStreamRE = regexp.MustCompile(`(?s)<<(.*?)>>\s*stream\r?\n`)
	pdfTextRE   = regexp.MustCompile(`(?s)\[(.*?)\]\s*TJ|\((.*?)\)\s*Tj|(T\*|Td|TD|')`)
	pdfStrRE    = regexp.MustCompile(`\(((?:\\.|[^\\)])*)\)`)
)

// pdfText is a best-effort extractor for text-based PDFs (Tj/TJ operators
// in plain or Flate-compressed content streams). Scanned PDFs and custom
// font encodings yield little; the caller reports that.
func pdfText(raw []byte) (string, error) {
	if !bytes.HasPrefix(raw, []byte("%PDF")) {
		return "", fmt.Errorf("%w: not a PDF", ErrUnsupported)
	}
	var b strings.Builder
	for _, loc := range pdfStreamRE.FindAllSubmatchIndex(raw, -1) {
		dict := string(raw[loc[2]:loc[3]])
		start := loc[1]
		end := bytes.Index(raw[start:], []byte("endstream"))
		if end < 0 {
			break
		}
		data := raw[start : start+end]
		if strings.Contains(dict, "/FlateDecode") {
			zr, err := zlib.NewReader(bytes.NewReader(data))
			if err != nil {
				continue
			}
			data, err = io.ReadAll(io.LimitReader(zr, 20<<20))
			if err != nil && len(data) == 0 {
				continue
			}
		} else if strings.Contains(dict, "/Filter") {
			continue // images and other encodings
		}
		for _, m := range pdfTextRE.FindAllSubmatch(data, -1) {
			switch {
			case m[1] != nil:
				for _, s := range pdfStrRE.FindAllSubmatch(m[1], -1) {
					b.WriteString(pdfUnescape(s[1]))
				}
			case m[2] != nil:
				b.WriteString(pdfUnescape(m[2]))
			default:
				b.WriteByte('\n')
			}
		}
		b.WriteByte('\n')
	}
	out := strings.TrimSpace(regexp.MustCompile(`\n{3,}`).ReplaceAllString(b.String(), "\n\n"))
	if len(out) < 20 {
		return "", fmt.Errorf("%w: no extractable text in this PDF (scanned?); upload a .docx or paste the text as .md", ErrUnsupported)
	}
	return out, nil
}

func pdfUnescape(s []byte) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 >= len(s) {
			if s[i] >= 0x20 || s[i] == '\t' {
				b.WriteByte(s[i])
			}
			continue
		}
		i++
		switch s[i] {
		case 'n':
			b.WriteByte('\n')
		case 't':
			b.WriteByte('\t')
		case '(', ')', '\\':
			b.WriteByte(s[i])
		}
	}
	return b.String()
}
