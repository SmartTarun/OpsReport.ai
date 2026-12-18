package engagements

import (
	"fmt"
	"strings"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/deck"
)

// The scope review deck: what the FDE presents to the customer at the end
// of the scope stage. Facts (names, dates, statuses, signatures) come from
// the engagement record, so the deck cannot disagree with what was signed;
// the FDE edits the wording in PowerPoint before presenting. Internal ids,
// server paths and engineering terms are left out.

const (
	defaultPrimary = "1F3A93"
	defaultAccent  = "F08C00"
	ink            = "1F2933"
	quiet          = "5B6474"
	reqRowsPerPage = 8
)

var statusWords = map[string]string{"proposed": "Proposed", "agreed": "Agreed", "in-progress": "In progress", "delivered": "Delivered", "signed-off": "Signed off"}
var priorityWords = map[string]string{"must": "Must have", "should": "Should have", "could": "Could have"}

func day(t time.Time) string { return t.Format("2 Jan 2006") }

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// signOffWords says where a requirement stands with the customer.
func signOffWords(r Requirement) string {
	switch {
	case r.SignOff != nil && r.SignOff.Decision == "approve":
		return "Signed by " + r.SignOff.By + ", " + day(r.SignOff.At)
	case r.SignOff != nil:
		return "Sent back by " + r.SignOff.By
	case r.Status == "delivered":
		return "Waiting for your sign-off"
	}
	return "After delivery"
}

// ScopeReviewDeck lays out the deck for e as it stands at now.
func ScopeReviewDeck(e Engagement, reqs []Requirement, by string, now time.Time) deck.Deck {
	primary, accent, credit := defaultPrimary, defaultAccent, true
	if e.Brand != nil {
		if e.Brand.Primary != "" {
			primary = e.Brand.Primary
		}
		if e.Brand.Accent != "" {
			accent = e.Brand.Accent
		}
		credit = !e.Brand.HideCredit
	}
	signed, waiting, open := 0, AwaitingCustomer(reqs), []Requirement{}
	proposed := []Requirement{}
	for _, r := range reqs {
		switch r.Status {
		case "signed-off":
			signed++
		case "proposed":
			proposed = append(proposed, r)
		}
		if r.Priority == "must" && r.Status != "delivered" && r.Status != "signed-off" {
			open = append(open, r)
		}
	}

	pages := (len(reqs) + reqRowsPerPage - 1) / reqRowsPerPage
	total := 3 + max(pages, 1)
	n := 0
	frame := func(title string) deck.Slide {
		n++
		els := []deck.Element{
			{Box: &deck.Box{X: 0, Y: 0, W: deck.PageW, H: 8, Fill: primary}},
			{Text: &deck.Text{X: 48, Y: 32, W: 700, H: 44, Paras: []deck.Para{{Text: title, Size: 26, Bold: true, Color: primary}}}},
			{Image: &deck.Image{X: 812, Y: 26, W: 100, H: 50}},
			{Box: &deck.Box{X: 48, Y: 84, W: 64, H: 3, Fill: accent}},
			{Text: &deck.Text{X: 48, Y: 506, W: 560, H: 18, Paras: []deck.Para{{Text: e.Customer + " · " + e.Name + " · Scope review", Size: 10, Color: quiet}}}},
			{Text: &deck.Text{X: 852, Y: 506, W: 60, H: 18, Paras: []deck.Para{{Text: fmt.Sprintf("%d / %d", n, total), Size: 10, Color: quiet, Align: "r"}}}},
		}
		if credit {
			els = append(els, deck.Element{Text: &deck.Text{X: 612, Y: 506, W: 230, H: 18, Paras: []deck.Para{{Text: "Prepared with Ops-release.ai", Size: 10, Color: quiet, Align: "r"}}}})
		}
		return deck.Slide{Elements: els}
	}

	// 1. Title.
	n++
	title := deck.Slide{Background: primary, Elements: []deck.Element{
		{Box: &deck.Box{X: 0, Y: 520, W: deck.PageW, H: 20, Fill: accent}},
		{Box: &deck.Box{X: 772, Y: 36, W: 148, H: 74, Fill: "FFFFFF"}},
		{Image: &deck.Image{X: 786, Y: 46, W: 120, H: 54}},
		{Text: &deck.Text{X: 64, Y: 150, W: 680, H: 30, Paras: []deck.Para{{Text: e.Customer, Size: 18, Color: "E6E9F0"}}}},
		{Text: &deck.Text{X: 64, Y: 186, W: 820, H: 110, Paras: []deck.Para{{Text: e.Name, Size: 40, Bold: true, Color: "FFFFFF"}}}},
		{Text: &deck.Text{X: 64, Y: 300, W: 820, H: 40, Paras: []deck.Para{{Text: "Scope review", Size: 26, Color: "FFFFFF"}}}},
		{Text: &deck.Text{X: 64, Y: 420, W: 820, H: 60, Paras: []deck.Para{
			{Text: day(now), Size: 14, Color: "E6E9F0"},
			{Text: "Prepared by " + by, Size: 14, Color: "E6E9F0"}}}},
	}}

	// 2. Where we are.
	where := frame("Where we are")
	facts := []deck.Para{}
	if e.Summary != "" {
		facts = append(facts, deck.Para{Text: clip(e.Summary, 300), Size: 16, Color: ink})
	}
	if t, err := time.Parse("2006-01-02", e.GoLive); err == nil {
		facts = append(facts, deck.Para{Text: "Go-live planned for " + day(t), Size: 16, Color: ink, Bullet: true})
	}
	if len(e.Environments) > 0 {
		facts = append(facts, deck.Para{Text: "Release path: " + strings.Join(e.Environments, " → "), Size: 16, Color: ink, Bullet: true})
	}
	if len(e.Team) > 0 {
		facts = append(facts, deck.Para{Text: "Delivery team: " + strings.Join(e.Team, ", "), Size: 16, Color: ink, Bullet: true})
	}
	where.Elements = append(where.Elements, deck.Element{Text: &deck.Text{X: 48, Y: 108, W: 864, H: 190, Paras: facts}})
	kpis := []struct {
		n     int
		label string
	}{{len(reqs), "items in scope"}, {signed, "signed off"}, {len(waiting), "waiting for your sign-off"}}
	for i, k := range kpis {
		x := 48 + float64(i)*296
		where.Elements = append(where.Elements,
			deck.Element{Box: &deck.Box{X: x, Y: 316, W: 272, H: 150, Fill: "F5F6F8"}},
			deck.Element{Box: &deck.Box{X: x, Y: 316, W: 6, H: 150, Fill: primary}},
			deck.Element{Text: &deck.Text{X: x + 24, Y: 336, W: 230, H: 60, Paras: []deck.Para{{Text: fmt.Sprint(k.n), Size: 40, Bold: true, Color: primary}}}},
			deck.Element{Text: &deck.Text{X: x + 24, Y: 402, W: 230, H: 50, Paras: []deck.Para{{Text: k.label, Size: 16, Color: ink}}}})
	}

	// 3. The scope, a table per page.
	slides := []deck.Slide{title, where}
	if len(reqs) == 0 {
		s := frame("The scope")
		s.Elements = append(s.Elements, deck.Element{Text: &deck.Text{X: 48, Y: 120, W: 864, H: 60, Paras: []deck.Para{{Text: "No scope items yet. Add them in Ops-release.ai before the review.", Size: 18, Color: quiet}}}})
		slides = append(slides, s)
	}
	for p := 0; p < pages; p++ {
		name := "The scope"
		if pages > 1 {
			name = fmt.Sprintf("The scope (%d of %d)", p+1, pages)
		}
		s := frame(name)
		rows := [][]string{{"Requirement", "Priority", "Status", "Your sign-off"}}
		for _, r := range reqs[p*reqRowsPerPage : min((p+1)*reqRowsPerPage, len(reqs))] {
			rows = append(rows, []string{clip(r.Title, 90), priorityWords[r.Priority], statusWords[r.Status], signOffWords(r)})
		}
		s.Elements = append(s.Elements, deck.Element{Table: &deck.Table{X: 48, Y: 108, Widths: []float64{410, 110, 110, 234}, RowH: 40, Size: 12, Rows: rows, Header: primary, Stripe: "F5F6F8"}})
		slides = append(slides, s)
	}

	// 4. What we need from you, and what comes next.
	next := frame("What we need from you")
	asks := []deck.Para{}
	if len(waiting) > 0 {
		asks = append(asks, deck.Para{Text: "Sign off " + plural(len(waiting), "delivered item", "delivered items") + ":", Size: 18, Bold: true, Color: ink})
		for i, r := range waiting {
			if i == 5 {
				asks = append(asks, deck.Para{Text: fmt.Sprintf("and %d more", len(waiting)-5), Size: 16, Color: ink, Bullet: true})
				break
			}
			asks = append(asks, deck.Para{Text: clip(r.Title, 90), Size: 16, Color: ink, Bullet: true})
		}
	}
	if len(proposed) > 0 {
		asks = append(asks, deck.Para{Text: "Agree " + plural(len(proposed), "proposed item", "proposed items") + " so we can plan the work.", Size: 18, Bold: true, Color: ink})
	}
	if len(asks) == 0 {
		asks = append(asks, deck.Para{Text: "Nothing is waiting for you today.", Size: 18, Bold: true, Color: ink})
	}
	asks = append(asks, deck.Para{Text: "Next", Size: 18, Bold: true, Color: primary})
	if len(open) > 0 {
		asks = append(asks, deck.Para{Text: "We are delivering " + plural(len(open), "must-have item", "must-have items") + ".", Size: 16, Color: ink, Bullet: true})
	}
	if t, err := time.Parse("2006-01-02", e.GoLive); err == nil {
		asks = append(asks, deck.Para{Text: "Go-live readiness review before " + day(t) + ".", Size: 16, Color: ink, Bullet: true})
	}
	asks = append(asks, deck.Para{Text: "Questions and decisions: add them here before the meeting.", Size: 16, Color: quiet, Bullet: true})
	next.Elements = append(next.Elements, deck.Element{Text: &deck.Text{X: 48, Y: 108, W: 864, H: 380, Paras: asks}})
	slides = append(slides, next)

	return deck.Deck{Title: "Scope review: " + e.Name, Author: by, Created: now, Slides: slides}
}
