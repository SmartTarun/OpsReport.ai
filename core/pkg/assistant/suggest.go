package assistant

import (
	"context"
	"encoding/json"
	"regexp"
	"sort"
	"strings"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/engagements"
)

// Suggestion is a requirement the documents imply, for a person to accept
// into the scope. Nothing is added until they do.
type Suggestion struct {
	Title      string   `json:"title"`
	Priority   string   `json:"priority"` // must | should | could
	Acceptance []string `json:"acceptance"`
	Source     string   `json:"source"` // document name
}

var (
	reMustHave   = regexp.MustCompile(`(?i)^\s*(must|should|could)(?:[- ]have)?s?\s*[:\-]\s*(.+)$`)
	reScopeHead  = regexp.MustCompile(`(?i)^#+\s*(scope|requirements?|deliverables?|acceptance|in scope|goals?)\b`)
	reAnyHead    = regexp.MustCompile(`^#+\s`)
	reBulletLine = regexp.MustCompile(`^\s*(?:[-*+]|\d+[.)])\s+(.+)$`)
	reJSONArray  = regexp.MustCompile(`(?s)\[.*\]`)
	// "BR-1 Lease abstraction: every lease ...", "NFR-2: Availability 99.5%"
	reReqID     = regexp.MustCompile(`^\s*(?:[-*+]\s+)?\**((?:BR|FR|NFR|UR|SR|REQ|R)[- ]?\d+(?:\.\d+)?)\**[:.)\s-]+(.{6,})$`)
	reAcceptHd  = regexp.MustCompile(`(?i)^#+\s*(acceptance|success criteria|definition of done)\b`)
	reMeasure   = regexp.MustCompile(`(?i)\d|\bmust\b|\bshall\b|\bnever\b|\bevery\b|\bno\s+(?:\w+\s+){1,3}may\b|\bto the cent\b|\bbefore\b|\bwithin\b`)
	reSentences = regexp.MustCompile(`[^.;]+(?:\.\d+[^.;]*)*[.;]?`)
)

// SuggestRequirements reads the engagement's documents and proposes
// requirements not already in the scope. With a model it asks the model and
// keeps only well-formed items; otherwise, or if the model gives nothing
// usable, it reads the documents' scope lists and "Must have:" lines.
func (a *Assistant) SuggestRequirements(ctx context.Context, eid string) ([]Suggestion, string, error) {
	if _, ok := a.Eng.Get(eid); !ok {
		return nil, "", engagements.ErrNotFound
	}
	c := a.suggestCorpus(eid)
	have := map[string]bool{}
	for _, r := range c.reqs {
		have[normTitle(r.Title)] = true
	}
	keep := func(in []Suggestion) []Suggestion {
		out := []Suggestion{}
		seen := map[string]bool{}
		for _, s := range in {
			s.Title = strings.TrimRight(strings.TrimSpace(s.Title), ".")
			k := normTitle(s.Title)
			if s.Title == "" || len(s.Title) > 200 || have[k] || seen[k] {
				continue
			}
			if s.Priority != "must" && s.Priority != "should" && s.Priority != "could" {
				s.Priority = "should"
			}
			if s.Acceptance == nil {
				s.Acceptance = []string{}
			}
			seen[k] = true
			out = append(out, s)
			if len(out) == 20 {
				break
			}
		}
		return out
	}
	if len(c.docs) == 0 {
		return []Suggestion{}, "rules", nil
	}
	rules := ruleSuggestions(c)
	if a.Status(ctx).Mode == "model" {
		if s := keep(mergeSuggestions(a.modelSuggestions(ctx, c), rules)); len(s) > 0 {
			return s, modelName(ctx, a.LLM), nil
		}
	}
	return keep(rules), "rules", nil
}

func normTitle(s string) string { return strings.Join(tokensLower(s), " ") }

func tokensLower(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9')
	})
}

func (a *Assistant) modelSuggestions(ctx context.Context, c corpus) []Suggestion {
	var docs strings.Builder
	for _, n := range c.docNames() {
		docs.WriteString("DOCUMENT " + n + ":\n" + clip(c.docs[n], 6000) + "\n\n")
	}
	prompt := `List the business requirements these customer documents ask for, as a JSON array and nothing else.
Each item: {"title": short requirement in the customer's words, "priority": "must" | "should" | "could", "acceptance": [how the customer will check it, copied from the documents when they say], "source": document name}.
Read every document, not only the first. When a document numbers its requirements (BR-1, NFR-2), give one item per number and start its title with the number.
Give each item at least one acceptance criterion taken from the documents: a figure, a date, or a check the customer named.
Use only what the documents say. Do not invent figures.

` + docs.String()
	out, err := a.LLM.Chat(ctx, []ChatMessage{{Role: "system", Content: "You extract requirements from documents and reply with JSON only."}, {Role: "user", Content: prompt}})
	if err != nil {
		return nil
	}
	m := reJSONArray.FindString(out)
	var s []Suggestion
	if json.Unmarshal([]byte(m), &s) != nil {
		return nil
	}
	known := ""
	for _, t := range c.docs {
		known += t + "\n"
	}
	// Drop items whose figures are not in the documents.
	clean := s[:0]
	for _, x := range s {
		if len(ungrounded(x.Title+" "+strings.Join(x.Acceptance, " "), known)) == 0 {
			clean = append(clean, x)
		}
	}
	return clean
}

func (c corpus) docNames() []string {
	if c.order != nil {
		return c.order
	}
	names := make([]string, 0, len(c.docs))
	for n := range c.docs {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// suggestCorpus is the corpus without contracts (a lease states terms, not
// what the customer asks the team to build), requirements documents first.
func (a *Assistant) suggestCorpus(eid string) corpus {
	c := corpus{reqs: a.Eng.Requirements(eid), docs: map[string]string{}, order: []string{}}
	rank := map[string]int{"requirements": 0, "sow": 1, "meeting-notes": 2, "architecture": 3, "other": 4, "runbook": 5}
	docs := a.Eng.Documents(eid)
	sort.SliceStable(docs, func(i, j int) bool { return rank[docs[i].Category] < rank[docs[j].Category] })
	for _, d := range docs {
		_, txt, err := a.Eng.DocumentText(eid, d.ID)
		if err != nil || engagements.IsContract(d, engagements.AbstractContract(d.Name, txt)) {
			continue
		}
		c.docs[d.Name] = txt
		c.order = append(c.order, d.Name)
	}
	return c
}

// mergeSuggestions keeps the model's items and adds the numbered
// requirements it skipped; items without acceptance criteria take them from
// the matching rule item.
func mergeSuggestions(model, rules []Suggestion) []Suggestion {
	out := append([]Suggestion(nil), model...)
	for i := range out {
		if len(out[i].Acceptance) == 0 {
			if r, ok := bestMatch(out[i].Title, rules); ok {
				out[i].Acceptance = r.Acceptance
			}
		}
	}
	for _, r := range rules {
		id := reqID(r.Title)
		covered := false
		for _, m := range out {
			if (id != "" && reqID(m.Title) == id) || overlap(m.Title, r.Title) >= 3 {
				covered = true
				break
			}
		}
		if !covered && id != "" {
			out = append(out, r)
		}
	}
	return out
}

func reqID(title string) string {
	if m := reReqID.FindStringSubmatch(title); m != nil {
		return strings.ToUpper(strings.ReplaceAll(m[1], " ", "-"))
	}
	return ""
}

var stopWords = map[string]bool{"the": true, "and": true, "for": true, "with": true, "are": true, "every": true, "each": true, "that": true, "this": true, "from": true, "into": true, "its": true, "all": true, "any": true, "one": true}

func overlap(a, b string) int {
	in := map[string]bool{}
	for _, w := range tokensLower(a) {
		if len(w) > 2 && !stopWords[w] {
			in[w] = true
		}
	}
	n := 0
	for w := range map[string]bool(func() map[string]bool {
		m := map[string]bool{}
		for _, w := range tokensLower(b) {
			m[w] = true
		}
		return m
	}()) {
		if in[w] {
			n++
		}
	}
	return n
}

func bestMatch(title string, in []Suggestion) (Suggestion, bool) {
	best, score := Suggestion{}, 1
	for _, s := range in {
		if o := overlap(title, s.Title+" "+strings.Join(s.Acceptance, " ")); o > score {
			best, score = s, o
		}
	}
	return best, score > 1
}

// measurable returns the sentences of text that say how the customer will
// check it: figures, "must", "never", "to the cent".
func measurable(text string) []string {
	out := []string{}
	for _, s := range reSentences.FindAllString(text, -1) {
		s = strings.TrimRight(strings.TrimSpace(s), ".;")
		if len(s) > 8 && reMeasure.MatchString(s) {
			out = append(out, upperFirst(s))
		}
	}
	return out
}

// ruleSuggestions reads "Must have: a; b" lines and the bullet lists under
// scope and acceptance headings.
func ruleSuggestions(c corpus) []Suggestion {
	var out []Suggestion
	var accept []string // bullets under an acceptance heading, matched to items afterwards
	for _, n := range c.docNames() {
		inScope, inAccept := false, false
		for _, line := range strings.Split(strings.ReplaceAll(c.docs[n], "\r\n", "\n"), "\n") {
			t := strings.TrimSpace(line)
			if reAnyHead.MatchString(t) {
				inScope, inAccept = reScopeHead.MatchString(t), reAcceptHd.MatchString(t)
				continue
			}
			if m := reReqID.FindStringSubmatch(t); m != nil {
				id, body := strings.ToUpper(strings.ReplaceAll(m[1], " ", "-")), strings.TrimSpace(m[2])
				name, rest := body, ""
				if i := strings.Index(body, ":"); i > 0 && i <= 60 {
					name, rest = strings.TrimSpace(body[:i]), strings.TrimSpace(body[i+1:])
				} else if ss := reSentences.FindAllString(body, 2); len(ss) > 1 {
					name, rest = strings.TrimSpace(ss[0]), strings.TrimSpace(body[len(ss[0]):])
				}
				name = strings.TrimRight(name, ".")
				if len(name) > 120 {
					name = name[:120]
				}
				acc := measurable(rest)
				if len(acc) == 0 && rest != "" {
					acc = []string{upperFirst(strings.TrimRight(rest, "."))}
				}
				if len(acc) == 0 {
					acc = measurable(name)
				}
				out = append(out, Suggestion{Title: id + " " + upperFirst(name), Priority: "must", Acceptance: acc, Source: n})
				continue
			}
			if m := reBulletLine.FindStringSubmatch(line); m != nil && inAccept {
				accept = append(accept, upperFirst(strings.TrimRight(strings.TrimSpace(m[1]), ".")))
				continue
			}
			if m := reMustHave.FindStringSubmatch(t); m != nil {
				for _, part := range strings.Split(m[2], ";") {
					out = append(out, Suggestion{Title: upperFirst(strings.TrimSpace(part)), Priority: strings.ToLower(m[1]), Source: n})
				}
				continue
			}
			if m := reBulletLine.FindStringSubmatch(line); m != nil && inScope {
				out = append(out, Suggestion{Title: upperFirst(strings.TrimSpace(m[1])), Priority: "must", Source: n})
			}
		}
	}
	// Acceptance bullets join the item they check; one that matches nothing
	// is a requirement of its own.
	for _, a := range accept {
		best, score := -1, 1
		for i, s := range out {
			if o := overlap(a, s.Title); o > score {
				best, score = i, o
			}
		}
		if best < 0 {
			out = append(out, Suggestion{Title: a, Priority: "must", Acceptance: []string{a}})
			continue
		}
		out[best].Acceptance = append(out[best].Acceptance, a)
	}
	return out
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
