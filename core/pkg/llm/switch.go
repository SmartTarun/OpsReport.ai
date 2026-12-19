package llm

import (
	"context"
	"errors"
	"net/http"
)

// Switch is a Provider that follows a scope's stored setting, so a change in
// settings takes effect on the next question without a restart. With no
// stored setting it uses Default (the server's configured local model), and
// with neither it reports ErrNotConfigured.
//
// When the stored provider is GitHub Copilot, Switch acts as the person in
// the request context (WithCaller): it passes their own GitHub token, and
// uses Default instead for someone who has not connected GitHub or for an
// engagement where an admin blocked Copilot.
type Switch struct {
	Store   *Store
	Scope   string
	Default Provider
	Client  *http.Client
}

// Current returns the provider in use and whether it came from settings.
func (s *Switch) Current() (Provider, bool, error) {
	if s.Store != nil {
		p, _, err := s.Store.Provider(s.scope(), s.Client)
		if err == nil {
			return p, true, nil
		}
		if err != ErrNotConfigured {
			return nil, true, err
		}
	}
	if s.Default == nil {
		return nil, false, ErrNotConfigured
	}
	return s.Default, false, nil
}

// For returns the provider that answers this request, and the context to
// call it with.
func (s *Switch) For(ctx context.Context) (Provider, context.Context, error) {
	p, _, err := s.Current()
	if err != nil {
		return nil, ctx, err
	}
	if _, ok := p.(Copilot); !ok {
		return p, ctx, nil
	}
	c := CallerFrom(ctx)
	why := error(nil)
	switch {
	case s.Store.CopilotBlocked(c.Engagement):
		why = ErrCopilotBlocked
	default:
		tok, err := s.Store.GitHubToken(c.Login)
		if err != nil {
			why = err
		} else if tok == "" {
			why = ErrGitHubNotConnected
		} else {
			return p, withGitHubToken(ctx, tok), nil
		}
	}
	if s.Default != nil {
		return fallback{s.Default, why}, ctx, nil
	}
	return nil, ctx, why
}

// fallback is the local model standing in for Copilot, saying why.
type fallback struct {
	Provider
	why error
}

func (f fallback) Describe() string {
	d := ""
	if x, ok := f.Provider.(Describer); ok {
		d = x.Describe()
	}
	reason := "you have not connected GitHub"
	if errors.Is(f.why, ErrCopilotBlocked) {
		reason = "an admin turned GitHub Copilot off for this engagement"
	}
	if d == "" {
		return "Local model, because " + reason
	}
	return d + " (instead of GitHub Copilot, because " + reason + ")"
}

func (s *Switch) scope() string {
	if s.Scope == "" {
		return "default"
	}
	return s.Scope
}

// Name is the current model name.
func (s *Switch) Name() string {
	if p, _, err := s.Current(); err == nil {
		return p.Name()
	}
	return ""
}

// NameFor is the model that answers this request.
func (s *Switch) NameFor(ctx context.Context) string {
	if p, _, err := s.For(ctx); err == nil {
		return p.Name()
	}
	return s.Name()
}

// Describe says where data goes for the current provider.
func (s *Switch) Describe() string {
	if p, _, err := s.Current(); err == nil {
		if d, ok := p.(Describer); ok {
			return d.Describe()
		}
	}
	return ""
}

// DescribeFor says where data goes for this request.
func (s *Switch) DescribeFor(ctx context.Context) string {
	if p, _, err := s.For(ctx); err == nil {
		if d, ok := p.(Describer); ok {
			return d.Describe()
		}
	}
	return s.Describe()
}

// Ready reports whether the provider for this request can answer.
func (s *Switch) Ready(ctx context.Context) error {
	p, ctx, err := s.For(ctx)
	if err != nil {
		return err
	}
	return p.Ready(ctx)
}

// Chat asks the provider for this request.
func (s *Switch) Chat(ctx context.Context, msgs []ChatMessage) (string, error) {
	p, ctx, err := s.For(ctx)
	if err != nil {
		return "", err
	}
	return p.Chat(ctx, msgs)
}

// ContextNamer is implemented by providers whose model depends on who asks.
type ContextNamer interface {
	NameFor(ctx context.Context) string
	DescribeFor(ctx context.Context) string
}

// ModelName is the name of the model that answers this request.
func ModelName(ctx context.Context, p Provider) string {
	if p == nil {
		return ""
	}
	if n, ok := p.(ContextNamer); ok {
		return n.NameFor(ctx)
	}
	return p.Name()
}

// Description says where data goes for this request ("" when unknown).
func Description(ctx context.Context, p Provider) string {
	if n, ok := p.(ContextNamer); ok {
		return n.DescribeFor(ctx)
	}
	if d, ok := p.(Describer); ok {
		return d.Describe()
	}
	return ""
}

// KeepsDataLocal reports whether prompts sent to p for this request stay on
// the customer's machine: only a local Ollama does. Callers use it to decide
// whether customer data (not just schema) may go into a prompt.
func KeepsDataLocal(ctx context.Context, p Provider) bool {
	switch v := p.(type) {
	case nil:
		return false
	case *Switch:
		q, ctx, err := v.For(ctx)
		if err != nil {
			return false
		}
		return KeepsDataLocal(ctx, q)
	case fallback:
		return KeepsDataLocal(ctx, v.Provider)
	case Ollama:
		return v.Local()
	case *Ollama:
		return v != nil && v.Local()
	}
	return false
}
