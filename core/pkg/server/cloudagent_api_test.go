package server

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/agents"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/cloudagent"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/engagements"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/qeagent"
)

const acmeDir = "../../../examples/cloud-agent/acme-retail"

func acmeFile(t *testing.T, n string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(acmeDir, n))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestCloudAgentAPI(t *testing.T) {
	var mem *cloudagent.Memory
	_, priv, _ := ed25519.GenerateKey(nil)
	signer := dsse.NewEd25519Signer(priv)
	c := setupConsoleWith(t, func(o *Options) {
		m, err := cloudagent.OpenMemory(filepath.Join(t.TempDir(), "cloudagent.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { m.Close() })
		mem = m
		a := &cloudagent.Agent{Memory: m, Index: &agents.Index{}}
		reg := agents.NewRegistry()
		reg.Register(a.Card())
		reg.Register((&qeagent.Agent{}).Card())
		o.CloudAgent = CloudAgentOptions{Agent: a, Registry: reg, Signer: signer}
		o.Roles = Roles{Customers: []string{"bob"}}
	})
	var e engagements.Engagement
	if code := c.call("tarun", "POST", "/api/engagements", map[string]any{"name": "Storefront move", "customer": "Acme Retail"}, &e); code != 201 {
		t.Fatalf("create %d", code)
	}
	var d engagements.Document
	if code := c.call("tarun", "POST", "/api/engagements/"+e.ID+"/documents", map[string]string{"name": "brd-storefront.md", "category": "requirements",
		"contentBase64": base64.StdEncoding.EncodeToString(acmeFile(t, "brd-storefront.md"))}, &d); code != 201 {
		t.Fatalf("upload %d", code)
	}
	base := "/api/engagements/" + e.ID + "/cloud-agent/"

	// BRD in the engagement -> hosting advice
	var adv cloudagent.Advice
	if code := c.call("tarun", "POST", base+"advise", map[string]any{"documentId": d.ID}, &adv); code != 200 || adv.Recommended != "aws" || adv.Options[0].Region != "eu-west-2 (London)" {
		t.Fatalf("advise %d %+v", code, adv.Options)
	}
	// email about it (no model: template)
	var em cloudagent.Email
	if code := c.call("tarun", "POST", base+"email", map[string]any{"kind": "hosting", "to": "Priya", "advice": adv}, &em); code != 200 || !strings.Contains(em.Body, "Hi Priya") || !strings.Contains(em.Body, "tarun") {
		t.Fatalf("email %d %+v", code, em)
	}
	// scan with a signed report and a failing gate
	var sc struct {
		Report   cloudagent.Report     `json:"report"`
		Digest   string                `json:"digest"`
		Envelope dsse.Envelope         `json:"envelope"`
		Vulns    cloudagent.VulnReport `json:"vulnerabilities"`
		VulnMD   string                `json:"vulnerabilityMarkdown"`
		VulnEnv  dsse.Envelope         `json:"vulnerabilityEnvelope"`
		Gate     struct {
			Pass    bool     `json:"pass"`
			Reasons []string `json:"reasons"`
		} `json:"gate"`
	}
	in := map[string]any{"environment": map[string]any{"name": "prod", "production": true}, "plans": map[string]json.RawMessage{"prod": acmeFile(t, "plan-prod.json")},
		"scanners": []map[string]any{{"name": "storefront image", "data": json.RawMessage(acmeFile(t, "trivy-storefront.json"))}}}
	if code := c.call("tarun", "POST", base+"scan", in, &sc); code != 200 || sc.Gate.Pass || len(sc.Envelope.Signatures) != 1 || !strings.HasPrefix(sc.Digest, "sha256:") {
		t.Fatalf("scan %d gate %+v", code, sc.Gate)
	}
	if _, _, err := cloudagent.VerifyReport(sc.Envelope, dsse.NewKeyring(signer.Verifier()), 1); err != nil {
		t.Fatalf("signed report does not verify: %v", err)
	}
	if sc.Vulns.Total == 0 || sc.Vulns.ScanDigest != sc.Digest || !strings.Contains(sc.VulnMD, "# Vulnerability report") {
		t.Fatalf("vulnerability report %+v", sc.Vulns)
	}
	if _, _, err := cloudagent.VerifyVulnReport(sc.VulnEnv, dsse.NewKeyring(signer.Verifier()), 1); err != nil {
		t.Fatalf("signed vulnerability report does not verify: %v", err)
	}
	// accept a risk, then it is in memory
	f := sc.Report.Findings[0]
	if code := c.call("tarun", "POST", base+"accept", map[string]any{"findingId": f.ID}, nil); code != 400 {
		t.Fatalf("accept without reason %d", code)
	}
	if code := c.call("tarun", "POST", base+"accept", map[string]any{"findingId": f.ID, "reason": "compensating control: WAF"}, nil); code != 201 {
		t.Fatalf("accept %d", code)
	}
	var es []cloudagent.Entry
	if code := c.call("tarun", "GET", base+"memory", nil, &es); code != 200 || len(es) != 4 { // advice, email, scan, accept
		t.Fatalf("memory %d %d", code, len(es))
	}
	// ask: answered from the engagement's BRD
	var ans cloudagent.Answer
	if code := c.call("tarun", "POST", base+"ask", map[string]string{"question": "What RPO does Acme need?"}, &ans); code != 200 || len(ans.Sources) == 0 || ans.Sources[0].Doc != "brd-storefront.md" {
		t.Fatalf("ask %d %+v", code, ans)
	}
	// agent-to-agent over HTTP
	var res agents.Result
	if code := c.call("tarun", "POST", base+"skills/cloud.extract", map[string]any{"name": "b.txt", "text": "We need 99.95% uptime."}, &res); code != 200 || !strings.Contains(string(res.Output), "99.95") {
		t.Fatalf("skill %d %s", code, res.Output)
	}
	if code := c.call("tarun", "POST", base+"skills/nope.x", map[string]any{}, nil); code != 404 {
		t.Fatalf("unknown skill %d", code)
	}
	// a customer who is not invited cannot see the engagement at all
	if code := c.call("bob", "POST", base+"advise", map[string]any{"documentId": d.ID}, nil); code != 404 && code != 403 {
		t.Fatalf("customer %d", code)
	}
	if code := c.call("tarun", "GET", "/api/engagements/nope/cloud-agent/status", nil, nil); code != 404 {
		t.Fatalf("missing engagement %d", code)
	}
	if _, err := mem.Verify(t.Context()); err != nil {
		t.Fatal(err)
	}
}
