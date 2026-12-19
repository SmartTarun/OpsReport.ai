package engagements

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Term is one abstracted contract term with the clause it comes from, so a
// person can check the figure against the signed text.
type Term struct {
	Field  string `json:"field"`
	Label  string `json:"label"`
	Value  string `json:"value"`
	Clause string `json:"clause"`
}

// Abstract is the key terms of one contract (a lease or a services
// agreement). Rules only: the same text always gives the same abstract, and
// nothing leaves the machine.
type Abstract struct {
	Document string `json:"document"`
	// Kind is "lease" or "agreement" (carrier, supply, services, ...).
	Kind  string `json:"kind"`
	Terms []Term `json:"terms"`
	// Missing lists the usual terms the text does not state.
	Missing []string `json:"missing"`
	// Flags are things a person should check before relying on the
	// abstract, such as two different spaces named for one lease.
	Flags []string `json:"flags"`
}

// Get returns the term for field, if the contract states it.
func (a Abstract) Get(field string) (Term, bool) {
	for _, t := range a.Terms {
		if t.Field == field {
			return t, true
		}
	}
	return Term{}, false
}

const datePat = `(?:January|February|March|April|May|June|July|August|September|October|November|December)\s+\d{1,2},\s+\d{4}`

var (
	spaceRE  = regexp.MustCompile(`\s+`)
	longDate = regexp.MustCompile(datePat)
	numWords = map[string]int{"one": 1, "two": 2, "three": 3, "four": 4, "five": 5, "six": 6, "seven": 7, "eight": 8, "nine": 9, "ten": 10,
		"eleven": 11, "twelve": 12, "fifteen": 15, "eighteen": 18, "twenty": 20, "twenty-four": 24, "thirty": 30, "thirty-six": 36}
	termRules = []struct {
		field, label string
		res          []*regexp.Regexp
		format       func(m []string) string
	}{
		{"landlord", "Landlord", rx(`Landlord:\s*([A-Z][^()]*?)(?:\s*\(|\.\s+(?:Tenant|\d)|$)`), nil},
		{"tenant", "Tenant", rx(`Tenant:\s*([A-Z][^()]*?)(?:\s*\(|\.\s+\d|\.\s*$)`), nil},
		{"premises", "Premises", rx(`\b((?:Suite|Unit)\s+[A-Z0-9][A-Z0-9-]*)`), nil},
		{"area", "Area", rx(`([\d,]{3,})\s+(?:rentable\s+)?square\s+feet`), func(m []string) string { return m[1] + " sq ft" }},
		{"commencement", "Commencement", rx(`Term\.\s+(`+datePat+`)\s+(?:to|until|through)`, `(?i:commenc\w*|from)\s+(`+datePat+`)`), nil},
		{"expiry", "Expiry", rx(`Term\.\s+`+datePat+`\s+(?:to|until|through)\s+(`+datePat+`)`, `(?i:expir\w*|until|through)\s+(`+datePat+`)`), nil},
		{"base_rent", "Base rent", rx(`\$\s?([\d,]+(?:\.\d+)?)\s+per\s+(?:rentable\s+)?square\s+foot`), func(m []string) string { return "$" + m[1] + " per sq ft per year" }},
		{"escalation", "Escalation", rx(
			`(?i)increas\w*\s+by\s+\$([\d.]+)\s+per\s+square\s+foot\s+each\s+(?:lease\s+)?year`,
			`(?i)(?:increas\w*|ris\w*)\s+(?:by\s+)?(?:[a-z\-]+\s+){0,2}\(?(\d+(?:\.\d+)?)%\)?\s+(?:on\s+each\s+anniversary|each|a|per)\b`),
			func(m []string) string {
				if strings.Contains(strings.ToLower(m[0]), "$") {
					return "+$" + m[1] + " per sq ft each lease year"
				}
				return m[1] + "% a year"
			}},
		{"renewal", "Renewal option", rx(
			`(?i)option\s+to\s+renew\s+for\s+(?:([a-z\-]+)\s+)?\(?(\d+)?\)?\s*years`,
			`(?i)\b(one|two|three)\s+([a-z\-]+|\d+)-year\s+option`),
			func(m []string) string {
				if n := firstNumber(m[1:]...); n > 0 {
					if strings.Contains(strings.ToLower(m[0]), "-year") {
						return strconv.Itoa(firstNumber(m[2])) + " years"
					}
					return strconv.Itoa(n) + " years"
				}
				return m[0]
			}},
		{"notice", "Renewal notice", rx(
			`(?i)notice\s+(?:at\s+least\s+)?(?:([a-z\-]+)\s+)?\((\d+)\)\s+months`,
			`(?i)(?:([a-z\-]+)\s+)?\((\d+)\)\s+months'?\s+(?:prior\s+)?written\s+notice`,
			`(?i)(\d+)\s+months'?\s+(?:prior\s+)?(?:written\s+)?notice`),
			func(m []string) string { return strconv.Itoa(firstNumber(m[1:]...)) + " months before expiry" }},
		{"cam_share", "CAM share", rx(`(?i)(?:proportionate|pro-rata)\s+share[^%]{0,80}?(\d+(?:\.\d+)?)%`), func(m []string) string { return m[1] + "% of the building's CAM" }},
		{"cam_cap", "CAM cap", rx(
			`(?i)(?:may\s+not|shall\s+not|will\s+not)\s+increase\s+(?:by\s+)?more\s+than\s+(?:[a-z\-]+\s+){0,2}\(?(\d+(?:\.\d+)?)%\)?([^.]{0,60})`,
			`(?i)\bcap(?:ped)?\s+(?:at|of)\s+(\d+(?:\.\d+)?)%()`,
			`(?i)\b(no)\s+cap\b()`),
			func(m []string) string {
				if strings.EqualFold(m[1], "no") {
					return "none"
				}
				return m[1] + "% a year" + strings.TrimRight(strings.ReplaceAll(m[2], "  ", " "), " ")
			}},
		{"holdover", "Holdover rent", rx(`(?i)(?:holdover|stays?\s+after\s+(?:expiry|the\s+term))[^%]{0,120}?(\d+)%`), func(m []string) string { return m[1] + "% of the last base rent" }},
		{"deposit", "Security deposit", rx(`(?i)security\s+deposit\.?\s+([^.]{3,80})\.`), nil},
		{"amendment", "Amendment", rx(`(?i)((?:first|second|third)?\s*amendment\b)`), nil},
	}
)

var (
	trailingNum = regexp.MustCompile(`\s+\d+\.$`)
	spaceRefRE  = regexp.MustCompile(`\b(?:Suite|Unit)\s+([A-Z0-9][A-Z0-9-]*)`)
)

func rx(ps ...string) []*regexp.Regexp {
	out := make([]*regexp.Regexp, len(ps))
	for i, p := range ps {
		out[i] = regexp.MustCompile(p)
	}
	return out
}

func firstNumber(ss ...string) int {
	for _, s := range ss {
		s = strings.ToLower(strings.TrimSpace(s))
		if n, err := strconv.Atoi(s); err == nil {
			return n
		}
		if n, ok := numWords[s]; ok {
			return n
		}
	}
	return 0
}

// clauseAround returns the sentence (or numbered clause) that holds the
// match, so the reader sees the figure in its own words.
func clauseAround(text string, start, end int) string {
	isBreak := func(i int) bool { // ". " followed by a capital or a clause number
		if i+2 >= len(text) || text[i] != '.' || text[i+1] != ' ' {
			return false
		}
		c := text[i+2]
		prev := byte(' ')
		if i > 0 {
			prev = text[i-1]
		}
		// not a decimal point or an abbreviation such as "Inc." or "No."
		return (c >= 'A' && c <= 'Z' || c >= '0' && c <= '9') && !(prev >= '0' && prev <= '9' && c >= '0' && c <= '9') &&
			!strings.HasSuffix(text[:i], "Inc") && !strings.HasSuffix(text[:i], "Ltd") && !strings.HasSuffix(text[:i], "No")
	}
	s := start
	for s > 0 && !isBreak(s-1) {
		s--
	}
	if s > 0 {
		s++
	}
	e := end
	for e < len(text) && !isBreak(e) {
		e++
	}
	if e < len(text) {
		e++
	}
	// a clause number on its own ("5.") belongs to the next sentence
	out := strings.TrimSpace(trailingNum.ReplaceAllString(strings.TrimSpace(text[s:e]), ""))
	if len(out) > 600 {
		out = out[:600] + "…"
	}
	return out
}

// AbstractContract reads the key terms of a contract.
func AbstractContract(document, text string) Abstract {
	flat := spaceRE.ReplaceAllString(text, " ")
	a := Abstract{Document: document, Terms: []Term{}, Missing: []string{}, Flags: []string{}}
	for _, r := range termRules {
		found := false
		for _, re := range r.res {
			loc := re.FindStringSubmatchIndex(flat)
			if loc == nil {
				continue
			}
			m := make([]string, len(loc)/2)
			for i := range m {
				if loc[2*i] >= 0 {
					m[i] = flat[loc[2*i]:loc[2*i+1]]
				}
			}
			v := strings.TrimSpace(m[1])
			if r.format != nil {
				v = r.format(m)
			}
			if v == "" {
				continue
			}
			clause := clauseAround(flat, loc[0], loc[1])
			if r.field == "amendment" {
				v = clause
			}
			a.Terms = append(a.Terms, Term{Field: r.field, Label: r.label, Value: v, Clause: clause})
			found = true
			break
		}
		if !found && r.field != "amendment" && r.field != "deposit" && r.field != "holdover" {
			a.Missing = append(a.Missing, r.label)
		}
	}
	// two different spaces in one lease (often an amendment naming the
	// wrong suite) need a person to confirm which one is right
	seen := []string{}
	for _, m := range spaceRefRE.FindAllStringSubmatch(flat, -1) {
		if !slices.Contains(seen, m[1]) {
			seen = append(seen, m[1])
		}
	}
	if len(seen) > 1 && strings.Contains(flat, "Tenant") {
		a.Flags = append(a.Flags, "The text names more than one space ("+strings.Join(seen, ", ")+"): confirm which one this lease covers.")
	}
	if _, ok := a.Get("cam_share"); ok {
		if _, ok := a.Get("cam_cap"); !ok {
			a.Flags = append(a.Flags, "No CAM cap found: check whether the lease caps CAM increases.")
		}
	}
	// A lease has a landlord-and-tenant shape; anything else is read as a
	// general agreement, and the lease-only terms are not "missing".
	n := 0
	for _, f := range []string{"landlord", "tenant", "premises", "base_rent", "cam_share"} {
		if _, ok := a.Get(f); ok {
			n++
		}
	}
	lease := n >= 2
	a.Kind = "agreement"
	if lease {
		a.Kind = "lease"
	}
	general := agreementTerms(flat, func(f string) bool { _, ok := a.Get(f); return ok })
	if lease { // the parties line is the landlord and tenant already
		kept := general[:0]
		for _, t := range general {
			if t.Field != "parties" {
				kept = append(kept, t)
			}
		}
		general = kept
		a.Terms = append(a.Terms, general...)
	} else {
		kept := a.Terms[:0]
		for _, t := range a.Terms { // lease terms that matched by chance stay only if they make sense
			switch t.Field {
			case "commencement", "expiry", "notice", "renewal", "amendment", "deposit":
				kept = append(kept, t)
			}
		}
		a.Terms = append(append([]Term{}, general...), kept...)
		a.Flags = slices.DeleteFunc(a.Flags, func(f string) bool { return strings.Contains(f, "CAM") })
	}
	a.finish(lease)
	return a
}

// minusMonths steps back whole months, keeping the end of the month: six
// months before October 31 is April 30, not May 1.
func minusMonths(d time.Time, n int) time.Time {
	first := time.Date(d.Year(), d.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, -n, 0)
	last := first.AddDate(0, 1, -1).Day()
	day := d.Day()
	if day > last || d.AddDate(0, 0, 1).Day() == 1 { // past the end, or d is a month end
		day = last
	}
	return first.AddDate(0, 0, day-1)
}

// IsContract reports whether a document reads like a contract: its
// category says so, or the abstract finds the usual terms.
func IsContract(d Document, a Abstract) bool {
	if d.Category == "contract" {
		return true
	}
	n := 0
	for _, t := range a.Terms {
		switch t.Field {
		case "tenant", "landlord", "expiry", "base_rent", "notice", "renewal", "cam_share", "parties", "late_penalty", "liability_cap", "service_level", "notice_days":
			n++
		}
	}
	return n >= 3
}

// Abstracts returns the abstract of every contract in the engagement.
func (s *Service) Abstracts(eid string) []Abstract {
	out := []Abstract{}
	for _, d := range s.Documents(eid) {
		_, txt, err := s.DocumentText(eid, d.ID)
		if err != nil {
			continue
		}
		if a := AbstractContract(d.Name, txt); IsContract(d, a) {
			out = append(out, a)
		}
	}
	return out
}

// ensure dateRE stays used for callers that look for dates in clauses
var _ = longDate
