package llm

import (
	"context"
	"net/http"
)

// Switch is a Provider that follows a scope's stored setting, so a change in
// settings takes effect on the next question without a restart. With no
// stored setting it uses Default (the server's configured local model), and
// with neither it reports ErrNotConfigured.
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

// Describe says where data goes for the current provider.
func (s *Switch) Describe() string {
	if p, _, err := s.Current(); err == nil {
		if d, ok := p.(Describer); ok {
			return d.Describe()
		}
	}
	return ""
}

// Ready reports whether the current provider can answer.
func (s *Switch) Ready(ctx context.Context) error {
	p, _, err := s.Current()
	if err != nil {
		return err
	}
	return p.Ready(ctx)
}

// Chat asks the current provider.
func (s *Switch) Chat(ctx context.Context, msgs []ChatMessage) (string, error) {
	p, _, err := s.Current()
	if err != nil {
		return "", err
	}
	return p.Chat(ctx, msgs)
}
