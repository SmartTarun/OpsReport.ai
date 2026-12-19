package cloudagent

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/llm"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/policy"
)

const acme = "../../../examples/cloud-agent/acme-retail"

func read(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(acme, name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func inv(t *testing.T, name string) Inventory {
	t.Helper()
	i, err := Parse(name, read(t, name))
	if err != nil {
		t.Fatal(err)
	}
	return i
}

func rules(fs []Finding) map[string][]string {
	out := map[string][]string{}
	for _, f := range fs {
		out[f.Rule] = append(out[f.Rule], f.Resource)
	}
	for k := range out {
		sort.Strings(out[k])
	}
	return out
}

func find(fs []Finding, rule, res string) *Finding {
	for i := range fs {
		if fs[i].Rule == rule && fs[i].Resource == res {
			return &fs[i]
		}
	}
	return nil
}

var fixedNow = func() time.Time { return time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC) }

// --- inventory -----------------------------------------------------------------

func TestParsePlanSkipsDeletesAndData(t *testing.T) {
	raw := []byte(`{"resource_changes":[
	 {"address":"aws_s3_bucket.a","mode":"managed","type":"aws_s3_bucket","change":{"actions":["create"],"after":{"bucket":"a"}}},
	 {"address":"aws_s3_bucket.gone","mode":"managed","type":"aws_s3_bucket","change":{"actions":["delete"],"after":null}},
	 {"address":"data.aws_caller_identity.me","mode":"data","type":"aws_caller_identity","change":{"actions":["read"],"after":{}}},
	 {"address":"azurerm_resource_group.rg","mode":"managed","type":"azurerm_resource_group","change":{"actions":["delete","create"],"after":{"name":"rg"}}}]}`)
	i, err := Parse("prod", raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(i.Resources) != 2 || i.Resources[0].Cloud != AWS || i.Resources[1].Cloud != Azure || i.Resources[1].Action != "replace" {
		t.Fatalf("got %+v", i.Resources)
	}
}

func TestParseStateWalksChildModules(t *testing.T) {
	raw := []byte(`{"values":{"root_module":{"resources":[{"address":"google_compute_firewall.f","mode":"managed","type":"google_compute_firewall","values":{"name":"f"}}],
	 "child_modules":[{"resources":[{"address":"module.db.aws_db_instance.x","mode":"managed","type":"aws_db_instance","values":{"publicly_accessible":true}}]}]}}}`)
	i, err := Parse("", raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(i.Resources) != 2 || i.Resources[1].Address != "module.db.aws_db_instance.x" {
		t.Fatalf("got %+v", i.Resources)
	}
	if fs := ScanSecurity(i, DefaultSecurityRules()); find(fs, "SEC-AWS-RDS-PUBLIC", "module.db.aws_db_instance.x") == nil {
		t.Fatalf("child module resource not scanned: %+v", fs)
	}
}

func TestParseRejectsOtherJSON(t *testing.T) {
	for _, raw := range []string{`not json`, `{"foo":1}`} {
		if _, err := Parse("x", []byte(raw)); err == nil {
			t.Fatalf("%s: want error", raw)
		}
	}
}

// --- security ------------------------------------------------------------------

func TestSecurityAcmeProd(t *testing.T) {
	got := rules(ScanSecurity(inv(t, "plan-prod.json"), DefaultSecurityRules()))
	want := map[string][]string{
		"SEC-AWS-SG-OPEN-ADMIN":  {"aws_security_group.web"},
		"SEC-AWS-S3-PUBLIC":      {"aws_s3_bucket_acl.product_images"},
		"SEC-AWS-S3-ENCRYPTION":  {"aws_s3_bucket.product_images"},
		"SEC-AWS-RDS-PUBLIC":     {"aws_db_instance.legacy_reports"},
		"SEC-AWS-RDS-ENCRYPTION": {"aws_db_instance.legacy_reports"},
		"SEC-AWS-EBS-ENCRYPTION": {"aws_ebs_volume.search_data"},
		"SEC-AWS-IAM-WILDCARD":   {"aws_iam_policy.ci_deployer"},
		"SEC-AWS-EC2-IMDSV1":     {"aws_instance.storefront[0]"},
		"SEC-AZ-STORAGE-PUBLIC":  {"azurerm_storage_account.loyalty"},
		"SEC-AZ-STORAGE-TLS":     {"azurerm_storage_account.loyalty"},
		"SEC-AZ-NSG-OPEN-ADMIN":  {"azurerm_network_security_group.loyalty"},
		"SEC-GCP-FW-OPEN-ADMIN":  {"google_compute_firewall.analytics"},
		"SEC-GCP-BUCKET-PUBLIC":  {"google_storage_bucket_iam_member.exports"},
	}
	for r, res := range want {
		if strings.Join(got[r], ",") != strings.Join(res, ",") {
			t.Errorf("%s: got %v want %v", r, got[r], res)
		}
	}
	for r := range got {
		if _, ok := want[r]; !ok {
			t.Errorf("unexpected finding %s on %v", r, got[r])
		}
	}
}

func TestSecurityNoFalsePositives(t *testing.T) {
	raw := []byte(`{"resource_changes":[
	 {"address":"aws_security_group.ok","mode":"managed","type":"aws_security_group","change":{"actions":["create"],"after":{"ingress":[{"from_port":443,"to_port":443,"cidr_blocks":["0.0.0.0/0"]},{"from_port":22,"to_port":22,"cidr_blocks":["10.0.0.0/8"]}]}}},
	 {"address":"azurerm_network_security_rule.deny","mode":"managed","type":"azurerm_network_security_rule","change":{"actions":["create"],"after":{"direction":"Inbound","access":"Deny","source_address_prefix":"*","destination_port_range":"22"}}},
	 {"address":"google_compute_firewall.egress","mode":"managed","type":"google_compute_firewall","change":{"actions":["create"],"after":{"direction":"EGRESS","source_ranges":["0.0.0.0/0"],"allow":[{"ports":["22"]}]}}},
	 {"address":"aws_iam_policy.scoped","mode":"managed","type":"aws_iam_policy","change":{"actions":["create"],"after":{"policy":"{\"Statement\":[{\"Effect\":\"Allow\",\"Action\":\"s3:GetObject\",\"Resource\":\"*\"}]}"}}}]}`)
	i, _ := Parse("x", raw)
	if fs := ScanSecurity(i, DefaultSecurityRules()); len(fs) != 0 {
		t.Fatalf("want no findings, got %+v", fs)
	}
}

func TestSecurityAllTrafficRule(t *testing.T) {
	raw := []byte(`{"resource_changes":[{"address":"aws_vpc_security_group_ingress_rule.all","mode":"managed","type":"aws_vpc_security_group_ingress_rule","change":{"actions":["create"],"after":{"ip_protocol":"-1","cidr_ipv4":"0.0.0.0/0"}}}]}`)
	i, _ := Parse("x", raw)
	if fs := ScanSecurity(i, DefaultSecurityRules()); len(fs) != 1 || fs[0].Severity != Critical {
		t.Fatalf("got %+v", fs)
	}
}

// --- cost ----------------------------------------------------------------------

func TestCostAcmeProd(t *testing.T) {
	var usage map[string]Usage
	if err := json.Unmarshal(read(t, "usage-prod.json"), &usage); err != nil {
		t.Fatal(err)
	}
	fs := ScanCost(inv(t, "plan-prod.json"), nil, Env{Name: "prod", Production: true}, usage)
	check := func(rule, res string, saving float64) {
		t.Helper()
		f := find(fs, rule, res)
		if f == nil {
			t.Fatalf("missing %s on %s in %+v", rule, res, rules(fs))
		}
		if saving >= 0 && f.MonthlySaving != saving {
			t.Errorf("%s %s: saving %.2f want %.2f", rule, res, f.MonthlySaving, saving)
		}
	}
	check("COST-IDLE-INSTANCE", "aws_instance.reporting", -1)
	check("COST-RIGHTSIZE", "aws_instance.storefront[0]", 70.08)
	check("COST-GP2-TO-GP3", "aws_ebs_volume.search_data", 10)
	check("COST-UNATTACHED-VOLUME", "aws_ebs_volume.old_backup", 16)
	check("COST-UNUSED-EIP", "aws_eip.old_bastion", -1)
	check("COST-LOG-RETENTION", "aws_cloudwatch_log_group.app", 0)
	check("COST-S3-LIFECYCLE", "aws_s3_bucket.product_images", 0)
	if find(fs, "COST-S3-LIFECYCLE", "aws_s3_bucket.invoices") != nil {
		t.Error("invoices has a lifecycle configuration")
	}
	if find(fs, "COST-MULTIAZ-NONPROD", "aws_db_instance.orders") != nil {
		t.Error("multi-AZ is expected in production")
	}
	if find(fs, "COST-SPOT-NONPROD", "google_compute_instance.etl") != nil {
		t.Error("spot advice is for non-production only")
	}
}

func TestCostAcmeDev(t *testing.T) {
	fs := ScanCost(inv(t, "plan-dev.json"), nil, Env{Name: "dev"}, nil)
	r := rules(fs)
	if len(r["COST-NAT-PER-AZ"]) != 3 || len(r["COST-MULTIAZ-NONPROD"]) != 1 || len(r["COST-PREVIOUS-GEN"]) != 1 {
		t.Fatalf("got %v", r)
	}
	if f := find(fs, "COST-PREVIOUS-GEN", "aws_instance.storefront"); f == nil || !strings.Contains(f.Fix, "t3.medium") {
		t.Fatalf("t2 should move to t3: %+v", f)
	}
}

// --- anomalies -----------------------------------------------------------------

func TestAnomaliesAcme(t *testing.T) {
	var series []Series
	if err := json.Unmarshal(read(t, "series-prod.json"), &series); err != nil {
		t.Fatal(err)
	}
	fs := DetectAnomalies(series, AnomalyOptions{})
	r := rules(fs)
	if len(r) != 2 || len(r["ANOM-COST-SPIKE"]) != 1 || len(r["ANOM-SECURITY-ACTIVITY"]) != 1 {
		t.Fatalf("got %+v", fs)
	}
	spike := find(fs, "ANOM-COST-SPIKE", "aws.spend.daily")
	if !strings.Contains(spike.Detail, "14 Dec 2026") || !strings.Contains(spike.Detail, "above a normal day") {
		t.Fatalf("spike: %+v", spike)
	}
	if find(fs, "ANOM-SECURITY-ACTIVITY", "aws.iam.changes").Severity != High {
		t.Fatal("security anomalies are at least high")
	}
}

func TestAnomalyIgnoresOneEarlySpikeInBaseline(t *testing.T) {
	var pts []Point
	day := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < 30; i++ {
		v := 100.0 + float64(i%3)
		if i == 5 {
			v = 900 // an earlier spike must not hide a later one or flag its neighbours
		}
		if i == 29 {
			v = 400
		}
		pts = append(pts, Point{day.AddDate(0, 0, i), v})
	}
	fs := DetectAnomalies([]Series{{Name: "s", Kind: "cost", Points: pts}}, AnomalyOptions{LookBack: 10})
	if len(fs) != 1 || !strings.Contains(fs[0].Detail, "30 Jan 2026") {
		t.Fatalf("got %+v", fs)
	}
}

func TestAnomalyFlatAndShortSeries(t *testing.T) {
	flat := []Point{}
	for i := 0; i < 20; i++ {
		flat = append(flat, Point{time.Unix(int64(i)*86400, 0), 5})
	}
	if fs := DetectAnomalies([]Series{{Name: "flat", Points: flat}, {Name: "short", Points: flat[:3]}}, AnomalyOptions{}); len(fs) != 0 {
		t.Fatalf("got %+v", fs)
	}
}

// --- vulnerabilities -----------------------------------------------------------

func TestTriageVulnerabilities(t *testing.T) {
	reps := []ScannerReport{{Name: "storefront image", Data: read(t, "trivy-storefront.json")}, {Name: "checkov", Data: read(t, "checkov.sarif")}}
	fs, err := TriageVulnerabilities(reps, VulnOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(fs) != 4 || fs[0].Severity != Critical || !strings.Contains(fs[0].Fix, "3.0.15-1") {
		t.Fatalf("got %+v", fs)
	}
	fs, _ = TriageVulnerabilities(reps, VulnOptions{IgnoreUnfixed: true, MinSeverity: High})
	if len(fs) != 3 {
		t.Fatalf("filtered: got %+v", fs)
	}
	// the same CVE from two scanners or images is one finding
	twice := []ScannerReport{reps[0], {Name: "worker image", Data: read(t, "trivy-storefront.json")}}
	fs, _ = TriageVulnerabilities(twice, VulnOptions{})
	if len(fs) != 3 || !strings.Contains(fs[0].Detail, "worker image") {
		t.Fatalf("dedupe: got %+v", fs)
	}
	if _, err := TriageVulnerabilities([]ScannerReport{{Name: "junk", Data: []byte(`{"a":1}`)}}, VulnOptions{}); !errors.Is(err, ErrInput) {
		t.Fatalf("want ErrInput, got %v", err)
	}
}

func TestGrype(t *testing.T) {
	g := `{"matches":[{"vulnerability":{"id":"CVE-2026-9","severity":"High","fix":{"versions":["2.0.1"]}},"artifact":{"name":"lodash","version":"2.0.0","locations":[{"path":"/app/node_modules/lodash"}]}}]}`
	fs, err := TriageVulnerabilities([]ScannerReport{{Name: "api", Data: json.RawMessage(g)}}, VulnOptions{})
	if err != nil || len(fs) != 1 || fs[0].Severity != High || !strings.Contains(fs[0].Fix, "2.0.1") {
		t.Fatalf("got %+v %v", fs, err)
	}
}

// --- full scan, signing, gate --------------------------------------------------

func prodInput(t *testing.T) ScanInput {
	var usage map[string]Usage
	var series []Series
	json.Unmarshal(read(t, "usage-prod.json"), &usage)
	json.Unmarshal(read(t, "series-prod.json"), &series)
	return ScanInput{
		Scope: "acme", Environment: Env{Name: "prod", Production: true},
		Plans: map[string]json.RawMessage{"prod": read(t, "plan-prod.json")},
		Usage: usage, Series: series,
		Scanners: []ScannerReport{{Name: "storefront image", Data: read(t, "trivy-storefront.json")}},
	}
}

func TestScanAcmeProd(t *testing.T) {
	a := &Agent{Now: fixedNow}
	r, err := a.Scan(context.Background(), prodInput(t), "maya")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(r.Clouds, ",") != "aws,azure,gcp" || r.Score != 0 || r.Summary.Security[Critical] < 5 || r.Summary.Vulnerabilities[Critical] != 1 || r.Summary.MonthlySavings < 100 || r.Summary.MonthlyCost <= 0 {
		t.Fatalf("summary: score %d %+v", r.Score, r.Summary)
	}
	if r.Findings[0].Severity != Critical {
		t.Fatal("most severe first")
	}
	d1, _ := r.Digest()
	r2, _ := a.Scan(context.Background(), prodInput(t), "maya")
	d2, _ := r2.Digest()
	if d1 != d2 {
		t.Fatal("the same input must give the same report (deterministic)")
	}
}

func TestScanNeedsInput(t *testing.T) {
	if _, err := (&Agent{}).Scan(context.Background(), ScanInput{}, "x"); !errors.Is(err, ErrInput) {
		t.Fatalf("got %v", err)
	}
	if _, err := (&Agent{}).Scan(context.Background(), ScanInput{Plans: map[string]json.RawMessage{"x": []byte(`{}`)}}, "x"); !errors.Is(err, ErrInput) {
		t.Fatalf("got %v", err)
	}
}

func TestSignedReportIsImmutable(t *testing.T) {
	_, priv, _ := ed25519.GenerateKey(nil)
	s := dsse.NewEd25519Signer(priv)
	r, _ := (&Agent{Now: fixedNow}).Scan(context.Background(), prodInput(t), "maya")
	env, err := Sign(r, s)
	if err != nil {
		t.Fatal(err)
	}
	keys := dsse.NewKeyring(s.Verifier())
	got, by, err := VerifyReport(env, keys, 1)
	if err != nil || len(by) != 1 {
		t.Fatal(err)
	}
	d1, _ := r.Digest()
	d2, _ := got.Digest()
	if d1 != d2 {
		t.Fatal("round trip changed the report")
	}
	// change one finding inside the envelope: verification must fail
	var payload Report
	json.Unmarshal(mustDecode(t, env.Payload), &payload)
	payload.Findings[0].Severity = Low
	raw, _ := canonicalJSON(payload)
	env.Payload = encode(raw)
	if _, _, err := VerifyReport(env, keys, 1); err == nil {
		t.Fatal("tampered report verified")
	}
	_, other, _ := ed25519.GenerateKey(nil)
	env2, _ := Sign(r, dsse.NewEd25519Signer(other))
	if _, _, err := VerifyReport(env2, keys, 1); err == nil {
		t.Fatal("untrusted signer verified")
	}
}

func TestGate(t *testing.T) {
	ctx := context.Background()
	r, _ := (&Agent{Now: fixedNow}).Scan(ctx, prodInput(t), "maya")
	g := Gate(r, Thresholds{})
	d, err := g.Evaluate(ctx, policy.Subject{Action: "promote", Target: "prod"})
	if err != nil || d.Allowed || !strings.Contains(d.Reason, "SEC-AWS-SG-OPEN-ADMIN") || !strings.Contains(d.Reason, "sha256:") {
		t.Fatalf("got %+v %v", d, err)
	}
	// re-evaluation gives the same decision (retries and rollbacks)
	d2, _ := g.Evaluate(ctx, policy.Subject{})
	if d2 != d {
		t.Fatal("gate is not idempotent")
	}
	if _, err := (policy.Chain{g}).Evaluate(ctx, policy.Subject{}); !errors.Is(err, policy.ErrDenied) {
		t.Fatalf("chain: %v", err)
	}
	clean, _ := (&Agent{Now: fixedNow}).Scan(ctx, ScanInput{Environment: Env{Name: "dev"}, Plans: map[string]json.RawMessage{"dev": read(t, "plan-dev.json")}}, "maya")
	if d, _ := Gate(clean, Thresholds{}).Evaluate(ctx, policy.Subject{}); !d.Allowed {
		t.Fatalf("dev has no blocking findings: %+v", d)
	}
	if v := (Thresholds{MinScore: 101}).Check(clean); len(v) != 1 {
		t.Fatalf("min score: %v", v)
	}
}

// --- memory: persistence, idempotency, tamper evidence, recovery ----------------

func openMem(t *testing.T) (*Memory, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "agent.db")
	m, err := OpenMemory(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { m.Close() })
	return m, p
}

func TestMemoryIdempotentAndScoped(t *testing.T) {
	ctx := context.Background()
	m, _ := openMem(t)
	e1, created, err := m.Remember(ctx, "acme", KindNote, "k1", "maya", Note{Text: "prod stays in eu-west-2"})
	if err != nil || !created {
		t.Fatal(err)
	}
	e2, created, _ := m.Remember(ctx, "acme", KindNote, "k1", "maya", Note{Text: "different"})
	if created || e2.Seq != e1.Seq {
		t.Fatal("same key must not store twice")
	}
	m.Remember(ctx, "globex", KindNote, "k1", "sam", Note{Text: "globex secret"})
	notes, _ := m.Recall(ctx, "acme", 10)
	if len(notes) != 1 || notes[0] != "prod stays in eu-west-2" {
		t.Fatalf("scope leak or missing note: %v", notes)
	}
	if _, _, err := m.Remember(ctx, " ", KindNote, "", "x", Note{}); !errors.Is(err, ErrScope) {
		t.Fatal("empty scope must fail")
	}
}

func TestMemoryIsAppendOnlyAndTamperEvident(t *testing.T) {
	ctx := context.Background()
	m, _ := openMem(t)
	for i := 0; i < 3; i++ {
		m.Remember(ctx, "acme", KindNote, "", "maya", Note{Text: "n"})
	}
	if n, err := m.Verify(ctx); err != nil || n != 3 {
		t.Fatalf("verify: %d %v", n, err)
	}
	if _, err := m.db.Exec(`UPDATE agent_memory SET body='{"text":"x"}' WHERE seq=2`); err == nil {
		t.Fatal("update must be refused")
	}
	if _, err := m.db.Exec(`DELETE FROM agent_memory WHERE seq=1`); err == nil {
		t.Fatal("delete must be refused")
	}
	// someone with file access drops the trigger and edits a row
	m.db.Exec(`DROP TRIGGER agent_memory_no_update`)
	if _, err := m.db.Exec(`UPDATE agent_memory SET body='{"text":"x"}' WHERE seq=2`); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Verify(ctx); err == nil || !strings.Contains(err.Error(), "entry 2") {
		t.Fatalf("tamper not detected: %v", err)
	}
}

func TestMemorySurvivesRestartAndConcurrentWriters(t *testing.T) {
	ctx := context.Background()
	m, p := openMem(t)
	done := make(chan error, 20)
	for i := 0; i < 20; i++ {
		go func(i int) {
			_, _, err := m.Remember(ctx, "acme", KindNote, "same-key", "maya", Note{Text: "once"})
			done <- err
		}(i)
	}
	for i := 0; i < 20; i++ {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	m.Remember(ctx, "acme", KindNote, "", "maya", Note{Text: "second"})
	m.Close()
	m2, err := OpenMemory(p)
	if err != nil {
		t.Fatal(err)
	}
	defer m2.Close()
	if n, err := m2.Verify(ctx); err != nil || n != 2 {
		t.Fatalf("after restart: %d %v", n, err)
	}
	e, created, _ := m2.Remember(ctx, "acme", KindNote, "same-key", "maya", Note{Text: "again"})
	if created || e.Seq != 1 {
		t.Fatal("retry after restart must be a no-op")
	}
}

func TestScanMemoryNewResolvedAndAcceptedRisk(t *testing.T) {
	ctx := context.Background()
	m, _ := openMem(t)
	a := &Agent{Memory: m, Now: fixedNow}
	in := prodInput(t)
	r1, err := a.Scan(ctx, in, "maya")
	if err != nil {
		t.Fatal(err)
	}
	if r1.Summary.New != 0 {
		t.Fatal("first scan has nothing to compare with")
	}
	// fix the open SSH port, accept the public product images bucket
	var plan map[string]any
	json.Unmarshal(in.Plans["prod"], &plan)
	for _, rc := range plan["resource_changes"].([]any) {
		c := rc.(map[string]any)
		if c["address"] == "aws_security_group.web" {
			c["change"].(map[string]any)["after"].(map[string]any)["ingress"] = []any{map[string]any{"from_port": 443.0, "to_port": 443.0, "cidr_blocks": []any{"0.0.0.0/0"}}}
		}
	}
	in.Plans["prod"], _ = json.Marshal(plan)
	pub := find(r1.Findings, "SEC-AWS-S3-PUBLIC", "aws_s3_bucket_acl.product_images")
	if _, err := m.Accept(ctx, "acme", pub.ID, "maya", ""); !errors.Is(err, ErrInput) {
		t.Fatal("acceptance needs a reason")
	}
	if _, err := m.Accept(ctx, "acme", pub.ID, "maya", "product images are public by design"); err != nil {
		t.Fatal(err)
	}
	a.Now = func() time.Time { return fixedNow().Add(time.Hour) }
	r2, err := a.Scan(ctx, in, "maya")
	if err != nil {
		t.Fatal(err)
	}
	if r2.Summary.Resolved != 1 || r2.Summary.Accepted != 1 || r2.Score < r1.Score {
		t.Fatalf("second scan: %+v score %d -> %d", r2.Summary, r1.Score, r2.Score)
	}
	if f := find(r2.Findings, "SEC-AWS-S3-PUBLIC", "aws_s3_bucket_acl.product_images"); !f.Accepted || f.AcceptedBy != "maya" {
		t.Fatalf("not marked accepted: %+v", f)
	}
	for _, v := range (Thresholds{}).Check(r2) {
		if strings.Contains(v, "SEC-AWS-S3-PUBLIC") {
			t.Fatal("accepted risk must not fail the gate")
		}
	}
	m.Revoke(ctx, "acme", pub.ID, "lead")
	acc, _ := m.Accepted(ctx, "acme")
	if len(acc) != 0 {
		t.Fatal("revoke did not withdraw the acceptance")
	}
	// the same scan again is stored once
	before, _ := m.List(ctx, "acme", KindScan, 100)
	a.Scan(ctx, in, "maya")
	after, _ := m.List(ctx, "acme", KindScan, 100)
	if len(after) != len(before)+1 { // revocation changed the report, so it is a new one
		t.Fatalf("scans %d -> %d", len(before), len(after))
	}
	a.Scan(ctx, in, "maya")
	again, _ := m.List(ctx, "acme", KindScan, 100)
	if len(again) != len(after) {
		t.Fatal("identical report stored twice")
	}
	if _, err := m.Verify(ctx); err != nil {
		t.Fatal(err)
	}
}

// --- BRD extraction and hosting advice -----------------------------------------

func TestExtractAcmeBRD(t *testing.T) {
	req := ExtractRequirements("brd-storefront.md", string(read(t, "brd-storefront.md")))
	val := func(f *Field) string {
		if f == nil {
			return ""
		}
		return f.Value
	}
	checks := map[string][2]string{
		"application":  {val(req.Application), "Acme Retail Online Storefront"},
		"users":        {val(req.Users), "1200000 monthly"},
		"peak":         {val(req.PeakRPS), "400"},
		"availability": {val(req.Availability), "99.9"},
		"rto":          {val(req.RTO), "4 hours"},
		"rpo":          {val(req.RPO), "15 minutes"},
		"budget":       {val(req.Budget), "GBP 4000"},
		"database":     {val(req.Database), "PostgreSQL"},
		"storage":      {val(req.StorageGB), "800"},
		"event":        {val(req.Peak), "Black Friday"},
		"workload":     {val(req.Workload), "web"},
		"golive":       {val(req.GoLive), "Oct 2027"},
	}
	for k, c := range checks {
		if c[0] != c[1] {
			t.Errorf("%s: got %q want %q", k, c[0], c[1])
		}
	}
	names := func(fs []Field) string {
		var s []string
		for _, f := range fs {
			s = append(s, f.Value)
		}
		return strings.Join(s, ",")
	}
	if !strings.HasPrefix(names(req.Regions), "UK") || names(req.Compliance) != "PCI DSS,GDPR" || names(req.Clouds) != "aws" || !strings.Contains(names(req.Stack), "Node.js") {
		t.Errorf("lists: regions=%s compliance=%s clouds=%s stack=%s", names(req.Regions), names(req.Compliance), names(req.Clouds), names(req.Stack))
	}
	if len(req.Functional) != 3 || len(req.NonFunctional) != 5 || len(req.Missing) != 0 {
		t.Errorf("functional %d non-functional %d missing %v", len(req.Functional), len(req.NonFunctional), req.Missing)
	}
	if req.Availability.Evidence == "" || req.Availability.Source != "rule" {
		t.Error("each value carries its evidence")
	}
}

func TestExtractDocumentFormatsAndGaps(t *testing.T) {
	req, _, err := ExtractDocument("brief.txt", []byte("We need a website for 5,000 concurrent users."))
	if err != nil {
		t.Fatal(err)
	}
	if req.Users == nil || req.Users.Value != "5000 concurrent" || len(req.Missing) != 4 {
		t.Fatalf("got %+v", req)
	}
	if _, _, err := ExtractDocument("x.png", []byte{1, 2}); !errors.Is(err, ErrInput) {
		t.Fatalf("unsupported type: %v", err)
	}
}

func TestAdviseAcme(t *testing.T) {
	req := ExtractRequirements("brd", string(read(t, "brd-storefront.md")))
	adv := (&Agent{}).Advise(context.Background(), req, nil)
	if adv.Recommended != AWS || len(adv.Options) != 3 {
		t.Fatalf("recommended %s", adv.Recommended)
	}
	o := adv.Options[0]
	if o.Region != "eu-west-2 (London)" || o.Pattern != "Managed containers" || o.Monthly <= o.Optimized || o.Optimized <= 0 {
		t.Fatalf("option: %+v", o)
	}
	roles := map[string]bool{}
	for _, c := range o.Components {
		roles[c.Role] = true
	}
	for _, r := range []string{"App", "Database", "Cache", "CDN", "Web firewall", "Load balancer"} {
		if !roles[r] {
			t.Errorf("missing %s", r)
		}
	}
	if adv.Sizing.AppReplicas != 4 || adv.Sizing.MaxReplicas != 16 || !adv.Sizing.HA || adv.Sizing.DR || adv.Sizing.DBSize != "large" {
		t.Errorf("sizing: %+v", adv.Sizing)
	}
	pci := false
	for _, s := range o.Savings {
		if strings.Contains(s.Title, "card data") {
			pci = true
		}
	}
	if !pci || !strings.Contains(adv.Summary, "AWS") || !strings.Contains(adv.Summary, "estimates") {
		t.Errorf("summary or PCI advice missing: %s", adv.Summary)
	}
	// deterministic
	if b := (&Agent{}).Advise(context.Background(), req, nil); b.Options[0].Monthly != o.Monthly {
		t.Error("not deterministic")
	}
}

func TestAdviseAzureForMicrosoftShopAndDR(t *testing.T) {
	req := ExtractRequirements("brd", "Our ASP.NET application uses SQL Server. Availability must be 99.99% for 2,000 concurrent users in Germany.")
	adv := (&Agent{}).Advise(context.Background(), req, nil)
	if adv.Recommended != Azure || !adv.Sizing.DR || !strings.Contains(adv.Options[0].Region, "germanywestcentral") {
		t.Fatalf("got %s dr=%v region=%s", adv.Recommended, adv.Sizing.DR, adv.Options[0].Region)
	}
}

// --- model use: Copilot or any provider, never raw attributes ------------------

type fakeLLM struct {
	reply   string
	ready   error
	prompts []string
}

func (f *fakeLLM) Name() string                { return "fake-copilot" }
func (f *fakeLLM) Ready(context.Context) error { return f.ready }
func (f *fakeLLM) Chat(_ context.Context, msgs []llm.ChatMessage) (string, error) {
	for _, m := range msgs {
		f.prompts = append(f.prompts, m.Content)
	}
	return f.reply, nil
}

func TestEmailUsesModelWithFindingsOnly(t *testing.T) {
	ctx := context.Background()
	m, _ := openMem(t)
	f := &fakeLLM{reply: "Subject: Your cloud review\n\nHi Priya,\nAll good."}
	a := &Agent{LLM: f, Memory: m, Now: fixedNow}
	r, _ := a.Scan(ctx, prodInput(t), "maya")
	e, err := a.DraftEmail(ctx, EmailRequest{Kind: EmailScan, To: "Priya", From: "Maya", Report: &r, Scope: "acme"}, "maya")
	if err != nil {
		t.Fatal(err)
	}
	if e.Subject != "Your cloud review" || e.Model != "fake-copilot" || !strings.HasPrefix(e.Body, "Hi Priya") {
		t.Fatalf("got %+v", e)
	}
	all := strings.Join(f.prompts, "\n")
	for _, secret := range []string{"ami-0acme01", "acme-ci-deployer", "\"Action\":\"*\""} {
		if strings.Contains(all, secret) {
			t.Fatalf("raw attribute %q reached the model", secret)
		}
	}
	if es, _ := m.List(ctx, "acme", KindEmail, 10); len(es) != 1 {
		t.Fatal("draft not remembered")
	}
}

func TestEmailFallsBackToTemplate(t *testing.T) {
	ctx := context.Background()
	a := &Agent{LLM: &fakeLLM{ready: llm.ErrNotConfigured}, Now: fixedNow}
	r, _ := a.Scan(ctx, prodInput(t), "maya")
	e, err := a.DraftEmail(ctx, EmailRequest{Kind: EmailScan, To: "Priya", Customer: "Acme Retail", Report: &r}, "maya")
	if err != nil || e.Model != "" || !strings.Contains(e.Subject, "Acme Retail") || !strings.Contains(e.Body, "Hi Priya") || !strings.Contains(e.Body, "What we suggest first") {
		t.Fatalf("got %+v %v", e, err)
	}
	adv := a.Advise(ctx, ExtractRequirements("brd", string(read(t, "brd-storefront.md"))), nil)
	h, err := a.DraftEmail(ctx, EmailRequest{Kind: EmailHosting, Advice: &adv}, "maya")
	if err != nil || !strings.Contains(h.Subject, "Acme Retail Online Storefront") {
		t.Fatalf("hosting: %+v %v", h, err)
	}
	if _, err := a.DraftEmail(ctx, EmailRequest{Kind: "spam"}, "x"); !errors.Is(err, ErrInput) {
		t.Fatal("unknown kind")
	}
}

func TestRefineOnlyFillsGapsWithRealEvidence(t *testing.T) {
	text := "Shoppers are mostly in India. The platform needs 99.95% uptime."
	req := ExtractRequirements("b", text)
	f := &fakeLLM{reply: `{"regions":[{"value":"India","evidence":"Shoppers are mostly in India."}],"budgetMonthly":{"value":"USD 1","evidence":"made up sentence"},"availability":{"value":"50","evidence":"The platform needs 99.95% uptime."}}`}
	got := (&Agent{LLM: f}).RefineRequirements(context.Background(), req, text)
	if len(got.Regions) != 1 || !strings.HasPrefix(got.Regions[0].Source, "model:") {
		t.Fatalf("regions: %+v", got.Regions)
	}
	if got.Budget != nil {
		t.Fatal("a value whose evidence is not in the document must be dropped")
	}
	if got.Availability.Value != "99.95" || got.Availability.Source != "rule" {
		t.Fatalf("rule values are never overwritten: %+v", got.Availability)
	}
}

func mustDecode(t *testing.T, s string) []byte {
	t.Helper()
	b, err := decodeB64(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func encode(b []byte) string             { return base64.StdEncoding.EncodeToString(b) }
func decodeB64(s string) ([]byte, error) { return base64.StdEncoding.DecodeString(s) }

func TestModelTextWithWrongCurrencyIsRejected(t *testing.T) {
	req := ExtractRequirements("brd", string(read(t, "brd-storefront.md")))
	bad := (&Agent{LLM: &fakeLLM{reply: "Go with AWS for £1,228.88 a month."}}).Advise(context.Background(), req, nil)
	if bad.Model != "" || strings.Contains(bad.Summary, "£") {
		t.Fatalf("wrong-currency text kept: %s", bad.Summary)
	}
	good := (&Agent{LLM: &fakeLLM{reply: "Go with AWS for 1,228.88 USD a month."}}).Advise(context.Background(), req, nil)
	if good.Model != "fake-copilot" {
		t.Fatalf("good text dropped: %+v", good.Summary)
	}
}

// A small internal tool: 25 users, 5,000 report views a month. The advice
// uses the stated volume, picks the pay-per-request database the document
// allows, and adds no cache or CDN.
func TestAdviceSizesFromStatedVolume(t *testing.T) {
	brd := `NFR-1 Users: 25 internal users (leasing, finance, property managers). About 5,000 report views a month; peak 20 requests per second at month end.
NFR-2 Availability 99.5% per month. RTO of 8 hours and RPO of 1 hour.
NFR-3 Data stays in the United States (us-east-1 preferred).
NFR-5 Budget: cloud spend under USD 150 per month for the platform. Preferred cloud AWS. Stack: serverless or containers, PostgreSQL or DynamoDB.`
	req := ExtractRequirements("brd.md", brd)
	if req.MonthlyRequests == nil || req.MonthlyRequests.Value != "5000 views" || len(req.Databases) != 2 {
		t.Fatalf("monthly %+v databases %+v", req.MonthlyRequests, req.Databases)
	}
	a := (&Agent{}).Advise(context.Background(), req, nil)
	var aws Option
	for _, o := range a.Options {
		if o.Cloud == AWS {
			aws = o
		}
	}
	roles := map[string]Component{}
	for _, c := range aws.Components {
		roles[c.Role] = c
	}
	if _, ok := roles["Cache"]; ok {
		t.Error("a cache for 25 users")
	}
	if _, ok := roles["CDN"]; ok {
		t.Error("a CDN for 5,000 views a month")
	}
	if roles["Database"].Service != "DynamoDB on-demand" {
		t.Errorf("database = %+v", roles["Database"])
	}
	if a.Sizing.MonthlyRequests != 25000 || aws.Monthly > 60 {
		t.Errorf("requests %v, monthly %v: %+v", a.Sizing.MonthlyRequests, aws.Monthly, aws.Components)
	}
	// only PostgreSQL allowed: the managed relational database stays
	req2 := ExtractRequirements("brd.md", strings.ReplaceAll(brd, "PostgreSQL or DynamoDB", "PostgreSQL"))
	for _, c := range (&Agent{}).Advise(context.Background(), req2, nil).Options[0].Components {
		if c.Role == "Database" && strings.Contains(c.Service, "DynamoDB") {
			t.Errorf("DynamoDB chosen though the document allows only PostgreSQL")
		}
	}
}

// The cold-chain BRD: 99.9% at low volume is still serverless, the named
// region is used, the users line is read, and over-budget options say so.
func TestAdviceLowVolumeHighAvailability(t *testing.T) {
	brd := `NFR-1 Users: 40 internal users (dispatch, quality, finance). About 2,000 shipments and 15,000 report views a month.
NFR-2 Availability 99.9% per month during shipping hours.
NFR-3 Data stays in the United States; us-east-2 (Ohio) preferred, us-east-1 acceptable.
NFR-5 Budget: cloud spend under USD 200 per month. Preferred cloud AWS.`
	req := ExtractRequirements("brd.docx", brd)
	if req.Users == nil || req.Users.Value != "40 internal" || req.PreferredRegion == nil || req.PreferredRegion.Value != "us-east-2" {
		t.Fatalf("users %+v region %+v", req.Users, req.PreferredRegion)
	}
	a := (&Agent{}).Advise(context.Background(), req, nil)
	o := a.Options[0]
	if o.Cloud != AWS || o.Pattern != "Serverless" || o.Region != "us-east-2 (Ohio)" || o.Monthly > 60 {
		t.Fatalf("got %s %s %s %.2f", o.Cloud, o.Pattern, o.Region, o.Monthly)
	}
	// a tight budget is called out on each option over it
	req.Budget.Value = "USD 20"
	a = (&Agent{}).Advise(context.Background(), req, nil)
	if !strings.Contains(strings.Join(a.Options[0].Watch, " "), "over the USD 20 budget") {
		t.Fatalf("over budget not flagged: %v", a.Options[0].Watch)
	}
}
