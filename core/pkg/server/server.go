// Package server is the Ops-release.ai HTTP surface: GitHub login, the GitHub
// webhook that turns pushes into releases, the run/health API used by the
// release canvas, and Prometheus metrics.
//
//	GET  /                 sign-in page, or the console when signed in
//	GET  /runs             probes and pipeline runs        (session)
//	GET  /auth/login       start "Sign in with GitHub"
//	GET  /auth/callback    OAuth callback
//	GET  /auth/oidc/login  single sign-on (OpenID Connect); /auth/oidc/callback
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
//	GET  /api/connectors, /api/connections[/{id}[/schemas|/tables|/columns]]
//	POST /api/connections[/test|/{id}/test|/{id}/query], PUT|DELETE /api/connections/{id}
//	/git/{owner}/{name}.git                Git smart HTTP (basic auth: user + token)
package server

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"net/http"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/assistant"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/codeagent"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/connectors"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/connectors/ask"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/engagements"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/ghlogin"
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
	// MetricsToken, when set, lets a scraper read /metrics with
	// "Authorization: Bearer <token>". Otherwise /metrics needs a sign-in:
	// its labels name customer repositories and health checks.
	MetricsToken string
	Engine       *pipeline.Engine
	Monitor      *monitor.Monitor

	Lifecycle  *lifecycle.Service // environments, promotions, approvals (nil = off)
	Repos      *gitserver.Server  // built-in Git hosting (nil = off)
	Tokens     *gitserver.Tokens  // personal access tokens for Git over HTTP
	GitBackend string             // path of git-http-backend; default from git --exec-path

	Modules     *modules.Catalog // predefined module catalog (nil = off)
	ModulesRepo string           // its hosted repository, e.g. "platform/modules"

	Graph     *graph.Store      // release graph read model (nil = off)
	GraphSync *graphsync.Syncer // indexer behind POST /api/graph/sync

	Engagements   *engagements.Service // FDE workspace: customer engagements (nil = off)
	Assistant     *assistant.Assistant // engagement assistant (nil = off)
	Connections   *connectors.Service  // customers' databases, read-only (nil = off)
	DataAssistant *ask.Assistant       // questions, tiles and notes about a connection's data (nil = no model)
	Reindex       func()               // asks the graph indexer for a pass (optional)

	AISettings *llm.Store  // which model answers, with its key (nil = off)
	AIDefault  *llm.Config // the model used when nothing is saved (nil = none), for the form
	// GitHub sign-in for GitHub Copilot: each person connects their own
	// account. Device is nil when no GitHub app is set up; people can still
	// paste a fine-grained token. GitHubAPI defaults to https://api.github.com.
	GitHubDevice *ghlogin.Device
	// SSOName is the single sign-on provider shown on the sign-in button
	// ("Microsoft", "Okta", "Keycloak"); "" says "your company account".
	SSOName   string
	GitHubAPI string
	Agent     *codeagent.Engine // coding agent in the repository editor (nil = off)
	Proposals *codeagent.Store  // agent changes waiting for a signed sign-off
	// CloudAgent is the cloud agent (security, cost, anomalies, hosting
	// advice) and the registry of specialist agents (zero value = off).
	CloudAgent CloudAgentOptions

	Roles Roles // customer and admin accounts; everyone else is on the delivery team
}

const maxWebhookBody = 25 << 20 // GitHub caps payloads at 25 MB

// Handler builds the HTTP handler.
func Handler(o Options) http.Handler {
	mux := http.NewServeMux()
	a := o.Auth
	mux.HandleFunc("GET /auth/login", a.Login)
	mux.HandleFunc("GET /auth/callback", a.Callback)
	mux.HandleFunc("GET /auth/oidc/login", a.OIDCLogin)
	mux.HandleFunc("GET /auth/oidc/callback", a.OIDCCallback)
	mux.HandleFunc("POST /auth/logout", a.Logout)
	mux.HandleFunc("POST /webhooks/github", o.webhook)
	mux.Handle("GET /api/me", a.Require(http.HandlerFunc(a.Me)))
	mux.Handle("GET /api/runs", a.Require(o.guard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeRedacted(w, http.StatusOK, o.Engine.Store().List())
	}))))
	mux.Handle("GET /api/pipeline/locks", a.Require(o.guard(http.HandlerFunc(o.locks))))
	mux.Handle("GET /api/runs/{id}", a.Require(o.guard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		run, ok := o.Engine.Store().Get(r.PathValue("id"))
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such run"})
			return
		}
		writeRedacted(w, http.StatusOK, run)
	}))))
	mux.Handle("GET /api/health", a.Require(http.HandlerFunc(o.health)))
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok\n") })
	metrics := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		_ = o.Engine.Metrics().WritePrometheus(w)
	})
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		if t := o.MetricsToken; t != "" && subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+t)) == 1 {
			metrics(w, r)
			return
		}
		a.Require(metrics).ServeHTTP(w, r)
	})
	o.registerConsole(mux)
	o.registerGraph(mux)
	o.registerPipelines(mux)
	o.registerEngagements(mux)
	o.registerDashboard(mux)
	o.registerAISettings(mux)
	o.registerCopilot(mux)
	o.registerRBAC(mux)
	o.registerPermissions(mux)
	o.registerAgent(mux)
	o.registerCloudAgent(mux)
	o.registerConnections(mux)
	mux.HandleFunc("GET /{$}", o.landing)
	mux.HandleFunc("GET /runs", o.runsPage)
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

// The start page (signed out) and the runs page, in the console's look.
var page = template.Must(template.New("p").Parse(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Ops-release.ai</title>
<style>*{box-sizing:border-box}body{font:14px/1.45 system-ui,-apple-system,Segoe UI,Roboto,sans-serif;margin:0;background:#f6f7f9;color:#1b1f24}a{color:#3b5bdb}
header{background:#141a26;color:#fff;display:flex;align-items:center;gap:18px;padding:0 20px;height:52px}header b{font-size:16px}header b span{color:#8ea6ff}header a{color:#c9d1dc;text-decoration:none}header .who{margin-left:auto;color:#c9d1dc}
main{padding:22px clamp(20px,2.5vw,60px) 60px}h1{font-size:20px;margin:0 0 12px}h2{font-size:14px;margin:0 0 6px}.card{background:#fff;border:1px solid #e3e7ec;border-radius:10px;padding:16px;margin-bottom:14px;overflow-x:auto}
.signin{max-width:400px;margin:12vh auto 0;padding:28px;text-align:center}.signin p{color:#5f6b7a;margin:0 0 20px}.btn{display:block;background:#3b5bdb;color:#fff;border-radius:7px;padding:10px 14px;text-decoration:none;font-weight:600}
table{width:100%;border-collapse:collapse}td,th{padding:8px 10px;border-bottom:1px solid #e3e7ec;text-align:left;vertical-align:top}th{color:#5f6b7a;font-size:12px}
.succeeded{color:#137333}.blocked,.rolled_back{color:#a05a00}.failed,.rollback_failed{color:#c5221f}code{font-size:12px}</style></head><body>
<header><b>Ops-release<span>.ai</span></b>{{if .Login}}<a href="/console/">Back to the console</a><span class="who">{{.Login}}</span>{{end}}</header><main>
{{if not .Login}}<div class="card signin"><h1>Sign in to Ops-release.ai</h1><p>Take a customer engagement from signed scope to an audited go-live.</p>{{if .SSO}}<a class="btn" href="/auth/oidc/login">Sign in with {{.SSO}}</a>{{if .GitHub}}<p class="small"><a href="/auth/login?with=github">Or sign in with GitHub</a></p>{{end}}{{else}}<a class="btn" href="/auth/login">Sign in with GitHub</a>{{end}}</div>{{else}}
<h1>Runs</h1><div class="card"><h2>Probes</h2><p>Live health: {{if .Healthy}}<b class="succeeded">healthy</b>{{else}}<b class="failed">not healthy</b>{{end}}</p>
<table><tr><th>Probe</th><th>Type</th><th>OK</th><th>Detail</th></tr>
{{range .Probes}}<tr><td>{{.Probe}}</td><td>{{.Type}}</td><td>{{.OK}}</td><td>{{.Detail}}</td></tr>{{end}}</table></div>
<div class="card"><h2>Runs</h2><table><tr><th>Run</th><th>Repo</th><th>Commit</th><th>Status</th><th>Reason</th></tr>
{{range .Runs}}<tr><td><a href="/api/runs/{{.ID}}">{{.ID}}</a></td><td>{{.Repo}}</td><td><code>{{printf "%.12s" .Commit}}</code></td><td class="{{.Status}}">{{.Status}}</td><td>{{.Reason}}</td></tr>{{end}}</table></div>{{end}}
</main></body></html>`))

type pageData struct {
	Login   string
	SSO     string // the single sign-on provider's name, when set up
	GitHub  bool
	Healthy bool
	Probes  []monitor.Result
	Runs    []pipeline.Run
}

func renderPage(w http.ResponseWriter, d pageData) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store") // depends on the session
	_ = page.Execute(w, d)
}

// landing sends signed-in users to the console and offers sign-in otherwise.
func (o Options) landing(w http.ResponseWriter, r *http.Request) {
	if _, err := o.Auth.FromRequest(r); err == nil {
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, "/console/", http.StatusFound)
		return
	}
	d := pageData{GitHub: o.Auth.GitHubEnabled()}
	if o.Auth.OIDC != nil {
		d.SSO = o.SSOName
		if d.SSO == "" {
			d.SSO = "your company account"
		}
	}
	renderPage(w, d)
}

// runsPage lists probes and pipeline runs.
func (o Options) runsPage(w http.ResponseWriter, r *http.Request) {
	id, err := o.Auth.FromRequest(r)
	if err != nil {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	if o.Roles.Customer(id.Login) { // runs are for the delivery team
		http.Redirect(w, r, "/console/", http.StatusFound)
		return
	}
	d := pageData{Login: id.Login, Runs: o.Engine.Store().List()}
	if o.Monitor != nil {
		d.Healthy, d.Probes = o.Monitor.Healthy(), o.Monitor.Last()
	}
	renderPage(w, d)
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
