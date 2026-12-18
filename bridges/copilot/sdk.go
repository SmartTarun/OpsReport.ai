package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	copilot "github.com/microsoft/copilot-sdk/go/v2"
)

// sdkAsker runs questions through the GitHub Copilot SDK. One Copilot
// runtime serves everyone in multi-user ("empty") mode: each question is its
// own session, authenticated with that person's token, with no tools.
type sdkAsker struct {
	client *copilot.Client
	once   sync.Once
	err    error
}

func newSDKAsker(dataDir, runtimePath string) *sdkAsker {
	rt := copilot.SpawnedStdioConnection{BaseDirectory: dataDir, Path: runtimePath}
	f := false
	return &sdkAsker{client: copilot.NewClient(&copilot.ClientOptions{
		Mode:    copilot.ModeEmpty,
		Runtime: rt,
		// Never fall back to a signed-in user or a token in the environment:
		// every session runs as the person who asked.
		GitHub:        copilot.ClientGitHubOptions{UseLoggedInUser: &f},
		ClientInfo:    &copilot.ClientInfo{ApplicationName: "Ops-release.ai", IntegrationName: "copilot-bridge"},
		Observability: copilot.ClientObservabilityOptions{LogLevel: "error"},
	})}
}

func (s *sdkAsker) start(ctx context.Context) error {
	s.once.Do(func() { s.err = s.client.Start(ctx) })
	return s.err
}

func (s *sdkAsker) Healthy(ctx context.Context) error {
	if err := s.start(ctx); err != nil {
		return fmt.Errorf("the Copilot runtime did not start (set COPILOT_CLI_PATH to an installed Copilot CLI): %w", err)
	}
	return nil
}

func (s *sdkAsker) Stop() error { return s.client.Stop() }

func (s *sdkAsker) Ask(ctx context.Context, token, model, system, prompt string) (string, error) {
	if err := s.Healthy(ctx); err != nil {
		return "", err
	}
	opts := &copilot.CreateSessionOptions{
		Model:      model,
		ClientName: "opsrelease",
		GitHub:     copilot.SessionGitHubOptions{Token: token},
		Tools:      copilot.SessionToolOptions{AvailableTools: []string{}}, // answer only: no tools, files or shell
	}
	if strings.TrimSpace(system) != "" {
		opts.SystemMessage = &copilot.SystemMessageConfig{Mode: "append", Content: system}
	}
	sess, err := s.client.CreateSession(ctx, opts)
	if err != nil {
		return "", classify(err)
	}
	defer sess.Disconnect()
	ev, err := sess.SendAndWait(ctx, copilot.MessageOptions{Prompt: prompt})
	if err != nil {
		return "", classify(err)
	}
	if ev != nil {
		if d, ok := ev.Data.(*copilot.AssistantMessageData); ok && strings.TrimSpace(d.Content) != "" {
			return strings.TrimSpace(d.Content), nil
		}
	}
	return "", errors.New("Copilot returned no answer")
}

// classify turns sign-in and licence failures into errAuth.
func classify(err error) error {
	s := strings.ToLower(err.Error())
	for _, w := range []string{"unauthorized", "401", "403", "not authorized", "authentication", "no copilot", "copilot access", "subscription", "token"} {
		if strings.Contains(s, w) {
			return fmt.Errorf("%w (%v)", errAuth, err)
		}
	}
	return err
}
