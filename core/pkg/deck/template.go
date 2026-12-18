package deck

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"regexp"
	"sort"
	"strings"
)

// Look is what a customer's own PowerPoint template gives a deck: its main
// and accent colours and its body typeface.
type Look struct {
	Primary string `json:"primary"` // hex
	Accent  string `json:"accent"`  // hex
	Font    string `json:"font"`
}

// MaxTemplateBytes bounds an uploaded template.
const MaxTemplateBytes = 20 << 20

var (
	reColour = func(slot string) *regexp.Regexp {
		return regexp.MustCompile(`<a:` + slot + `>\s*<a:(?:srgbClr val="([0-9A-Fa-f]{6})"|sysClr [^>]*lastClr="([0-9A-Fa-f]{6})")`)
	}
	reAccent1 = reColour("accent1")
	reAccent2 = reColour("accent2")
	reDk2     = reColour("dk2")
	reMinor   = regexp.MustCompile(`<a:minorFont>\s*<a:latin typeface="([^"]+)"`)
)

// LookFromTemplate reads the theme of a .pptx or .potx file. Only the theme
// is read; nothing in the file is run or kept.
func LookFromTemplate(raw []byte) (Look, error) {
	if len(raw) > MaxTemplateBytes {
		return Look{}, errors.New("the template is limited to 20 MB")
	}
	z, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return Look{}, errors.New("the template must be a PowerPoint file (.pptx or .potx)")
	}
	var themes []*zip.File
	for _, f := range z.File {
		if strings.HasPrefix(f.Name, "ppt/theme/theme") && strings.HasSuffix(f.Name, ".xml") {
			themes = append(themes, f)
		}
	}
	if len(themes) == 0 {
		return Look{}, errors.New("the template has no theme: save it from PowerPoint and try again")
	}
	sort.Slice(themes, func(i, j int) bool { return themes[i].Name < themes[j].Name })
	rc, err := themes[0].Open()
	if err != nil {
		return Look{}, err
	}
	body, err := io.ReadAll(io.LimitReader(rc, 2<<20))
	rc.Close()
	if err != nil {
		return Look{}, err
	}
	t := string(body)
	pick := func(re *regexp.Regexp) string {
		if m := re.FindStringSubmatch(t); m != nil {
			if m[1] != "" {
				return strings.ToUpper(m[1])
			}
			return strings.ToUpper(m[2])
		}
		return ""
	}
	l := Look{Primary: pick(reAccent1), Accent: pick(reAccent2)}
	if l.Primary == "" {
		l.Primary = pick(reDk2)
	}
	if m := reMinor.FindStringSubmatch(t); m != nil && !strings.HasPrefix(m[1], "+") {
		l.Font = m[1]
	}
	if l.Primary == "" && l.Font == "" {
		return Look{}, errors.New("no colours or fonts found in the template's theme")
	}
	return l, nil
}
