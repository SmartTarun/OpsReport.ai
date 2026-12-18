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
)

// SuggestRequirements reads the engagement's documents and proposes
// requirements not already in the scope. With a model it asks the model and
// keeps only well-formed items; otherwise, or if the model gives nothing
// usable, it reads the documents' scope lists and "Must have:" lines.
func (a *Assistant) SuggestRequirements(ctx context.Context, eid string) ([]Suggestion, string, error) {
	if _, ok := a.Eng.Get(eid); !ok {
		return nil, "", engagements.ErrNotFound
	}
	c := a.corpus(eid)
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
			if len(out) == 12 {
				break
			}
		}
		return out
	}
	if len(c.docs) == 0 {
		return []Suggestion{}, "rules", nil
	}
	if a.Status(ctx).Mode == "model" {
		if s := keep(a.modelSuggestions(ctx, c)); len(s) > 0 {
			return s, modelName(ctx, a.LLM), nil
		}
	}
	return keep(ruleSuggestions(c)), "rules", nil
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
	names := make([]string, 0, len(c.docs))
	for n := range c.docs {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// ruleSuggestions reads "Must have: a; b" lines and the bullet lists under
// scope and acceptance headings.
func ruleSuggestions(c corpus) []Suggestion {
	var out []Suggestion
	for _, n := range c.docNames() {
		inScope := false
		for _, line := range strings.Split(strings.ReplaceAll(c.docs[n], "\r\n", "\n"), "\n") {
			t := strings.TrimSpace(line)
			if reAnyHead.MatchString(t) {
				inScope = reScopeHead.MatchString(t)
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
	return out
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
