package server

import (
	"errors"
	"net/http"
	"strings"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/gitserver"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/modules"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/pipeline"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/pipelinefile"
)

// pipelineView is a pipeline file checked and laid out for the console.
type pipelineView struct {
	Path     string                 `json:"path"`
	Exists   bool                   `json:"exists"`
	Content  string                 `json:"content,omitempty"`
	Valid    bool                   `json:"valid"`
	Problems []pipelinefile.Problem `json:"problems"`
	File     *pipelinefile.File     `json:"file,omitempty"`
	Order    []string               `json:"order,omitempty"`
	Template string                 `json:"template,omitempty"`
	Schema   string                 `json:"schemaUrl"`
}

func (o Options) schemaURL() string {
	if o.Repos != nil && o.Repos.BaseURL != "" {
		return strings.TrimRight(o.Repos.BaseURL, "/") + "/schema/oprelease.json"
	}
	return "/schema/oprelease.json"
}

func checkPipeline(raw []byte) pipelineView {
	v := pipelineView{Exists: true, Content: string(raw), Problems: []pipelinefile.Problem{}}
	f, err := pipelinefile.Parse(raw)
	var pe *pipelinefile.Error
	switch {
	case errors.As(err, &pe):
		v.Problems = pe.Problems
	case err != nil:
		v.Problems = []pipelinefile.Problem{{Path: "$", Message: err.Error()}}
	default:
		v.Valid, v.File = true, &f
		v.Order, _ = f.Order()
	}
	return v
}

func (o Options) registerPipelines(mux *http.ServeMux) {
	a := o.Auth
	api := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, a.Require(o.guard(jsonOnly(h)))) }

	// Public: editors fetch it for autocomplete and validation.
	mux.HandleFunc("GET /schema/oprelease.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/schema+json")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Cache-Control", "max-age=300")
		_, _ = w.Write(pipelinefile.Schema())
	})
	api("POST /api/pipeline/validate", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Content string `json:"content"`
		}
		if !decodeN(w, r, &in, 2<<20) {
			return
		}
		v := checkPipeline([]byte(in.Content))
		v.Content, v.Schema = "", o.schemaURL()
		writeJSON(w, http.StatusOK, v)
	})
	if rp := o.Repos; rp != nil {
		api("GET /api/repos/{owner}/{name}/pipeline", func(w http.ResponseWriter, r *http.Request) {
			ow, n := r.PathValue("owner"), r.PathValue("name")
			repo, err := rp.Get(r.Context(), ow, n)
			if err != nil {
				writeJSON(w, gitCode(err), errBody(err.Error()))
				return
			}
			ref := r.URL.Query().Get("ref")
			if ref == "" {
				ref = repo.DefaultBranch
			}
			v := pipelineView{Path: pipelinefile.Names[0], Problems: []pipelinefile.Problem{}}
			for _, name := range pipelinefile.Names {
				raw, err := rp.Blob(r.Context(), ow, n, ref, name)
				if err == nil {
					v = checkPipeline(raw)
					v.Path = name
					break
				}
				if !errors.Is(err, gitserver.ErrFileNotFound) && !errors.Is(err, gitserver.ErrNotFound) && !repo.Empty {
					writeJSON(w, gitCode(err), errBody(err.Error()))
					return
				}
			}
			if !v.Exists {
				v.Template = pipelinefile.Template(n, o.schemaURL())
			}
			v.Schema = o.schemaURL()
			var runs []pipeline.Run
			if o.Engine != nil {
				for _, run := range o.Engine.Store().List() {
					if run.Repo == gitserver.SourcePrefix+repo.FullName && len(runs) < 8 {
						run.Steps = nil
						runs = append(runs, run)
					}
				}
			}
			out := map[string]any{"pipeline": v, "ref": ref, "runs": runs}
			if o.Lifecycle != nil {
				out["environments"] = o.Lifecycle.Config().Environments
			}
			writeJSON(w, http.StatusOK, out)
		})
	}
	if c := o.Modules; c != nil {
		api("GET /api/modules", func(w http.ResponseWriter, r *http.Request) {
			ms, err := c.List(r.Context())
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, errBody(err.Error()))
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"modules": ms, "repo": o.ModulesRepo})
		})
		api("GET /api/modules/{name}", func(w http.ResponseWriter, r *http.Request) {
			m, err := c.Get(r.Context(), r.PathValue("name"))
			if errors.Is(err, modules.ErrNotFound) {
				writeJSON(w, http.StatusNotFound, errBody(err.Error()))
				return
			}
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, errBody(err.Error()))
				return
			}
			writeJSON(w, http.StatusOK, m)
		})
	}
}
