// Package server is the Oprelease HTTP surface: GitHub login, the GitHub
// webhook that turns pushes into releases, the run/health API used by the
// release canvas, and Prometheus metrics.
//
//	GET  /                 dashboard (sign-in link when signed out)
//	GET  /auth/login       start "Sign in with GitHub"
//	GET  /auth/callback    OAuth callback
//	POST /auth/logout
//	POST /webhooks/github  push -> release run (HMAC-verified, delivery-deduplicated)
//	GET  /api/me           signed-in user                  (session)
//	GET  /api/runs         runs, newest first              (session)
//	GET  /api/runs/{id}    one run                         (session)
//	GET  /api/health       live probe results, known-good  (session)
//	GET  /healthz          liveness
//	GET  /metrics          Prometheus text format
//
// Console (session; POST/DELETE need JSON and X-Requested-With: oprelease):
//
//	GET  /console/                         console UI
//	GET  /api/environments|overview|releases|approvals|audit
//	GET  /api/releases/{id}                release with deployments
//	POST /api/releases/{id}/promote        {"environment":"qa"}
//	POST /api/deployments/{id}/decision    {"decision":"approve|reject","comment":""}
//	GET  /api/deployments/{id}/approvals   envelopes, re-verified
//	GET  /api/repos, POST /api/repos       hosted repositories
//	GET  /api/repos/{owner}/{name}[/tree|/blob]
//	GET|POST /api/tokens, DELETE /api/tokens/{id}
//	/git/{owner}/{name}.git                Git smart HTTP (basic auth: user + token)
package server

import (
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"net/http"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/assistant"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/codeagent"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/engagements"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/github"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/gitserver"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/graph"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/graphsync"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/lifecycle"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/llm"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/modules"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/monitor"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/pipeline"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/webauth"
)

// Options configures the handler.
type Options struct {
	Auth          *webauth.Authenticator
	WebhookSecret []byte
	Engine        *pipeline.Engine
	Monitor       *monitor.Monitor

	Lifecycle  *lifecycle.Service // environments, promotions, approvals (nil = off)
	Repos      *gitserver.Server  // built-in Git hosting (nil = off)
	Tokens     *gitserver.Tokens  // personal access tokens for Git over HTTP
	GitBackend string             // path of git-http-backend; default from git --exec-path

	Modules     *modules.Catalog // predefined module catalog (nil = off)
	ModulesRepo string           // its hosted repository, e.g. "platform/modules"

	Graph     *graph.Store      // release graph read model (nil = off)
	GraphSync *graphsync.Syncer // indexer behind POST /api/graph/sync

	Engagements *engagements.Service // FDE workspace: customer engagements (nil = off)
	Assistant   *assistant.Assistant // engagement assistant (nil = off)
	Reindex     func()               // asks the graph indexer for a pass (optional)

	AISettings *llm.Store        // which model answers, with its key (nil = off)
	AIDefault  *llm.Config       // the model used when nothing is saved (nil = none), for the form
	Agent      *codeagent.Engine // coding agent in the repository editor (nil = off)
	Proposals  *codeagent.Store  // agent changes waiting for a signed sign-off
}

const maxWebhookBody = 25 << 20 // GitHub caps payloads at 25 MB

// Handler builds the HTTP handler.
func Handler(o Options) http.Handler {
	mux := http.NewServeMux()
	a := o.Auth
	mux.HandleFunc("GET /auth/login", a.Login)
	mux.HandleFunc("GET /auth/callback", a.Callback)
	mux.HandleFunc("POST /auth/logout", a.Logout)
	mux.HandleFunc("POST /webhooks/github", o.webhook)
	mux.Handle("GET /api/me", a.Require(http.HandlerFunc(a.Me)))
	mux.Handle("GET /api/runs", a.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, o.Engine.Store().List())
	})))
	mux.Handle("GET /api/runs/{id}", a.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		run, ok := o.Engine.Store().Get(r.PathValue("id"))
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such run"})
			return
		}
		writeJSON(w, http.StatusOK, run)
	})))
	mux.Handle("GET /api/health", a.Require(http.HandlerFunc(o.health)))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok\n") })
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		_ = o.Engine.Metrics().WritePrometheus(w)
	})
	o.registerConsole(mux)
	o.registerGraph(mux)
	o.registerPipelines(mux)
	o.registerEngagements(mux)
	o.registerAISettings(mux)
	o.registerAgent(mux)
	mux.HandleFunc("GET /{$}", o.dashboard)
	return securityHeaders(mux)
}

func (o Options) webhook(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxWebhookBody))
	if err != nil {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "payload too large"})
		return
	}
	if err := github.VerifySignature(o.WebhookSecret, body, r.Header.Get("X-Hub-Signature-256")); err != nil {
		code := http.StatusUnauthorized
		if errors.Is(err, github.ErrNoSecret) {
			code = http.StatusServiceUnavailable
		}
		writeJSON(w, code, map[string]string{"error": err.Error()})
		return
	}
	switch r.Header.Get("X-GitHub-Event") {
	case "ping":
		writeJSON(w, http.StatusOK, map[string]string{"pong": "oprelease"})
		return
	case "push":
	default:
		w.WriteHeader(http.StatusNoContent)
		return
	}
	ev, err := github.ParsePush(body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	run, created, err := o.Engine.Submit(r.Header.Get("X-GitHub-Delivery"), ev)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	code := http.StatusAccepted
	if !created {
		code = http.StatusOK // redelivery: already handled
	}
	writeJSON(w, code, map[string]any{"runId": run.ID, "status": run.Status, "duplicate": !created})
}

func (o Options) health(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{"knownGood": o.Engine.Store().AllKnownGood()}
	if o.Monitor != nil {
		out["healthy"] = o.Monitor.Healthy()
		out["probes"] = o.Monitor.Last()
	}
	writeJSON(w, http.StatusOK, out)
}

var page = template.Must(template.New("p").Parse(`<!doctype html><html><head><meta charset="utf-8"><title>Oprelease</title>
<style>body{font:14px system-ui;margin:2rem;color:#1b1f24}table{border-collapse:collapse}td,th{padding:.3rem .7rem;border-bottom:1px solid #ddd;text-align:left}
.succeeded{color:#137333}.blocked,.rolled_back{color:#b06000}.failed,.rollback_failed{color:#c5221f}code{font-size:12px}</style></head><body>
<h1>Oprelease</h1>
{{if not .Login}}<p><a href="/auth/login">Sign in with GitHub</a></p>{{else}}
<p><a href="/console/">Open the console</a> (environments, approvals, releases, repositories)</p>
<p>Signed in as <b>{{.Login}}</b>. Live health: {{if .Healthy}}<b class="succeeded">healthy</b>{{else}}<b class="failed">not healthy</b>{{end}}</p>
<h2>Probes</h2><table><tr><th>Probe</th><th>Type</th><th>OK</th><th>Detail</th></tr>
{{range .Probes}}<tr><td>{{.Probe}}</td><td>{{.Type}}</td><td>{{.OK}}</td><td>{{.Detail}}</td></tr>{{end}}</table>
<h2>Runs</h2><table><tr><th>Run</th><th>Repo</th><th>Commit</th><th>Status</th><th>Reason</th></tr>
{{range .Runs}}<tr><td><a href="/api/runs/{{.ID}}">{{.ID}}</a></td><td>{{.Repo}}</td><td><code>{{printf "%.12s" .Commit}}</code></td><td class="{{.Status}}">{{.Status}}</td><td>{{.Reason}}</td></tr>{{end}}</table>{{end}}
</body></html>`))

func (o Options) dashboard(w http.ResponseWriter, r *http.Request) {
	data := struct {
		Login   string
		Healthy bool
		Probes  []monitor.Result
		Runs    []pipeline.Run
	}{}
	if id, err := o.Auth.FromRequest(r); err == nil {
		data.Login = id.Login
		data.Runs = o.Engine.Store().List()
		if o.Monitor != nil {
			data.Healthy, data.Probes = o.Monitor.Healthy(), o.Monitor.Last()
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = page.Execute(w, data)
}

func securityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self' data:; worker-src 'self' blob:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'")
		h.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}
