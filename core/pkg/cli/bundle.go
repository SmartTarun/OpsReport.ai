// Package cli is the Ops-release.ai command-line tool, installed as
// opsrelease (and as oprelease, its earlier name, which keeps working).
//
// Offline, on the FDE's machine:
//
//	opsrelease keygen --out policy
//	opsrelease bundle create --spec oprelease.json --key policy.key --out bundle.json
//	opsrelease bundle verify --bundle bundle.json --trust policy.pub [--json]
//	opsrelease preflight --bundle bundle.json --spec oprelease.json --trust policy.pub [--json]
//
// Against an Ops-release.ai server (see server.go): login, releases,
// promote, rollback, approvals, approve, engagements, scope, deck, evidence.
//
// Exit codes: 0 ok, 1 error, 2 usage, 3 not signed in, 4 busy (a live runner
// holds a workspace lease), 6 not releasable (a policy denied or preflight
// found drift), 7 bundle failed verification.
package cli

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/bundle"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/bundlebuild"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/intoto"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/lease"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/policy"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/preflight"
)

const (
	exitOK       = 0
	exitErr      = 1
	exitUsage    = 2
	exitAuth     = 3
	exitBusy     = 4
	exitDenied   = 6
	exitUnverify = 7
)

// Version is set at build time (-ldflags "-X .../pkg/cli.Version=1.2.3").
var Version = "dev"

// prog is the name the tool was started as, for messages.
var prog = "opsrelease"

const usageText = `Ops-release.ai command line

Release bundles (offline):
  %[1]s keygen --out <prefix>
  %[1]s bundle create --spec <oprelease.json> --key <policy.key> --out <bundle.json>
  %[1]s bundle verify --bundle <bundle.json> --trust <policy.pub> [--json]
  %[1]s preflight --bundle <bundle.json> --spec <oprelease.json> --trust <policy.pub> [--json]

Cloud and QE agents (offline, on files):
  %[1]s cloud-agent scan --plan [ws=]<plan.json> [--scanner trivy.json] [--usage u.json] [--series s.json] [--env prod --production] [--sign <policy.key>] [--fail-on high] [--json]
  %[1]s cloud-agent advise --brd <brd.pdf|docx|md> [--json]
  %[1]s qe review --junit <run.xml> [--junit ...] [--coverage lcov.info] [--baseline 80] [--defects defects.json] [--json]

Deploy helpers (inside a pipeline; credentials come from the environment):
  %[1]s s3 upload <dir> s3://<bucket>/<prefix>    signed upload of every file in dir

Server (sign in once with a personal access token from the console):
  %[1]s login --server <url> [--token <token>]    (or set OPSRELEASE_TOKEN)
  %[1]s logout | whoami
  %[1]s releases [--repo <owner/name>]
  %[1]s promote <release-id> --env <environment> [--wait]
  %[1]s rollback --repo <owner/name> --env <environment> [--to <release-id>] [--yes] [--wait]
  %[1]s approvals
  %[1]s approve <deployment-id> [--reject] [--comment <text>]
  %[1]s engagements
  %[1]s engagement <id>
  %[1]s scope <engagement-id>
  %[1]s deck <engagement-id> --kind scope-review|golive-readiness|handover [--out <file.pptx>]
  %[1]s evidence <engagement-id> [--out <file.json>]

  %[1]s version
Add --json to server commands for machine-readable output.
`

func usage(w io.Writer) { fmt.Fprintf(w, usageText, prog) }

// Main runs the tool and exits. name is the binary's name for messages.
func Main(name string) {
	prog = name
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// Run runs one command and returns its exit code (Main without the exit).
func Run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return run(ctx, args, stdout, stderr)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return exitUsage
	}
	switch {
	case args[0] == "keygen":
		return keygen(args[1:], stdout, stderr)
	case args[0] == "bundle" && len(args) > 1 && args[1] == "create":
		return create(ctx, args[2:], stdout, stderr)
	case args[0] == "bundle" && len(args) > 1 && args[1] == "verify":
		return verify(args[2:], stdout, stderr)
	case args[0] == "cloud-agent" && len(args) > 1 && args[1] == "scan":
		return cloudScan(ctx, args[2:], stdout, stderr)
	case args[0] == "cloud-agent" && len(args) > 1 && args[1] == "advise":
		return cloudAdvise(ctx, args[2:], stdout, stderr)
	case args[0] == "qe" && len(args) > 1 && args[1] == "review":
		return qeReview(ctx, args[2:], stdout, stderr)
	case args[0] == "s3" && len(args) > 1 && args[1] == "upload":
		return s3Upload(ctx, args[2:], stdout, stderr)
	case args[0] == "preflight":
		return runPreflight(ctx, args[1:], stdout, stderr)
	case args[0] == "version" || args[0] == "--version":
		fmt.Fprintf(stdout, "%s %s (Ops-release.ai)\n", prog, Version)
		return exitOK
	case args[0] == "help" || args[0] == "-h" || args[0] == "--help":
		usage(stdout)
		return exitOK
	}
	if cmd, ok := serverCommands[args[0]]; ok {
		return cmd(ctx, args[1:], stdout, stderr)
	}
	usage(stderr)
	return exitUsage
}

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

func newFlags(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	return fs
}

func fail(stderr io.Writer, code int, err error) int {
	fmt.Fprintln(stderr, prog+":", err)
	return code
}

// ---- keys -----------------------------------------------------------------

func keygen(args []string, stdout, stderr io.Writer) int {
	fs := newFlags("keygen", stderr)
	out := fs.String("out", "", "path prefix; writes <prefix>.key and <prefix>.pub")
	if fs.Parse(args) != nil || *out == "" {
		fs.Usage()
		return exitUsage
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return fail(stderr, exitErr, err)
	}
	keyPath := *out + ".key"
	f, err := os.OpenFile(keyPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fail(stderr, exitErr, err) // never overwrite an existing key
	}
	_, werr := fmt.Fprintln(f, hex.EncodeToString(priv.Seed()))
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return fail(stderr, exitErr, werr)
	}
	if err := os.WriteFile(*out+".pub", []byte(hex.EncodeToString(pub)+"\n"), 0o644); err != nil {
		return fail(stderr, exitErr, err)
	}
	fmt.Fprintf(stdout, "keyId %s\n", dsse.KeyIDFor(pub))
	return exitOK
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

func loadSigner(path string) (*dsse.Ed25519Signer, error) {
	seed, err := readHex(path, ed25519.SeedSize)
	if err != nil {
		return nil, err
	}
	return dsse.NewEd25519Signer(ed25519.NewKeyFromSeed(seed)), nil
}

func loadKeyring(paths []string) (dsse.Keyring, error) {
	if len(paths) == 0 {
		return nil, errors.New("at least one --trust public key is required")
	}
	var vs []dsse.Verifier
	for _, p := range paths {
		pub, err := readHex(p, ed25519.PublicKeySize)
		if err != nil {
			return nil, err
		}
		vs = append(vs, dsse.NewEd25519Verifier(ed25519.PublicKey(pub)))
	}
	return dsse.NewKeyring(vs...), nil
}

// ---- bundle create ----------------------------------------------------------

func create(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlags("bundle create", stderr)
	var (
		specPath   = fs.String("spec", "oprelease.json", "release spec")
		keyPath    = fs.String("key", "", "policy attestation signing key (from keygen)")
		out        = fs.String("out", "bundle.json", "where to write the sealed bundle")
		createdAt  = fs.String("created-at", "", "RFC 3339 timestamp to use instead of now (reproducible builds)")
		allowDirty = fs.Bool("allow-dirty", false, "allow uncommitted changes in the git work tree")
		opaBin     = fs.String("opa", "", "opa binary (default: spec opa.binary or \"opa\")")
		tfBin      = fs.String("terraform", "terraform", "terraform binary (for state pull)")
		gitBin     = fs.String("git", "git", "git binary")
		asJSON     = fs.Bool("json", false, "print a JSON summary")
	)
	if fs.Parse(args) != nil || *keyPath == "" {
		fs.Usage()
		return exitUsage
	}
	spec, err := bundlebuild.LoadSpec(*specPath)
	if err != nil {
		return fail(stderr, exitErr, err)
	}
	if *opaBin != "" {
		spec.OPA.Binary = *opaBin
	}
	signer, err := loadSigner(*keyPath)
	if err != nil {
		return fail(stderr, exitErr, err)
	}
	now := time.Now
	if *createdAt != "" {
		ts, err := time.Parse(time.RFC3339, *createdAt)
		if err != nil {
			return fail(stderr, exitUsage, fmt.Errorf("--created-at: %w", err))
		}
		now = func() time.Time { return ts }
	}
	res, err := bundlebuild.Builder{
		Signers: []dsse.Signer{signer}, Now: now, AllowDirty: *allowDirty,
		GitBin: *gitBin, TerraformBin: *tfBin,
	}.Build(ctx, spec)
	if err != nil {
		return fail(stderr, exitErr, err)
	}
	enc, err := res.Bundle.Encode()
	if err != nil {
		return fail(stderr, exitErr, err)
	}
	if err := writeAtomic(*out, enc); err != nil {
		return fail(stderr, exitErr, err)
	}
	if *asJSON {
		writeJSON(stdout, map[string]any{"bundleDigest": res.Digest, "out": *out, "denied": res.Denied, "results": res.Results})
	} else {
		fmt.Fprintf(stdout, "bundle %s -> %s\n", res.Digest, *out)
		for _, r := range res.Results {
			fmt.Fprintf(stdout, "  %-6s %-8s %s %s\n", r.Decision, r.Category, r.PolicyID, strings.Join(r.Violations, "; "))
		}
	}
	if res.Denied {
		fmt.Fprintln(stderr, prog+": one or more policies denied the release; the bundle is written as evidence but will not verify")
		return exitDenied
	}
	return exitOK
}

func writeAtomic(path string, b []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".bundle-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(b); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func writeJSON(w io.Writer, v any) {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func readBundle(path string) (bundle.SealedBundle, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return bundle.SealedBundle{}, err
	}
	return bundle.Decode(raw)
}

// ---- bundle verify ----------------------------------------------------------

// View is the read-only JSON view of a bundle ("oprelease.ai/bundle-view/v1"),
// shared with the canvas UI. Policy results are decoded from attestations that
// verify cryptographically, even when the release as a whole is not approved,
// so the UI can show why.
type View struct {
	Schema       string          `json:"schema"`
	BundleDigest string          `json:"bundleDigest"`
	Verified     bool            `json:"verified"`
	Error        string          `json:"error,omitempty"`
	Manifest     bundle.Manifest `json:"manifest"`
	Policies     []PolicyView    `json:"policies"`
}

type PolicyView struct {
	bundle.PolicyResult
	Signers []string `json:"signers"`
	Error   string   `json:"error,omitempty"`
}

func buildView(sb bundle.SealedBundle, opts bundle.VerifyOptions) View {
	v := View{Schema: "oprelease.ai/bundle-view/v1", Manifest: sb.Manifest, Policies: []PolicyView{}}
	digest, err := sb.Manifest.Digest()
	if err != nil {
		v.Error = err.Error()
		return v
	}
	v.BundleDigest = digest
	for _, env := range sb.PolicyAttestations {
		var pv PolicyView
		signers, err := intoto.VerifyStatement(env, opts.PolicyKeys, opts.Threshold, bundle.SubjectFor(digest), bundle.PolicyResultPredicateType, &pv.PolicyResult)
		pv.Signers = signers
		if pv.Signers == nil {
			pv.Signers = []string{}
		}
		if err != nil {
			pv.Error = err.Error()
		}
		v.Policies = append(v.Policies, pv)
	}
	if _, err := bundle.Verify(sb, opts); err != nil {
		v.Error = err.Error()
	} else {
		v.Verified = true
	}
	return v
}

func verify(args []string, stdout, stderr io.Writer) int {
	fs := newFlags("bundle verify", stderr)
	var trust multi
	path := fs.String("bundle", "bundle.json", "sealed bundle")
	threshold := fs.Int("threshold", 1, "distinct trusted signatures required per attestation")
	asJSON := fs.Bool("json", false, "print the bundle view as JSON")
	fs.Var(&trust, "trust", "trusted policy public key file (repeatable)")
	if fs.Parse(args) != nil {
		return exitUsage
	}
	keys, err := loadKeyring(trust)
	if err != nil {
		return fail(stderr, exitUsage, err)
	}
	sb, err := readBundle(*path)
	if err != nil {
		return fail(stderr, exitUnverify, err)
	}
	v := buildView(sb, bundle.VerifyOptions{PolicyKeys: keys, Threshold: *threshold})
	if *asJSON {
		writeJSON(stdout, v)
	} else {
		fmt.Fprintf(stdout, "bundle %s  version %s  commit %s\n", v.BundleDigest, sb.Manifest.Metadata.VersionID, sb.Manifest.Metadata.CommitSHA)
		for _, p := range v.Policies {
			fmt.Fprintf(stdout, "  %-6s %-8s %s %s%s\n", p.Decision, p.Category, p.PolicyID, strings.Join(p.Violations, "; "), p.Error)
		}
	}
	if !v.Verified {
		fmt.Fprintln(stderr, prog+": NOT VERIFIED:", v.Error)
		return exitUnverify
	}
	fmt.Fprintln(stderr, prog+": verified")
	return exitOK
}

// ---- preflight ------------------------------------------------------------

func runPreflight(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlags("preflight", stderr)
	var trust multi
	var (
		path      = fs.String("bundle", "bundle.json", "sealed bundle")
		specPath  = fs.String("spec", "oprelease.json", "release spec (locates workspaces)")
		stateDir  = fs.String("state-dir", ".oprelease", "oprelease-apply state directory (lease records)")
		threshold = fs.Int("threshold", 1, "distinct trusted signatures required per attestation")
		tfBin     = fs.String("terraform", "terraform", "terraform binary (for state pull)")
		principal = fs.String("principal", os.Getenv("USER"), "identity requesting promotion (passed to gates)")
		asJSON    = fs.Bool("json", false, "print the report as JSON")
	)
	fs.Var(&trust, "trust", "trusted policy public key file (repeatable)")
	if fs.Parse(args) != nil {
		return exitUsage
	}
	keys, err := loadKeyring(trust)
	if err != nil {
		return fail(stderr, exitUsage, err)
	}
	sb, err := readBundle(*path)
	if err != nil {
		return fail(stderr, exitUnverify, err)
	}
	spec, err := bundlebuild.LoadSpec(*specPath)
	if err != nil {
		return fail(stderr, exitErr, err)
	}
	o := preflight.Options{
		Verify: bundle.VerifyOptions{PolicyKeys: keys, Threshold: *threshold},
		Spec:   spec, TerraformBin: *tfBin,
		Subject: policy.Subject{Principal: *principal},
		Gates:   gates(),
	}
	// Only read an existing lease store; preflight must not create state.
	leaseDir := filepath.Join(*stateDir, "leases")
	if _, err := os.Stat(leaseDir); err == nil {
		if o.Leases, err = lease.NewFileStore(leaseDir); err != nil {
			return fail(stderr, exitErr, err)
		}
	}
	rep, err := preflight.Run(ctx, sb, o)
	if err != nil {
		return fail(stderr, exitErr, err)
	}
	if *asJSON {
		writeJSON(stdout, rep)
	} else {
		fmt.Fprintf(stdout, "preflight %s\n", rep.BundleDigest)
		for _, c := range rep.Checks {
			fmt.Fprintf(stdout, "  %-4s %-20s %-16s %s\n", c.Status, c.Name, c.Workspace, c.Detail)
		}
	}
	switch {
	case rep.Ready:
		fmt.Fprintln(stderr, prog+": ready to promote")
		return exitOK
	case rep.Busy:
		fmt.Fprintln(stderr, prog+": busy, another runner holds a workspace lease")
		return exitBusy
	default:
		fmt.Fprintln(stderr, prog+": not ready")
		return exitDenied
	}
}

// gates returns the promotion gates compiled into this binary. Open core has
// none; an enterprise build links its RBAC/tenancy gates via core/pkg/policy.
var gates = func() policy.Chain { return nil }
