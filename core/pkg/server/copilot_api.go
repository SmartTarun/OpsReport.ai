package server

import (
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/ghlogin"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/llm"
)

// pendingDevice is a device sign-in waiting for the person to approve it.
type pendingDevice struct {
	code    ghlogin.Code
	expires time.Time
	next    time.Time // GitHub asks clients not to poll faster than the interval
}

// registerCopilot serves "Your GitHub Copilot": each person connects their
// own GitHub account, and admins can turn Copilot off per engagement. Tokens
// are stored encrypted and never returned.
func (o Options) registerCopilot(mux *http.ServeMux) {
	st := o.AISettings
	if st == nil {
		return
	}
	api := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, o.Auth.Require(o.guard(jsonOnly(h)))) }
	var mu sync.Mutex
	pending := map[string]*pendingDevice{}

	status := func(w http.ResponseWriter, r *http.Request) {
		who := login(r)
		selected := false
		if s, ok := st.Get(aiScope); ok && s.Config.Kind == llm.KindCopilot {
			selected = true
		}
		out := map[string]any{"selected": selected, "deviceSignIn": o.GitHubDevice != nil, "connection": nil,
			"blockedEngagements": st.CopilotBlockedEngagements()}
		if c, ok := st.GitHubConnectionOf(who); ok {
			out["connection"] = c
		}
		mu.Lock()
		if p := pending[who]; p != nil && time.Now().Before(p.expires) {
			out["pending"] = p.code
		}
		mu.Unlock()
		writeJSON(w, http.StatusOK, out)
	}
	connect := func(w http.ResponseWriter, r *http.Request, token, via string) {
		gh, err := ghlogin.User(r.Context(), o.GitHubAPI, token, nil)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, errBody(err.Error()))
			return
		}
		if _, err := st.ConnectGitHub(login(r), gh, token, via); err != nil {
			writeJSON(w, http.StatusInternalServerError, errBody(err.Error()))
			return
		}
		status(w, r)
	}

	api("GET /api/ai/copilot", status)
	// Paste a token: a fine-grained personal access token with the Copilot
	// Requests permission, or a user token from the customer's GitHub app.
	api("POST /api/ai/copilot/token", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Token string `json:"token"`
		}
		if !decode(w, r, &in) {
			return
		}
		if err := ghlogin.CheckTokenType(in.Token); err != nil {
			writeJSON(w, http.StatusBadRequest, errBody(err.Error()))
			return
		}
		connect(w, r, in.Token, "token")
	})
	api("POST /api/ai/copilot/device", func(w http.ResponseWriter, r *http.Request) {
		if o.GitHubDevice == nil {
			writeJSON(w, http.StatusBadRequest, errBody("GitHub sign-in is not set up on this server (OPRELEASE_GITHUB_CLIENT_ID); paste a fine-grained token instead"))
			return
		}
		code, err := o.GitHubDevice.Start(r.Context())
		if err != nil {
			writeJSON(w, http.StatusBadGateway, errBody(err.Error()))
			return
		}
		mu.Lock()
		pending[login(r)] = &pendingDevice{code: code, expires: time.Now().Add(time.Duration(code.ExpiresIn) * time.Second),
			next: time.Now().Add(time.Duration(code.Interval) * time.Second)}
		mu.Unlock()
		writeJSON(w, http.StatusOK, code)
	})
	// The page polls this while the person enters the code on GitHub.
	api("POST /api/ai/copilot/device/poll", func(w http.ResponseWriter, r *http.Request) {
		who := login(r)
		mu.Lock()
		p := pending[who]
		mu.Unlock()
		if p == nil || o.GitHubDevice == nil || time.Now().After(p.expires) {
			writeJSON(w, http.StatusOK, map[string]any{"status": "expired"})
			return
		}
		if time.Now().Before(p.next) {
			writeJSON(w, http.StatusOK, map[string]any{"status": "pending"})
			return
		}
		tok, err := o.GitHubDevice.Poll(r.Context(), p.code.DeviceCode)
		mu.Lock()
		p.next = time.Now().Add(time.Duration(p.code.Interval) * time.Second)
		if errors.Is(err, ghlogin.ErrSlowDown) {
			p.code.Interval += 5
			p.next = time.Now().Add(time.Duration(p.code.Interval) * time.Second)
		}
		mu.Unlock()
		switch {
		case errors.Is(err, ghlogin.ErrPending), errors.Is(err, ghlogin.ErrSlowDown):
			writeJSON(w, http.StatusOK, map[string]any{"status": "pending"})
			return
		case err != nil:
			mu.Lock()
			delete(pending, who)
			mu.Unlock()
			writeJSON(w, http.StatusOK, map[string]any{"status": "failed", "error": userMessage(err.Error())})
			return
		}
		mu.Lock()
		delete(pending, who)
		mu.Unlock()
		connect(w, r, tok, "device")
	})
	api("DELETE /api/ai/copilot", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		delete(pending, login(r))
		mu.Unlock()
		if err := st.DisconnectGitHub(login(r)); err != nil {
			writeJSON(w, http.StatusInternalServerError, errBody(err.Error()))
			return
		}
		status(w, r)
	})
	// Admins turn Copilot off for an engagement whose documents must stay on
	// the network; that engagement's assistant then uses the local model.
	api("PUT /api/engagements/{id}/copilot", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Blocked bool `json:"blocked"`
		}
		if !decode(w, r, &in) {
			return
		}
		id := r.PathValue("id")
		if o.Engagements != nil {
			if _, ok := o.Engagements.Get(id); !ok {
				writeJSON(w, http.StatusNotFound, errBody("no such engagement"))
				return
			}
		}
		if err := st.SetCopilotBlocked(id, in.Blocked, login(r)); err != nil {
			writeJSON(w, http.StatusInternalServerError, errBody(err.Error()))
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"engagement": id, "copilotBlocked": st.CopilotBlocked(id)})
	})
}
