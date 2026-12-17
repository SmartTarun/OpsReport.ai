package assistant

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/engagements"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/llm"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/modules"
)

// Assistant answers questions and drafts deliverables for engagements.
type Assistant struct {
	Eng   *engagements.Service
	LLM   Provider   // nil: offline mode only
	Facts FactSource // live delivery data
	// Modules lists the predefined module catalog (nil: none).
	Modules func(ctx context.Context) ([]modules.Module, error)
	// SchemaURL is put at the top of drafted pipeline files.
	SchemaURL string
	Now       func() time.Time
}

func (a *Assistant) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

// Status is the assistant's model status.
type Status struct {
	Mode   string `json:"mode"` // model | offline
	Model  string `json:"model,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// Status reports whether a local model is answering.
func (a *Assistant) Status(ctx context.Context) Status {
	if a.LLM == nil {
		return Status{Mode: "offline", Detail: "no model configured; answers come from search and live data"}
	}
	if err := a.LLM.Ready(ctx); err != nil {
		return Status{Mode: "offline", Model: a.LLM.Name(), Detail: err.Error()}
	}
	detail := "model is ready"
	if d, ok := a.LLM.(llm.Describer); ok {
		detail = d.Describe()
	}
	return Status{Mode: "model", Model: a.LLM.Name(), Detail: detail}
}

const systemPrompt = `You are the Oprelease engagement assistant for a Forward Deployed Engineer (FDE).
You help deliver one customer engagement: you answer questions about the customer's documents, business requirements and the live delivery status.
Rules:
- Use plain business language a customer stakeholder understands (customer, engagement, business requirement, deliverable, go-live, sign-off, compliance evidence). Explain technical terms briefly.
- Answer only from the CONTEXT below. If the context does not contain the answer, say so and suggest which document or requirement is missing.
- Cite sources inline with their labels, for example [D1] for a document passage, [R2] for a requirement and [L1] for live delivery data.
- Be concise: a short answer first, then up to five bullet points.
- You cannot change anything. Deployments, approvals and requirement sign-offs are done by people in Oprelease. When asked to produce a pipeline file or a go-live plan, say the user can use the "Draft" actions, which create a draft for signed sign-off.`

var (
	draftPipelineRE = regexp.MustCompile(`(?i)\b(draft|generate|create|write|build|propose|make)\b.*\b(pipeline|\.?oprelease\.ya?ml|yaml)\b`)
	draftPlanRE     = regexp.MustCompile(`(?i)\b(draft|generate|create|write|build|propose|make|prepare)\b.*\b(go-?live|cut-?over|release|launch|rollout)\s+plan\b`)
)

// Intent classifies a question: "pipeline", "golive-plan" or "" (question).
func Intent(q string) string {
	switch {
	case draftPlanRE.MatchString(q):
		return "golive-plan"
	case draftPipelineRE.MatchString(q):
		return "pipeline"
	}
	return ""
}

// context is what one answer is grounded in.
type grounding struct {
	Hits  []engagements.Hit // labelled D1, D2, ... by ground
	Reqs  []engagements.Requirement
	Facts []Fact
}

// sources is the list shown under an answer: every document passage and live
// fact that was in the context, under the label the context gave it.
func (g grounding) sources() []engagements.Hit {
	out := append([]engagements.Hit(nil), g.Hits...)
	for _, f := range g.Facts {
		out = append(out, engagements.Hit{Chunk: engagements.Chunk{Kind: "live", Ref: f.ID, Title: f.Title, Text: f.Text}, Label: f.ID})
	}
	return out
}

// citeRE matches citation labels. They are numbered per answer, so labels in
// earlier answers would point at the wrong sources if a model saw them again.
var citeRE = regexp.MustCompile(`\s*\[[DRL]\d+(?:\s*,\s*[DRL]\d+)*\]`)

func (g grounding) render(e engagements.Engagement) string {
	var b strings.Builder
	fmt.Fprintf(&b, "ENGAGEMENT: %s for customer %s. Stage: %s.", e.Name, e.Customer, e.Stage)
	if e.GoLive != "" {
		fmt.Fprintf(&b, " Go-live date: %s.", e.GoLive)
	}
	if len(e.Environments) > 0 {
		fmt.Fprintf(&b, " Environments: %s.", strings.Join(e.Environments, ", "))
	}
	if e.Summary != "" {
		fmt.Fprintf(&b, "\nSummary: %s", e.Summary)
	}
	b.WriteString("\n\nBUSINESS REQUIREMENTS:\n")
	if len(g.Reqs) == 0 {
		b.WriteString("(none recorded)\n")
	}
	for i, r := range g.Reqs {
		fmt.Fprintf(&b, "[R%d] %s (priority %s, status %s)", i+1, r.Title, r.Priority, r.Status)
		if r.Detail != "" {
			fmt.Fprintf(&b, ": %s", r.Detail)
		}
		if len(r.Acceptance) > 0 {
			fmt.Fprintf(&b, " Acceptance: %s.", strings.Join(r.Acceptance, "; "))
		}
		b.WriteString("\n")
	}
	b.WriteString("\nDOCUMENT PASSAGES:\n")
	if len(g.Hits) == 0 {
		b.WriteString("(no matching passages)\n")
	}
	for _, h := range g.Hits {
		fmt.Fprintf(&b, "[%s] %s:\n%s\n", h.Label, h.Title, h.Text)
	}
	b.WriteString("\nLIVE DELIVERY DATA:\n")
	if len(g.Facts) == 0 {
		b.WriteString("(no deployments yet for this engagement's repositories)\n")
	}
	for _, f := range g.Facts {
		fmt.Fprintf(&b, "[%s] %s: %s\n", f.ID, f.Title, f.Text)
	}
	return b.String()
}

func (a *Assistant) ground(e engagements.Engagement, q string) grounding {
	hits := a.Eng.Search(e.ID, q, 6)
	for i := range hits {
		hits[i].Label = fmt.Sprintf("D%d", i+1)
	}
	return grounding{Hits: hits, Reqs: a.Eng.Requirements(e.ID), Facts: a.Facts.For(e)}
}

// Ask records the user's question and the assistant's answer. Requests to
// draft a pipeline or go-live plan create a draft deliverable instead.
func (a *Assistant) Ask(ctx context.Context, eid, user, question string) (engagements.Message, error) {
	question = strings.TrimSpace(question)
	if question == "" || len(question) > 4000 {
		return engagements.Message{}, fmt.Errorf("%w: ask a question of 1 to 4000 characters", engagements.ErrInvalid)
	}
	e, ok := a.Eng.Get(eid)
	if !ok {
		return engagements.Message{}, engagements.ErrNotFound
	}
	history := a.Eng.Messages(eid, 6)
	if _, err := a.Eng.AppendMessage(eid, engagements.Message{Role: "user", Author: user, Text: question}); err != nil {
		return engagements.Message{}, err
	}
	switch Intent(question) {
	case "pipeline":
		repo := ""
		if len(e.Repos) > 0 {
			repo = e.Repos[0]
		}
		d, err := a.DraftPipeline(ctx, eid, repo, user)
		if err != nil {
			return engagements.Message{}, err
		}
		return a.Eng.AppendMessage(eid, engagements.Message{Role: "assistant", Author: "assistant", Mode: d.GeneratedBy, Deliverable: d.ID,
			Text: draftReply(d)})
	case "golive-plan":
		d, err := a.DraftGoLivePlan(ctx, eid, user)
		if err != nil {
			return engagements.Message{}, err
		}
		return a.Eng.AppendMessage(eid, engagements.Message{Role: "assistant", Author: "assistant", Mode: d.GeneratedBy, Deliverable: d.ID,
			Text: draftReply(d)})
	}
	g := a.ground(e, question)
	msg := engagements.Message{Role: "assistant", Author: "assistant", Sources: g.sources()}
	if st := a.Status(ctx); st.Mode == "model" {
		msgs := []ChatMessage{{Role: "system", Content: systemPrompt + "\n\nCONTEXT:\n" + g.render(e)}}
		for _, h := range history {
			text := h.Text
			if h.Role == "assistant" {
				text = citeRE.ReplaceAllString(text, "")
			}
			msgs = append(msgs, ChatMessage{Role: h.Role, Content: text})
		}
		msgs = append(msgs, ChatMessage{Role: "user", Content: question})
		text, err := a.LLM.Chat(ctx, msgs)
		if err == nil && text != "" {
			msg.Text, msg.Mode = text, a.LLM.Name()
			return a.Eng.AppendMessage(eid, msg)
		}
	}
	msg.Text, msg.Mode = offlineAnswer(e, question, g), "offline"
	return a.Eng.AppendMessage(eid, msg)
}

func draftReply(d engagements.Deliverable) string {
	what := map[string]string{"pipeline": "a pipeline file (.oprelease.yml)", "golive-plan": "a go-live plan"}[d.Kind]
	s := fmt.Sprintf("I drafted %s: %q. It is a draft and changes nothing until someone signs it off on the Deliverables tab.", what, d.Title)
	if len(d.Problems) > 0 {
		s += fmt.Sprintf(" It has %d validation problem(s) to fix first.", len(d.Problems))
	} else if d.Kind == "pipeline" {
		s += " It passed validation against the pipeline schema."
	}
	if len(d.Sources) > 0 {
		s += " It traces to " + strings.Join(d.Sources, ", ") + "."
	}
	return s
}

func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= n {
		return s
	}
	cut := strings.LastIndex(s[:n], " ")
	if cut < n/2 {
		cut = n
	}
	return s[:cut] + "…"
}

// offlineAnswer is a useful answer without a model: the best passages, the
// matching requirements and the live delivery status.
func offlineAnswer(e engagements.Engagement, q string, g grounding) string {
	var b strings.Builder
	b.WriteString("Here is what the engagement record says (local model not running, so this is a search answer):\n")
	for i, h := range g.Hits {
		if i == 3 {
			break
		}
		fmt.Fprintf(&b, "\n• [%s] %s: %s", h.Label, h.Title, clip(h.Text, 260))
	}
	if len(g.Hits) == 0 {
		b.WriteString("\n• No document passage matches. Upload the SOW, requirements or meeting notes on the Documents tab.")
	}
	if regexp.MustCompile(`(?i)status|ready|go-?live|deploy|release|approv|sign|cost|polic|complian|blocked|prod`).MatchString(q) {
		for i, f := range g.Facts {
			if i == 4 {
				break
			}
			fmt.Fprintf(&b, "\n• [%s] %s: %s", f.ID, f.Title, f.Text)
		}
		open := 0
		for _, r := range g.Reqs {
			if r.Status != "signed-off" {
				open++
			}
		}
		if len(g.Reqs) > 0 {
			fmt.Fprintf(&b, "\n• %d of %d business requirements are signed off.", len(g.Reqs)-open, len(g.Reqs))
		}
		if e.GoLive != "" {
			fmt.Fprintf(&b, " Go-live is %s.", e.GoLive)
		}
	}
	return b.String()
}
