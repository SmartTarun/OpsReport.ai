// Package assistant is the FDE engagement assistant. It answers questions
// about one customer engagement from its documents, business requirements and
// the live delivery record (releases, approvals, policy and cost results),
// and drafts deliverables (a pipeline file, a go-live plan) for signed
// sign-off. By default it runs on a local model through Ollama, so no data
// leaves the machine and there is no per-token cost; a workspace can instead
// plug in its own provider (Claude, OpenAI, Azure OpenAI, Gemini, Bedrock,
// Mistral, GitHub Copilot or any OpenAI-compatible endpoint) through package llm. With no
// model available it still answers from search and live facts ("offline").
//
// The assistant is read-only: it never changes infrastructure, approvals or
// requirements. Anything it drafts is stored as a draft deliverable that a
// person must sign off before it can be committed to a repository.
package assistant

import (
	"context"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/llm"
)

// ChatMessage is one message sent to a model.
type ChatMessage = llm.ChatMessage

// Provider is a chat model.
type Provider = llm.Provider

// Ollama is the local model provider.
type Ollama = llm.Ollama

// ErrModelMissing means Ollama is running but the model is not pulled.
var ErrModelMissing = llm.ErrModelMissing

// modelName is the model that answers this request.
func modelName(ctx context.Context, p Provider) string { return llm.ModelName(ctx, p) }
