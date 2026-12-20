package cloudagent

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/engagements"
)

// Field is one extracted value and where it came from, so a person can check it.
type Field struct {
	Value    string `json:"value"`
	Evidence string `json:"evidence,omitempty"` // the sentence it came from
	Source   string `json:"source"`             // rule | model
}

// Requirements is what the agent pulled out of a BRD, SOW or similar.
type Requirements struct {
	Document     string  `json:"document,omitempty"`
	Application  *Field  `json:"application,omitempty"`
	Workload     *Field  `json:"workload,omitempty"`     // web | api | batch | data | ml
	Users        *Field  `json:"users,omitempty"`        // concurrent or monthly users, as written
	PeakRPS      *Field  `json:"peakRps,omitempty"`      // requests per second at peak
	Availability *Field  `json:"availability,omitempty"` // percent, e.g. 99.9
	RTO          *Field  `json:"rto,omitempty"`
	RPO          *Field  `json:"rpo,omitempty"`
	Regions      []Field `json:"regions,omitempty"`
	// PreferredRegion is a cloud region named in the document ("us-east-2").
	PreferredRegion *Field  `json:"preferredRegion,omitempty"`
	Compliance      []Field `json:"compliance,omitempty"`
	Clouds          []Field `json:"preferredClouds,omitempty"`
	Budget          *Field  `json:"budgetMonthly,omitempty"` // in the document's currency
	Database        *Field  `json:"database,omitempty"`
	Databases       []Field `json:"databases,omitempty"` // every database the document allows ("PostgreSQL or DynamoDB")
	// MonthlyRequests is a stated monthly volume: views, requests, orders.
	MonthlyRequests *Field   `json:"monthlyRequests,omitempty"`
	StorageGB       *Field   `json:"storageGb,omitempty"`
	Peak            *Field   `json:"peakEvent,omitempty"` // e.g. Black Friday
	Containers      *Field   `json:"containers,omitempty"`
	GoLive          *Field   `json:"goLive,omitempty"`
	Stack           []Field  `json:"stack,omitempty"` // .NET, Java, Node, Python...
	Functional      []string `json:"functional,omitempty"`
	NonFunctional   []string `json:"nonFunctional,omitempty"`
	Missing         []string `json:"missing,omitempty"` // things a hosting decision needs that the document does not say
}

// sentences splits text into sentences and list items.
func sentences(text string) []string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	var out []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "-*•#0123456789.) "))
		if line == "" {
			continue
		}
		start := 0
		for i := 0; i+2 < len(line); i++ {
			if (line[i] == '.' || line[i] == '!' || line[i] == '?') && line[i+1] == ' ' && line[i+2] >= 'A' && line[i+2] <= 'Z' {
				if s := strings.TrimSpace(line[start : i+1]); s != "" {
					out = append(out, s)
				}
				start = i + 2
			}
		}
		if s := strings.TrimSpace(line[start:]); s != "" {
			out = append(out, s)
		}
	}
	return out
}

var (
	reRegionCode = regexp.MustCompile(`(?i)\b(?:us|eu|ap|ca|sa|me|af)-(?:east|west|north|south|central|northeast|southeast|southwest|northwest)-\d\b`)
	reNumber     = `(\d[\d,]*(?:\.\d+)?)\s*(k|K|m|M|million|thousand)?`
	reUsers      = regexp.MustCompile(`(?i)` + reNumber + `\s*\+?\s*(concurrent|simultaneous|active|daily|monthly|registered|internal|named)?\s*(users|customers|shoppers|visitors|sessions)`)
	reRPS        = regexp.MustCompile(`(?i)` + reNumber + `\s*(requests|req|transactions|orders|tps|rps)\s*(per|/|a)\s*(second|sec|s|minute|min|hour|hr)`)
	reRPS2       = regexp.MustCompile(`(?i)` + reNumber + `\s*(rps|tps)\b`)
	reMonthly    = regexp.MustCompile(`(?i)` + reNumber + `\s*(?:report |page |dashboard )?(views|visits|requests|api calls|calls|transactions|orders|reports|page loads)\s*(?:a|per|/|each)\s*month`)
	reAvail      = regexp.MustCompile(`(?i)(99(?:\.\d+)?)\s*%`)
	reRTO        = regexp.MustCompile(`(?i)\bRTO\b[^0-9]{0,40}(\d+(?:\.\d+)?)\s*(minutes?|mins?|hours?|hrs?|h|seconds?|days?)`)
	reRPO        = regexp.MustCompile(`(?i)\bRPO\b[^0-9]{0,40}(\d+(?:\.\d+)?)\s*(minutes?|mins?|hours?|hrs?|h|seconds?|days?)`)
	reBudget     = regexp.MustCompile(`(?i)(?:budget|spend|cost|run rate)[^.$£€\d]{0,60}([$£€]|USD|GBP|EUR|INR|₹)\s?(\d[\d,]*(?:\.\d+)?)\s*(k|K)?\s*(?:per|a|/)?\s*(month|mo|year|yr|annum)?`)
	reBudget2    = regexp.MustCompile(`(?i)([$£€]|USD|GBP|EUR|INR|₹)\s?(\d[\d,]*(?:\.\d+)?)\s*(k|K)?\s*(?:per|a|/)\s*(month|mo|year|yr|annum)`)
	reStorage    = regexp.MustCompile(`(?i)(\d[\d,]*(?:\.\d+)?)\s*(GB|TB|PB)\b`)
	reGoLive     = regexp.MustCompile(`(?i)(?:go[- ]live|launch|in production by|live by)[^.]{0,30}?((?:\d{1,2}\s+)?(?:jan|feb|mar|apr|may|jun|jul|aug|sep|oct|nov|dec)[a-z]*\.?\s+\d{4}|Q[1-4]\s*\d{4}|\d{4}-\d{2}-\d{2})`)
)

var regionWords = []struct{ re, name string }{
	{`\b(EU|European Union|Europe|GDPR region)\b`, "EU"},
	{`\b(UK|United Kingdom|London)\b`, "UK"},
	{`\b(US|USA|United States|North America)\b`, "US"},
	{`\b(India|Mumbai|Hyderabad)\b`, "India"},
	{`\b(Australia|Sydney)\b`, "Australia"},
	{`\b(Singapore|APAC|Asia Pacific)\b`, "APAC"},
	{`\b(Canada|Toronto)\b`, "Canada"},
	{`\b(Germany|Frankfurt)\b`, "Germany"},
	{`\b(UAE|Dubai|Middle East)\b`, "Middle East"},
}

var complianceWords = []struct{ re, name string }{
	{`\bPCI[- ]?DSS\b|\bPCI\b|card ?holder data`, "PCI DSS"},
	{`\bHIPAA\b|protected health information|\bPHI\b`, "HIPAA"},
	{`\bGDPR\b`, "GDPR"},
	{`\bSOC ?2\b`, "SOC 2"},
	{`\bISO ?27001\b`, "ISO 27001"},
	{`\bFedRAMP\b`, "FedRAMP"},
	{`\bDPDP\b|Digital Personal Data Protection`, "DPDP (India)"},
}

var cloudWords = []struct{ re, name string }{
	{`\b(AWS|Amazon Web Services)\b`, AWS},
	{`\b(Azure|Microsoft cloud)\b`, Azure},
	{`\b(GCP|Google Cloud)\b`, GCP},
}

var stackWords = []struct{ re, name string }{
	{`\.NET\b|\bC#|\bASP\.NET`, ".NET"},
	{`\bJava\b|\bSpring\b`, "Java"},
	{`\bNode(\.js)?\b|\bTypeScript\b|\bNext\.js\b`, "Node.js"},
	{`\bPython\b|\bDjango\b|\bFastAPI\b`, "Python"},
	{`\bGo(lang)?\b`, "Go"},
	{`\bSQL Server\b|\bMSSQL\b`, "SQL Server"},
	{`\bActive Directory\b|\bEntra\b|\bOffice 365\b|\bMicrosoft 365\b`, "Microsoft 365"},
	{`\bBigQuery\b`, "BigQuery"},
}

func expandNum(n, mult string) float64 {
	f, _ := strconv.ParseFloat(strings.ReplaceAll(n, ",", ""), 64)
	switch strings.ToLower(mult) {
	case "k", "thousand":
		f *= 1e3
	case "m", "million":
		f *= 1e6
	}
	return f
}

func field(v, ev string) *Field { return &Field{Value: v, Evidence: clip(ev, 240), Source: "rule"} }

func clip(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= n {
		return s
	}
	return s[:n-3] + "..."
}

func addUnique(fs []Field, f Field) []Field {
	for _, x := range fs {
		if x.Value == f.Value {
			return fs
		}
	}
	return append(fs, f)
}

// ExtractRequirements pulls hosting-relevant requirements out of plain text.
// It is rule-based and deterministic; RefineRequirements can fill gaps with a model.
func ExtractRequirements(name, text string) Requirements {
	req := Requirements{Document: name}
	ss := sentences(text)
	lowerAll := strings.ToLower(text)
	for i, s := range ss {
		l := strings.ToLower(s)
		if req.Application == nil {
			if m := regexp.MustCompile(`(?i)^(?:project|application|system|product|app)(?: name)?\s*[:\-–]\s*(.+)$`).FindStringSubmatch(s); m != nil {
				req.Application = field(strings.TrimSpace(m[1]), s)
			}
		}
		if req.Users == nil {
			// "NFR-1 Users: 40 internal users": skip the "1 Users" of the label
			for _, m := range reUsers.FindAllStringSubmatch(s, -1) {
				n := expandNum(m[1], m[2])
				kind := strings.ToLower(m[3])
				if kind == "" {
					kind = "total"
				}
				if n >= 10 {
					req.Users = field(fmt.Sprintf("%.0f %s", n, kind), s)
					break
				}
			}
		}
		if req.PreferredRegion == nil {
			if m := reRegionCode.FindString(s); m != "" && regexp.MustCompile(`(?i)prefer|primary|must|region|host`).MatchString(s) {
				req.PreferredRegion = field(strings.ToLower(m), s)
			}
		}
		if req.PeakRPS == nil {
			if m := reRPS.FindStringSubmatch(s); m != nil {
				n := expandNum(m[1], m[2])
				switch strings.ToLower(m[5]) {
				case "minute", "min":
					n /= 60
				case "hour", "hr":
					n /= 3600
				}
				req.PeakRPS = field(trim(round2(n)), s)
			} else if m := reRPS2.FindStringSubmatch(s); m != nil {
				req.PeakRPS = field(trim(expandNum(m[1], m[2])), s)
			}
		}
		if req.Availability == nil && (strings.Contains(l, "availab") || strings.Contains(l, "uptime") || strings.Contains(l, "sla")) {
			if m := reAvail.FindStringSubmatch(s); m != nil {
				req.Availability = field(m[1], s)
			}
		}
		if req.RTO == nil {
			if m := reRTO.FindStringSubmatch(s); m != nil {
				req.RTO = field(m[1]+" "+unit(m[2]), s)
			}
		}
		if req.RPO == nil {
			if m := reRPO.FindStringSubmatch(s); m != nil {
				req.RPO = field(m[1]+" "+unit(m[2]), s)
			}
		}
		if req.Budget == nil {
			m := reBudget.FindStringSubmatch(s)
			if m == nil {
				m = reBudget2.FindStringSubmatch(s)
				if m != nil {
					m = append([]string{m[0]}, m[1:]...)
				}
			}
			if m != nil {
				v := expandNum(m[2], m[3])
				per := strings.ToLower(m[4])
				if per == "year" || per == "yr" || per == "annum" {
					v /= 12
				}
				if v > 0 {
					req.Budget = field(fmt.Sprintf("%s %.0f", currency(m[1]), v), s)
				}
			}
		}
		if req.StorageGB == nil && (strings.Contains(l, "data") || strings.Contains(l, "storage") || strings.Contains(l, "images") || strings.Contains(l, "database")) {
			if m := reStorage.FindStringSubmatch(s); m != nil {
				gb := expandNum(m[1], "")
				switch strings.ToUpper(m[2]) {
				case "TB":
					gb *= 1024
				case "PB":
					gb *= 1024 * 1024
				}
				req.StorageGB = field(trim(gb), s)
			}
		}
		if req.MonthlyRequests == nil {
			if m := reMonthly.FindStringSubmatch(s); m != nil {
				if n := expandNum(m[1], m[2]); n > 0 {
					req.MonthlyRequests = field(fmt.Sprintf("%.0f %s", n, strings.ToLower(m[3])), s)
				}
			}
		}
		for _, db := range []struct{ re, name string }{{`postgres(ql)?`, "PostgreSQL"}, {`mysql|mariadb`, "MySQL"}, {`sql server|mssql`, "SQL Server"}, {`mongo(db)?|document database`, "MongoDB"}, {`dynamodb|nosql|key[- ]value|cosmos ?db|firestore`, "NoSQL key-value"}, {`oracle`, "Oracle"}} {
			if regexp.MustCompile(`(?i)\b(` + db.re + `)\b`).MatchString(s) {
				req.Databases = addUnique(req.Databases, *field(db.name, s))
			}
		}
		if req.Database == nil {
			for _, db := range []struct{ re, name string }{{`postgres(ql)?`, "PostgreSQL"}, {`mysql|mariadb`, "MySQL"}, {`sql server|mssql`, "SQL Server"}, {`mongo(db)?|document database`, "MongoDB"}, {`dynamodb|nosql|key[- ]value`, "NoSQL key-value"}, {`oracle`, "Oracle"}, {`relational`, "relational"}} {
				if regexp.MustCompile(`(?i)\b(` + db.re + `)\b`).MatchString(s) {
					req.Database = field(db.name, s)
					break
				}
			}
		}
		if req.Peak == nil {
			if m := regexp.MustCompile(`(?i)(black friday|cyber monday|boxing day|diwali|christmas|holiday season|end of month|month[- ]end|seasonal|flash sale)`).FindString(s); m != "" {
				req.Peak = field(m, s)
			}
		}
		if req.Containers == nil {
			if m := regexp.MustCompile(`(?i)(kubernetes|k8s|containers?|docker|serverless|virtual machines?|VMs?)\b`).FindString(s); m != "" {
				req.Containers = field(strings.ToLower(m), s)
			}
		}
		if req.GoLive == nil {
			if m := reGoLive.FindStringSubmatch(s); m != nil {
				req.GoLive = field(m[1], s)
			}
		}
		for _, w := range regionWords {
			if regexp.MustCompile(`(?i)`+w.re).MatchString(s) && (strings.Contains(l, "data") || strings.Contains(l, "region") || strings.Contains(l, "host") || strings.Contains(l, "resid") || strings.Contains(l, "customers") || strings.Contains(l, "users")) {
				req.Regions = addUnique(req.Regions, *field(w.name, s))
			}
		}
		for _, w := range complianceWords {
			if regexp.MustCompile(`(?i)` + w.re).MatchString(s) {
				req.Compliance = addUnique(req.Compliance, *field(w.name, s))
			}
		}
		for _, w := range cloudWords {
			if regexp.MustCompile(`(?i)` + w.re).MatchString(s) {
				req.Clouds = addUnique(req.Clouds, *field(w.name, s))
			}
		}
		for _, w := range stackWords {
			if regexp.MustCompile(w.re).MatchString(s) {
				req.Stack = addUnique(req.Stack, *field(w.name, s))
			}
		}
		switch {
		case regexp.MustCompile(`(?i)^(non[- ])?functional requirements:?$`).MatchString(s):
		case regexp.MustCompile(`(?i)^(FR[-\s]?\d+|functional)`).MatchString(s) || regexp.MustCompile(`(?i)\b(must|shall) (allow|let|enable|support) (users|customers|shoppers|staff)`).MatchString(s):
			req.Functional = append(req.Functional, clip(s, 200))
		case regexp.MustCompile(`(?i)^(NFR[-\s]?\d+|non[- ]functional)`).MatchString(s):
			req.NonFunctional = append(req.NonFunctional, clip(s, 200))
		}
		_ = i
	}
	if req.Workload == nil {
		switch {
		case strings.Contains(lowerAll, "machine learning") || strings.Contains(lowerAll, "model training") || strings.Contains(lowerAll, "inference"):
			req.Workload = field("ml", "")
		case strings.Contains(lowerAll, "batch") || strings.Contains(lowerAll, "nightly job") || strings.Contains(lowerAll, "etl"):
			req.Workload = field("batch", "")
		case strings.Contains(lowerAll, "website") || strings.Contains(lowerAll, "web app") || strings.Contains(lowerAll, "storefront") || strings.Contains(lowerAll, "portal") || strings.Contains(lowerAll, "e-commerce") || strings.Contains(lowerAll, "ecommerce"):
			req.Workload = field("web", "")
		case strings.Contains(lowerAll, "api"):
			req.Workload = field("api", "")
		}
		if req.Workload != nil {
			req.Workload.Evidence = "inferred from the document's wording"
		}
	}
	req.Missing = missing(req)
	return req
}

func missing(req Requirements) []string {
	var m []string
	if req.Users == nil && req.PeakRPS == nil {
		m = append(m, "expected users or peak requests per second")
	}
	if req.Availability == nil {
		m = append(m, "availability target (for example 99.9%)")
	}
	if len(req.Regions) == 0 {
		m = append(m, "where users are and where data must stay")
	}
	if req.Budget == nil {
		m = append(m, "monthly budget")
	}
	if req.RPO == nil || req.RTO == nil {
		m = append(m, "recovery objectives (RTO and RPO)")
	}
	return m
}

func unit(u string) string {
	u = strings.ToLower(u)
	switch {
	case strings.HasPrefix(u, "min"):
		return "minutes"
	case strings.HasPrefix(u, "h"):
		return "hours"
	case strings.HasPrefix(u, "s"):
		return "seconds"
	case strings.HasPrefix(u, "d"):
		return "days"
	}
	return u
}

func currency(s string) string {
	switch s {
	case "$":
		return "USD"
	case "£":
		return "GBP"
	case "€":
		return "EUR"
	case "₹":
		return "INR"
	}
	return strings.ToUpper(s)
}

// ExtractDocument reads a BRD or SOW file (PDF, DOCX, Markdown, text) and
// extracts its requirements.
func ExtractDocument(name string, raw []byte) (Requirements, string, error) {
	text, err := engagements.ExtractText(name, raw)
	if err != nil {
		return Requirements{}, "", fmt.Errorf("%w: %v", ErrInput, err)
	}
	if strings.TrimSpace(text) == "" {
		return Requirements{}, "", fmt.Errorf("%w: %s has no readable text (a scanned PDF needs OCR first)", ErrInput, name)
	}
	return ExtractRequirements(name, text), text, nil
}

// RefineRequirements asks the model to fill fields the rules missed. The
// model only fills gaps; rule-based values are never overwritten, and model
// values are marked Source "model" so a person knows to check them.
func (a *Agent) RefineRequirements(ctx context.Context, req Requirements, text string) Requirements {
	if len(req.Missing) == 0 || !a.ready(ctx) {
		return req
	}
	if len(text) > 16000 {
		text = text[:16000]
	}
	sys := `You extract hosting requirements from a business requirements document. Reply with one JSON object and nothing else, using only these keys when the document states them: users, peakRps, availability, rto, rpo, regions (array), budgetMonthly. Each value is {"value": "...", "evidence": "exact sentence from the document"}. Leave out anything the document does not say. Never guess.`
	out, model := a.chat(ctx, sys, "Document:\n"+text)
	if out == "" {
		return req
	}
	if i, j := strings.Index(out, "{"), strings.LastIndex(out, "}"); i >= 0 && j > i {
		out = out[i : j+1]
	}
	var got map[string]json.RawMessage
	if json.Unmarshal([]byte(out), &got) != nil {
		return req
	}
	one := func(k string) *Field {
		var f Field
		if raw, ok := got[k]; ok && json.Unmarshal(raw, &f) == nil && f.Value != "" && f.Evidence != "" && strings.Contains(strings.ToLower(text), strings.ToLower(firstWords(f.Evidence, 6))) {
			f.Source = "model:" + model
			f.Evidence = clip(f.Evidence, 240)
			return &f
		}
		return nil
	}
	set := func(dst **Field, k string) {
		if *dst == nil {
			*dst = one(k)
		}
	}
	set(&req.Users, "users")
	set(&req.PeakRPS, "peakRps")
	set(&req.Availability, "availability")
	set(&req.RTO, "rto")
	set(&req.RPO, "rpo")
	set(&req.Budget, "budgetMonthly")
	if len(req.Regions) == 0 {
		var rs []Field
		if raw, ok := got["regions"]; ok && json.Unmarshal(raw, &rs) == nil {
			for _, r := range rs {
				if r.Value != "" {
					r.Source = "model:" + model
					req.Regions = append(req.Regions, r)
				}
			}
		}
	}
	req.Missing = missing(req)
	return req
}

// firstWords is used to check that model evidence is really in the document.
func firstWords(s string, n int) string {
	f := strings.Fields(s)
	if len(f) > n {
		f = f[:n]
	}
	return strings.Join(f, " ")
}

func sortStrings(s []string) { sort.Strings(s) }
