package cloudagent

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/agents"
)

// AgentName is the cloud agent's name in the agent registry.
const AgentName = "cloud"

// Answer is a reply to a question about an engagement's documents.
type Answer struct {
	Answer  string       `json:"answer"`
	Sources []agents.Hit `json:"sources"`
	Model   string       `json:"model,omitempty"`
}

// Ask answers a question from the engagement's documents (RAG) and the
// agent's notes for that engagement. Without a model it returns the best
// passages so a person can read the answer themselves.
func (a *Agent) Ask(ctx context.Context, scope, question string) (Answer, error) {
	if strings.TrimSpace(question) == "" {
		return Answer{}, fmt.Errorf("%w: ask a question", ErrInput)
	}
	out := Answer{Sources: []agents.Hit{}}
	if a.Index != nil {
		hits, err := a.Index.Search(ctx, scope, question, 5)
		if err != nil {
			return out, err
		}
		out.Sources = hits
	}
	var notes []string
	if a.Memory != nil && scope != "" {
		notes, _ = a.Memory.Recall(ctx, scope, 10)
	}
	if len(out.Sources) == 0 && len(notes) == 0 {
		out.Answer = "I found nothing about that in this engagement's documents."
		return out, nil
	}
	sys := "You answer questions about one customer engagement for a cloud consultant. Use only the sources and notes given. Cite sources as [S1], [S2]. If they do not answer the question, say so. Be brief."
	user := "Question: " + question + "\n\nSources:\n" + agents.Context(out.Sources)
	if len(notes) > 0 {
		user += "Notes the team asked you to remember:\n- " + strings.Join(notes, "\n- ")
	}
	if text, model := a.chat(ctx, sys, user); text != "" {
		out.Answer, out.Model = strings.TrimSpace(text), model
		return out, nil
	}
	var b strings.Builder
	b.WriteString("No model is answering right now, so here are the most relevant passages:")
	for _, h := range out.Sources {
		fmt.Fprintf(&b, "\n[%s] %s: %s", h.Label, h.Doc, clip(h.Text, 300))
	}
	out.Answer = b.String()
	return out, nil
}

// docInput is a document passed to a skill, as text or base64 file bytes.
type docInput struct {
	Name   string `json:"name"`
	Text   string `json:"text,omitempty"`
	Base64 string `json:"base64,omitempty"`
	Refine bool   `json:"refine,omitempty"` // let the model fill gaps
}

func (d docInput) extract(ctx context.Context, a *Agent) (Requirements, string, error) {
	var req Requirements
	var text string
	switch {
	case d.Text != "":
		text = d.Text
		req = ExtractRequirements(d.Name, text)
	case d.Base64 != "":
		raw, err := base64.StdEncoding.DecodeString(d.Base64)
		if err != nil {
			return req, "", fmt.Errorf("%w: base64: %v", ErrInput, err)
		}
		if req, text, err = ExtractDocument(d.Name, raw); err != nil {
			return req, "", err
		}
	default:
		return req, "", fmt.Errorf("%w: give the document as text or base64", ErrInput)
	}
	if d.Refine {
		req = a.RefineRequirements(ctx, req, text)
	}
	return req, text, nil
}

// Card describes the cloud agent's skills for the agent registry.
func (a *Agent) Card() agents.Card {
	return agents.Card{
		Name:        AgentName,
		Description: "Cloud agent: security, vulnerability, cost and anomaly reviews of AWS, Azure and GCP from Terraform, and hosting advice from a BRD.",
		Edition:     "community",
		Skills: []agents.Skill{
			{Name: "cloud.scan", Description: "Review Terraform plans or state, metrics and scanner output for security, vulnerabilities, cost and anomalies.", Input: map[string]string{"plans": "workspace -> terraform show -json", "usage": "address -> utilisation", "series": "metric series", "scanners": "Trivy/Grype/SARIF reports", "environment": "{name, production}"}, Output: "Report",
				Run: func(ctx context.Context, c agents.Call) (any, error) {
					var in ScanInput
					if err := c.Decode(&in); err != nil {
						return nil, err
					}
					in.Scope = c.Scope
					return a.Scan(ctx, in, c.Actor)
				}},
			{Name: "cloud.vulns", Description: "Vulnerability report for a scan: open vulnerabilities by severity, SLA due dates and overdue items, and the upgrades that close the most.", Input: map[string]string{"report": "Report from cloud.scan", "sla": "days per severity (default 7/30/90/180)"}, Output: "VulnReport",
				Run: func(ctx context.Context, c agents.Call) (any, error) {
					var in struct {
						Report Report  `json:"report"`
						SLA    VulnSLA `json:"sla"`
					}
					if err := c.Decode(&in); err != nil {
						return nil, err
					}
					if in.Report.Scope != "" && in.Report.Scope != c.Scope {
						return nil, ErrScope
					}
					return a.VulnerabilityReport(ctx, in.Report, in.SLA)
				}},
			{Name: "cloud.extract", Description: "Extract hosting requirements (load, availability, regions, compliance, budget, stack) from a BRD or SOW: PDF, DOCX, Markdown or text.", Input: map[string]string{"name": "file name", "text": "plain text", "base64": "file bytes", "refine": "let the model fill gaps"}, Output: "Requirements",
				Run: func(ctx context.Context, c agents.Call) (any, error) {
					var d docInput
					if err := c.Decode(&d); err != nil {
						return nil, err
					}
					req, text, err := d.extract(ctx, a)
					if err == nil && a.Index != nil && c.Scope != "" && d.Name != "" {
						_, _ = a.Index.Add(ctx, c.Scope, d.Name, text)
					}
					return req, err
				}},
			{Name: "cloud.advise", Description: "Recommend the best cloud, architecture and region for a BRD, with monthly estimates for AWS, Azure and GCP and ways to save.", Input: map[string]string{"document": "as for cloud.extract", "requirements": "or already extracted requirements"}, Output: "Advice",
				Run: func(ctx context.Context, c agents.Call) (any, error) {
					var in struct {
						Document     *docInput     `json:"document"`
						Requirements *Requirements `json:"requirements"`
					}
					if err := c.Decode(&in); err != nil {
						return nil, err
					}
					var req Requirements
					switch {
					case in.Requirements != nil:
						req = *in.Requirements
					case in.Document != nil:
						out, err := c.Handoff(ctx, "cloud.extract", "advice needs the requirements", in.Document)
						if err != nil {
							return nil, err
						}
						if err := jsonUnmarshal(out, &req); err != nil {
							return nil, err
						}
					default:
						return nil, fmt.Errorf("%w: give a document or requirements", ErrInput)
					}
					adv := a.Advise(ctx, req, nil)
					if a.Memory != nil && c.Scope != "" {
						_, _, _ = a.Memory.Remember(ctx, c.Scope, KindAdvice, "", c.Actor, adv)
					}
					return adv, nil
				}},
			{Name: "cloud.email", Description: "Draft an email to the customer about a scan or a hosting recommendation. Never sends it.", Input: map[string]string{"kind": "scan | hosting", "report": "Report", "advice": "Advice", "to": "name", "from": "name", "tone": "executive | technical"}, Output: "Email",
				Run: func(ctx context.Context, c agents.Call) (any, error) {
					var in EmailRequest
					if err := c.Decode(&in); err != nil {
						return nil, err
					}
					in.Scope = c.Scope
					return a.DraftEmail(ctx, in, c.Actor)
				}},
			{Name: "cloud.ask", Description: "Answer a question from the engagement's documents (RAG) and the agent's notes, citing sources.", Input: map[string]string{"question": "text"}, Output: "Answer",
				Run: func(ctx context.Context, c agents.Call) (any, error) {
					var in struct {
						Question string `json:"question"`
					}
					if err := c.Decode(&in); err != nil {
						return nil, err
					}
					return a.Ask(ctx, c.Scope, in.Question)
				}},
			{Name: "cloud.remember", Description: "Remember a note for this engagement (for example \"prod must stay in eu-west-2\").", Input: map[string]string{"text": "note", "tags": "optional"}, Output: "Entry",
				Run: func(ctx context.Context, c agents.Call) (any, error) {
					var n Note
					if err := c.Decode(&n); err != nil {
						return nil, err
					}
					if a.Memory == nil {
						return nil, fmt.Errorf("%w: memory is not configured", ErrInput)
					}
					if strings.TrimSpace(n.Text) == "" {
						return nil, fmt.Errorf("%w: a note needs text", ErrInput)
					}
					e, _, err := a.Memory.Remember(ctx, c.Scope, KindNote, "", c.Actor, n)
					return e, err
				}},
		},
	}
}
