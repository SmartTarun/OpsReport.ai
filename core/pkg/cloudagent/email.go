package cloudagent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// Email kinds.
const (
	EmailScan    = "scan"    // security, cost and anomaly findings
	EmailHosting = "hosting" // hosting recommendation from a BRD
)

// EmailRequest asks for a draft. The agent never sends email: a person
// reviews the draft and sends it from their own mail client.
type EmailRequest struct {
	Kind     string  `json:"kind"`
	To       string  `json:"to,omitempty"` // recipient's name, for the greeting
	From     string  `json:"from,omitempty"`
	Customer string  `json:"customer,omitempty"`
	Tone     string  `json:"tone,omitempty"` // executive | technical (default executive)
	Report   *Report `json:"report,omitempty"`
	Advice   *Advice `json:"advice,omitempty"`
	Scope    string  `json:"scope,omitempty"` // engagement id: the draft is kept in memory
}

// Email is a draft.
type Email struct {
	Subject string `json:"subject"`
	Body    string `json:"body"`
	Model   string `json:"model,omitempty"` // "" = template
}

const emailSystem = `You draft emails for a cloud consultancy to send to its customer. Use only the facts in the JSON you are given. Never invent numbers, names or dates. Copy money amounts with their currency code exactly as given. Plain, friendly business English, short paragraphs, no markdown tables. First line "Subject: ...", then a blank line, then the body. Under 220 words for an executive email, under 350 for a technical one. Sign off with the sender's name if given.`

// DraftEmail writes an email about a scan or a hosting recommendation, with
// the configured model (GitHub Copilot, Ollama or the workspace's provider)
// or, without one, from a template. Only findings and estimates are sent to
// the model, never resource attributes.
func (a *Agent) DraftEmail(ctx context.Context, in EmailRequest, actor string) (Email, error) {
	var facts any
	var tmpl Email
	switch in.Kind {
	case EmailScan:
		if in.Report == nil {
			return Email{}, fmt.Errorf("%w: a scan email needs a report", ErrInput)
		}
		facts, tmpl = scanFacts(*in.Report), scanTemplate(in)
	case EmailHosting:
		if in.Advice == nil {
			return Email{}, fmt.Errorf("%w: a hosting email needs advice", ErrInput)
		}
		facts, tmpl = map[string]any{"recommended": in.Advice.Recommended, "summary": in.Advice.Summary, "options": in.Advice.Options, "missing": in.Advice.Requirements.Missing, "priceNote": in.Advice.PriceSource}, hostingTemplate(in)
	default:
		return Email{}, fmt.Errorf("%w: kind must be %q or %q", ErrInput, EmailScan, EmailHosting)
	}
	tone := in.Tone
	if tone == "" {
		tone = "executive"
	}
	raw, _ := json.Marshal(map[string]any{"to": in.To, "from": in.From, "customer": in.Customer, "tone": tone, "facts": facts})
	out := tmpl
	cur := "USD"
	if in.Report != nil && in.Report.Summary.Currency != "" {
		cur = in.Report.Summary.Currency
	} else if in.Advice != nil && in.Advice.Currency != "" {
		cur = in.Advice.Currency
	}
	if text, model := a.chat(ctx, emailSystem, string(raw)); text != "" && trustworthy(text, cur) {
		subj, body := splitSubject(text)
		if subj == "" {
			subj = tmpl.Subject
		}
		out = Email{Subject: subj, Body: body, Model: model}
	}
	if a.Memory != nil && in.Scope != "" {
		if _, _, err := a.Memory.Remember(ctx, in.Scope, KindEmail, "", actor, out); err != nil {
			return out, err
		}
	}
	return out, nil
}

func splitSubject(text string) (string, string) {
	text = strings.TrimSpace(text)
	first, rest, _ := strings.Cut(text, "\n")
	if s, ok := strings.CutPrefix(strings.TrimSpace(first), "Subject:"); ok {
		return strings.TrimSpace(s), strings.TrimSpace(rest)
	}
	return "", text
}

// scanFacts is what a model may see about a report: no attributes.
func scanFacts(r Report) map[string]any {
	type f struct {
		Severity, Category, Title, Resource, Fix string
		Saving                                   float64 `json:",omitempty"`
		Accepted                                 bool    `json:",omitempty"`
	}
	var top []f
	for i, x := range r.Findings {
		if i >= 12 {
			break
		}
		top = append(top, f{x.Severity, x.Category, x.Title, x.Resource, x.Fix, x.MonthlySaving, x.Accepted})
	}
	return map[string]any{"environment": r.Environment.Name, "score": r.Score, "summary": r.Summary, "topFindings": top, "resolvedSinceLastScan": len(r.Resolved), "clouds": r.Clouds}
}

func greet(to string) string {
	if to == "" {
		return "Hello,"
	}
	return "Hi " + to + ","
}

func signoff(from string) string {
	if from == "" {
		return "Best regards"
	}
	return "Best regards,\n" + from
}

func scanTemplate(in EmailRequest) Email {
	r := *in.Report
	env := r.Environment.Name
	if env == "" {
		env = "your environment"
	}
	crit := r.Summary.Security[Critical] + r.Summary.Security[High]
	subj := fmt.Sprintf("Cloud review for %s: score %d/100", env, r.Score)
	if in.Customer != "" {
		subj = in.Customer + " " + subj
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\nWe reviewed %s (%d resources on %s). It scores %d out of 100.\n\n", greet(in.To), env, r.Resources, strings.Join(upper(r.Clouds), ", "), r.Score)
	fmt.Fprintf(&b, "Security: %d high or critical issues to fix. Cost: %d savings worth about %s a month. Anomalies: %d.\n", crit, r.Summary.CostFindings, money(r.Summary.MonthlySavings, r.Summary.Currency), r.Summary.Anomalies)
	if r.Summary.Resolved > 0 {
		fmt.Fprintf(&b, "Since the last review, %d issues were fixed.\n", r.Summary.Resolved)
	}
	n := 0
	for _, f := range r.Findings {
		if f.Accepted || n >= 5 {
			continue
		}
		if n == 0 {
			b.WriteString("\nWhat we suggest first:\n")
		}
		n++
		line := fmt.Sprintf("%d. %s (%s): %s", n, f.Title, f.Resource, f.Fix)
		if f.MonthlySaving > 0 {
			line += fmt.Sprintf(" Saves about %s a month.", money(f.MonthlySaving, r.Summary.Currency))
		}
		b.WriteString(line + "\n")
	}
	b.WriteString("\nThe full signed report is attached to the release record. Happy to walk through it.\n\n" + signoff(in.From))
	return Email{Subject: subj, Body: b.String()}
}

func hostingTemplate(in EmailRequest) Email {
	a := *in.Advice
	app := "your application"
	if a.Requirements.Application != nil {
		app = a.Requirements.Application.Value
	}
	subj := "Hosting recommendation for " + app
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\nThank you for the requirements document. Here is our recommendation for hosting %s.\n\n%s\n", greet(in.To), app, a.Summary)
	if len(a.Options) > 0 && len(a.Options[0].Savings) > 0 {
		b.WriteString("\nWays to keep the cost down:\n")
		for i, s := range a.Options[0].Savings {
			if i >= 3 {
				break
			}
			fmt.Fprintf(&b, "- %s: %s\n", s.Title, s.Detail)
		}
	}
	if len(a.Requirements.Missing) > 0 {
		b.WriteString("\nTo firm up the estimate, could you confirm: " + strings.Join(a.Requirements.Missing, "; ") + "?\n")
	}
	b.WriteString("\n" + signoff(in.From))
	return Email{Subject: subj, Body: b.String()}
}

func upper(xs []string) []string {
	out := make([]string, len(xs))
	for i, x := range xs {
		out[i] = map[string]string{AWS: "AWS", Azure: "Azure", GCP: "Google Cloud"}[x]
		if out[i] == "" {
			out[i] = x
		}
	}
	return out
}
