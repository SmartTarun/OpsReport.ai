package engagements

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// The terms any commercial agreement has (carrier, supply, services,
// software): who the parties are, how it renews and the notice to stop it,
// rates, late penalties with their grace and cap, liability caps, service
// levels and service credits. Leases add their own terms on top.

// abstractNow is the clock for "this deadline has passed" (tests set it).
var abstractNow = time.Now

var (
	clauseHeadRE = regexp.MustCompile(`(?:^|\s)(\d{1,2})\.\s+([A-Z][A-Za-z\- ]{1,40}?)\.\s`)
	partyRE      = regexp.MustCompile(`\b(Landlord|Tenant|Shipper|Carrier|Supplier|Customer|Client|Provider|Vendor|Buyer|Seller|Licensor|Licensee|Contractor):\s*([A-Z][^.()]*?(?:\b(?:Inc|LLC|Ltd|LLP|Corp|Co)\b\.?)?)\s*(?:\(|\.\s|$)`)
	numPat       = `(?:[a-z\-]+\s+)?(?:percent\s+)?\(?(\d+(?:\.\d+)?)\)?`
	noticeDaysRE = []*regexp.Regexp{
		regexp.MustCompile(`(?i)notice[^.]{0,60}?at\s+least\s+` + numPat + `\s+days\s+before\s+the\s+end`),
		regexp.MustCompile(`(?i)\bon\s+` + numPat + `\s+days'?\s+(?:prior\s+)?(?:written\s+)?notice`),
		regexp.MustCompile(`(?i)` + numPat + `\s+days'?\s+(?:prior\s+)?(?:written\s+)?notice`),
	}
	autoRenewRE = regexp.MustCompile(`(?i)(renews?\s+(?:automatically\s+)?for\s+[^.]{3,60}?)(?:\s+unless|\.|$)`)
	rateRE      = regexp.MustCompile(`(?i)(USD|\$)\s?([\d,]+(?:\.\d+)?)\s+per\s+(loaded\s+mile|mile|kilometre|km|hour|load|pallet|case|unit|month|user|seat|shipment|delivery)\b`)
	graceRE     = []*regexp.Regexp{regexp.MustCompile(`(?i)grace\s+period\s+of\s+` + numPat + `\s+(minutes?|hours?)`), regexp.MustCompile(`(?i)` + numPat + `\s+(minutes?|hours?)\s+grace`)}
	latePctRE   = regexp.MustCompile(`(?i)(\d+(?:\.\d+)?)%\s+of\s+the\s+([a-z ]+?value|[a-z ]+?invoice|[a-z ]+?charges?)\b`)
	lateFlatRE  = regexp.MustCompile(`(?i)(?:USD|\$)\s?([\d,]+(?:\.\d+)?)\s+(?:for\s+)?(?:each|per|every)\s+(?:full\s+)?(hour|day)`)
	capRE       = regexp.MustCompile(`(?i)(?:up\s+to\s+a\s+maximum\s+of|not\s+to\s+exceed|capped\s+at|limited\s+to|maximum\s+of|up\s+to)\s+((?:USD|\$)\s?[\d,]+(?:\.\d+)?|` + numPat + `%?\)?(?:\s+of\s+the\s+[a-z' ]+?(?:value|invoice))?)`)
	slaRE       = regexp.MustCompile(`(?i)at\s+least\s+` + numPat + `%?\)?\s+of\s+([a-z ]+?)\s+(?:arrive|are|is|be|must|shall)`)
	creditRE    = regexp.MustCompile(`(?i)(?:credits?|refunds?|pays?)\s+(\d+(?:\.\d+)?)%\s+of\s+([a-z' ]+?invoice|[a-z' ]+?fees?|[a-z' ]+?charges?)`)
)

type clauseText struct{ Heading, Text string }

// splitClauses cuts a contract into its numbered clauses ("3. Late
// Delivery. ..."); the text before the first one is the preamble.
func splitClauses(flat string) []clauseText {
	locs := clauseHeadRE.FindAllStringSubmatchIndex(flat, -1)
	out := []clauseText{}
	if len(locs) == 0 {
		return []clauseText{{Heading: "", Text: flat}}
	}
	out = append(out, clauseText{Text: strings.TrimSpace(flat[:locs[0][0]])})
	for i, l := range locs {
		end := len(flat)
		if i+1 < len(locs) {
			end = locs[i+1][0]
		}
		out = append(out, clauseText{Heading: flat[l[4]:l[5]], Text: strings.TrimSpace(flat[l[0]:end])})
	}
	return out
}

func numOf(m []string, from int) (float64, bool) {
	for _, s := range m[from:] {
		if f, err := strconv.ParseFloat(strings.ReplaceAll(s, ",", ""), 64); err == nil {
			return f, true
		}
	}
	return 0, false
}

func trimNum(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

// agreementTerms reads the general terms. have holds fields already found.
func agreementTerms(flat string, have func(string) bool) []Term {
	var out []Term
	add := func(field, label, value, clause string) {
		if value != "" && !have(field) {
			out = append(out, Term{Field: field, Label: label, Value: value, Clause: clip(clause, 600)})
			have = func(prev func(string) bool, f string) func(string) bool {
				return func(x string) bool { return x == f || prev(x) }
			}(have, field)
		}
	}
	cls := splitClauses(flat)
	// Parties: "Shipper: A. Carrier: B (fictional)".
	var parties []string
	pc := ""
	for _, m := range partyRE.FindAllStringSubmatch(flat, 6) {
		p := m[1] + ": " + strings.TrimRight(strings.TrimSpace(m[2]), ".")
		if !strings.Contains(strings.Join(parties, ";"), p) {
			parties = append(parties, p)
			if pc == "" {
				pc = m[0]
			}
		}
	}
	if len(parties) > 0 {
		add("parties", "Parties", strings.Join(parties, "; "), cls[0].Text)
	}
	for _, c := range cls {
		h, t := strings.ToLower(c.Heading), c.Text
		if m := autoRenewRE.FindStringSubmatch(t); m != nil {
			add("auto_renewal", "Renewal", strings.TrimSpace(m[1]), t)
		}
		for _, re := range noticeDaysRE {
			if m := re.FindStringSubmatch(t); m != nil {
				if n, ok := numOf(m, 1); ok {
					v := trimNum(n) + " days notice"
					if strings.Contains(strings.ToLower(m[0]), "before the end") {
						v = trimNum(n) + " days before the end of the term"
					}
					add("notice_days", "Notice", v, t)
				}
				break
			}
		}
		if m := rateRE.FindStringSubmatch(t); m != nil {
			add("rate", "Rate", "USD "+m[2]+" per "+strings.ToLower(m[3]), t)
		}
		late := strings.Contains(h, "late") || regexp.MustCompile(`(?i)\b(late|delay)\w*\b`).MatchString(t) && strings.Contains(strings.ToLower(t), "hour")
		liab := strings.Contains(h, "liab") || strings.Contains(h, "temperature") || strings.Contains(h, "cargo") || strings.Contains(strings.ToLower(t), "liable")
		if late && !liab {
			for _, re := range graceRE {
				if m := re.FindStringSubmatch(t); m != nil {
					if n, ok := numOf(m, 1); ok {
						add("grace", "Late grace period", trimNum(n)+" "+strings.ToLower(strings.TrimSuffix(m[len(m)-1], "s"))+"s", t)
					}
					break
				}
			}
			if m := latePctRE.FindStringSubmatch(t); m != nil && regexp.MustCompile(`(?i)each\s+(?:full\s+)?hour`).MatchString(t) {
				add("late_penalty", "Late penalty", m[1]+"% of the "+strings.TrimSpace(m[2])+" per full hour late", t)
			} else if m := lateFlatRE.FindStringSubmatch(t); m != nil {
				add("late_penalty", "Late penalty", "USD "+m[1]+" per full "+strings.ToLower(m[2])+" late", t)
			}
			if m := capRE.FindStringSubmatch(t); m != nil {
				add("penalty_cap", "Late penalty cap", capValue(m), t)
			}
		}
		if liab {
			if m := capRE.FindStringSubmatch(t); m != nil {
				add("liability_cap", "Liability cap", capValue(m), t)
			}
		}
		if m := slaRE.FindStringSubmatch(t); m != nil {
			if n, ok := numOf(m, 1); ok {
				add("service_level", "Service level", trimNum(n)+"% of "+strings.TrimSpace(m[len(m)-1]), t)
			}
		}
		if m := creditRE.FindStringSubmatch(t); m != nil {
			v := m[1] + "% of " + strings.TrimSpace(m[2])
			if regexp.MustCompile(`(?i)percentage\s+point`).MatchString(t) {
				v += " for each percentage point below the service level"
			}
			if c := capRE.FindStringSubmatch(t); c != nil {
				v += ", up to " + capValue(c)
			}
			add("service_credit", "Service credit", v, t)
		}
	}
	return out
}

func capValue(m []string) string {
	v := strings.TrimSpace(m[1])
	if strings.HasPrefix(v, "$") {
		v = "USD " + strings.TrimSpace(v[1:])
	}
	if strings.HasPrefix(strings.ToUpper(v), "USD") {
		return v
	}
	if n, ok := numOf(m, 2); ok {
		rest := ""
		if i := strings.Index(strings.ToLower(v), " of the "); i >= 0 {
			rest = v[i:]
		}
		return trimNum(n) + "%" + rest
	}
	return v
}

// noticeDeadline is the last day to give notice: the end of the term less
// the notice period.
func noticeDeadline(a Abstract) (time.Time, Term, bool) {
	exp, ok := a.Get("expiry")
	if !ok {
		return time.Time{}, Term{}, false
	}
	d, err := time.Parse("January 2, 2006", exp.Value)
	if err != nil {
		return time.Time{}, Term{}, false
	}
	if n, ok := a.Get("notice"); ok {
		return minusMonths(d, firstNumber(strings.Fields(n.Value)[0])), n, true
	}
	if n, ok := a.Get("notice_days"); ok {
		days := firstNumber(strings.Fields(n.Value)[0])
		return d.AddDate(0, 0, -days), n, true
	}
	return time.Time{}, Term{}, false
}

func (a *Abstract) finish(lease bool) {
	if dl, n, ok := noticeDeadline(*a); ok {
		label := "Notice deadline"
		if lease {
			label = "Renewal notice deadline"
		}
		exp, _ := a.Get("expiry")
		a.Terms = append(a.Terms, Term{Field: "notice_deadline", Label: label, Value: dl.Format("January 2, 2006"),
			Clause: fmt.Sprintf("%s The term ends %s; %s.", n.Clause, exp.Value, n.Value)})
		if days := int(dl.Sub(abstractNow()).Hours() / 24); dl.Before(abstractNow()) {
			a.Flags = append(a.Flags, "The notice deadline ("+dl.Format("January 2, 2006")+") has passed: check what happens now (holdover, renewal or a new contract).")
		} else if days <= 90 {
			a.Flags = append(a.Flags, fmt.Sprintf("Notice is due in %d days (by %s): decide now whether to renew, end or renegotiate.", days, dl.Format("January 2, 2006")))
		}
	}
	if _, ok := a.Get("late_penalty"); ok {
		if _, ok := a.Get("penalty_cap"); !ok {
			a.Flags = append(a.Flags, "A late penalty with no cap found: check whether the agreement limits it.")
		}
	}
	if !lease {
		a.Missing = []string{}
		for _, f := range [][2]string{{"parties", "Parties"}, {"expiry", "End of term"}, {"notice_deadline", "Notice to end or renew"}} {
			if _, ok := a.Get(f[0]); !ok {
				a.Missing = append(a.Missing, f[1])
			}
		}
	}
}
