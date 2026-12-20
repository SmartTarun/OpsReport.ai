package assistant

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/engagements"
)

// contractMath works out the figure a contract question needs, from the
// terms the contract states and the numbers in the question, and shows the
// working. Language models quote clauses well and do arithmetic badly, so
// the sums are done here: notice dates, service credits, late penalties
// and liability.

var (
	mPct     = regexp.MustCompile(`(\d+(?:\.\d+)?)\s?%`)
	mMoney   = regexp.MustCompile(`(?i)(?:USD|\$)\s?([\d,]+(?:\.\d+)?)\s*(k|m|thousand|million)?`)
	mLate    = regexp.MustCompile(`(?i)(\d+(?:\.\d+)?)\s*(hours?|hrs?|h|minutes?|mins?)\s+late`)
	mNum     = regexp.MustCompile(`(\d+(?:\.\d+)?)`)
	mAskCalc = regexp.MustCompile(`(?i)\b(how much|what (?:service )?credit|owe|penalt|liab|charge|cost us|claim)`)
)

func money(s string) float64 {
	m := mMoney.FindStringSubmatch(s)
	if m == nil {
		return 0
	}
	f, _ := strconv.ParseFloat(strings.ReplaceAll(m[1], ",", ""), 64)
	switch strings.ToLower(m[2]) {
	case "k", "thousand":
		f *= 1000
	case "m", "million":
		f *= 1e6
	}
	return f
}

func usd(f float64) string {
	s := strconv.FormatFloat(math.Round(f*100)/100, 'f', 2, 64)
	whole, frac, _ := strings.Cut(s, ".")
	var b strings.Builder
	for i, c := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	return "USD " + b.String() + "." + frac
}

func pctOf(s string) (float64, bool) {
	m := mPct.FindStringSubmatch(s)
	if m == nil {
		return 0, false
	}
	f, err := strconv.ParseFloat(m[1], 64)
	return f, err == nil
}

func num(s string) float64 {
	f, _ := strconv.ParseFloat(strings.ReplaceAll(mNum.FindString(strings.ReplaceAll(s, ",", "")), ",", ""), 64)
	return f
}

var soonestRE = regexp.MustCompile(`(?i)\b(soonest|earliest|next|upcoming|first|due soon|coming up)\b.*\b(deadline|decision|notice|renew\w*|expir\w*|end)\b|\b(deadline|decision|notice|renew\w*)\w*\b.*\b(soonest|earliest|next|upcoming|first)\b`)

func contractMath(q string, abs []engagements.Abstract) string {
	if soonestRE.MatchString(q) {
		return deadlines(abs)
	}
	pick := aboutContracts(abs, q)
	if len(pick) != 1 {
		// one contract has the term the question is about: use it
		pick = nil
		for _, w := range termWords {
			if !w.re.MatchString(q) {
				continue
			}
			for _, a := range abs {
				if _, ok := a.Get(w.field); ok {
					pick = append(pick, a)
				}
			}
			break
		}
		if len(pick) != 1 {
			return ""
		}
	}
	a := pick[0]
	name := contractName(a)
	ql := strings.ToLower(q)

	// Notice dates.
	if fieldRE("notice_deadline").MatchString(q) || strings.Contains(ql, "notice") && (strings.Contains(ql, "date") || strings.Contains(ql, "when")) {
		if d, ok := a.Get("notice_deadline"); ok {
			exp, _ := a.Get("expiry")
			n, ok := a.Get("notice_days")
			if !ok {
				n, _ = a.Get("notice")
			}
			return fmt.Sprintf("Worked out from the %s contract: the term ends %s and notice is %s, so the last day to give notice is %s.", name, exp.Value, n.Value, d.Value)
		}
	}
	if !mAskCalc.MatchString(q) {
		return ""
	}
	// Service credits: "on-time was 95% with a USD 250,000 invoice".
	if sl, ok := a.Get("service_level"); ok {
		if cr, ok := a.Get("service_credit"); ok && (strings.Contains(ql, "credit") || strings.Contains(ql, "sla") || strings.Contains(ql, "on-time") || strings.Contains(ql, "on time")) {
			target, _ := pctOf(sl.Value)
			got, okg := pctOf(q)
			inv := money(q)
			per, _ := pctOf(cr.Value)
			if okg && inv > 0 && strings.Contains(cr.Value, "percentage point") {
				capPct := math.Inf(1)
				if i := strings.Index(cr.Value, "up to "); i >= 0 {
					if c, ok := pctOf(cr.Value[i:]); ok {
						capPct = c
					}
				}
				below := math.Max(0, target-got)
				pct := below * per
				capped := ""
				if pct > capPct {
					capped = fmt.Sprintf(", capped at %s%%", trim(capPct))
					pct = capPct
				} else if !math.IsInf(capPct, 1) {
					capped = fmt.Sprintf(" (under the %s%% cap)", trim(capPct))
				}
				return fmt.Sprintf("Worked out from the %s contract: %s%% target minus %s%% achieved is %s points; %s points x %s%% = %s%%%s; %s%% of %s is %s.",
					name, trim(target), trim(got), trim(below), trim(below), trim(per), trim(below*per), capped, trim(pct), usd(inv), usd(pct/100*inv))
			}
		}
	}
	// Late penalties: "a load worth USD 30,000 delivered 3.5 hours late".
	if lp, ok := a.Get("late_penalty"); ok {
		if m := mLate.FindStringSubmatch(q); m != nil {
			late, _ := strconv.ParseFloat(m[1], 64)
			if strings.HasPrefix(strings.ToLower(m[2]), "h") {
				late *= 60
			}
			grace := 0.0
			if g, ok := a.Get("grace"); ok {
				grace = num(g.Value)
				if strings.Contains(g.Value, "hour") {
					grace *= 60
				}
			}
			hours := math.Floor(math.Max(0, late-grace) / 60)
			val := money(q)
			var pen float64
			var how string
			if p, ok := pctOf(lp.Value); ok {
				if val == 0 {
					return ""
				}
				pen = hours * p / 100 * val
				how = fmt.Sprintf("%s full hours x %s%% of %s = %s", trim(hours), trim(p), usd(val), usd(pen))
			} else {
				rate := money(lp.Value)
				pen = hours * rate
				how = fmt.Sprintf("%s full hours x %s = %s", trim(hours), usd(rate), usd(pen))
			}
			if c, ok := a.Get("penalty_cap"); ok {
				lim := money(c.Value)
				if p, ok := pctOf(c.Value); ok && lim == 0 {
					lim = p / 100 * val
				}
				if lim > 0 && pen > lim {
					how += fmt.Sprintf(", capped at %s (%s)", usd(lim), c.Value)
					pen = lim
				}
			}
			return fmt.Sprintf("Worked out from the %s contract: %s minutes late less a %s minute grace period leaves %s full hours; %s. Penalty: %s.",
				name, trim(late), trim(grace), trim(hours), how, usd(pen))
		}
	}
	// Liability for a spoiled load: the load value up to the cap.
	if lc, ok := a.Get("liability_cap"); ok && (strings.Contains(ql, "spoil") || strings.Contains(ql, "excursion") || strings.Contains(ql, "liab") || strings.Contains(ql, "claim")) {
		if val := money(q); val > 0 {
			lim := money(lc.Value)
			if lim > 0 && val > lim {
				return fmt.Sprintf("Worked out from the %s contract: the load is worth %s and liability is capped at %s, so the most you can claim is %s.", name, usd(val), usd(lim), usd(lim))
			}
			return fmt.Sprintf("Worked out from the %s contract: the load is worth %s, under the %s cap, so the claim is %s.", name, usd(val), usd(lim), usd(val))
		}
	}
	return ""
}

func trim(f float64) string { return strconv.FormatFloat(math.Round(f*100)/100, 'f', -1, 64) }

func fieldRE(field string) *regexp.Regexp {
	for _, w := range termWords {
		if w.field == field {
			return w.re
		}
	}
	return regexp.MustCompile(`$^`)
}

var lastFigRE = regexp.MustCompile(`(?:USD [\d,]+\.\d{2}|(?:January|February|March|April|May|June|July|August|September|October|November|December) \d{1,2}, \d{4})`)

// lastFigure is the result of a worked sum: its last amount or date.
func lastFigure(w string) string {
	m := lastFigRE.FindAllString(w, -1)
	if len(m) == 0 {
		return w
	}
	return m[len(m)-1]
}

var (
	usdPctRE    = regexp.MustCompile(`\b(?:USD|\$)\s?(\d+(?:\.\d+)?\s?%)`)
	sentenceRE  = regexp.MustCompile(`[^.!?\n]*[.!?]?`)
	notStatedRE = regexp.MustCompile(`(?i)\b(do(?:es)? not state|not provided|cannot (?:calculate|determine)|i apologi[sz]e|no information)`)
	apologyRE   = regexp.MustCompile(`(?i)^\s*(i apologi[sz]e[^.]*\.|sorry[^.]*\.)\s*`)
)

// tidyAnswer fixes what small models get wrong around contract figures: a
// percentage written as money ("USD 10%"), and, when the sum was worked out
// for them, sentences saying the documents do not give it.
func tidyAnswer(text string, worked bool) string {
	text = apologyRE.ReplaceAllString(usdPctRE.ReplaceAllString(text, "$1"), "")
	if !worked || !notStatedRE.MatchString(text) {
		return text
	}
	var keep []string
	for _, line := range strings.Split(text, "\n") {
		var b strings.Builder
		for _, s := range sentenceRE.FindAllString(line, -1) {
			if !notStatedRE.MatchString(s) {
				b.WriteString(s)
			}
		}
		if t := strings.TrimSpace(b.String()); t != "" || line == "" {
			keep = append(keep, t)
		}
	}
	return strings.TrimSpace(strings.Join(keep, "\n"))
}

// deadlines lists every contract's notice deadline, soonest first.
func deadlines(abs []engagements.Abstract) string {
	type dl struct {
		t    time.Time
		line string
	}
	var ds []dl
	for _, a := range abs {
		d, ok := a.Get("notice_deadline")
		if !ok {
			continue
		}
		t, err := time.Parse("January 2, 2006", d.Value)
		if err != nil {
			continue
		}
		exp, _ := a.Get("expiry")
		ds = append(ds, dl{t, fmt.Sprintf("%s: notice by %s (term ends %s)", contractName(a), d.Value, exp.Value)})
	}
	if len(ds) == 0 {
		return ""
	}
	sort.Slice(ds, func(i, j int) bool { return ds[i].t.Before(ds[j].t) })
	lines := make([]string, len(ds))
	for i, d := range ds {
		lines[i] = fmt.Sprintf("%d. %s", i+1, d.line)
	}
	return "Notice deadlines from the contracts, soonest first:\n" + strings.Join(lines, "\n")
}

// workedClauses quotes the clause behind each term the question is about.
func workedClauses(q string, terms []engagements.Hit) string {
	var b strings.Builder
	for _, w := range termWords {
		if !w.re.MatchString(q) {
			continue
		}
		l := strings.ToLower(fieldLabel(w.field))
		for _, t := range terms {
			if l != "" && strings.HasSuffix(strings.ToLower(t.Title), ", "+l) {
				_, clause, ok := strings.Cut(t.Text, `(clause: "`)
				if !ok {
					clause = t.Text
				}
				fmt.Fprintf(&b, "\n\nFrom %s [%s]: \"%s\"", strings.SplitN(t.Title, ",", 2)[0], t.Label, strings.TrimSuffix(clause, `")`))
				return b.String()
			}
		}
	}
	return ""
}

// termAnswer answers a question that asks for several terms of one contract
// ("its late penalty, the cap and the liability cap") straight from the
// terms: small models drop or contradict one of them.
func termAnswer(q string, abs []engagements.Abstract) string {
	pick := aboutContracts(abs, q)
	if len(pick) != 1 {
		return ""
	}
	a := pick[0]
	var fields []string
	add := func(f string) {
		if _, ok := a.Get(f); ok && !slices.Contains(fields, f) {
			fields = append(fields, f)
		}
	}
	asked := 0
	for _, w := range termWords {
		if w.re.MatchString(q) {
			asked++
			add(w.field)
			if w.field == "late_penalty" {
				add("grace")
				add("penalty_cap")
			}
		}
	}
	if asked < 2 || len(fields) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "From the %s contract:", contractName(a))
	for _, f := range fields {
		t, _ := a.Get(f)
		fmt.Fprintf(&b, "\n- %s: %s", t.Label, t.Value)
	}
	return b.String()
}
