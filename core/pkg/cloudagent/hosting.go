package cloudagent

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

//go:embed hosting.json
var defaultHosting []byte

// HostingPrices is the planning price list for hosting advice.
type HostingPrices struct {
	Currency           string                  `json:"currency"`
	Source             string                  `json:"source"`
	CommitmentDiscount float64                 `json:"commitmentDiscount"`
	CommitmentNote     string                  `json:"commitmentNote"`
	Clouds             map[string]cloudCatalog `json:"clouds"`
}

type svc struct {
	Service            string            `json:"service"`
	Unit               string            `json:"unit,omitempty"`
	Monthly            float64           `json:"monthly,omitempty"`
	ControlPlane       float64           `json:"controlPlane,omitempty"`
	PerMillionRequests float64           `json:"perMillionRequests,omitempty"`
	PerGB              float64           `json:"perGB,omitempty"`
	PerGBEgress        float64           `json:"perGBEgress,omitempty"`
	StoragePerGB       float64           `json:"storagePerGB,omitempty"`
	Small              float64           `json:"small,omitempty"`
	Medium             float64           `json:"medium,omitempty"`
	Large              float64           `json:"large,omitempty"`
	Sizes              map[string]string `json:"sizes,omitempty"`
}

type cloudCatalog struct {
	Label      string            `json:"label"`
	Regions    map[string]string `json:"regions"`
	Containers svc               `json:"containers"`
	Kubernetes svc               `json:"kubernetes"`
	Serverless svc               `json:"serverless"`
	VM         svc               `json:"vm"`
	Database   svc               `json:"database"`
	// ServerlessDatabase is a pay-per-request key-value database, used with
	// the serverless pattern when the document allows one.
	ServerlessDatabase svc `json:"serverlessDatabase"`
	Cache              svc `json:"cache"`
	LoadBalancer       svc `json:"loadBalancer"`
	CDN                svc `json:"cdn"`
	ObjectStorage      svc `json:"objectStorage"`
	NAT                svc `json:"nat"`
	WAF                svc `json:"waf"`
	Monitoring         svc `json:"monitoring"`
}

// DefaultHostingPrices returns the built-in planning prices.
func DefaultHostingPrices() HostingPrices {
	var h HostingPrices
	if err := json.Unmarshal(defaultHosting, &h); err != nil {
		panic(err)
	}
	return h
}

// Component is one line of a hosting option.
type Component struct {
	Role    string  `json:"role"`
	Service string  `json:"service"`
	Size    string  `json:"size,omitempty"`
	Count   int     `json:"count"`
	Monthly float64 `json:"monthly"`
	Steady  bool    `json:"-"` // runs all the time: a commitment discount applies
}

// Saving is a way to run the option for less.
type Saving struct {
	Title   string  `json:"title"`
	Detail  string  `json:"detail"`
	Monthly float64 `json:"monthly"` // estimated saving per month (0 = not estimated)
}

// Option is one way to host the application on one cloud.
type Option struct {
	Cloud      string      `json:"cloud"`
	Label      string      `json:"label"`
	Region     string      `json:"region"`
	Pattern    string      `json:"pattern"`
	Components []Component `json:"components"`
	Monthly    float64     `json:"monthly"`          // on-demand estimate
	Optimized  float64     `json:"monthlyOptimized"` // after the savings below
	Savings    []Saving    `json:"savings"`
	Fit        int         `json:"fit"` // how well it fits the requirements (higher is better)
	Why        []string    `json:"why"`
	Watch      []string    `json:"watchOuts,omitempty"`
}

// Sizing is how the agent read the load.
type Sizing struct {
	PeakRPS float64 `json:"peakRps"`
	// MonthlyRequests is the expected requests a month: from the document's
	// stated volume when it gives one, else from the peak.
	MonthlyRequests float64  `json:"monthlyRequests"`
	AppReplicas     int      `json:"appReplicas"`
	MaxReplicas     int      `json:"maxReplicas"` // autoscaling ceiling for the peak event
	DBSize          string   `json:"dbSize"`
	HA              bool     `json:"highAvailability"`
	DR              bool     `json:"multiRegionDR"`
	StorageGB       float64  `json:"storageGb"`
	EgressGB        float64  `json:"egressGbMonth"`
	Assumptions     []string `json:"assumptions"`
}

// Advice is the hosting recommendation for a set of requirements.
type Advice struct {
	Requirements Requirements `json:"requirements"`
	Sizing       Sizing       `json:"sizing"`
	Recommended  string       `json:"recommended"` // cloud of the best option
	Options      []Option     `json:"options"`     // best first
	Budget       string       `json:"budget,omitempty"`
	Currency     string       `json:"currency"`
	PriceSource  string       `json:"priceSource"`
	Summary      string       `json:"summary"`
	Model        string       `json:"model,omitempty"` // model that wrote Summary ("" = template)
}

func num(f *Field) (float64, bool) {
	if f == nil {
		return 0, false
	}
	s := strings.Fields(f.Value)
	if len(s) == 0 {
		return 0, false
	}
	v, err := strconv.ParseFloat(strings.ReplaceAll(s[len(s)-1], ",", ""), 64)
	if err != nil {
		v, err = strconv.ParseFloat(strings.ReplaceAll(s[0], ",", ""), 64)
	}
	return v, err == nil
}

func size(req Requirements) Sizing {
	sz := Sizing{}
	if v, ok := num(req.PeakRPS); ok && v > 0 {
		sz.PeakRPS = v
	} else if req.Users != nil {
		parts := strings.Fields(req.Users.Value)
		n, _ := strconv.ParseFloat(parts[0], 64)
		kind := ""
		if len(parts) > 1 {
			kind = parts[1]
		}
		conc := n
		switch kind {
		case "concurrent", "simultaneous", "active":
		case "daily":
			conc = n * 0.1
		default: // monthly, registered, total
			conc = n * 0.01
		}
		sz.PeakRPS = math.Max(1, math.Round(conc*0.2))
		sz.Assumptions = append(sz.Assumptions, fmt.Sprintf("peak load of %.0f requests per second from %s users (one request every 5 seconds per active user)", sz.PeakRPS, req.Users.Value))
	} else {
		sz.PeakRPS = 20
		sz.Assumptions = append(sz.Assumptions, "no load figures in the document: sized for 20 requests per second")
	}
	avail := 99.5
	if v, ok := num(req.Availability); ok {
		avail = v
	}
	sz.HA = avail >= 99.9
	rto := 0.0
	if req.RTO != nil {
		if v, ok := num(&Field{Value: strings.Fields(req.RTO.Value)[0]}); ok {
			rto = v
			if strings.Contains(req.RTO.Value, "hour") {
				rto *= 60
			}
		}
	}
	sz.DR = avail >= 99.99 || (rto > 0 && rto <= 15)
	sz.AppReplicas = int(math.Ceil(sz.PeakRPS / 100))
	if sz.HA && sz.AppReplicas < 2 {
		sz.AppReplicas = 2
	}
	if sz.AppReplicas < 1 {
		sz.AppReplicas = 1
	}
	sz.MaxReplicas = sz.AppReplicas * 2
	if req.Peak != nil {
		sz.MaxReplicas = sz.AppReplicas * 4
		sz.Assumptions = append(sz.Assumptions, "autoscaling up to 4x for "+req.Peak.Value)
	}
	sz.Assumptions = append(sz.Assumptions, "about 100 requests per second per app replica (1 vCPU, 2 GB)")
	switch {
	case sz.PeakRPS < 50:
		sz.DBSize = "small"
	case sz.PeakRPS < 400:
		sz.DBSize = "medium"
	default:
		sz.DBSize = "large"
	}
	sz.StorageGB = 100
	if v, ok := num(req.StorageGB); ok && v > 0 {
		sz.StorageGB = v
	} else {
		sz.Assumptions = append(sz.Assumptions, "100 GB of data")
	}
	if v, ok := num(req.MonthlyRequests); ok && v > 0 {
		// A stated monthly volume beats any estimate from the peak: a peak
		// is one busy hour, not the month.
		sz.MonthlyRequests = v * 5
		sz.EgressGB = math.Ceil(sz.MonthlyRequests * 0.05 / 1024)
		sz.Assumptions = append(sz.Assumptions, fmt.Sprintf("%s a month as the document states, about 5 requests each: %.0f requests and %.0f GB of traffic out a month (50 KB per response)",
			req.MonthlyRequests.Value, sz.MonthlyRequests, sz.EgressGB))
		return sz
	}
	// Peak figures in a BRD are usually for the busiest hour of the year.
	avgShare, share := 0.25, "a quarter"
	if req.Peak != nil {
		avgShare, share = 0.1, "a tenth"
	}
	avg := sz.PeakRPS * avgShare
	sz.MonthlyRequests = avg * 2592000
	sz.EgressGB = math.Round(avg * 2592000 * 0.05 / 1024) // 50 KB average response
	sz.Assumptions = append(sz.Assumptions, fmt.Sprintf("average load %s of peak, 50 KB per response: about %.0f GB of traffic out a month", share, sz.EgressGB))
	return sz
}

func pattern(req Requirements, sz Sizing) string {
	c := ""
	if req.Containers != nil {
		c = req.Containers.Value
	}
	switch {
	case strings.Contains(c, "kubernetes") || c == "k8s" || sz.PeakRPS > 1500:
		return "kubernetes"
	case strings.HasPrefix(c, "vm") || strings.HasPrefix(c, "virtual machine"):
		return "vm"
	case c == "serverless" || (sz.PeakRPS <= 5 && !sz.HA):
		return "serverless"
	case c == "" && sz.PeakRPS <= 50 && sz.MonthlyRequests > 0 && sz.MonthlyRequests < 5e6 && !sz.DR:
		// Low volume: functions and a pay-per-request database run across
		// availability zones by design, so they meet 99.9% without paying
		// for idle replicas.
		return "serverless"
	}
	return "containers"
}

var patternLabel = map[string]string{"containers": "Managed containers", "kubernetes": "Kubernetes", "serverless": "Serverless", "vm": "Virtual machines"}

// awsRegionNames names the AWS regions a document may ask for by code.
var awsRegionNames = map[string]string{"us-east-1": "N. Virginia", "us-east-2": "Ohio", "us-west-1": "N. California", "us-west-2": "Oregon",
	"ca-central-1": "Montreal", "eu-west-1": "Ireland", "eu-west-2": "London", "eu-west-3": "Paris", "eu-central-1": "Frankfurt", "eu-north-1": "Stockholm",
	"ap-south-1": "Mumbai", "ap-southeast-1": "Singapore", "ap-southeast-2": "Sydney", "ap-northeast-1": "Tokyo", "me-central-1": "UAE", "sa-east-1": "Sao Paulo"}

func regionFor(cat cloudCatalog, req Requirements) (string, string) {
	if req.PreferredRegion != nil && cat.Label == "AWS" {
		if n, ok := awsRegionNames[req.PreferredRegion.Value]; ok {
			area := "US"
			if len(req.Regions) > 0 {
				area = req.Regions[0].Value
			}
			return req.PreferredRegion.Value + " (" + n + ")", area
		}
	}
	want := "US"
	if len(req.Regions) > 0 {
		want = req.Regions[0].Value
	}
	if r, ok := cat.Regions[want]; ok {
		return r, want
	}
	return cat.Regions["US"], "US"
}

func (h HostingPrices) option(cloud string, req Requirements, sz Sizing) Option {
	cat := h.Clouds[cloud]
	region, area := regionFor(cat, req)
	pat := pattern(req, sz)
	o := Option{Cloud: cloud, Label: cat.Label, Region: region, Pattern: patternLabel[pat]}
	add := func(c Component) { c.Monthly = round2(c.Monthly); o.Components = append(o.Components, c) }
	reqsMonth := sz.MonthlyRequests / 1e6
	switch pat {
	case "kubernetes":
		nodes := int(math.Ceil(float64(sz.AppReplicas) / 2))
		if nodes < 2 {
			nodes = 2
		}
		add(Component{Role: "Cluster", Service: cat.Kubernetes.Service + " control plane", Count: 1, Monthly: cat.Kubernetes.ControlPlane, Steady: true})
		add(Component{Role: "App", Service: cat.Kubernetes.Service, Size: cat.Kubernetes.Unit, Count: nodes, Monthly: float64(nodes) * cat.Kubernetes.Monthly, Steady: true})
	case "serverless":
		add(Component{Role: "App", Service: cat.Serverless.Service, Size: requestsLabel(sz.MonthlyRequests), Count: 1, Monthly: math.Max(reqsMonth*cat.Serverless.PerMillionRequests, 1)})
	case "vm":
		add(Component{Role: "App", Service: cat.VM.Service, Count: sz.AppReplicas, Monthly: float64(sz.AppReplicas) * cat.VM.Monthly, Steady: true})
	default:
		add(Component{Role: "App", Service: cat.Containers.Service, Size: cat.Containers.Unit, Count: sz.AppReplicas, Monthly: float64(sz.AppReplicas) * cat.Containers.Monthly, Steady: true})
	}
	if pat != "serverless" {
		add(Component{Role: "Load balancer", Service: cat.LoadBalancer.Service, Count: 1, Monthly: cat.LoadBalancer.Monthly, Steady: true})
		add(Component{Role: "Outbound internet", Service: cat.NAT.Service, Count: 1, Monthly: cat.NAT.Monthly, Steady: true})
	}
	db := cat.Database
	dbPrice := map[string]float64{"small": db.Small, "medium": db.Medium, "large": db.Large}[sz.DBSize]
	dbName := db.Service
	dbSize := db.Sizes[sz.DBSize]
	count := 1
	if sz.HA {
		dbPrice *= 2
		dbSize += ", high availability (standby in a second zone)"
	}
	if req.Database != nil && req.Database.Value == "SQL Server" {
		dbName += " (consider SQL Server licence cost: PostgreSQL shown)"
	}
	if sdb := cat.ServerlessDatabase; pat == "serverless" && sdb.Service != "" && allowsKeyValue(req) {
		dbGB := math.Max(1, math.Round(sz.StorageGB*0.1))
		add(Component{Role: "Database", Service: sdb.Service, Size: fmt.Sprintf("pay per request, about %.0f GB", dbGB), Count: 1,
			Monthly: reqsMonth*sdb.PerMillionRequests + dbGB*sdb.StoragePerGB})
	} else {
		add(Component{Role: "Database", Service: dbName, Size: dbSize, Count: count, Monthly: dbPrice + sz.StorageGB*db.StoragePerGB, Steady: true})
	}
	// A cache and a CDN pay off with real traffic, not for a few internal users.
	if sz.PeakRPS >= 50 {
		add(Component{Role: "Cache", Service: cat.Cache.Service, Count: 1, Monthly: cat.Cache.Monthly, Steady: true})
	}
	add(Component{Role: "Files and images", Service: cat.ObjectStorage.Service, Size: fmt.Sprintf("%.0f GB", sz.StorageGB), Count: 1, Monthly: sz.StorageGB * cat.ObjectStorage.PerGB})
	if sz.EgressGB >= 50 || req.Peak != nil && sz.PeakRPS >= 50 {
		add(Component{Role: "CDN", Service: cat.CDN.Service, Size: fmt.Sprintf("%.0f GB out", sz.EgressGB), Count: 1, Monthly: cat.CDN.Monthly + sz.EgressGB*cat.CDN.PerGBEgress})
	}
	if hasCompliance(req, "PCI DSS") || sz.PeakRPS >= 50 {
		add(Component{Role: "Web firewall", Service: cat.WAF.Service, Count: 1, Monthly: cat.WAF.Monthly, Steady: true})
	}
	add(Component{Role: "Monitoring", Service: cat.Monitoring.Service, Count: 1, Monthly: cat.Monitoring.Monthly})
	if sz.DR {
		base := 0.0
		for _, c := range o.Components {
			if c.Role == "Database" || c.Role == "App" {
				base += c.Monthly
			}
		}
		add(Component{Role: "Disaster recovery", Service: "Warm standby in a second region (database replica, one app replica)", Count: 1, Monthly: base * 0.4, Steady: true})
	}
	steady := 0.0
	for _, c := range o.Components {
		o.Monthly += c.Monthly
		if c.Steady {
			steady += c.Monthly
		}
	}
	o.Monthly = round2(o.Monthly)

	// savings
	commit := round2(steady * h.CommitmentDiscount * 0.7) // compute and databases are ~70% of steady spend
	o.Savings = append(o.Savings, Saving{Title: "Commit to a year", Detail: "Buy " + h.CommitmentNote + " once the load is known (after about a month in production).", Monthly: commit})
	if pat == "containers" || pat == "kubernetes" {
		o.Savings = append(o.Savings, Saving{Title: "Scale with demand", Detail: fmt.Sprintf("Run %d replicas normally and autoscale to %d for peaks instead of sizing for the peak all month.", sz.AppReplicas, sz.MaxReplicas)})
		if cloud == AWS || cloud == Azure {
			o.Savings = append(o.Savings, Saving{Title: "Use ARM (Graviton / Ampere) compute", Detail: "Prices shown already assume ARM; x86 costs about 15-20% more.", Monthly: 0})
		}
	}
	o.Savings = append(o.Savings, Saving{Title: "Switch off non-production at night", Detail: "Dev and test environments on a schedule (12 hours a day, weekdays) cost about 65% less. Not included in the totals above."})
	o.Savings = append(o.Savings, Saving{Title: "Cache at the edge", Detail: "Serve images and static pages from the CDN so the app and database see fewer requests."})
	if hasCompliance(req, "PCI DSS") {
		o.Savings = append(o.Savings, Saving{Title: "Keep card data out of scope", Detail: "Use the payment provider's hosted fields or tokenisation so card numbers never touch your servers. This shrinks the PCI DSS audit scope to a self-assessment in most cases."})
	}
	o.Optimized = round2(o.Monthly - commit)

	// fit
	o.Fit = 5
	for _, c := range req.Clouds {
		if c.Value == cloud {
			o.Fit += 4
			o.Why = append(o.Why, "the document prefers "+cat.Label)
		}
	}
	for _, s := range req.Stack {
		switch {
		case cloud == Azure && (s.Value == ".NET" || s.Value == "SQL Server" || s.Value == "Microsoft 365"):
			o.Fit += 2
			o.Why = append(o.Why, s.Value+" in the stack runs well on Azure, with licence benefits")
		case cloud == GCP && s.Value == "BigQuery":
			o.Fit += 2
			o.Why = append(o.Why, "BigQuery is already in use")
		}
	}
	if area != "US" && len(req.Regions) > 0 && req.Regions[0].Value != area {
		o.Fit -= 3
		o.Watch = append(o.Watch, "no region found for "+req.Regions[0].Value)
	} else if len(req.Regions) > 0 {
		o.Why = append(o.Why, "data stays in "+req.Regions[0].Value+" ("+region+")")
	}
	if cloud == Azure && pat != "serverless" {
		o.Watch = append(o.Watch, "Application Gateway is the costliest load balancer of the three; Front Door alone can replace it for public web apps")
	}
	if hasCompliance(req, "HIPAA") {
		o.Watch = append(o.Watch, "sign the cloud's HIPAA Business Associate Agreement and use only eligible services")
	}
	return o
}

func requestsLabel(n float64) string {
	if n >= 1e5 {
		return fmt.Sprintf("%.1f million requests a month", n/1e6)
	}
	return fmt.Sprintf("about %s requests a month", trim(math.Round(n/1000)*1000))
}

// allowsKeyValue reports whether the document leaves room for a key-value
// database: it names one, or names no database at all.
func allowsKeyValue(req Requirements) bool {
	if len(req.Databases) == 0 {
		return req.Database == nil
	}
	for _, d := range req.Databases {
		if d.Value == "NoSQL key-value" {
			return true
		}
	}
	return false
}

func hasCompliance(req Requirements, name string) bool {
	for _, c := range req.Compliance {
		if c.Value == name {
			return true
		}
	}
	return false
}

// Advise recommends where and how to host the application described by the
// requirements, with a monthly estimate and ways to pay less, for each cloud.
// The numbers are deterministic; a model, when ready, only writes Summary.
func (a *Agent) Advise(ctx context.Context, req Requirements, prices *HostingPrices) Advice {
	h := DefaultHostingPrices()
	if prices != nil {
		h = *prices
	}
	sz := size(req)
	adv := Advice{Requirements: req, Sizing: sz, Currency: h.Currency, PriceSource: h.Source}
	for _, c := range []string{AWS, Azure, GCP} {
		if _, ok := h.Clouds[c]; ok {
			adv.Options = append(adv.Options, h.option(c, req, sz))
		}
	}
	// cheapest gets a point, then rank by fit, then by price
	cheapest := 0
	for i, o := range adv.Options {
		if o.Optimized < adv.Options[cheapest].Optimized {
			cheapest = i
		}
	}
	if len(adv.Options) > 0 {
		adv.Options[cheapest].Fit += 2
		adv.Options[cheapest].Why = append(adv.Options[cheapest].Why, "lowest estimated monthly cost of the three")
	}
	sort.SliceStable(adv.Options, func(i, j int) bool {
		if adv.Options[i].Fit != adv.Options[j].Fit {
			return adv.Options[i].Fit > adv.Options[j].Fit
		}
		return adv.Options[i].Optimized < adv.Options[j].Optimized
	})
	if len(adv.Options) > 0 {
		adv.Recommended = adv.Options[0].Cloud
	}
	if req.Budget != nil {
		adv.Budget = req.Budget.Value
		if v, err := strconv.ParseFloat(strings.TrimPrefix(adv.Budget, h.Currency+" "), 64); err == nil && strings.HasPrefix(adv.Budget, h.Currency+" ") {
			for i, o := range adv.Options {
				switch {
				case o.Optimized > v:
					adv.Options[i].Watch = append(adv.Options[i].Watch, fmt.Sprintf("over the %s budget even after savings (%s a month)", adv.Budget, money(o.Optimized, h.Currency)))
				case o.Monthly > v:
					adv.Options[i].Watch = append(adv.Options[i].Watch, fmt.Sprintf("over the %s budget on demand (%s a month); fits only with the savings listed", adv.Budget, money(o.Monthly, h.Currency)))
				}
			}
		}
	}
	adv.Summary = adviceSummary(adv)
	if a != nil {
		if text, model := a.chat(ctx, adviceSystem, adviceFacts(adv)); text != "" && trustworthy(text, adv.Currency) {
			adv.Summary, adv.Model = strings.TrimSpace(text), model
		}
	}
	return adv
}

const adviceSystem = `You are a cloud architect writing for a customer. Using only the facts given, write a short recommendation (under 180 words, plain sentences, no markdown, no headings, no tables): which cloud and pattern to use and why, the estimated monthly cost on demand and after savings, the two biggest ways to save, and what is still unknown. Copy money amounts exactly as written in the facts, with their currency code. Never invent numbers; say that prices are estimates to confirm.`

func adviceFacts(a Advice) string {
	type opt struct {
		Cloud, Pattern, Region, OnDemand, AfterSavings string
		Why, WatchOuts                                 []string
		Savings                                        []string
	}
	var os []opt
	for _, o := range a.Options {
		x := opt{Cloud: o.Label, Pattern: o.Pattern, Region: o.Region, OnDemand: money(o.Monthly, a.Currency), AfterSavings: money(o.Optimized, a.Currency), Why: o.Why, WatchOuts: o.Watch}
		for _, s := range o.Savings {
			line := s.Title + ": " + s.Detail
			if s.Monthly > 0 {
				line += " (about " + money(s.Monthly, a.Currency) + " a month)"
			}
			x.Savings = append(x.Savings, line)
		}
		os = append(os, x)
	}
	raw, _ := json.Marshal(map[string]any{"currency": a.Currency, "recommendedFirst": os, "budget": a.Budget, "missing": a.Requirements.Missing, "assumptions": a.Sizing.Assumptions})
	return string(raw)
}

// trustworthy rejects model text that names a currency the facts do not use
// (a model that turns "1,228.88 USD" into "£1,228.88" misleads a customer).
func trustworthy(text, currency string) bool {
	for sym, code := range map[string]string{"£": "GBP", "€": "EUR", "₹": "INR", "$": "USD"} {
		if code != currency && strings.Contains(text, sym) {
			return false
		}
	}
	return true
}

func adviceSummary(a Advice) string {
	if len(a.Options) == 0 {
		return "No clouds in the price list."
	}
	o := a.Options[0]
	var b strings.Builder
	fmt.Fprintf(&b, "Recommended: %s on %s in %s. Estimated %s a month on demand, about %s with the savings below.", o.Pattern, o.Label, o.Region, money(o.Monthly, a.Currency), money(o.Optimized, a.Currency))
	if len(o.Why) > 0 {
		fmt.Fprintf(&b, " Why: %s.", strings.Join(o.Why, "; "))
	}
	if len(a.Options) > 1 {
		var alts []string
		for _, x := range a.Options[1:] {
			alts = append(alts, fmt.Sprintf("%s %s", x.Label, money(x.Optimized, a.Currency)))
		}
		fmt.Fprintf(&b, " Alternatives after savings: %s.", strings.Join(alts, ", "))
	}
	if strings.HasPrefix(a.Budget, a.Currency+" ") {
		if v, err := strconv.ParseFloat(strings.TrimPrefix(a.Budget, a.Currency+" "), 64); err == nil {
			if o.Optimized <= v {
				fmt.Fprintf(&b, " This fits the budget of %s a month.", money(v, a.Currency))
			} else {
				fmt.Fprintf(&b, " This is over the budget of %s a month.", money(v, a.Currency))
			}
		}
	}
	if a.Budget != "" && !strings.HasPrefix(a.Budget, a.Currency+" ") {
		fmt.Fprintf(&b, " The budget is %s a month; these estimates are in %s.", a.Budget, a.Currency)
	}
	if len(a.Requirements.Missing) > 0 {
		fmt.Fprintf(&b, " Still to confirm: %s.", strings.Join(a.Requirements.Missing, "; "))
	}
	b.WriteString(" Prices are planning estimates to confirm with each cloud's calculator.")
	return b.String()
}
