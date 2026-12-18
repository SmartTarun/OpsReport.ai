package assistant

import (
	"context"
	"errors"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/engagements"
)

type fixedLLM struct {
	reply string
	err   error
}

func (f fixedLLM) Chat(context.Context, []ChatMessage) (string, error) { return f.reply, f.err }
func (f fixedLLM) Name() string                                        { return "fixed" }
func (f fixedLLM) Ready(context.Context) error                         { return nil }

func TestDeckNotes(t *testing.T) {
	out := []engagements.SlideOutline{{Title: "A", Notes: "draft a"}, {Title: "B", Notes: "draft b"}}
	e := engagements.Engagement{Name: "Store", Customer: "Acme"}
	if got, ok := (&Assistant{}).DeckNotes(context.Background(), e, out); ok || got[0].Notes != "draft a" {
		t.Fatal("offline should keep drafts")
	}
	a := &Assistant{LLM: fixedLLM{reply: "1. [A] Say hello.\n2. Then the numbers."}}
	got, ok := a.DeckNotes(context.Background(), e, out)
	if !ok || got[0].Notes != "Say hello." || got[1].Notes != "Then the numbers." {
		t.Fatalf("%+v", got)
	}
	a.LLM = fixedLLM{reply: "1. only one"}
	if got, ok := a.DeckNotes(context.Background(), e, out); ok || got[1].Notes != "draft b" {
		t.Fatal("short reply should keep drafts")
	}
	a.LLM = fixedLLM{err: errors.New("down")}
	if _, ok := a.DeckNotes(context.Background(), e, out); ok {
		t.Fatal("error should keep drafts")
	}
}
