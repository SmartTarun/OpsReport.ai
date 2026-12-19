package assistant

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/engagements"
)

// contractTerms puts the abstracted terms of the contracts a question is
// about into the context. A question that names no contract gets every
// contract's terms when there are few, so "which leases expire first" works.
func contractTerms(abs []engagements.Abstract, q string) []engagements.Hit {
	pick := aboutContracts(abs, q)
	if len(pick) == 0 && len(abs) <= 6 {
		pick = abs
	}
	out := []engagements.Hit{}
	for _, a := range pick {
		for _, t := range a.Terms {
			if t.Field == "amendment" && len(t.Value) > 300 {
				t.Value = t.Value[:300] + "…"
			}
			out = append(out, engagements.Hit{Chunk: engagements.Chunk{Kind: "contract", Ref: a.Document, Title: a.Document + ", " + t.Label,
				Text: t.Value + ` (clause: "` + clip(t.Clause, 240) + `")`}})
		}
		for _, f := range a.Flags {
			out = append(out, engagements.Hit{Chunk: engagements.Chunk{Kind: "contract", Ref: a.Document, Title: a.Document + ", check", Text: f}})
		}
	}
	if len(out) > 60 {
		out = out[:60]
	}
	for i := range out {
		out[i].Label = fmt.Sprintf("C%d", i+1)
	}
	return out
}

// aboutContracts returns the contracts a question names: by tenant,
// landlord-side space (suite or unit) or document name.
func aboutContracts(abs []engagements.Abstract, q string) []engagements.Abstract {
	ql := " " + normTitle(q) + " "
	var out []engagements.Abstract
	// a party named in every contract (the customer itself) picks none
	common := map[string]int{}
	for _, a := range abs {
		for _, k := range partyKeys(a) {
			common[k]++
		}
	}
	for _, a := range abs {
		keys := []string{}
		for _, k := range partyKeys(a) {
			if len(abs) == 1 || common[k] < len(abs) {
				keys = append(keys, k)
			}
		}
		if t, ok := a.Get("tenant"); ok {
			if f := tokensLower(t.Value); len(f) > 0 {
				keys = append(keys, f[0]) // "Northwind" from "Northwind Analytics, Inc."
			}
		}
		if p, ok := a.Get("premises"); ok {
			keys = append(keys, normTitle(p.Value))
		}
		for _, w := range tokensLower(strings.TrimSuffix(a.Document, ".pdf")) {
			if len(w) > 3 && !map[string]bool{"lease": true, "docx": true, "agreement": true, "contract": true, "carrier": true, "customer": true, "supply": true}[w] {
				keys = append(keys, w)
			}
		}
		for _, k := range keys {
			if k != "" && strings.Contains(ql, " "+k+" ") {
				out = append(out, a)
				break
			}
		}
	}
	return out
}

// partyKeys are the first words of each named party ("polar" from
// "Carrier: Polar Freight Inc").
func partyKeys(a engagements.Abstract) []string {
	t, ok := a.Get("parties")
	if !ok {
		return nil
	}
	var out []string
	for _, p := range strings.Split(t.Value, ";") {
		_, name, _ := strings.Cut(p, ":")
		if f := tokensLower(name); len(f) > 0 && len(f[0]) > 2 {
			out = append(out, f[0])
		}
	}
	return out
}

// termWords maps the words people use to the abstract's fields.
var termWords = []struct {
	field string
	re    *regexp.Regexp
}{
	{"cam_cap", regexp.MustCompile(`(?i)\b(cam|operating|service charge)\b.*\bcap\b|\bcap\b.*\bcam\b`)},
	{"cam_share", regexp.MustCompile(`(?i)\b(share|pro-?rata|proportion)\b`)},
	{"notice_deadline", regexp.MustCompile(`(?i)\b(deadline|by when|last day|what date|by what date|when must)\b.*\b(notice|renew)|\b(notice|renew)\w*\b.*\b(deadline|by when|last day|what date)\b`)},
	{"service_credit", regexp.MustCompile(`(?i)\bservice credit|\bcredit\w*\b.*\b(owe|due|sla|service level)\b`)},
	{"liability_cap", regexp.MustCompile(`(?i)\bliab\w*\b.*\bcap\b|\b(excursion|spoil\w*|damage|cargo)\b.*\b(cap|limit|liab)\w*`)},
	{"late_penalty", regexp.MustCompile(`(?i)\blate\b.*\b(penalt|charge|credit)\w*|\bpenalt\w*\b.*\blate\b`)},
	{"service_level", regexp.MustCompile(`(?i)\bservice level\b|\bsla\b|\bon-?time target\b`)},
	{"notice", regexp.MustCompile(`(?i)\bnotice period\b|\bhow (much|many months'?) notice\b`)},
	{"holdover", regexp.MustCompile(`(?i)\bhold ?over\b`)},
	{"escalation", regexp.MustCompile(`(?i)\b(escalat|increase|bump|step)\w*\b.*\brent\b|\brent\b.*\b(escalat|increase)\w*`)},
	{"expiry", regexp.MustCompile(`(?i)\b(expir|end date|term end|lease end)\w*`)},
	{"base_rent", regexp.MustCompile(`(?i)\bbase rent\b|\brent per (sq|square)`)},
}

var keyFigureRE = regexp.MustCompile(`\d[\d,]*(?:\.\d+)?%?|\bnone\b|(?:January|February|March|April|May|June|July|August|September|October|November|December) \d{1,2}, \d{4}`)

// termCheck compares a model's answer with the abstracted term the question
// asks about. When the answer does not carry the contract's figure, it adds
// the figure with its clause, so a wrong number never stands alone.
func termCheck(q, answer string, abs []engagements.Abstract) string {
	pick := aboutContracts(abs, q)
	if len(pick) != 1 {
		return ""
	}
	a := pick[0]
	var notes []string
	for _, w := range termWords {
		if !w.re.MatchString(q) {
			continue
		}
		t, ok := a.Get(w.field)
		if !ok {
			continue
		}
		key := keyFigureRE.FindString(t.Value)
		if key == "" || strings.Contains(strings.ToLower(answer), strings.ToLower(key)) {
			break
		}
		notes = append(notes, fmt.Sprintf("%s for %s: %s. The clause reads: \"%s\"", t.Label, contractName(a), t.Value, clip(t.Clause, 300)))
		break // the first matching term is the one asked about
	}
	if len(notes) == 0 {
		return ""
	}
	return "\n\nChecked against the contract: " + strings.Join(notes, " ")
}

func contractName(a engagements.Abstract) string {
	if t, ok := a.Get("tenant"); ok {
		return t.Value
	}
	if t, ok := a.Get("parties"); ok { // the counterparty, named second
		ps := strings.Split(t.Value, ";")
		_, name, _ := strings.Cut(ps[len(ps)-1], ":")
		return strings.TrimSpace(name)
	}
	return a.Document
}

// askedTerm returns the contract term a question asks for, when the
// context holds exactly one contract's terms for it.
func askedTerm(q string, terms []engagements.Hit) *engagements.Hit {
	for _, w := range termWords {
		if !w.re.MatchString(q) {
			continue
		}
		var found *engagements.Hit
		for i, t := range terms {
			if l := strings.ToLower(fieldLabel(w.field)); l != "" && (strings.HasSuffix(strings.ToLower(t.Title), ", "+l) || strings.HasSuffix(strings.ToLower(t.Title), " "+l)) {
				if found != nil {
					return nil
				}
				found = &terms[i]
			}
		}
		return found
	}
	return nil
}

func fieldLabel(field string) string {
	return map[string]string{"cam_cap": "CAM cap", "cam_share": "CAM share", "notice_deadline": "Notice deadline", "notice": "Renewal notice",
		"service_credit": "Service credit", "liability_cap": "Liability cap", "late_penalty": "Late penalty", "service_level": "Service level",
		"holdover": "Holdover rent", "escalation": "Escalation", "expiry": "Expiry", "base_rent": "Base rent"}[field]
}
