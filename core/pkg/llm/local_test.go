package llm

import (
	"context"
	"testing"
)

func TestKeepsDataLocal(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name string
		p    Provider
		want bool
	}{
		{"nil", nil, false},
		{"default ollama", Ollama{Model: "m"}, true},
		{"ollama on 127.0.0.1", Ollama{URL: "http://127.0.0.1:11434", Model: "m"}, true},
		{"ollama in compose", Ollama{URL: "http://ollama:11434", Model: "m"}, true},
		{"ollama elsewhere", Ollama{URL: "https://gpu.example.com", Model: "m"}, false},
		{"switch with local default", &Switch{Default: Ollama{Model: "m"}}, true},
		{"switch with remote default", &Switch{Default: Ollama{URL: "https://gpu.example.com", Model: "m"}}, false},
		{"switch with nothing", &Switch{}, false},
		{"fallback to local", fallback{Provider: Ollama{Model: "m"}}, true},
		{"copilot", Copilot{}, false},
	}
	for _, c := range cases {
		if got := KeepsDataLocal(ctx, c.p); got != c.want {
			t.Errorf("%s: KeepsDataLocal = %v, want %v", c.name, got, c.want)
		}
	}
}
