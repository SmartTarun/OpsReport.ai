package engagements

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/deck"
)

// Client decks: what the FDE presents to the customer at three moments of
// an engagement. Facts (names, dates, statuses, signatures, versions) come
// from the record, so a deck cannot disagree with what was signed; speaker
// notes are drafted for each slide and the FDE edits them before the deck
// is made. Internal ids, server paths and engineering terms are left out.

// DeckKinds are the decks the server can build.
var DeckKinds = map[string]string{
	"scope-review":     "Scope review",
	"golive-readiness": "Go-live readiness",
	"handover":         "Hand-over",
}

// DeliveryFact is where one repository stands in one environment, for the
// decks that show what runs where. The server fills it from the release
// path; the engagements package does not know about deployments.
type DeliveryFact struct {
	Repo        string    `json:"repo"`
	Environment string    `json:"environment"`
	Version     string    `json:"version"` // short commit
	Status      string    `json:"status"`  // live | waiting for approval | failed | ...
	At          time.Time `json:"at"`
}

// DeckInput is what the caller adds to the engagement record.
type DeckInput struct {
	Notes    []string       // speaker notes by slide; empty entries keep the draft
	Delivery []DeliveryFact // what runs where
	Evidence *Evidence      // hand-over: the checked evidence pack
	Author   string         // display name for the cover; empty: the login
	// Names maps logins to people's names, so slides say "Jordan Hale",
	// not "harbour-sponsor".
	Names map[string]string
	// Results are the business figures and checks to show the customer:
	// what the delivered system produces, the security score, the cost.
	Results []DeckResult
}

// DeckResult is one figure on the results slide.
type DeckResult struct {
	Label  string `json:"label"`
	Value  string `json:"value"`
	Source string `json:"source,omitempty"` // where it comes from, for the speaker notes
}

func (in DeckInput) name(login string) string {
	if n := in.Names[login]; n != "" {
		return n
	}
	return login
}

func (in DeckInput) names(logins []string) []string {
	out := make([]string, len(logins))
	for i, l := range logins {
		out[i] = in.name(l)
	}
	return out
}

// SlideOutline is a slide's title and its drafted speaker notes.
type SlideOutline struct {
	Title string `json:"title"`
	Notes string `json:"notes"`
}

const (
	defaultPrimary = "1F3A93"
	defaultAccent  = "F08C00"
	ink            = "1F2933"
	quiet          = "5B6474"
	tableRows      = 8
)

var statusWords = map[string]string{"proposed": "Proposed", "agreed": "Agreed", "in-progress": "In progress", "delivered": "Delivered", "signed-off": "Signed off"}
var priorityWords = map[string]string{"must": "Must have", "should": "Should have", "could": "Could have"}

func day(t time.Time) string { return t.Format("2 Jan 2006") }

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > n {
		cut := string(r[:n-1])
		// End on a word, not halfway through one.
		if i := strings.LastIndexByte(cut, ' '); i > len(cut)*2/3 {
			cut = cut[:i]
		}
		return strings.TrimRight(cut, " ,;:") + "…"
	}
	return s
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

func signOffWords(r Requirement, in DeckInput) string {
	switch {
	case r.SignOff != nil && r.SignOff.Decision == "approve":
		return "Signed by " + in.name(r.SignOff.By) + ", " + day(r.SignOff.At)
	case r.SignOff != nil:
		return "Sent back by " + in.name(r.SignOff.By)
	case r.Status == "delivered":
		return "Waiting for your sign-off"
	}
	return "After delivery"
}

// layout builds the slides of one deck in the customer's look.
type layout struct {
	e               Engagement
	kind            string
	primary, accent string
	credit          bool
	slides          []deck.Slide
	outline         []SlideOutline
}

func newLayout(e Engagement, kind string) *layout {
	l := &layout{e: e, kind: kind, primary: defaultPrimary, accent: defaultAccent, credit: true}
	if b := e.Brand; b != nil {
		if b.Primary != "" {
			l.primary = b.Primary
		}
		if b.Accent != "" {
			l.accent = b.Accent
		}
		l.credit = !b.HideCredit
	}
	return l
}

func (l *layout) text(x, y, w, h float64, paras ...deck.Para) deck.Element {
	return deck.Element{Text: &deck.Text{X: x, Y: y, W: w, H: h, Paras: paras}}
}

func (l *layout) title(by string, now time.Time, notes string) {
	l.slides = append(l.slides, deck.Slide{Background: l.primary, Notes: notes, Elements: []deck.Element{
		{Box: &deck.Box{X: 0, Y: 520, W: deck.PageW, H: 20, Fill: l.accent}},
		{Box: &deck.Box{X: 772, Y: 36, W: 148, H: 74, Fill: "FFFFFF", LogoFrame: true}},
		{Image: &deck.Image{X: 786, Y: 46, W: 120, H: 54}},
		l.text(64, 150, 680, 30, deck.Para{Text: l.e.Customer, Size: 18, Color: "E6E9F0"}),
		l.text(64, 186, 820, 110, deck.Para{Text: l.e.Name, Size: 40, Bold: true, Color: "FFFFFF"}),
		l.text(64, 300, 820, 40, deck.Para{Text: DeckKinds[l.kind], Size: 26, Color: "FFFFFF"}),
		l.text(64, 420, 820, 60, deck.Para{Text: day(now), Size: 14, Color: "E6E9F0"}, deck.Para{Text: "Prepared by " + by, Size: 14, Color: "E6E9F0"}),
	}})
	l.outline = append(l.outline, SlideOutline{Title: DeckKinds[l.kind], Notes: notes})
}

// page adds a content slide with the frame: title, rule, logo and footer.
func (l *layout) page(title, notes string, els ...deck.Element) {
	frame := []deck.Element{
		{Box: &deck.Box{X: 0, Y: 0, W: deck.PageW, H: 8, Fill: l.primary}},
		l.text(48, 32, 700, 44, deck.Para{Text: title, Size: 26, Bold: true, Color: l.primary}),
		{Image: &deck.Image{X: 812, Y: 26, W: 100, H: 50}},
		{Box: &deck.Box{X: 48, Y: 84, W: 64, H: 3, Fill: l.accent}},
		l.text(48, 506, 560, 18, deck.Para{Text: l.e.Customer + " · " + l.e.Name + " · " + DeckKinds[l.kind], Size: 10, Color: quiet}),
	}
	if l.credit {
		frame = append(frame, l.text(612, 506, 230, 18, deck.Para{Text: "Prepared with Ops-release.ai", Size: 10, Color: quiet, Align: "r"}))
	}
	l.slides = append(l.slides, deck.Slide{Notes: notes, Elements: append(frame, els...)})
	l.outline = append(l.outline, SlideOutline{Title: title, Notes: notes})
}

// kpis is a row of up to three big numbers.
func (l *layout) kpis(y float64, items ...[2]string) []deck.Element {
	var out []deck.Element
	for i, k := range items {
		x := 48 + float64(i)*296
		out = append(out,
			deck.Element{Box: &deck.Box{X: x, Y: y, W: 272, H: 140, Fill: "F5F6F8"}},
			deck.Element{Box: &deck.Box{X: x, Y: y, W: 6, H: 140, Fill: l.primary}},
			l.text(x+24, y+18, 230, 60, deck.Para{Text: k[0], Size: 40, Bold: true, Color: l.primary}),
			l.text(x+24, y+84, 230, 48, deck.Para{Text: k[1], Size: 16, Color: ink}))
	}
	return out
}

func (l *layout) table(widths []float64, header []string, rows [][]string) deck.Element {
	return deck.Element{Table: &deck.Table{X: 48, Y: 108, Widths: widths, RowH: 40, Size: 12, Rows: append([][]string{header}, rows...), Header: l.primary, Stripe: "F5F6F8"}}
}

// tablePages adds as many slides as the rows need.
func (l *layout) tablePages(title, notes, empty string, widths []float64, header []string, rows [][]string) {
	if len(rows) == 0 {
		l.page(title, notes, l.text(48, 120, 864, 60, deck.Para{Text: empty, Size: 18, Color: quiet}))
		return
	}
	pages := (len(rows) + tableRows - 1) / tableRows
	for p := 0; p < pages; p++ {
		t := title
		if pages > 1 {
			t = fmt.Sprintf("%s (%d of %d)", title, p+1, pages)
		}
		l.page(t, notes, l.table(widths, header, rows[p*tableRows:min((p+1)*tableRows, len(rows))]))
	}
}

func bullet(s string) deck.Para { return deck.Para{Text: s, Size: 16, Color: ink, Bullet: true} }
func head(s string, c string) deck.Para {
	return deck.Para{Text: s, Size: 18, Bold: true, Color: c}
}

// finish numbers the pages and applies the FDE's notes.
func (l *layout) finish(by string, now time.Time, notes []string) deck.Deck {
	n := len(l.slides)
	for i := range l.slides {
		if i > 0 {
			l.slides[i].Elements = append(l.slides[i].Elements, l.text(852, 506, 60, 18, deck.Para{Text: fmt.Sprintf("%d / %d", i+1, n), Size: 10, Color: quiet, Align: "r"}))
		}
		if i < len(notes) && strings.TrimSpace(notes[i]) != "" {
			l.slides[i].Notes = strings.TrimSpace(notes[i])
			l.outline[i].Notes = l.slides[i].Notes
		}
	}
	font := ""
	if l.e.Brand != nil {
		font = l.e.Brand.Font
	}
	return deck.Deck{Title: DeckKinds[l.kind] + ": " + l.e.Name, Author: by, Created: now, Slides: l.slides, Font: font}
}

func goLive(e Engagement) (time.Time, bool) {
	t, err := time.Parse("2006-01-02", e.GoLive)
	return t, err == nil
}

func whereRows(facts []DeliveryFact) [][]string {
	rows := [][]string{}
	for _, f := range facts {
		when := ""
		if !f.At.IsZero() {
			when = day(f.At)
		}
		rows = append(rows, []string{clip(f.Repo, 60), f.Environment, f.Version, f.Status, when})
	}
	return rows
}

// BuildDeck lays out a deck of the given kind for e as it stands at now.
func BuildDeck(kind string, e Engagement, reqs []Requirement, dels []Deliverable, docs []Document, in DeckInput, by string, now time.Time) (deck.Deck, []SlideOutline, error) {
	if _, ok := DeckKinds[kind]; !ok {
		return deck.Deck{}, nil, fmt.Errorf("%w: deck kind must be one of scope-review, golive-readiness, handover", ErrInvalid)
	}
	l := newLayout(e, kind)
	signed, waiting := 0, AwaitingCustomer(reqs)
	var proposed, openMust, must []Requirement
	for _, r := range reqs {
		if r.Status == "signed-off" {
			signed++
		}
		if r.Status == "proposed" {
			proposed = append(proposed, r)
		}
		if r.Priority == "must" {
			must = append(must, r)
			if r.Status != "delivered" && r.Status != "signed-off" {
				openMust = append(openMust, r)
			}
		}
	}
	gl, hasGL := goLive(e)
	reqRows := func() [][]string {
		rows := [][]string{}
		for _, r := range reqs {
			rows = append(rows, []string{clip(r.Title, 90), priorityWords[r.Priority], statusWords[r.Status], signOffWords(r, in)})
		}
		return rows
	}
	reqCols, reqHead := []float64{410, 110, 110, 234}, []string{"Requirement", "Priority", "Status", "Your sign-off"}
	whereCols, whereHead := []float64{300, 130, 110, 190, 134}, []string{"System", "Environment", "Version", "Status", "Since"}

	switch kind {
	case "scope-review":
		l.title(by, now, fmt.Sprintf("Thank %s for the time. Today: where we are, the scope as it stands, and what we need from them to keep the go-live date.", e.Customer))
		facts := []deck.Para{}
		if e.Summary != "" {
			facts = append(facts, deck.Para{Text: clip(e.Summary, 300), Size: 16, Color: ink})
		}
		if hasGL {
			facts = append(facts, bullet("Go-live planned for "+day(gl)))
		}
		if len(e.Environments) > 0 {
			facts = append(facts, bullet("Release path: "+strings.Join(e.Environments, " → ")))
		}
		if len(e.Team) > 0 {
			facts = append(facts, bullet("Delivery team: "+strings.Join(in.names(e.Team), ", ")))
		}
		l.page("Where we are", fmt.Sprintf("%s in scope, %d signed off, %d waiting for their sign-off. Check the go-live date still holds for them.", plural(len(reqs), "item", "items"), signed, len(waiting)),
			append([]deck.Element{l.text(48, 108, 864, 190, facts...)},
				l.kpis(316, [2]string{fmt.Sprint(len(reqs)), "items in scope"}, [2]string{fmt.Sprint(signed), "signed off"}, [2]string{fmt.Sprint(len(waiting)), "waiting for your sign-off"})...)...)
		l.tablePages("The scope", "Walk through each line. Agree the proposed ones or change them now; every change is re-signed.", "No scope items yet. Add them in Ops-release.ai before the review.", reqCols, reqHead, reqRows())
		asks := []deck.Para{}
		if len(waiting) > 0 {
			asks = append(asks, head("Sign off "+plural(len(waiting), "delivered item:", "delivered items:"), ink))
			for i, r := range waiting {
				if i == 5 {
					asks = append(asks, bullet(fmt.Sprintf("and %d more", len(waiting)-5)))
					break
				}
				asks = append(asks, bullet(clip(r.Title, 90)))
			}
		}
		if len(proposed) > 0 {
			asks = append(asks, head("Agree "+plural(len(proposed), "proposed item", "proposed items")+" so we can plan the work.", ink))
		}
		if len(asks) == 0 {
			asks = append(asks, head("Nothing is waiting for you today.", ink))
		}
		asks = append(asks, head("Next", l.primary))
		if len(openMust) > 0 {
			asks = append(asks, bullet("We are delivering "+plural(len(openMust), "must-have item", "must-have items")+"."))
		}
		if hasGL {
			asks = append(asks, bullet("Go-live readiness review before "+day(gl)+"."))
		}
		asks = append(asks, deck.Para{Text: "Questions and decisions: add them here before the meeting.", Size: 16, Color: quiet, Bullet: true})
		l.page("What we need from you", "Close with the asks and a date for each. Sign-offs are given in Ops-release.ai, so they are on record.", l.text(48, 108, 864, 380, asks...))

	case "golive-readiness":
		l.title(by, now, "The question for today: are we ready to go live, and if not, what is left and who owns it.")
		mustDone := len(must) - len(openMust)
		plan := ""
		planReady := false
		// dels are newest first: take the newest signed plan, else the newest draft.
		for _, d := range dels {
			if d.Kind != "golive-plan" {
				continue
			}
			signed := d.Status == "signed-off" || d.Status == "applied" || d.Status == "merged"
			if plan == "" || signed && !planReady {
				plan, planReady = d.Content, signed
			}
		}
		waitingApproval, live := 0, 0
		for _, f := range in.Delivery {
			if f.Status == "waiting for approval" {
				waitingApproval++
			}
			if f.Status == "live" {
				live++
			}
		}
		check := func(ok bool, s string) deck.Para {
			mark := "✓ "
			c := "2F7D32"
			if !ok {
				mark, c = "✗ ", "C62828"
			}
			return deck.Para{Text: mark + s, Size: 18, Color: c}
		}
		checks := []deck.Para{
			check(len(openMust) == 0, fmt.Sprintf("Must-haves delivered: %d of %d", mustDone, len(must))),
			check(len(waiting) == 0, "Every delivered item signed off by you"),
			check(planReady, "Go-live plan signed off"),
			check(waitingApproval == 0, "No production change waiting for approval"),
		}
		l.page("Are we ready?", "Go down the checklist. Anything with a cross needs an owner and a date before we agree to go live.",
			append([]deck.Element{l.text(48, 108, 864, 150, checks...)},
				l.kpis(300, [2]string{fmt.Sprintf("%d/%d", mustDone, len(must)), "must-haves delivered"}, [2]string{fmt.Sprint(signed), "items signed off"}, [2]string{fmt.Sprint(live), "environments live"})...)...)
		l.resultsPage("What the system shows today", "The figures the delivered system produced in its last release, and the checks behind it. Ask the customer to confirm the figures match their own.", in.Results)
		l.tablePages("Where it runs today", "What is live in each environment, by version. Production changes are approved by the named approvers before they run.", "Nothing is deployed yet.", whereCols, whereHead, whereRows(in.Delivery))
		steps := []deck.Para{}
		for i, t := range planSection(plan, "cut-?over|cutover|steps on the day") {
			if i < 7 {
				steps = append(steps, bullet(fmt.Sprintf("%d. %s", i+1, clip(t, 200))))
			}
		}
		if rb := planSection(plan, "rollback"); len(rb) > 0 {
			steps = append(steps, deck.Para{Text: " ", Size: 8}, head("If it goes wrong", l.primary), bullet(clip(rb[0], 220)))
		}
		if len(steps) == 0 {
			steps = append(steps, deck.Para{Text: "The go-live plan is not drafted yet. Draft it in Ops-release.ai, then make this deck again.", Size: 18, Color: quiet})
		}
		l.page("The cut-over plan", "The steps on the day, from the go-live plan. Confirm the window and who is on call on their side.", l.text(48, 108, 864, 380, steps...))
		dec := []deck.Para{head("Go or no-go", l.primary)}
		if hasGL {
			dec = append(dec, bullet("Go-live on "+day(gl)+"."))
		}
		for i, r := range openMust {
			if i == 4 {
				dec = append(dec, bullet(fmt.Sprintf("and %d more open must-haves", len(openMust)-4)))
				break
			}
			dec = append(dec, bullet("Open: "+clip(r.Title, 90)))
		}
		if len(waiting) > 0 {
			dec = append(dec, bullet("Your sign-off on "+plural(len(waiting), "delivered item", "delivered items")+"."))
		}
		dec = append(dec, deck.Para{Text: "Add the people who will be on call during the cut-over.", Size: 16, Color: quiet, Bullet: true})
		l.page("Decisions we need", "Ask for the go or no-go in the room, and record it in Ops-release.ai afterwards.", l.text(48, 108, 864, 380, dec...))

	case "handover":
		l.title(by, now, fmt.Sprintf("Thank the %s team. Today we hand over: what was delivered, where it runs, and the proof that it was agreed and approved.", e.Customer))
		l.tablePages("What we delivered", "Every item with who signed it off and when. Each sign-off is signed and can be checked.", "No scope items on record.", reqCols, append(reqHead[:3:3], "Signed off"), reqRows())
		l.resultsPage("What it delivers", "The business figures from the release now in production, and the checks behind them.", in.Results)
		l.tablePages("Where it runs", "The versions running in each environment at hand-over.", "Nothing is deployed.", whereCols, whereHead, whereRows(in.Delivery))
		verified, intact := 0, false
		if ev := in.Evidence; ev != nil {
			for _, it := range ev.SignOffs {
				if it.Verified {
					verified++
				}
			}
			intact = ev.AuditIntact
		}
		trail := "intact"
		if !intact {
			trail = "check needed"
		}
		l.page("Proof on record", "The evidence pack lists every signature and approval. Their auditors can check it without us or this server.",
			append(l.kpis(120, [2]string{fmt.Sprint(verified), "sign-offs checked"}, [2]string{trail, "audit trail"}, [2]string{fmt.Sprint(len(dels)), "deliverables on record"}),
				l.text(48, 290, 864, 180, bullet("The evidence pack is a file you keep: download it from Ops-release.ai."),
					bullet("Each sign-off is tied to the exact wording that was agreed."),
					bullet("Production changes carry the approvals that let them run.")))...)
		after := []deck.Para{head("Documents for your team", l.primary)}
		n := 0
		for _, d := range docs {
			if d.Category == "runbook" || d.Category == "architecture" {
				after = append(after, bullet(clip(d.Name, 90)))
				n++
			}
		}
		if n == 0 {
			after = append(after, deck.Para{Text: "Add the runbook and architecture documents in Ops-release.ai.", Size: 16, Color: quiet, Bullet: true})
		}
		after = append(after, head("After hand-over", l.primary))
		ho := e.Handover
		if ho != nil && ho.Hypercare != "" {
			after = append(after, bullet("Hypercare: "+clip(ho.Hypercare, 200)))
		} else {
			after = append(after, deck.Para{Text: "Hypercare: how to reach us, and for how long (add it to the engagement in Ops-release.ai).", Size: 16, Color: quiet, Bullet: true})
		}
		if ho != nil && len(ho.Owners) > 0 {
			after = append(after, head("Who owns what on your side", l.primary))
			for i, o := range ho.Owners {
				if i == 6 {
					break
				}
				after = append(after, bullet(clip(o, 120)))
			}
		} else {
			after = append(after, deck.Para{Text: "Who owns each system on your side (add the owners to the engagement).", Size: 16, Color: quiet, Bullet: true})
		}
		if len(e.Sponsors) > 0 {
			after = append(after, bullet("Sponsor: "+strings.Join(in.names(e.Sponsors), ", ")))
		}
		l.page("After hand-over", "Confirm the hypercare window and the named owners in the room.", l.text(48, 108, 864, 380, after...))
	}
	d := l.finish(by, now, in.Notes)
	return d, l.outline, nil
}

var (
	periodRE    = regexp.MustCompile(`^\d{4}-\d{2}(-\d{2})?$`)
	moneyWordRE = regexp.MustCompile(`(?i)\b(value|rent|revenue|cost|credit|penalt|liabil|balance|saving|spend|price|fee|amount|usd|eur|gbp|total|owed|loss|spoil)`)
)

// resultsPage shows the business figures: the first three as large numbers,
// all of them in a table, with where each comes from in the notes.
func (l *layout) resultsPage(title, notes string, rs []DeckResult) {
	if len(rs) == 0 {
		return
	}
	// The large numbers are the first three measured figures: dates and
	// versions go to the table.
	// The large numbers are the three that matter most to a customer:
	// money first, then rates, then counts. Dates, periods and versions go
	// to the table only.
	rank := func(r DeckResult) int {
		l, v := strings.ToLower(r.Label), r.Value
		switch {
		case !strings.ContainsAny(v, "0123456789") || periodRE.MatchString(v) || strings.Contains(l, "as of") || strings.Contains(l, "version") ||
			strings.Contains(l, "date") || l == "period" || strings.Contains(l, "requirements") || strings.Contains(l, "score") || strings.Contains(l, "estimate"):
			return -1
		case moneyWordRE.MatchString(l):
			return 3
		case strings.HasSuffix(v, "%"):
			return 2
		}
		return 1
	}
	var k [][2]string
	for want := 3; want >= 1 && len(k) < 3; want-- {
		for _, r := range rs {
			if len(k) < 3 && rank(r) == want {
				k = append(k, [2]string{clip(r.Value, 24), clip(r.Label, 40)})
			}
		}
	}
	rows := [][]string{}
	src := []string{}
	for _, r := range rs {
		rows = append(rows, []string{clip(r.Label, 60), clip(r.Value, 60), clip(r.Source, 80)})
		if r.Source != "" {
			src = append(src, r.Label+": "+r.Source)
		}
	}
	if len(src) > 0 {
		notes += " Sources: " + strings.Join(src, "; ") + "."
	}
	els := l.kpis(108, k...)
	if len(rows) <= len(k) {
		l.page(title, notes, els...)
		return
	}
	if len(rows) > 5 {
		l.page(title, notes, els...)
		l.tablePages(title+": every figure", notes, "", []float64{320, 250, 294}, []string{"Figure", "Value", "From"}, rows)
		return
	}
	els = append(els, deck.Element{Table: &deck.Table{X: 48, Y: 272, Widths: []float64{320, 250, 294}, RowH: 34, Size: 12,
		Rows: append([][]string{{"Figure", "Value", "From"}}, rows...), Header: l.primary, Stripe: "F5F6F8"}})
	l.page(title, notes, els...)
}

// planSection is the items under the headings of a Markdown plan that match
// pattern (case ignored): each list item, or each paragraph, as plain text
// without Markdown marks.
func planSection(plan, pattern string) []string {
	want := regexp.MustCompile(`(?i)^#+\s*(` + pattern + `)`)
	in := false
	out := []string{}
	for _, line := range strings.Split(plan, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "#") {
			in = want.MatchString(t)
			continue
		}
		if !in || t == "" {
			continue
		}
		t = strings.TrimSpace(listMarkRE.ReplaceAllString(t, ""))
		t = strings.NewReplacer("**", "", "__", "", "`", "").Replace(t)
		if t != "" {
			out = append(out, t)
		}
	}
	return out
}

var listMarkRE = regexp.MustCompile(`^(\d+[.)]|[-*+])\s+(\[[ xX]\]\s+)?`)
