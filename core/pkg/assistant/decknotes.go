package assistant

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/engagements"
)

var reNumbered = regexp.MustCompile(`^\s*(\d+)[.)]\s*(.+)$`)

// DeckNotes asks the model to rewrite a deck's speaker notes in a natural
// presenter's voice. Only the drafted notes and slide titles are sent, so
// the model cannot add facts that are not on the slides. Without a model,
// or when the reply does not fit, the drafts are returned unchanged.
func (a *Assistant) DeckNotes(ctx context.Context, e engagements.Engagement, out []engagements.SlideOutline) ([]engagements.SlideOutline, bool) {
	if a.LLM == nil || len(out) == 0 {
		return out, false
	}
	var b strings.Builder
	for i, s := range out {
		fmt.Fprintf(&b, "%d. [%s] %s\n", i+1, s.Title, s.Notes)
	}
	prompt := fmt.Sprintf(`These are speaker notes for a client presentation to %s about %q, one line per slide.
Rewrite each note as two or three short sentences a consultant would say out loud. Keep every fact, number and date exactly as given and add none. Plain words, no jargon.
Reply with exactly %d numbered lines in the same order and nothing else.

%s`, e.Customer, e.Name, len(out), b.String())
	reply, err := a.LLM.Chat(ctx, []ChatMessage{{Role: "system", Content: "You write speaker notes. Reply with numbered lines only."}, {Role: "user", Content: prompt}})
	if err != nil {
		return out, false
	}
	got := map[int]string{}
	for _, line := range strings.Split(reply, "\n") {
		if m := reNumbered.FindStringSubmatch(line); m != nil {
			var n int
			fmt.Sscan(m[1], &n)
			got[n] = strings.TrimSpace(regexp.MustCompile(`^\[[^\]]*\]\s*`).ReplaceAllString(m[2], ""))
		}
	}
	if len(got) != len(out) {
		return out, false
	}
	res := make([]engagements.SlideOutline, len(out))
	for i, s := range out {
		res[i] = engagements.SlideOutline{Title: s.Title, Notes: got[i+1]}
		if res[i].Notes == "" {
			res[i].Notes = s.Notes
		}
	}
	return res, true
}
