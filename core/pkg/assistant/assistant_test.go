package assistant

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/engagements"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/lifecycle"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/modules"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/pipelinefile"
)

func setup(t *testing.T) (*Assistant, engagements.Engagement) {
	t.Helper()
	_, priv, _ := ed25519.GenerateKey(nil)
	s := dsse.NewEd25519Signer(priv)
	svc, err := engagements.Open(t.TempDir(), s, dsse.NewKeyring(s.Verifier()))
	if err != nil {
		t.Fatal(err)
	}
	e, err := svc.Create(engagements.Engagement{Name: "Payments platform", Customer: "Acme Bank", GoLive: "2027-02-01",
		Repos: []string{"acme/payments-infra"}, Environments: []string{"dev", "qa", "prod"}}, "tarun")
	if err != nil {
		t.Fatal(err)
	}
	svc.AddDocument(e.ID, "sow.md", "sow", []byte("# Statement of work\n\nThe monthly cloud budget is $4,000.\n\nThe service is reached at https://pay.acme.example/healthz.\n"), "tarun")
	svc.AddRequirement(e.ID, engagements.Requirement{Title: "Customer data in a managed PostgreSQL database", Detail: "Encrypted at rest with KMS", Priority: "must"}, "tarun")
	svc.AddRequirement(e.ID, engagements.Requirement{Title: "Protect the public API", Detail: "Rate limit abusive clients with a WAF", Priority: "must",
		Acceptance: []string{"error rate below 1%", "p95 latency under 300 ms"}}, "tarun")
	cat := func(context.Context) ([]modules.Module, error) {
		return []modules.Module{{Name: "vpc", Latest: "1.2.0"}, {Name: "rds-postgres", Latest: "0.4.0"}}, nil
	}
	return &Assistant{Eng: svc, Modules: cat, SchemaURL: "http://localhost:8080/schema/oprelease.json",
		Now: func() time.Time { return time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC) }}, e
}

func TestIntent(t *testing.T) {
	for q, want := range map[string]string{
		"Draft the pipeline for this engagement":     "pipeline",
		"can you generate the .oprelease.yml please": "pipeline",
		"Prepare a go-live plan":                     "golive-plan",
		"write the cutover plan for prod":            "golive-plan",
		"What is the budget?":                        "",
		"Which pipeline run failed on qa?":           "",
	} {
		if got := Intent(q); got != want {
			t.Errorf("%q: %q want %q", q, got, want)
		}
	}
}

func TestOfflineAnswerIsGrounded(t *testing.T) {
	a, e := setup(t)
	if st := a.Status(context.Background()); st.Mode != "offline" {
		t.Fatalf("%+v", st)
	}
	m, err := a.Ask(context.Background(), e.ID, "tarun", "What is the monthly budget?")
	if err != nil {
		t.Fatal(err)
	}
	if m.Mode != "offline" || !strings.Contains(m.Text, "[D1] sow.md") || !strings.Contains(m.Text, "4,000") || len(m.Sources) == 0 {
		t.Fatalf("%+v", m)
	}
	if msgs := a.Eng.Messages(e.ID, 10); len(msgs) != 2 || msgs[0].Role != "user" {
		t.Fatalf("%+v", msgs)
	}
	m, _ = a.Ask(context.Background(), e.ID, "tarun", "Are we ready for go-live?")
	if !strings.Contains(m.Text, "0 of 2 business requirements are signed off") || !strings.Contains(m.Text, "2027-02-01") {
		t.Fatalf("%s", m.Text)
	}
}

func TestRulesPipelineDraftIsValidAndTraceable(t *testing.T) {
	a, e := setup(t)
	d, err := a.DraftPipeline(context.Background(), e.ID, "acme/payments-infra", "tarun")
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Problems) != 0 || d.GeneratedBy != "rules" || d.Status != "draft" {
		t.Fatalf("%+v\n%s", d.Problems, d.Content)
	}
	f, err := pipelinefile.Parse([]byte(d.Content))
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Modules) != 2 || f.Modules[1].Name != "rds-postgres" || f.Cost.MonthlyLimit != 4000 || f.Cost.MaxIncrease != 400 {
		t.Fatalf("%+v %+v", f.Modules, f.Cost)
	}
	if len(f.Monitoring.Probes) != 3 || f.Monitoring.Probes[0].URL != "https://pay.acme.example/healthz" || *f.Monitoring.Probes[2].Max != 0.3 {
		t.Fatalf("%+v", f.Monitoring.Probes)
	}
	for _, want := range []string{"security.encryption-at-rest", "network.waf-in-front", "Suggested modules not yet in the catalog: waf", "# from req-"} {
		if !strings.Contains(d.Content, want) {
			t.Errorf("missing %q in\n%s", want, d.Content)
		}
	}
	if len(d.Sources) < 3 {
		t.Fatalf("sources %v", d.Sources)
	}
	// Deterministic: the same inputs draft the same file.
	d2, _ := a.DraftPipeline(context.Background(), e.ID, "acme/payments-infra", "tarun")
	if d2.Digest != d.Digest {
		t.Fatal("rules draft is not deterministic")
	}
}

// fakeOllama answers /api/tags and /api/chat with scripted replies.
type fakeOllama struct {
	mu      sync.Mutex
	replies []string
	got     [][]ChatMessage
}

func (f *fakeOllama) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/tags":
		w.Write([]byte(`{"models":[{"name":"llama3.1:8b","model":"llama3.1:8b"}]}`))
	case "/api/chat":
		var req struct {
			Model    string        `json:"model"`
			Messages []ChatMessage `json:"messages"`
			Stream   bool          `json:"stream"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		f.mu.Lock()
		defer f.mu.Unlock()
		if req.Model != "llama3.1:8b" || req.Stream {
			http.Error(w, "bad request", 400)
			return
		}
		f.got = append(f.got, req.Messages)
		out := "no more replies"
		if len(f.replies) > 0 {
			out, f.replies = f.replies[0], f.replies[1:]
		}
		json.NewEncoder(w).Encode(map[string]any{"message": map[string]string{"role": "assistant", "content": out}, "done": true})
	default:
		http.NotFound(w, r)
	}
}

func TestModelAnswerUsesContext(t *testing.T) {
	a, e := setup(t)
	f := &fakeOllama{replies: []string{"The monthly budget is $4,000 [D1]."}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	a.LLM = Ollama{URL: srv.URL, Model: "llama3.1:8b"}
	if st := a.Status(context.Background()); st.Mode != "model" {
		t.Fatalf("%+v", st)
	}
	m, err := a.Ask(context.Background(), e.ID, "tarun", "What is the monthly budget?")
	if err != nil || m.Mode != "llama3.1:8b" || m.Text != "The monthly budget is $4,000 [D1]." {
		t.Fatalf("%+v %v", m, err)
	}
	sys := f.got[0][0].Content
	for _, want := range []string{"business language", "[D1] sow.md", "[R1] Customer data", "Go-live date: 2027-02-01"} {
		if !strings.Contains(sys, want) {
			t.Errorf("system prompt lacks %q", want)
		}
	}
	// Missing model: offline, with the pull command.
	a.LLM = Ollama{URL: srv.URL, Model: "mistral"}
	if st := a.Status(context.Background()); st.Mode != "offline" || !strings.Contains(st.Detail, "ollama pull mistral") {
		t.Fatalf("%+v", st)
	}
	// Unreachable: offline.
	a.LLM = Ollama{URL: "http://127.0.0.1:1", Model: "llama3.1:8b"}
	if m, _ := a.Ask(context.Background(), e.ID, "tarun", "budget?"); m.Mode != "offline" {
		t.Fatalf("%+v", m)
	}
}

func TestModelPipelineValidatedWithRetryAndFallback(t *testing.T) {
	a, e := setup(t)
	good, _ := a.DraftPipeline(context.Background(), e.ID, "acme/payments-infra", "tarun")
	f := &fakeOllama{replies: []string{"```yaml\nversion: 1\nname: x\nbogus: true\n```", "```yaml\n" + good.Content + "```"}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	a.LLM = Ollama{URL: srv.URL, Model: "llama3.1:8b"}
	m, err := a.Ask(context.Background(), e.ID, "tarun", "Please draft the pipeline")
	if err != nil {
		t.Fatal(err)
	}
	d, _ := a.Eng.Deliverable(e.ID, m.Deliverable)
	if d.GeneratedBy != "llama3.1:8b" || len(d.Problems) != 0 || len(f.got) != 2 {
		t.Fatalf("%+v calls=%d", d, len(f.got))
	}
	if retry := f.got[1][len(f.got[1])-1].Content; !strings.Contains(retry, "bogus") {
		t.Fatalf("retry did not feed back problems: %s", retry)
	}
	// Two bad answers: rules fallback, still valid.
	f.replies = []string{"not yaml: [", "modules:\n  - name: nope\n    version: 1.0.0\n"}
	d, _ = a.DraftPipeline(context.Background(), e.ID, "acme/payments-infra", "tarun")
	if d.GeneratedBy != "rules" || len(d.Problems) != 0 {
		t.Fatalf("%+v", d)
	}
	// A module outside the catalog is a problem.
	if ps := validate(strings.Replace(good.Content, "name: rds-postgres", "name: nope", 1), map[string]bool{"vpc": true}); len(ps) == 0 {
		t.Fatal("unknown module accepted")
	}
}

func TestGoLivePlan(t *testing.T) {
	a, e := setup(t)
	m, err := a.Ask(context.Background(), e.ID, "tarun", "prepare the go-live plan")
	if err != nil || m.Deliverable == "" {
		t.Fatalf("%+v %v", m, err)
	}
	d, _ := a.Eng.Deliverable(e.ID, m.Deliverable)
	for _, want := range []string{"# Go-live plan: Payments platform", "(48 days)", "- [ ] All must-have requirements delivered (2 outstanding)",
		"Promote the signed release to **prod**", "## Rollback"} {
		if !strings.Contains(d.Content, want) {
			t.Errorf("missing %q in\n%s", want, d.Content)
		}
	}
	if d.Kind != "golive-plan" || len(d.Sources) != 2 {
		t.Fatalf("%+v", d)
	}
}

// liveSetup adds a release of the engagement's repository waiting for QA
// sign-off, so the context has [L] facts.
func liveSetup(t *testing.T) (*Assistant, engagements.Engagement) {
	t.Helper()
	a, e := setup(t)
	_, priv, _ := ed25519.GenerateKey(nil)
	s := dsse.NewEd25519Signer(priv)
	lc, err := lifecycle.Open(t.TempDir(), lifecycle.Example(), s, dsse.NewKeyring(s.Verifier()))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := lc.CreateRelease(lifecycle.ReleaseInput{Repo: "hosted:acme/payments-infra", Branch: "main", Commit: strings.Repeat("a", 40), Pusher: "tarun"}); err != nil {
		t.Fatal(err)
	}
	a.Facts = FactSource{Lifecycle: lc}
	return a, e
}

var labelRE = regexp.MustCompile(`(?m)^\[([DL]\d+)\] ([^:\n]+):`)

// The labels the model sees and the source chips must be the same list.
func TestSourceLabelsMatchTheModelsContext(t *testing.T) {
	a, e := liveSetup(t)
	f := &fakeOllama{replies: []string{"Budget is $4,000 [D2].", "Not yet [L1]."}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	a.LLM = Ollama{URL: srv.URL, Model: "llama3.1:8b"}
	for i, q := range []string{"What is the monthly budget for customer data?", "Are we ready for go-live?"} {
		m, err := a.Ask(context.Background(), e.ID, "tarun", q)
		if err != nil {
			t.Fatal(err)
		}
		var want, got []string
		for _, x := range labelRE.FindAllStringSubmatch(f.got[i][0].Content, -1) {
			want = append(want, x[1]+" "+x[2])
		}
		for _, s := range m.Sources {
			got = append(got, s.Label+" "+s.Title)
		}
		if len(want) == 0 || !reflect.DeepEqual(got, want) {
			t.Fatalf("%s\nmodel saw %v\nchips say %v", q, want, got)
		}
	}
	// Labels of an earlier answer mean something else now: not replayed.
	for _, m := range f.got[1][1:] {
		if strings.Contains(m.Content, "[D2]") {
			t.Fatalf("stale citation replayed to the model: %q", m.Content)
		}
	}
}

func TestLiveFactsAreListedAsSources(t *testing.T) {
	a, e := liveSetup(t)
	m, err := a.Ask(context.Background(), e.ID, "tarun", "Are we ready for go-live?") // offline
	if err != nil || !strings.Contains(m.Text, "[L1]") {
		t.Fatalf("%v %s", err, m.Text)
	}
	live := 0
	for _, s := range m.Sources {
		if s.Kind == "live" && strings.HasPrefix(s.Label, "L") && s.Text != "" {
			live++
		}
	}
	if want := len(a.Facts.For(e)); live != want || live == 0 {
		t.Fatalf("%d live sources, want %d: %+v", live, want, m.Sources)
	}
}

// A figure that is in neither the context nor the question is asked about
// again, and if the model still invents it, the answer says so.
func TestModelAnswerFiguresAreChecked(t *testing.T) {
	a, e := setup(t)
	f := &fakeOllama{replies: []string{
		"The RPO is 1 hour and the RTO is 2 hours.",           // invented
		"The documents do not state the RPO or RTO.",          // corrected
		"The budget is $9,999 a month [D1].",                  // invented
		"The budget is $9,999 a month [D1].",                  // still invented
		"The monthly budget is $4,000 [D1].\n1. Ask finance.", // grounded; list marker ignored
	}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	a.LLM = Ollama{URL: srv.URL, Model: "llama3.1:8b"}
	m, _ := a.Ask(context.Background(), e.ID, "tarun", "What are the RPO and RTO?")
	if m.Text != "The documents do not state the RPO or RTO." || len(f.got) != 2 {
		t.Fatalf("not retried: %q after %d calls", m.Text, len(f.got))
	}
	if !strings.Contains(f.got[1][len(f.got[1])-1].Content, "These figures are not in the CONTEXT") {
		t.Fatalf("retry prompt %q", f.got[1][len(f.got[1])-1].Content)
	}
	m, _ = a.Ask(context.Background(), e.ID, "tarun", "What is the budget?")
	if !strings.Contains(m.Text, "Check before relying on this: 9,999 is not written") {
		t.Fatalf("invented figure not flagged: %q", m.Text)
	}
	m, _ = a.Ask(context.Background(), e.ID, "tarun", "What is the monthly budget?")
	if strings.Contains(m.Text, "Check before") || len(f.got) != 5 {
		t.Fatalf("grounded answer flagged or retried: %q (%d calls)", m.Text, len(f.got))
	}
}

func TestUngrounded(t *testing.T) {
	known := "Budget 12,500 USD. RPO 5 minutes. [D1] sow.md"
	if got := ungrounded("Budget is 12500 USD [D1], RPO 5 minutes, 80 percent alert.\n2. Next", known); len(got) != 1 || got[0] != "80 percent" {
		t.Fatalf("%v", got)
	}
	if got := ungrounded("The RPO is 1 hour and the RTO is 2 hours, in 3 steps.", known); len(got) != 2 || got[0] != "1 hour" || got[1] != "2 hours" {
		t.Fatalf("%v", got)
	}
}

// A pipeline draft takes the region and latency target from the documents,
// says what it could not find, and a model file that drops them is refused.
func TestDraftPipelineFollowsTheDocuments(t *testing.T) {
	a, e := setup(t)
	d, err := a.DraftPipeline(context.Background(), e.ID, "acme/payments-infra", "tarun")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(d.Content, "region: us-east-1               # not in the documents") {
		t.Fatalf("no region note:\n%s", d.Content)
	}
	if !strings.Contains(strings.Join(d.Checks, "\n"), "Not in the documents: the AWS region") {
		t.Fatalf("checks %q", d.Checks)
	}
	a.Eng.AddDocument(e.ID, "arch.md", "architecture", []byte("Runs in eu-west-2. The gateway answers at p99 under 250 ms.\n"), "tarun")
	d, _ = a.DraftPipeline(context.Background(), e.ID, "acme/payments-infra", "tarun")
	for _, want := range []string{"region: eu-west-2", "monthlyLimit: 4000"} {
		if !strings.Contains(d.Content, want) {
			t.Errorf("draft lacks %q:\n%s", want, d.Content)
		}
	}
	checks := strings.Join(d.Checks, "\n")
	for _, want := range []string{"Region eu-west-2 from arch.md", "Monthly budget 4,000 from sow.md"} {
		if !strings.Contains(checks, want) {
			t.Errorf("checks lack %q: %q", want, d.Checks)
		}
	}
	// A model file with the wrong region is sent back, then dropped for the rules file.
	wrong := "```yaml\n" + strings.Replace(d.Content, "region: eu-west-2", "region: us-east-1", 1) + "```"
	f := &fakeOllama{replies: []string{wrong, wrong}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	a.LLM = Ollama{URL: srv.URL, Model: "llama3.1:8b"}
	d, _ = a.DraftPipeline(context.Background(), e.ID, "acme/payments-infra", "tarun")
	if d.GeneratedBy != "rules" || !strings.Contains(d.Content, "region: eu-west-2") {
		t.Fatalf("wrong-region model file kept: %s\n%s", d.GeneratedBy, d.Content)
	}
	if len(f.got) != 2 || !strings.Contains(f.got[1][len(f.got[1])-1].Content, "keep `region: eu-west-2`") {
		t.Fatalf("model not told about the region: %d calls", len(f.got))
	}
}

// Suggested requirements come from the documents, skip what is already in
// the scope, and drop model items with figures the documents do not have.
func TestSuggestRequirements(t *testing.T) {
	a, e := setup(t)
	a.Eng.AddDocument(e.ID, "greenleaf.md", "sow", []byte("# SOW\n\nMust have: nightly stock import; store managers see stock within 15 minutes.\nShould have: low-stock email alerts.\n\n## Scope\n- Customer data in a managed PostgreSQL database\n- Inventory API for 40 stores\n"), "tarun")
	s, by, err := a.SuggestRequirements(context.Background(), e.ID)
	if err != nil || by != "rules" {
		t.Fatalf("%v %s", err, by)
	}
	var got []string
	for _, x := range s {
		got = append(got, x.Priority+":"+x.Title)
	}
	want := "must:Nightly stock import|must:Store managers see stock within 15 minutes|should:Low-stock email alerts|must:Inventory API for 40 stores"
	if strings.Join(got, "|") != want {
		t.Fatalf("got %q", got)
	}
	f := &fakeOllama{replies: []string{`Here: [{"title":"Stock within 15 minutes","priority":"must","acceptance":["15 minutes"],"source":"greenleaf.md"},{"title":"99.99% uptime","priority":"must","source":"greenleaf.md"}]`}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	a.LLM = Ollama{URL: srv.URL, Model: "llama3.1:8b"}
	s, by, _ = a.SuggestRequirements(context.Background(), e.ID)
	if by != "llama3.1:8b" || len(s) != 1 || s[0].Title != "Stock within 15 minutes" {
		t.Fatalf("%s %+v", by, s)
	}
}
