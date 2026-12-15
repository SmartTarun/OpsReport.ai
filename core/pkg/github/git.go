package github

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// Checkout fetches exactly commit sha from cloneURL into dir (created if
// needed) and checks it out detached. A non-empty token is sent as an HTTP
// basic-auth header through git's environment config, never in argv or the
// remote URL, so it does not show up in process listings or .git/config.
func Checkout(ctx context.Context, gitBin, cloneURL, sha, dir, token string) error {
	if gitBin == "" {
		gitBin = "git"
	}
	if !isSHA(sha) {
		return fmt.Errorf("github: checkout: %q is not a commit sha", sha)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	env := []string{"GIT_TERMINAL_PROMPT=0"}
	if token != "" {
		basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
		env = append(env, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.extraHeader",
			"GIT_CONFIG_VALUE_0=Authorization: Basic "+basic)
	}
	steps := [][]string{
		{"init", "-q"},
		{"fetch", "-q", "--depth", "1", "--no-tags", cloneURL, sha},
		{"-c", "advice.detachedHead=false", "checkout", "-q", "--detach", "FETCH_HEAD"},
	}
	for _, args := range steps {
		cmd := exec.CommandContext(ctx, gitBin, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), env...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			msg := stderr.String()
			if token != "" {
				msg = strings.ReplaceAll(msg, token, "***")
			}
			return fmt.Errorf("github: git %s: %w: %s", args[0], err, strings.TrimSpace(msg))
		}
	}
	out, err := exec.CommandContext(ctx, gitBin, "-C", dir, "rev-parse", "HEAD").Output()
	if err != nil {
		return err
	}
	if got := strings.TrimSpace(string(out)); got != sha {
		return fmt.Errorf("github: checkout: HEAD is %s, want %s", got, sha)
	}
	return nil
}
