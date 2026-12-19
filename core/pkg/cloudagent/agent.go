package cloudagent

import (
	"context"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/agents"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/cost"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/llm"
)

// Agent is the cloud agent. The zero value works: built-in rules and prices,
// no model (deterministic text), no memory.
type Agent struct {
	Prices *cost.Table    // nil: built-in list prices
	Rules  []SecurityRule // nil: DefaultSecurityRules
	LLM    llm.Provider   // explains and drafts; nil or not ready: templates
	Memory *Memory        // per-engagement memory in SQLite; nil: none
	Index  *agents.Index  // engagement documents for retrieval (RAG); nil: none
	Now    func() time.Time
}

func (a *Agent) prices() *cost.Table {
	if a.Prices != nil {
		return a.Prices
	}
	return cost.Default()
}

func (a *Agent) rules() []SecurityRule {
	if a.Rules != nil {
		return a.Rules
	}
	return DefaultSecurityRules()
}

func (a *Agent) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

// Status says which model answers, for the line shown next to every answer.
type Status struct {
	Mode   string `json:"mode"` // model | offline
	Model  string `json:"model,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// Status reports whether a model is answering.
func (a *Agent) Status(ctx context.Context) Status {
	if a.LLM == nil {
		return Status{Mode: "offline", Detail: "no model configured: checks run, text comes from templates"}
	}
	if err := a.LLM.Ready(ctx); err != nil {
		return Status{Mode: "offline", Model: llm.ModelName(ctx, a.LLM), Detail: err.Error()}
	}
	return Status{Mode: "model", Model: llm.ModelName(ctx, a.LLM), Detail: llm.Description(ctx, a.LLM)}
}

func (a *Agent) ready(ctx context.Context) bool { return a.LLM != nil && a.LLM.Ready(ctx) == nil }

// chat asks the model, returning "" when no model can answer (callers then
// use their template).
func (a *Agent) chat(ctx context.Context, system, user string) (string, string) {
	if !a.ready(ctx) {
		return "", ""
	}
	out, err := a.LLM.Chat(ctx, []llm.ChatMessage{{Role: "system", Content: system}, {Role: "user", Content: user}})
	if err != nil {
		return "", ""
	}
	return out, llm.ModelName(ctx, a.LLM)
}
