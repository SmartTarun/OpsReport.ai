package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/agents"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/cloudagent"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/dsse"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/engagements"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/lifecycle"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/rbac"
)

// maxCloudAgentBody allows Terraform plans and scanner reports of a real
// environment (plans are often a few MB).
const maxCloudAgentBody = 32 << 20

// CloudAgentOptions wires the cloud agent and the agent registry.
type CloudAgentOptions struct {
	Agent    *cloudagent.Agent
	Registry *agents.Registry
	Signer   dsse.Signer // signs scan reports (nil: unsigned)
}

func cloudCode(err error) int {
	switch {
	case errors.Is(err, cloudagent.ErrInput), errors.Is(err, agents.ErrInput), errors.Is(err, cloudagent.ErrScope):
		return http.StatusBadRequest
	case errors.Is(err, agents.ErrNoSkill), errors.Is(err, engagements.ErrNotFound):
		return http.StatusNotFound
	case errors.Is(err, agents.ErrDepth), errors.Is(err, agents.ErrLoop):
		return http.StatusUnprocessableEntity
	}
	return http.StatusInternalServerError
}

// docRef is a document given inline or by id from the engagement.
type docRef struct {
	DocumentID string `json:"documentId,omitempty"`
	Name       string `json:"name,omitempty"`
	Text       string `json:"text,omitempty"`
	Base64     string `json:"base64,omitempty"`
	Refine     bool   `json:"refine,omitempty"`
}

// registerCloudAgent serves the cloud agent under each engagement, so the
// guard's engagement isolation (customers see only engagements they are
// invited to; team members only those their roles cover) applies to every
// route, and the agent's memory and document index are scoped to it.
// Customer accounts can read the agent's status only: every other route is
// a delivery-team action.
func (o Options) registerCloudAgent(mux *http.ServeMux) {
	ca := o.CloudAgent
	if ca.Agent == nil {
		return
	}
	a, reg := ca.Agent, ca.Registry
	fail := func(w http.ResponseWriter, err error) { writeJSON(w, cloudCode(err), errBody(err.Error())) }
	const base = "/api/engagements/{id}/cloud-agent/"
	route := func(method, path string, act rbac.Action, h func(http.ResponseWriter, *http.Request, string)) {
		mux.Handle(method+" "+base+path, o.Auth.Require(o.guard(jsonOnly(func(w http.ResponseWriter, r *http.Request) {
			eid, who := r.PathValue("id"), login(r)
			if o.Engagements != nil && eid != "sample" {
				if _, ok := o.Engagements.Get(eid); !ok {
					writeJSON(w, http.StatusNotFound, errBody("no such engagement"))
					return
				}
			}
			if act != "" && (o.Roles.Customer(who) || !o.Roles.Can(who, act, rbac.Scope{Engagement: eid})) {
				writeJSON(w, http.StatusForbidden, errBody("the cloud agent is for the delivery team; your role ("+o.Roles.roleNames(who)+") cannot use it here"))
				return
			}
			h(w, r, eid)
		}))))
	}
	decodeBig := func(w http.ResponseWriter, r *http.Request, v any) bool { return decodeN(w, r, v, maxCloudAgentBody) }

	// resolve reads a document from the engagement or from the request.
	resolve := func(ctx context.Context, eid string, d docRef) (cloudagent.Requirements, error) {
		var req cloudagent.Requirements
		var text string
		var err error
		switch {
		case d.DocumentID != "":
			if o.Engagements == nil {
				return req, engagements.ErrNotFound
			}
			doc, t, err2 := o.Engagements.DocumentText(eid, d.DocumentID)
			if err2 != nil {
				return req, err2
			}
			text, d.Name = t, doc.Name
			req = cloudagent.ExtractRequirements(doc.Name, text)
		case d.Text != "":
			text = d.Text
			req = cloudagent.ExtractRequirements(d.Name, text)
		case d.Base64 != "":
			raw, err2 := base64.StdEncoding.DecodeString(d.Base64)
			if err2 != nil {
				return req, errors.Join(cloudagent.ErrInput, err2)
			}
			if req, text, err = cloudagent.ExtractDocument(d.Name, raw); err != nil {
				return req, err
			}
		default:
			return req, errors.Join(cloudagent.ErrInput, errors.New("pick an engagement document or upload one"))
		}
		if a.Index != nil && d.Name != "" {
			_, _ = a.Index.Add(ctx, eid, d.Name, text)
		}
		if d.Refine {
			req = a.RefineRequirements(ctx, req, text)
		}
		return req, nil
	}

	route("GET", "status", "", func(w http.ResponseWriter, r *http.Request, eid string) {
		out := map[string]any{"model": a.Status(r.Context()), "memory": a.Memory != nil}
		if reg != nil && !o.Roles.Customer(login(r)) {
			out["agents"] = reg.Cards()
		}
		writeJSON(w, http.StatusOK, out)
	})
	route("POST", "extract", rbac.AskAssistant, func(w http.ResponseWriter, r *http.Request, eid string) {
		var in docRef
		if !decodeBig(w, r, &in) {
			return
		}
		req, err := resolve(r.Context(), eid, in)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, req)
	})
	route("POST", "advise", rbac.AskAssistant, func(w http.ResponseWriter, r *http.Request, eid string) {
		var in struct {
			docRef
			Requirements *cloudagent.Requirements `json:"requirements,omitempty"`
		}
		if !decodeBig(w, r, &in) {
			return
		}
		var req cloudagent.Requirements
		if in.Requirements != nil {
			req = *in.Requirements
		} else {
			var err error
			if req, err = resolve(r.Context(), eid, in.docRef); err != nil {
				fail(w, err)
				return
			}
		}
		adv := a.Advise(r.Context(), req, nil)
		if a.Memory != nil {
			if _, _, err := a.Memory.Remember(r.Context(), eid, cloudagent.KindAdvice, "", login(r), adv); err != nil {
				fail(w, err)
				return
			}
		}
		writeJSON(w, http.StatusOK, adv)
	})
	route("POST", "scan", rbac.AskAssistant, func(w http.ResponseWriter, r *http.Request, eid string) {
		var in struct {
			cloudagent.ScanInput
			Gate *cloudagent.Thresholds `json:"gate,omitempty"`
			SLA  cloudagent.VulnSLA     `json:"sla,omitempty"`
			// Release scans the plan the pipeline made for this release in
			// Environment.Name: no one runs Terraform by hand.
			Release string `json:"release,omitempty"`
		}
		if !decodeBig(w, r, &in) {
			return
		}
		in.Scope = eid
		if in.Release != "" {
			plans, env, err := o.releasePlans(in.Release, in.Environment.Name)
			if err != nil {
				writeJSON(w, http.StatusBadRequest, errBody(err.Error()))
				return
			}
			if in.Plans == nil {
				in.Plans = map[string]json.RawMessage{}
			}
			for k, v := range plans {
				in.Plans[k] = v
			}
			if in.Environment.Name == "" {
				in.Environment.Name = env
			}
			if in.Environment.Name == "prod" || in.Environment.Name == "production" {
				in.Environment.Production = true
			}
		}
		rep, err := a.Scan(r.Context(), in.ScanInput, login(r))
		if err != nil {
			fail(w, err)
			return
		}
		out := map[string]any{"report": rep}
		if d, err := rep.Digest(); err == nil {
			out["digest"] = d
		}
		if ca.Signer != nil {
			env, err := cloudagent.Sign(rep, ca.Signer)
			if err != nil {
				fail(w, err)
				return
			}
			out["envelope"] = env
		}
		if len(in.Scanners) > 0 {
			vr, err := a.VulnerabilityReport(r.Context(), rep, in.SLA)
			if err != nil {
				fail(w, err)
				return
			}
			out["vulnerabilities"] = vr
			out["vulnerabilityMarkdown"] = vr.Markdown()
			if ca.Signer != nil {
				env, err := cloudagent.SignVulnReport(vr, ca.Signer)
				if err != nil {
					fail(w, err)
					return
				}
				out["vulnerabilityEnvelope"] = env
			}
		}
		t := cloudagent.Thresholds{}
		if in.Gate != nil {
			t = *in.Gate
		}
		v := t.Check(rep)
		out["gate"] = map[string]any{"pass": len(v) == 0, "reasons": v}
		writeJSON(w, http.StatusOK, out)
	})
	route("POST", "email", rbac.AskAssistant, func(w http.ResponseWriter, r *http.Request, eid string) {
		var in cloudagent.EmailRequest
		if !decodeBig(w, r, &in) {
			return
		}
		in.Scope = eid
		if in.From == "" {
			in.From = login(r)
		}
		e, err := a.DraftEmail(r.Context(), in, login(r))
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, e)
	})
	route("POST", "ask", rbac.AskAssistant, func(w http.ResponseWriter, r *http.Request, eid string) {
		var in struct {
			Question string `json:"question"`
		}
		if !decode(w, r, &in) {
			return
		}
		o.indexEngagementDocs(r.Context(), a, eid)
		ans, err := a.Ask(r.Context(), eid, in.Question)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, ans)
	})
	route("GET", "memory", rbac.AskAssistant, func(w http.ResponseWriter, r *http.Request, eid string) {
		if a.Memory == nil {
			writeJSON(w, http.StatusOK, []any{})
			return
		}
		es, err := a.Memory.List(r.Context(), eid, r.URL.Query().Get("kind"), 100)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, es)
	})
	route("POST", "memory/notes", rbac.EditEngagement, func(w http.ResponseWriter, r *http.Request, eid string) {
		var n cloudagent.Note
		if !decode(w, r, &n) {
			return
		}
		if a.Memory == nil || strings.TrimSpace(n.Text) == "" {
			fail(w, errors.Join(cloudagent.ErrInput, errors.New("a note needs text, and memory must be on")))
			return
		}
		e, _, err := a.Memory.Remember(r.Context(), eid, cloudagent.KindNote, "", login(r), n)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, e)
	})
	route("POST", "accept", rbac.EditEngagement, func(w http.ResponseWriter, r *http.Request, eid string) {
		var in struct {
			FindingID string `json:"findingId"`
			Reason    string `json:"reason"`
			Revoke    bool   `json:"revoke"`
		}
		if !decode(w, r, &in) {
			return
		}
		if a.Memory == nil || in.FindingID == "" {
			fail(w, errors.Join(cloudagent.ErrInput, errors.New("findingId is required, and memory must be on")))
			return
		}
		var e cloudagent.Entry
		var err error
		if in.Revoke {
			e, err = a.Memory.Revoke(r.Context(), eid, in.FindingID, login(r))
		} else {
			e, err = a.Memory.Accept(r.Context(), eid, in.FindingID, login(r), in.Reason)
		}
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, e)
	})
	// Any registered skill, for agent-to-agent calls over HTTP. The call
	// acts for the signed-in person and is scoped to this engagement.
	route("POST", "skills/{skill}", rbac.AskAssistant, func(w http.ResponseWriter, r *http.Request, eid string) {
		if reg == nil {
			fail(w, agents.ErrNoSkill)
			return
		}
		var in json.RawMessage
		if !decodeBig(w, r, &in) {
			return
		}
		res, err := reg.Invoke(r.Context(), r.PathValue("skill"), eid, login(r), in)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, res)
	})
}

// indexEngagementDocs makes sure the engagement's documents are in the
// agent's retrieval index (cheap when they already are: Add replaces).
func (o Options) indexEngagementDocs(ctx context.Context, a *cloudagent.Agent, eid string) {
	if a.Index == nil || o.Engagements == nil {
		return
	}
	for _, d := range o.Engagements.Documents(eid) {
		if _, text, err := o.Engagements.DocumentText(eid, d.ID); err == nil {
			_, _ = a.Index.Add(ctx, eid, d.Name, text)
		}
	}
}

// releasePlans finds the Terraform plans the pipeline made for a release in
// an environment (the last environment it ran in when env is empty).
func (o Options) releasePlans(releaseID, env string) (map[string]json.RawMessage, string, error) {
	if o.Lifecycle == nil || o.Engine == nil {
		return nil, "", errors.New("release scans need lifecycles and the pipeline engine")
	}
	rel, ok := o.Lifecycle.Release(releaseID)
	if !ok {
		return nil, "", fmt.Errorf("no such release %s", releaseID)
	}
	deps := o.Lifecycle.Deployments(func(d lifecycle.Deployment) bool { return d.ReleaseID == rel.ID && d.RunID != "" })
	var pick *lifecycle.Deployment
	for i := range deps {
		d := &deps[i]
		if env != "" && d.Environment != env {
			continue
		}
		if pick == nil || d.ID > pick.ID {
			pick = d
		}
	}
	if pick == nil {
		where := "any environment"
		if env != "" {
			where = env
		}
		return nil, "", fmt.Errorf("release %s has not run in %s yet", releaseID, where)
	}
	raw, err := o.Engine.Plans(pick.RunID)
	if err != nil {
		return nil, "", err
	}
	out := map[string]json.RawMessage{}
	for k, v := range raw {
		out[k] = v
	}
	return out, pick.Environment, nil
}
