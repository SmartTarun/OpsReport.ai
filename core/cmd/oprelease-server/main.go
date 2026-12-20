// Command oprelease-server runs the commit-to-infrastructure flow:
// GitHub login, push webhooks, signed release bundles, lease-locked
// terraform apply, health verification with autonomous rollback, and
// monitoring of the released AWS (or LocalStack) services.
//
// Configuration is by environment variable; see README.md.
package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/agents"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/assistant"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/awsapi"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/cloudagent"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/codeagent"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/connectors"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/connectors/ask"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/connectors/postgres"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/cost"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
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
	"github.com/SmartTarun/OpsReport.ai/core/pkg/qeagent"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/rbac"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/secretbox"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/server"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/webauth"
)

func main() {
	if err := run(); err != nil {
		log.Fatal("oprelease-server: ", err)
	}
}

func env(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

// secret reads K, or the file named by K_FILE (docker/k8s secrets).
func secret(k string) (string, error) {
	if f := os.Getenv(k + "_FILE"); f != "" {
		b, err := os.ReadFile(f)
		return strings.TrimSpace(string(b)), err
	}
	return os.Getenv(k), nil
}

// secretsKey is the key that encrypts stored provider keys: 32 bytes as
// base64 in OPRELEASE_SECRETS_KEY (or _FILE). nil means the store keeps a
// generated key next to its data.
func secretsKey() ([]byte, error) {
	v, err := secret("OPRELEASE_SECRETS_KEY")
	if err != nil || strings.TrimSpace(v) == "" {
		return nil, err
	}
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(v))
	if err != nil || len(b) != 32 {
		return nil, errors.New("OPRELEASE_SECRETS_KEY must be 32 bytes in base64 (create one with: openssl rand -base64 32)")
	}
	return b, nil
}

func readHex(path string, n int) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	b, err := hex.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(b) != n {
		return nil, fmt.Errorf("%s: expected %d hex-encoded bytes", path, n)
	}
	return b, nil
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func run() error {
	logger := log.New(os.Stderr, "", log.LstdFlags|log.LUTC)

	// Signing and trust (oprelease keygen --out keys/policy).
	keyPath := env("OPRELEASE_SIGNING_KEY", "")
	if keyPath == "" {
		return errors.New("OPRELEASE_SIGNING_KEY is required (create one with: oprelease keygen --out keys/policy)")
	}
	seed, err := readHex(keyPath, ed25519.SeedSize)
	if err != nil {
		return err
	}
	signer := dsse.NewEd25519Signer(ed25519.NewKeyFromSeed(seed))
	verifiers := []dsse.Verifier{signer.Verifier()}
	for _, p := range splitList(env("OPRELEASE_TRUST", "")) {
		pub, err := readHex(p, ed25519.PublicKeySize)
		if err != nil {
			return err
		}
		verifiers = append(verifiers, dsse.NewEd25519Verifier(ed25519.PublicKey(pub)))
	}

	// GitHub.
	whSecret, err := secret("GITHUB_WEBHOOK_SECRET")
	if err != nil || whSecret == "" {
		return errors.Join(errors.New("GITHUB_WEBHOOK_SECRET (or _FILE) is required"), err)
	}
	clientSecret, err := secret("GITHUB_CLIENT_SECRET")
	if err != nil {
		return err
	}
	apiURL := env("GITHUB_API_URL", github.DefaultAPIURL)
	var tokens github.TokenSource
	if appID := env("GITHUB_APP_ID", ""); appID != "" {
		id, _ := strconv.ParseInt(appID, 10, 64)
		inst, _ := strconv.ParseInt(env("GITHUB_APP_INSTALLATION_ID", ""), 10, 64)
		pemBytes, err := os.ReadFile(env("GITHUB_APP_PRIVATE_KEY_FILE", ""))
		if err != nil {
			return fmt.Errorf("GITHUB_APP_PRIVATE_KEY_FILE: %w", err)
		}
		key, err := github.ParseRSAPrivateKey(pemBytes)
		if err != nil {
			return err
		}
		tokens = &github.AppInstallation{AppID: id, InstallationID: inst, Key: key, APIURL: apiURL}
	} else if tok, _ := secret("GITHUB_TOKEN"); tok != "" {
		tokens = github.StaticToken(tok)
	}
	var statuses *github.Statuses
	if tokens != nil && env("OPRELEASE_REPORT_STATUS", "true") == "true" {
		statuses = &github.Statuses{APIURL: apiURL, Tokens: tokens}
	}

	sessionKey, err := secret("OPRELEASE_SESSION_KEY")
	if err != nil {
		return err
	}
	if len(sessionKey) < 32 {
		b := make([]byte, 32)
		_, _ = rand.Read(b)
		sessionKey = hex.EncodeToString(b)
		logger.Print("OPRELEASE_SESSION_KEY not set (>= 32 chars): using a random key, sessions end on restart")
	}
	baseURL := strings.TrimRight(env("OPRELEASE_BASE_URL", "http://localhost:8080"), "/")
	ssoName := ""
	auth := &webauth.Authenticator{
		OAuth: github.OAuth{ClientID: env("GITHUB_CLIENT_ID", ""), ClientSecret: clientSecret,
			BaseURL: env("GITHUB_BASE_URL", github.DefaultBaseURL), APIURL: apiURL},
		RedirectURL:   baseURL + "/auth/callback",
		AllowedLogins: splitList(env("OPRELEASE_ALLOWED_LOGINS", "")),
		SessionKey:    []byte(sessionKey),
		SecureCookies: strings.HasPrefix(baseURL, "https://"),
	}
	// Single sign-on with the customer's identity provider (Entra ID, Okta,
	// Google, Keycloak, ...). GitHub sign-in stays available when set up.
	if iss := env("OPRELEASE_OIDC_ISSUER", ""); iss != "" {
		oidcSecret, err := secret("OPRELEASE_OIDC_CLIENT_SECRET")
		if err != nil {
			return err
		}
		auth.OIDC = &webauth.OIDC{Issuer: iss, ClientID: env("OPRELEASE_OIDC_CLIENT_ID", ""), ClientSecret: oidcSecret,
			RedirectURL: baseURL + "/auth/oidc/callback", Scopes: strings.Fields(env("OPRELEASE_OIDC_SCOPES", "openid profile email")),
			LoginClaim: env("OPRELEASE_OIDC_LOGIN_CLAIM", "preferred_username"), GroupsClaim: env("OPRELEASE_OIDC_GROUPS_CLAIM", "groups"),
			AllowedGroups: splitList(env("OPRELEASE_OIDC_ALLOWED_GROUPS", "")), AllowAll: env("OPRELEASE_OIDC_ALLOW_ALL", "false") == "true"}
		if auth.OIDC.ClientID == "" {
			return errors.New("OPRELEASE_OIDC_ISSUER is set but OPRELEASE_OIDC_CLIENT_ID is not")
		}
		ssoName = env("OPRELEASE_OIDC_NAME", "")
		logger.Printf("single sign-on: %s", iss)
	}
	if len(auth.AllowedLogins) == 0 && auth.OIDC == nil {
		logger.Print("OPRELEASE_ALLOWED_LOGINS is empty: nobody can sign in")
	}

	// AWS / LocalStack.
	aws := &awsapi.Client{Endpoint: env("AWS_ENDPOINT_URL", ""), Region: env("AWS_REGION", "us-east-1"),
		Creds: awsapi.Credentials{AccessKeyID: os.Getenv("AWS_ACCESS_KEY_ID"), SecretAccessKey: os.Getenv("AWS_SECRET_ACCESS_KEY"),
			SessionToken: os.Getenv("AWS_SESSION_TOKEN")}}

	metrics := monitor.NewRegistry()
	iv, err := time.ParseDuration(env("OPRELEASE_MONITOR_INTERVAL", "15s"))
	if err != nil {
		return err
	}
	mon := &monitor.Monitor{Interval: iv, Timeout: 5 * time.Second, Metrics: metrics}
	if aws.Endpoint != "" {
		// Until the first release, watch the emulator itself.
		mon.SetProbes([]monitor.Probe{monitor.LocalStackHealth{ProbeName: "aws-services", Endpoint: aws.Endpoint,
			Services: splitList(env("OPRELEASE_LOCALSTACK_SERVICES", "s3,sqs,dynamodb"))}})
	}

	dataDir := env("OPRELEASE_DATA_DIR", "/var/lib/oprelease")
	trust := dsse.NewKeyring(verifiers...)

	// Environments and lifecycles (dev -> qa -> prod with signed approvals).
	var lc *lifecycle.Service
	if f := env("OPRELEASE_LIFECYCLE_FILE", ""); f != "" {
		cfg := lifecycle.Example()
		if f != "example" {
			if cfg, err = lifecycle.LoadConfig(f); err != nil {
				return err
			}
		}
		// OPRELEASE_APPROVERS names who may approve each environment,
		// e.g. "qa=qa-lead,release-manager;prod=qa-lead,release-manager".
		if err := applyApprovers(&cfg, env("OPRELEASE_APPROVERS", "")); err != nil {
			return err
		}
		if lc, err = lifecycle.Open(filepath.Join(dataDir, "lifecycle"), cfg, signer, trust); err != nil {
			return err
		}
	}

	// Pipeline files: the module catalog is a hosted repository (one folder
	// per module, tags "<module>/v<version>"); prices are built in unless a
	// table file is given; `run` checks need an explicit opt-in.
	modulesRepo := env("OPRELEASE_MODULES_REPO", "platform/modules")
	catalog := &modules.Catalog{Repo: filepath.Join(dataDir, "repos", filepath.FromSlash(modulesRepo)+".git"), GitBin: env("GIT_BIN", "git")}
	var prices *cost.Table
	if pf := os.Getenv("OPRELEASE_PRICES"); pf != "" {
		if prices, err = cost.Load(pf); err != nil {
			return err
		}
	}
	eng, err := pipeline.New(pipeline.Config{
		Modules: catalog, Prices: prices, RunScripts: env("OPRELEASE_RUN_SCRIPTS", "false") == "true",
		DataDir: dataDir, Lifecycle: lc,
		Signer: signer, Trust: trust,
		AWS: aws,
		Backend: pipeline.Backend{Bucket: env("OPRELEASE_STATE_BUCKET", "oprelease-tfstate"),
			LockTable: env("OPRELEASE_LOCK_TABLE", "oprelease-tflock"), Region: aws.Region},
		TerraformBin: env("TERRAFORM_BIN", "terraform"), OPABin: env("OPA_BIN", "opa"), GitBin: env("GIT_BIN", "git"),
		Branches: splitList(env("OPRELEASE_RELEASE_BRANCHES", "")),
		Tokens:   tokens, Statuses: statuses, BaseURL: baseURL,
		Metrics: metrics, Monitor: mon, Log: os.Stderr,
	})
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if env("OPRELEASE_BOOTSTRAP_BACKEND", "true") == "true" {
		bctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		err := eng.EnsureBackend(bctx)
		cancel()
		if err != nil {
			return err
		}
	}
	go eng.Start(ctx)
	go mon.Run(ctx)

	opts := server.Options{Auth: auth, WebhookSecret: []byte(whSecret), MetricsToken: env("OPRELEASE_METRICS_TOKEN", ""), Engine: eng, Monitor: mon, Lifecycle: lc,
		Modules: catalog, ModulesRepo: modulesRepo}
	// Built-in Git hosting: pushes start releases like GitHub webhooks.
	if env("OPRELEASE_REPOS", "true") == "true" {
		repos := &gitserver.Server{Root: filepath.Join(dataDir, "repos"), GitBin: env("GIT_BIN", "git"), BaseURL: baseURL}
		repos.OnPush = server.PushToPipeline(eng, repos)
		tk, err := gitserver.OpenTokens(filepath.Join(dataDir, "git-tokens.json"))
		if err != nil {
			return err
		}
		opts.Repos, opts.Tokens, opts.GitBackend = repos, tk, env("GIT_HTTP_BACKEND", "")
		auth.Bearer = tk.Check // the command-line tool signs in with a personal access token
	}
	// The model behind the assistant and the coding agent. The default is a
	// local one (Ollama), so no data leaves the machine and there is no
	// per-token cost; Settings > AI provider can switch to the customer's own
	// account, with its key encrypted at rest.
	aiKey, err := secretsKey()
	if err != nil {
		return err
	}
	ai, err := llm.OpenStore(filepath.Join(dataDir, "ai"), aiKey)
	if err != nil {
		return err
	}
	model := &llm.Switch{Store: ai}
	var local llm.Provider
	if m := env("OPRELEASE_AI_MODEL", "llama3.1:8b"); m != "off" {
		url := env("OPRELEASE_AI_URL", "http://localhost:11434")
		local = llm.Ollama{URL: url, Model: m}
		model.Default = local
		opts.AIDefault = &llm.Config{Kind: llm.KindOllama, Model: m, BaseURL: url}
	}
	// GitHub Copilot is the recommended default: each person answers on
	// their own Copilot licence, and the local model stands in for anyone
	// who has not connected GitHub, for engagements where an admin blocked
	// Copilot, and when the Copilot bridge is down. A provider saved in
	// Settings > AI provider still wins. OPRELEASE_AI_DEFAULT=local turns
	// this off.
	if env("OPRELEASE_AI_DEFAULT", "copilot") == "copilot" {
		bridge := env("OPRELEASE_COPILOT_BRIDGE", llm.CopilotBridgeURL)
		model.Default = llm.Copilot{BridgeURL: bridge, Model: env("OPRELEASE_COPILOT_MODEL", "auto"), BridgeKey: env("COPILOT_BRIDGE_KEY", "")}
		model.Fallback = local
		opts.AIDefault = &llm.Config{Kind: llm.KindCopilot, Model: env("OPRELEASE_COPILOT_MODEL", "auto"), BaseURL: bridge}
	}
	schemaURL := baseURL + "/schema/oprelease.json"
	opts.AISettings = ai
	// GitHub Copilot: each person connects their own GitHub account. Device
	// sign-in needs the customer's own OAuth app or GitHub App (device flow
	// on, no secret needed); without one, people paste a fine-grained token.
	if id := env("OPRELEASE_GITHUB_CLIENT_ID", ""); id != "" {
		opts.GitHubDevice = &ghlogin.Device{ClientID: id, Scope: env("OPRELEASE_GITHUB_SCOPE", "read:user"), BaseURL: env("OPRELEASE_GITHUB_URL", "")}
	}
	opts.GitHubAPI = env("OPRELEASE_GITHUB_API", "")
	if opts.Repos != nil {
		props, err := codeagent.OpenStore(filepath.Join(dataDir, "agent"), signer, trust)
		if err != nil {
			return err
		}
		opts.Agent, opts.Proposals = &codeagent.Engine{LLM: model, SchemaURL: schemaURL}, props
	}
	// Cloud agent and QE agent: security, vulnerabilities, cost, anomalies,
	// hosting advice from a BRD and quality metrics, with memory per
	// engagement in SQLite and retrieval over engagement documents. Local
	// semantic search turns on with OPRELEASE_AI_EMBED_MODEL (an Ollama
	// embedding model such as nomic-embed-text); keyword search otherwise.
	if env("OPRELEASE_CLOUD_AGENT", "on") != "off" {
		mem, err := cloudagent.OpenMemory(filepath.Join(dataDir, "cloudagent.db"))
		if err != nil {
			return err
		}
		defer mem.Close()
		idx := &agents.Index{}
		if em := env("OPRELEASE_AI_EMBED_MODEL", ""); em != "" {
			idx.Embedder = agents.OllamaEmbedder{URL: env("OPRELEASE_AI_URL", "http://localhost:11434"), Model: em}
		}
		ca := &cloudagent.Agent{LLM: model, Memory: mem, Index: idx, Prices: prices}
		reg := agents.NewRegistry()
		if err := reg.Register(ca.Card()); err != nil {
			return err
		}
		if err := reg.Register((&qeagent.Agent{LLM: model}).Card()); err != nil {
			return err
		}
		if n, err := mem.Verify(context.Background()); err != nil {
			log.Printf("cloud agent memory: %v (%d entries verified before the break)", err, n)
		}
		opts.CloudAgent = server.CloudAgentOptions{Agent: ca, Registry: reg, Signer: signer}
	}
	// FDE workspace: customer engagements, documents, business requirements
	// and the engagement assistant.
	// Roles: customer sponsors only read, ask and sign off; admins change
	// server-wide settings. Everyone else allowed in is the delivery team.
	opts.Roles = server.Roles{Customers: splitList(env("OPRELEASE_CUSTOMERS", "")), Admins: splitList(env("OPRELEASE_ADMINS", "")), Names: server.ParseNames(env("OPRELEASE_PEOPLE", ""))}
	// Role-based access: roles, FDE teams and scoped assignments, managed on
	// the Admin pages and kept in the data folder. The settings above (and
	// OPRELEASE_APPROVERS, OPRELEASE_GROUP_ROLES) seed it on start.
	roles, err := rbac.Open(filepath.Join(dataDir, "rbac"))
	if err != nil {
		return err
	}
	switch d := env("OPRELEASE_DEFAULT_ROLE", string(rbac.DeliveryLead)); d {
	case "none", "":
	default:
		if _, ok := rbac.Info(rbac.Role(d)); !ok {
			return fmt.Errorf("OPRELEASE_DEFAULT_ROLE: unknown role %q", d)
		}
		roles.Default = rbac.Role(d)
	}
	roleSeed, err := roleSeeds(opts.Roles.Admins, opts.Roles.Customers, env("OPRELEASE_APPROVERS", ""), env("OPRELEASE_GROUP_ROLES", ""))
	if err != nil {
		return err
	}
	if err := roles.Seed(roleSeed); err != nil {
		return err
	}
	opts.Roles.RBAC = roles
	opts.SSOName = ssoName
	auth.Known = func(login string) bool { return hasBinding(roles, login) }
	if env("OPRELEASE_ENGAGEMENTS", "true") == "true" {
		es, err := engagements.Open(filepath.Join(dataDir, "engagements"), signer, trust)
		if err != nil {
			return err
		}
		if len(opts.Roles.Customers) > 0 || hasRole(roles, rbac.Customer) {
			es.CustomerSignOff = opts.Roles.Customer
		}
		if opts.Repos != nil && tokens == nil {
			// Only built-in repositories can be delivered to: refuse names
			// that do not exist instead of failing when work is applied.
			rp := opts.Repos
			es.RepoKnown = func(full string) bool {
				owner, name, _ := strings.Cut(full, "/")
				_, err := rp.Get(context.Background(), owner, name)
				return err == nil
			}
		}
		opts.Engagements = es
		opts.Assistant = &assistant.Assistant{Eng: es, LLM: model, Facts: assistant.FactSource{Lifecycle: lc, Runs: eng.Store()}, Modules: catalog.List, SchemaURL: schemaURL}
		// Load the local model now, so the first question does not wait for it.
		go opts.Assistant.WarmUp(context.Background())
	}
	// Customers' databases, read-only. Passwords are sealed with a master key:
	// set OPRELEASE_SECRETS_KEY (or _FILE) to keep it away from the data.
	if env("OPRELEASE_CONNECTIONS", "true") == "true" {
		key := aiKey // the same OPRELEASE_SECRETS_KEY as the AI provider keys
		if key == nil {
			if key, err = secretbox.LoadOrCreateKey(filepath.Join(dataDir, "connections", "secrets.key")); err != nil {
				return err
			}
		}
		box, err := secretbox.New(key)
		if err != nil {
			return err
		}
		if opts.Connections, err = connectors.Open(filepath.Join(dataDir, "connections"), box, postgres.Connector{}); err != nil {
			return err
		}
		// The data assistant uses the same model as the engagement assistant.
		// Rows go into a prompt only when that model runs on this machine.
		opts.DataAssistant = &ask.Assistant{Data: opts.Connections, LLM: model}
	}
	// Release graph: an embedded SQLite read model (no extra service to run,
	// works air-gapped). The systems of record stay authoritative.
	if env("OPRELEASE_GRAPH", "true") == "true" {
		g, err := graph.Open(filepath.Join(dataDir, "graph.db"), graph.ReleaseSchema())
		if err != nil {
			return err
		}
		defer g.Close()
		syncer := &graphsync.Syncer{G: g, Src: graphsync.Sources{Lifecycle: lc, Runs: eng.Store(), Repos: opts.Repos, Keys: trust, Engagements: opts.Engagements}}
		kick := make(chan struct{}, 1)
		poke := func() {
			select {
			case kick <- struct{}{}:
			default:
			}
		}
		if lc != nil {
			lc.OnQueued(func(lifecycle.Deployment) { poke() })
		}
		if opts.Repos != nil {
			next := opts.Repos.OnPush
			opts.Repos.OnPush = func(p gitserver.Push) { next(p); poke() }
		}
		go syncer.Run(ctx, 10*time.Second, kick, logger.Printf)
		opts.Graph, opts.GraphSync, opts.Reindex = g, syncer, poke
	}
	srv := &http.Server{Addr: env("OPRELEASE_ADDR", ":8080"), ReadHeaderTimeout: 10 * time.Second,
		Handler: server.Handler(opts)}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	logger.Printf("listening on %s (base URL %s)", srv.Addr, baseURL)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// applyApprovers sets each named environment's approvers from a spec like
// "qa=alice,bob;prod=alice,carol". Empty spec: no change.
func applyApprovers(cfg *lifecycle.Config, spec string) error {
	for _, part := range strings.Split(spec, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		name, list, ok := strings.Cut(part, "=")
		i := slices.IndexFunc(cfg.Environments, func(e lifecycle.Environment) bool { return e.Name == strings.TrimSpace(name) })
		if !ok || i < 0 {
			return fmt.Errorf("OPRELEASE_APPROVERS: %q does not name an environment", part)
		}
		cfg.Environments[i].Approvers = splitList(list)
	}
	return cfg.Validate()
}

// roleSeeds turns the role settings into bindings: OPRELEASE_ADMINS,
// OPRELEASE_CUSTOMERS, OPRELEASE_APPROVERS ("qa=a,b;prod=c") and
// OPRELEASE_GROUP_ROLES ("platform-admins=admin;change-board=approver@prod").
func roleSeeds(admins, customers []string, approvers, groupRoles string) ([]rbac.Binding, error) {
	var out []rbac.Binding
	for _, a := range admins {
		out = append(out, rbac.Binding{Subject: a, Role: rbac.Admin})
	}
	for _, c := range customers {
		out = append(out, rbac.Binding{Subject: c, Role: rbac.Customer})
	}
	for _, part := range strings.Split(approvers, ";") {
		envName, list, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		for _, l := range splitList(list) {
			out = append(out, rbac.Binding{Subject: l, Role: rbac.Approver, Environment: strings.TrimSpace(envName)})
		}
	}
	for _, part := range strings.Split(groupRoles, ";") {
		g, role, ok := strings.Cut(part, "=")
		if g, role = strings.TrimSpace(g), strings.TrimSpace(role); !ok || g == "" {
			continue
		}
		role, envName, _ := strings.Cut(role, "@")
		if _, known := rbac.Info(rbac.Role(role)); !known {
			return nil, fmt.Errorf("OPRELEASE_GROUP_ROLES: unknown role %q", role)
		}
		out = append(out, rbac.Binding{Subject: rbac.GroupPrefix + g, Role: rbac.Role(role), Environment: envName})
	}
	return out, nil
}

func hasBinding(st *rbac.Store, login string) bool {
	for _, b := range st.Bindings() {
		if b.Subject == login {
			return true
		}
	}
	return false
}

func hasRole(st *rbac.Store, r rbac.Role) bool {
	for _, b := range st.Bindings() {
		if b.Role == r {
			return true
		}
	}
	return false
}
