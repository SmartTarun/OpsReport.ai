package cli

// Commands that talk to an Ops-release.ai server. The tool signs in with a
// personal access token (made on the console's Tokens page), sent as a
// bearer token. It never stores a password, and the token file is 0600.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"
	"time"
)

type serverCmd func(ctx context.Context, args []string, stdout, stderr io.Writer) int

var serverCommands map[string]serverCmd

func init() {
	serverCommands = map[string]serverCmd{
		"login": login, "logout": logout, "whoami": whoami,
		"releases": releases, "status": status, "promote": promote, "rollback": rollback,
		"approvals": approvals, "approve": approve,
		"engagements": engagementsCmd, "engagement": engagementCmd, "scope": scopeCmd,
		"deck": deckCmd, "evidence": evidenceCmd,
	}
}

// ---- configuration --------------------------------------------------------

// Config is what login saves: the server and the token.
type Config struct {
	Server string `json:"server"`
	Token  string `json:"token,omitempty"`
}

// configPath is OPSRELEASE_CONFIG, else <user config dir>/opsrelease/config.json.
func configPath() (string, error) {
	if p := os.Getenv("OPSRELEASE_CONFIG"); p != "" {
		return p, nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "opsrelease", "config.json"), nil
}

func loadConfig() (Config, error) {
	var c Config
	p, err := configPath()
	if err != nil {
		return c, err
	}
	if b, err := os.ReadFile(p); err == nil {
		if err := json.Unmarshal(b, &c); err != nil {
			return c, fmt.Errorf("%s: %w", p, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return c, err
	}
	if s := os.Getenv("OPSRELEASE_SERVER"); s != "" {
		c.Server = s
	}
	if t := os.Getenv("OPSRELEASE_TOKEN"); t != "" {
		c.Token = t
	}
	return c, nil
}

func saveConfig(c Config) (string, error) {
	p, err := configPath()
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return "", err
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	return p, writeAtomic(p, append(b, '\n'))
}

// ---- HTTP -----------------------------------------------------------------

type client struct {
	base  string
	token string
	http  *http.Client
}

// apiError is an error the server answered with.
type apiError struct {
	Code int
	Msg  string
}

func (e *apiError) Error() string { return e.Msg }

var errNotSignedIn = errors.New("not signed in")

func newClient() (*client, error) {
	c, err := loadConfig()
	if err != nil {
		return nil, err
	}
	if c.Server == "" || c.Token == "" {
		return nil, errNotSignedIn
	}
	return &client{base: strings.TrimRight(c.Server, "/"), token: c.Token, http: &http.Client{Timeout: 5 * time.Minute}}, nil
}

func (c *client) do(ctx context.Context, method, path string, in, out any) error {
	raw, _, err := c.raw(ctx, method, path, in)
	if err != nil {
		return err
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}

func (c *client) raw(ctx context.Context, method, path string, in any) ([]byte, http.Header, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return nil, nil, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("X-Requested-With", "oprelease")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "opsrelease/"+Version)
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, nil, errNotSignedIn
	}
	if resp.StatusCode >= 300 {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &e) != nil || e.Error == "" {
			e.Error = strings.TrimSpace(string(raw))
		}
		return nil, nil, &apiError{Code: resp.StatusCode, Msg: fmt.Sprintf("%s (HTTP %d)", e.Error, resp.StatusCode)}
	}
	return raw, resp.Header, nil
}

// failAPI maps a server error to a message and an exit code.
func failAPI(stderr io.Writer, err error) int {
	if errors.Is(err, errNotSignedIn) {
		fmt.Fprintf(stderr, "%s: not signed in, or the token was revoked: run `%s login --server <url>`\n", prog, prog)
		return exitAuth
	}
	return fail(stderr, exitErr, err)
}

// ---- argument parsing -------------------------------------------------------

// parse parses flags that may come before or after positional arguments
// (`promote rel-1 --env qa` and `promote --env qa rel-1` both work).
func parse(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return pos, nil
		}
		pos = append(pos, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

func table(w io.Writer, head []string, rows [][]string) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, strings.Join(head, "\t"))
	for _, r := range rows {
		fmt.Fprintln(tw, strings.Join(r, "\t"))
	}
	tw.Flush()
}

func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

func ago(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Local().Format("2006-01-02 15:04")
}

// ---- sign in ----------------------------------------------------------------

func login(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlags("login", stderr)
	server := fs.String("server", "", "server URL, e.g. https://ops.example.com")
	token := fs.String("token", "", "personal access token (default: OPSRELEASE_TOKEN, else asked on stdin)")
	if _, err := parse(fs, args); err != nil {
		return exitUsage
	}
	cfg, _ := loadConfig()
	if *server != "" {
		cfg.Server = *server
	}
	if cfg.Server == "" {
		fmt.Fprintf(stderr, "%s: --server is required the first time\n", prog)
		return exitUsage
	}
	if u, err := url.Parse(cfg.Server); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return fail(stderr, exitUsage, fmt.Errorf("--server must be an http(s) URL, got %q", cfg.Server))
	} else if u.Scheme == "http" && !local(u.Hostname()) {
		fmt.Fprintf(stderr, "%s: warning: %s is not HTTPS; the token is sent in clear text\n", prog, cfg.Server)
	}
	switch {
	case *token != "":
		cfg.Token = *token
	case os.Getenv("OPSRELEASE_TOKEN") != "":
		cfg.Token = os.Getenv("OPSRELEASE_TOKEN")
	default:
		fmt.Fprintf(stderr, "Paste a personal access token (console: Repositories, Personal access tokens) from %s: ", strings.TrimRight(cfg.Server, "/"))
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && line == "" {
			return fail(stderr, exitUsage, errors.New("no token given"))
		}
		cfg.Token = strings.TrimSpace(line)
	}
	c := &client{base: strings.TrimRight(cfg.Server, "/"), token: cfg.Token, http: &http.Client{Timeout: 30 * time.Second}}
	var me struct{ Login string }
	if err := c.do(ctx, "GET", "/api/me", nil, &me); err != nil {
		if errors.Is(err, errNotSignedIn) {
			return fail(stderr, exitAuth, errors.New("the server did not accept this token"))
		}
		return fail(stderr, exitErr, err)
	}
	p, err := saveConfig(cfg)
	if err != nil {
		return fail(stderr, exitErr, err)
	}
	fmt.Fprintf(stdout, "Signed in to %s as %s (saved in %s)\n", c.base, me.Login, p)
	return exitOK
}

func local(host string) bool { return host == "localhost" || host == "127.0.0.1" || host == "::1" }

func logout(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	cfg, err := loadConfig()
	if err != nil {
		return fail(stderr, exitErr, err)
	}
	cfg.Token = ""
	if _, err := saveConfig(cfg); err != nil {
		return fail(stderr, exitErr, err)
	}
	fmt.Fprintln(stdout, "Signed out. Revoke the token on the console's Tokens page if it may have leaked.")
	return exitOK
}

func whoami(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	c, err := newClient()
	if err != nil {
		return failAPI(stderr, err)
	}
	var me struct{ Login string }
	if err := c.do(ctx, "GET", "/api/me", nil, &me); err != nil {
		return failAPI(stderr, err)
	}
	fmt.Fprintf(stdout, "%s on %s\n", me.Login, c.base)
	return exitOK
}

// ---- releases -----------------------------------------------------------------

type release struct {
	ID        string    `json:"id"`
	Repo      string    `json:"repo"`
	Branch    string    `json:"branch"`
	Commit    string    `json:"commit"`
	Pusher    string    `json:"pusher"`
	Phases    []string  `json:"phases"`
	CreatedAt time.Time `json:"createdAt"`
}

type deployment struct {
	ID          string    `json:"id"`
	ReleaseID   string    `json:"releaseId"`
	Repo        string    `json:"repo"`
	Commit      string    `json:"commit"`
	Environment string    `json:"environment"`
	Status      string    `json:"status"`
	Required    int       `json:"requiredApprovals"`
	Approvers   []string  `json:"approvers"`
	RequestedBy string    `json:"requestedBy"`
	UpdatedAt   time.Time `json:"updatedAt"`
	RunID       string    `json:"runId"`
	Reason      string    `json:"reason"`
}

// repoMatch compares "owner/name" with a stored repo, which may carry a
// "hosted:" prefix for the built-in Git server.
func repoMatch(want, got string) bool {
	return want == "" || want == got || "hosted:"+want == got
}

func jsonFlag(fs *flag.FlagSet) *bool { return fs.Bool("json", false, "print the server's JSON") }

func printJSON(w io.Writer, raw []byte) {
	var v any
	if json.Unmarshal(raw, &v) == nil {
		writeJSON(w, v)
		return
	}
	w.Write(raw)
}

func releases(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlags("releases", stderr)
	repo := fs.String("repo", "", "only this repository (owner/name)")
	asJSON := jsonFlag(fs)
	if _, err := parse(fs, args); err != nil {
		return exitUsage
	}
	c, err := newClient()
	if err != nil {
		return failAPI(stderr, err)
	}
	raw, _, err := c.raw(ctx, "GET", "/api/releases", nil)
	if err != nil {
		return failAPI(stderr, err)
	}
	var rs []release
	if err := json.Unmarshal(raw, &rs); err != nil {
		return fail(stderr, exitErr, err)
	}
	rs = filter(rs, func(r release) bool { return repoMatch(*repo, r.Repo) })
	if *asJSON {
		writeJSON(stdout, rs)
		return exitOK
	}
	sort.Slice(rs, func(i, j int) bool { return rs[i].ID > rs[j].ID })
	var rows [][]string
	for _, r := range rs {
		rows = append(rows, []string{r.ID, strings.TrimPrefix(r.Repo, "hosted:"), r.Branch, short(r.Commit), r.Pusher, strings.Join(r.Phases, " > "), ago(r.CreatedAt)})
	}
	if len(rows) == 0 {
		fmt.Fprintln(stdout, "No releases yet. A push to the default branch of a linked repository starts one.")
		return exitOK
	}
	table(stdout, []string{"RELEASE", "REPOSITORY", "BRANCH", "COMMIT", "PUSHED BY", "ENVIRONMENTS", "CREATED"}, rows)
	return exitOK
}

func filter[T any](xs []T, keep func(T) bool) []T {
	out := xs[:0:0]
	for _, x := range xs {
		if keep(x) {
			out = append(out, x)
		}
	}
	return out
}

func status(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlags("status", stderr)
	repo := fs.String("repo", "", "only this repository (owner/name)")
	asJSON := jsonFlag(fs)
	if _, err := parse(fs, args); err != nil {
		return exitUsage
	}
	c, err := newClient()
	if err != nil {
		return failAPI(stderr, err)
	}
	var ov []struct {
		Repo string `json:"repo"`
		Envs []struct {
			Environment string      `json:"environment"`
			Current     *deployment `json:"current"`
			Latest      *deployment `json:"latest"`
		} `json:"environments"`
	}
	raw, _, err := c.raw(ctx, "GET", "/api/overview", nil)
	if err != nil {
		return failAPI(stderr, err)
	}
	if err := json.Unmarshal(raw, &ov); err != nil {
		return fail(stderr, exitErr, err)
	}
	if *asJSON {
		printJSON(stdout, raw)
		return exitOK
	}
	var rows [][]string
	for _, r := range ov {
		if !repoMatch(*repo, r.Repo) {
			continue
		}
		for _, e := range r.Envs {
			live, latest := "not deployed", ""
			if e.Current != nil {
				live = e.Current.ReleaseID + " " + short(e.Current.Commit)
			}
			if e.Latest != nil && (e.Current == nil || e.Latest.ID != e.Current.ID) {
				latest = e.Latest.ReleaseID + " " + e.Latest.Status
				if e.Latest.Reason != "" {
					latest += ": " + clip(e.Latest.Reason, 60)
				}
			}
			rows = append(rows, []string{strings.TrimPrefix(r.Repo, "hosted:"), e.Environment, live, latest})
		}
	}
	if len(rows) == 0 {
		fmt.Fprintln(stdout, "Nothing deployed yet.")
		return exitOK
	}
	table(stdout, []string{"REPOSITORY", "ENVIRONMENT", "LIVE", "LATEST ATTEMPT"}, rows)
	return exitOK
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func printDeployment(w io.Writer, verb string, d deployment) {
	fmt.Fprintf(w, "%s %s: %s of %s (%s) into %s\n", verb, d.ID, d.Status, d.ReleaseID, short(d.Commit), d.Environment)
	if d.Status == "awaiting_approval" {
		fmt.Fprintf(w, "Needs %d signed approval(s) in %s before it runs: `%s approve %s`.\n", d.Required, d.Environment, prog, d.ID)
	}
}

// wait follows a deployment until it finishes, printing each change.
func wait(ctx context.Context, c *client, d deployment, stdout io.Writer, timeout time.Duration) (deployment, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	last := d.Status
	for {
		switch last {
		case "succeeded", "failed", "rejected":
			return d, nil
		}
		select {
		case <-ctx.Done():
			return d, fmt.Errorf("stopped waiting after %s; %s is %s", timeout, d.ID, d.Status)
		case <-time.After(pollEvery):
		}
		var out struct {
			Deployments []deployment `json:"deployments"`
		}
		if err := c.do(ctx, "GET", "/api/releases/"+url.PathEscape(d.ReleaseID), nil, &out); err != nil {
			return d, err
		}
		for _, x := range out.Deployments {
			if x.ID == d.ID {
				d = x
			}
		}
		if d.Status != last {
			fmt.Fprintf(stdout, "%s  %s %s\n", time.Now().Format("15:04:05"), d.ID, d.Status)
			last = d.Status
		}
	}
}

var pollEvery = 2 * time.Second

func finished(stderr io.Writer, d deployment) int {
	switch d.Status {
	case "succeeded":
		return exitOK
	case "failed", "rejected":
		fmt.Fprintf(stderr, "%s: %s %s: %s\n", prog, d.ID, d.Status, d.Reason)
		return exitErr
	}
	return exitOK // still waiting for approvals
}

func promote(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlags("promote", stderr)
	env := fs.String("env", "", "environment to deploy into")
	doWait := fs.Bool("wait", false, "follow the deployment until it finishes")
	timeout := fs.Duration("timeout", 30*time.Minute, "how long --wait waits")
	asJSON := jsonFlag(fs)
	pos, err := parse(fs, args)
	if err != nil || len(pos) != 1 || *env == "" {
		fmt.Fprintf(stderr, "usage: %s promote <release-id> --env <environment> [--wait]\n", prog)
		return exitUsage
	}
	c, err := newClient()
	if err != nil {
		return failAPI(stderr, err)
	}
	var d deployment
	raw, _, err := c.raw(ctx, "POST", "/api/releases/"+url.PathEscape(pos[0])+"/promote", map[string]string{"environment": *env})
	if err != nil {
		return failAPI(stderr, err)
	}
	if err := json.Unmarshal(raw, &d); err != nil {
		return fail(stderr, exitErr, err)
	}
	if *asJSON && !*doWait {
		printJSON(stdout, raw)
		return exitOK
	}
	printDeployment(stdout, "Deployment", d)
	if !*doWait {
		return exitOK
	}
	if d, err = wait(ctx, c, d, stdout, *timeout); err != nil {
		return failAPI(stderr, err)
	}
	return finished(stderr, d)
}

func rollback(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlags("rollback", stderr)
	repo := fs.String("repo", "", "repository (owner/name)")
	env := fs.String("env", "", "environment to roll back")
	to := fs.String("to", "", "release to go back to (default: the one before the live one)")
	yes := fs.Bool("yes", false, "roll back without asking")
	doWait := fs.Bool("wait", false, "follow the deployment until it finishes")
	timeout := fs.Duration("timeout", 30*time.Minute, "how long --wait waits")
	if _, err := parse(fs, args); err != nil || *repo == "" || *env == "" {
		fmt.Fprintf(stderr, "usage: %s rollback --repo <owner/name> --env <environment> [--to <release-id>] [--yes] [--wait]\n", prog)
		return exitUsage
	}
	c, err := newClient()
	if err != nil {
		return failAPI(stderr, err)
	}
	// The server keys repositories on the built-in Git server as
	// "hosted:owner/name": find the one meant.
	r := *repo
	var ov []struct {
		Repo string `json:"repo"`
	}
	if err := c.do(ctx, "GET", "/api/overview", nil, &ov); err != nil {
		return failAPI(stderr, err)
	}
	for _, o := range ov {
		if repoMatch(*repo, o.Repo) {
			r = o.Repo
		}
	}
	type plan struct {
		From deployment `json:"from"`
		To   deployment `json:"to"`
	}
	var dry struct {
		Plan plan `json:"plan"`
	}
	path := "/api/environments/" + url.PathEscape(*env) + "/rollback"
	if err := c.do(ctx, "POST", path, map[string]any{"repo": r, "to": *to, "dryRun": true}, &dry); err != nil {
		return failAPI(stderr, err)
	}
	p := dry.Plan
	fmt.Fprintf(stdout, "Roll %s back from %s (%s) to %s (%s, live there since %s).\n",
		*env, p.From.ReleaseID, short(p.From.Commit), p.To.ReleaseID, short(p.To.Commit), ago(p.To.UpdatedAt))
	if !*yes {
		fmt.Fprintf(stdout, "Nothing changed. Run again with --yes to roll back; %s's approvals and gates apply.\n", *env)
		return exitOK
	}
	var out struct {
		Deployment deployment `json:"deployment"`
	}
	if err := c.do(ctx, "POST", path, map[string]any{"repo": r, "to": p.To.ReleaseID}, &out); err != nil {
		return failAPI(stderr, err)
	}
	printDeployment(stdout, "Rollback", out.Deployment)
	if !*doWait {
		return exitOK
	}
	d, err := wait(ctx, c, out.Deployment, stdout, *timeout)
	if err != nil {
		return failAPI(stderr, err)
	}
	return finished(stderr, d)
}

// ---- approvals ----------------------------------------------------------------

func approvals(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlags("approvals", stderr)
	asJSON := jsonFlag(fs)
	if _, err := parse(fs, args); err != nil {
		return exitUsage
	}
	c, err := newClient()
	if err != nil {
		return failAPI(stderr, err)
	}
	raw, _, err := c.raw(ctx, "GET", "/api/approvals", nil)
	if err != nil {
		return failAPI(stderr, err)
	}
	if *asJSON {
		printJSON(stdout, raw)
		return exitOK
	}
	var items []struct {
		Deployment deployment `json:"deployment"`
		CanDecide  bool       `json:"canDecide"`
		Why        string     `json:"why"`
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		return fail(stderr, exitErr, err)
	}
	if len(items) == 0 {
		fmt.Fprintln(stdout, "Nothing is waiting for approval.")
		return exitOK
	}
	var rows [][]string
	for _, it := range items {
		d := it.Deployment
		you := "yes"
		if !it.CanDecide {
			you = "no: " + it.Why
		}
		rows = append(rows, []string{d.ID, strings.TrimPrefix(d.Repo, "hosted:"), d.Environment, d.ReleaseID + " " + short(d.Commit),
			fmt.Sprintf("%d of %d", len(d.Approvers), d.Required), d.RequestedBy, you})
	}
	table(stdout, []string{"DEPLOYMENT", "REPOSITORY", "ENVIRONMENT", "RELEASE", "APPROVED", "REQUESTED BY", "YOU CAN DECIDE"}, rows)
	return exitOK
}

func approve(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlags("approve", stderr)
	reject := fs.Bool("reject", false, "reject instead of approve")
	comment := fs.String("comment", "", "why (kept with the signed decision)")
	pos, err := parse(fs, args)
	if err != nil || len(pos) != 1 {
		fmt.Fprintf(stderr, "usage: %s approve <deployment-id> [--reject] [--comment <text>]\n", prog)
		return exitUsage
	}
	c, err := newClient()
	if err != nil {
		return failAPI(stderr, err)
	}
	decision := "approve"
	if *reject {
		decision = "reject"
	}
	var d deployment
	if err := c.do(ctx, "POST", "/api/deployments/"+url.PathEscape(pos[0])+"/decision", map[string]string{"decision": decision, "comment": *comment}, &d); err != nil {
		return failAPI(stderr, err)
	}
	printDeployment(stdout, "Signed "+decision+":", d)
	return exitOK
}

// ---- engagements ------------------------------------------------------------------

type engagementCard struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Customer     string   `json:"customer"`
	Stage        string   `json:"stage"`
	GoLive       string   `json:"goLive"`
	Repos        []string `json:"repos"`
	Team         []string `json:"team"`
	Sponsors     []string `json:"sponsors"`
	Requirements int      `json:"requirements"`
	SignedOff    int      `json:"signedOff"`
	MustOpen     int      `json:"mustOpen"`
	Documents    int      `json:"documents"`
	Decks        int      `json:"decks"`
	Awaiting     int      `json:"awaitingCustomer"`
	Drafts       int      `json:"draftDeliverables"`
	DaysToGoLive *int     `json:"daysToGoLive"`
	Scope        struct {
		Agreed  bool `json:"agreed"`
		Changed bool `json:"changed"`
		Pending bool `json:"pending"`
	} `json:"scope"`
}

func engagementsCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlags("engagements", stderr)
	asJSON := jsonFlag(fs)
	if _, err := parse(fs, args); err != nil {
		return exitUsage
	}
	c, err := newClient()
	if err != nil {
		return failAPI(stderr, err)
	}
	raw, _, err := c.raw(ctx, "GET", "/api/engagements", nil)
	if err != nil {
		return failAPI(stderr, err)
	}
	if *asJSON {
		printJSON(stdout, raw)
		return exitOK
	}
	var es []engagementCard
	if err := json.Unmarshal(raw, &es); err != nil {
		return fail(stderr, exitErr, err)
	}
	if len(es) == 0 {
		fmt.Fprintln(stdout, "No engagements you can see.")
		return exitOK
	}
	var rows [][]string
	for _, e := range es {
		rows = append(rows, []string{e.ID, e.Customer, e.Name, e.Stage, e.GoLive, fmt.Sprintf("%d of %d", e.SignedOff, e.Requirements)})
	}
	table(stdout, []string{"ID", "CUSTOMER", "ENGAGEMENT", "STAGE", "GO-LIVE", "SIGNED OFF"}, rows)
	return exitOK
}

func engagementCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlags("engagement", stderr)
	asJSON := jsonFlag(fs)
	pos, err := parse(fs, args)
	if err != nil || len(pos) != 1 {
		fmt.Fprintf(stderr, "usage: %s engagement <id>\n", prog)
		return exitUsage
	}
	c, err := newClient()
	if err != nil {
		return failAPI(stderr, err)
	}
	raw, _, err := c.raw(ctx, "GET", "/api/engagements/"+url.PathEscape(pos[0]), nil)
	if err != nil {
		return failAPI(stderr, err)
	}
	if *asJSON {
		printJSON(stdout, raw)
		return exitOK
	}
	var e engagementCard
	if err := json.Unmarshal(raw, &e); err != nil {
		return fail(stderr, exitErr, err)
	}
	golive := e.GoLive
	if e.DaysToGoLive != nil {
		golive += fmt.Sprintf(" (in %d days)", *e.DaysToGoLive)
	}
	scope := "not agreed yet"
	switch {
	case e.Scope.Changed:
		scope = "changed after the customer agreed it: ask again"
	case e.Scope.Agreed:
		scope = "agreed by the customer"
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	for _, kv := range [][2]string{
		{"Engagement", e.Name}, {"Customer", e.Customer}, {"Stage", e.Stage}, {"Go-live", golive},
		{"Repositories", strings.Join(e.Repos, ", ")}, {"Delivery team", strings.Join(e.Team, ", ")}, {"Customer sponsors", strings.Join(e.Sponsors, ", ")},
		{"Scope", scope}, {"Requirements", fmt.Sprintf("%d, %d signed off, %d must-haves open, %d waiting for the customer", e.Requirements, e.SignedOff, e.MustOpen, e.Awaiting)},
		{"Documents", fmt.Sprint(e.Documents)}, {"Drafts to review", fmt.Sprint(e.Drafts)}, {"Presentations", fmt.Sprint(e.Decks)},
	} {
		fmt.Fprintf(tw, "%s\t%s\n", kv[0], kv[1])
	}
	tw.Flush()
	return exitOK
}

func scopeCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlags("scope", stderr)
	asJSON := jsonFlag(fs)
	pos, err := parse(fs, args)
	if err != nil || len(pos) != 1 {
		fmt.Fprintf(stderr, "usage: %s scope <engagement-id>\n", prog)
		return exitUsage
	}
	c, err := newClient()
	if err != nil {
		return failAPI(stderr, err)
	}
	raw, _, err := c.raw(ctx, "GET", "/api/engagements/"+url.PathEscape(pos[0])+"/requirements", nil)
	if err != nil {
		return failAPI(stderr, err)
	}
	if *asJSON {
		printJSON(stdout, raw)
		return exitOK
	}
	var rs []struct {
		ID, Title, Priority, Status string
		Acceptance                  []string
	}
	if err := json.Unmarshal(raw, &rs); err != nil {
		return fail(stderr, exitErr, err)
	}
	if len(rs) == 0 {
		fmt.Fprintln(stdout, "No requirements yet.")
		return exitOK
	}
	var rows [][]string
	for _, r := range rs {
		rows = append(rows, []string{r.ID, r.Priority, r.Status, clip(r.Title, 70), fmt.Sprint(len(r.Acceptance))})
	}
	table(stdout, []string{"ID", "PRIORITY", "STATUS", "REQUIREMENT", "CHECKS"}, rows)
	return exitOK
}

func deckCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlags("deck", stderr)
	kind := fs.String("kind", "", "scope-review, golive-readiness or handover")
	out := fs.String("out", "", "file to write (default: the server's file name, in this folder)")
	pos, err := parse(fs, args)
	if err != nil || len(pos) != 1 || *kind == "" {
		fmt.Fprintf(stderr, "usage: %s deck <engagement-id> --kind scope-review|golive-readiness|handover [--out <file.pptx>]\n", prog)
		return exitUsage
	}
	c, err := newClient()
	if err != nil {
		return failAPI(stderr, err)
	}
	var d struct {
		ID, Title, FileName string
		Slides              int
		Digest              string
	}
	eid := url.PathEscape(pos[0])
	if err := c.do(ctx, "POST", "/api/engagements/"+eid+"/decks", map[string]any{"kind": *kind}, &d); err != nil {
		return failAPI(stderr, err)
	}
	raw, _, err := c.raw(ctx, "GET", "/api/engagements/"+eid+"/decks/"+url.PathEscape(d.ID)+"/file", nil)
	if err != nil {
		return failAPI(stderr, err)
	}
	path := *out
	if path == "" {
		path = filepath.Base(d.FileName)
	}
	if err := writeAtomic(path, raw); err != nil {
		return fail(stderr, exitErr, err)
	}
	fmt.Fprintf(stdout, "Wrote %s: %s, %d slides (%s)\n", path, d.Title, d.Slides, d.Digest)
	return exitOK
}

func evidenceCmd(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlags("evidence", stderr)
	out := fs.String("out", "", "write the evidence pack (JSON) to this file")
	pos, err := parse(fs, args)
	if err != nil || len(pos) != 1 {
		fmt.Fprintf(stderr, "usage: %s evidence <engagement-id> [--out <file.json>]\n", prog)
		return exitUsage
	}
	c, err := newClient()
	if err != nil {
		return failAPI(stderr, err)
	}
	raw, _, err := c.raw(ctx, "GET", "/api/engagements/"+url.PathEscape(pos[0])+"/evidence", nil)
	if err != nil {
		return failAPI(stderr, err)
	}
	var pack struct {
		Evidence struct {
			SignOffs     []json.RawMessage `json:"signOffs"`
			Outstanding  []json.RawMessage `json:"outstanding"`
			Audit        []json.RawMessage `json:"audit"`
			AuditIntact  bool              `json:"auditIntact"`
			AuditProblem string            `json:"auditProblem"`
		} `json:"evidence"`
		Deployments []json.RawMessage `json:"deployments"`
		Runs        []json.RawMessage `json:"runs"`
	}
	if err := json.Unmarshal(raw, &pack); err != nil {
		return fail(stderr, exitErr, err)
	}
	ev := pack.Evidence
	if *out != "" {
		if err := writeAtomic(*out, raw); err != nil {
			return fail(stderr, exitErr, err)
		}
		fmt.Fprintf(stdout, "Wrote %s\n", *out)
	}
	trail := "audit trail intact"
	if !ev.AuditIntact {
		trail = "AUDIT TRAIL BROKEN: " + ev.AuditProblem
	}
	fmt.Fprintf(stdout, "%d signed decisions, %d requirements without sign-off, %d audit entries, %d deployments, %d sealed release bundles, %s\n",
		len(ev.SignOffs), len(ev.Outstanding), len(ev.Audit), len(pack.Deployments), len(pack.Runs), trail)
	if !ev.AuditIntact {
		return exitUnverify
	}
	return exitOK
}
