package server

import (
	"errors"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/webauth"
	"net/http"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/connectors"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/connectors/ask"
	"github.com/SmartTarun/OpsReport.ai/core/pkg/rbac"
)

// registerConnections serves database connections: connectors and their
// forms, saved connections, connection tests, schema browsing, read-only
// queries, business notes, dashboard tiles and the data assistant.
//
// Customer accounts never reach a connection. A delivery role needs
// data.query to browse, query, ask and build dashboards, and data.manage to
// add, change or remove a connection (FDEs query; delivery leads and admins
// manage).
func (o Options) registerConnections(mux *http.ServeMux) {
	cs := o.Connections
	if cs == nil {
		return
	}
	// reply writes v, or the error in the status it belongs to. Failures of
	// the customer's database are 502: this server worked.
	reply := func(w http.ResponseWriter, code int, v any, err error) {
		if err == nil {
			writeJSON(w, code, v)
			return
		}
		code = http.StatusInternalServerError
		switch {
		case errors.Is(err, connectors.ErrNotFound):
			code = http.StatusNotFound
		case errors.Is(err, connectors.ErrInvalid):
			code = http.StatusBadRequest
		case errors.Is(err, connectors.ErrDatabase):
			code = http.StatusBadGateway
		case errors.Is(err, connectors.ErrBusy):
			code = http.StatusTooManyRequests
		case errors.Is(err, ask.ErrNoModel):
			code = http.StatusServiceUnavailable
		}
		writeJSON(w, code, errBody(err.Error()))
	}
	// route serves pattern to people whose role allows action a.
	route := func(a rbac.Action, pattern string, h http.HandlerFunc) {
		mux.Handle(pattern, o.Auth.Require(jsonOnly(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store") // customer data
			if id, ok := webauth.IdentityFrom(r.Context()); ok && id.Via == "token" && r.Method != http.MethodGet && consoleOnly.MatchString(r.URL.Path) {
				writeJSON(w, http.StatusForbidden, errBody("an access token cannot add, change or remove database connections: sign in to the console for that"))
				return
			}
			who := login(r)
			if o.Roles.Customer(who) {
				writeJSON(w, http.StatusForbidden, errBody("databases are for the delivery team"))
				return
			}
			if !o.Roles.CanSomewhere(who, a) {
				what := "querying customer databases"
				if a == rbac.ManageData {
					what = "adding or changing database connections"
				}
				writeJSON(w, http.StatusForbidden, errBody("your role ("+o.Roles.roleNames(who)+") does not allow "+what))
				return
			}
			h(w, r)
		})))
	}
	api := func(pattern string, h http.HandlerFunc) { route(rbac.QueryData, pattern, h) }
	manage := func(pattern string, h http.HandlerFunc) { route(rbac.ManageData, pattern, h) }
	type input struct {
		ID       string              `json:"id"` // test only: take blank secrets from this connection
		Name     string              `json:"name"`
		Kind     string              `json:"kind"`
		Settings connectors.Settings `json:"settings"`
	}
	conn := func(in input) connectors.Connection {
		return connectors.Connection{Name: in.Name, Kind: in.Kind, Settings: in.Settings}
	}

	api("GET /api/connectors", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, http.StatusOK, cs.Kinds()) })
	api("GET /api/connections", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, http.StatusOK, cs.List()) })
	manage("POST /api/connections", func(w http.ResponseWriter, r *http.Request) {
		var in input
		if !decode(w, r, &in) {
			return
		}
		c, err := cs.Create(conn(in), login(r))
		reply(w, http.StatusCreated, c, err)
	})
	manage("POST /api/connections/test", func(w http.ResponseWriter, r *http.Request) {
		var in input
		if !decode(w, r, &in) {
			return
		}
		info, err := cs.TestDraft(r.Context(), in.ID, conn(in), login(r))
		reply(w, http.StatusOK, info, err)
	})
	api("GET /api/connections/{id}", func(w http.ResponseWriter, r *http.Request) {
		c, ok := cs.Get(r.PathValue("id"))
		if !ok {
			reply(w, 0, nil, connectors.ErrNotFound)
			return
		}
		writeJSON(w, http.StatusOK, c)
	})
	manage("PUT /api/connections/{id}", func(w http.ResponseWriter, r *http.Request) {
		var in input
		if !decode(w, r, &in) {
			return
		}
		c, err := cs.Update(r.PathValue("id"), conn(in), login(r))
		reply(w, http.StatusOK, c, err)
	})
	manage("DELETE /api/connections/{id}", func(w http.ResponseWriter, r *http.Request) {
		if err := cs.Delete(r.PathValue("id"), login(r)); err != nil {
			reply(w, 0, nil, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	api("POST /api/connections/{id}/test", func(w http.ResponseWriter, r *http.Request) {
		info, err := cs.Test(r.Context(), r.PathValue("id"), login(r))
		reply(w, http.StatusOK, info, err)
	})
	api("GET /api/connections/{id}/schemas", func(w http.ResponseWriter, r *http.Request) {
		l, err := cs.Schemas(r.Context(), r.PathValue("id"))
		reply(w, http.StatusOK, l, err)
	})
	api("GET /api/connections/{id}/tables", func(w http.ResponseWriter, r *http.Request) {
		l, err := cs.Tables(r.Context(), r.PathValue("id"), r.URL.Query().Get("schema"))
		reply(w, http.StatusOK, l, err)
	})
	api("GET /api/connections/{id}/columns", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		l, err := cs.Columns(r.Context(), r.PathValue("id"), q.Get("schema"), q.Get("table"))
		reply(w, http.StatusOK, l, err)
	})
	api("POST /api/connections/{id}/query", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Query string `json:"query"`
			Rows  int    `json:"rows"`
		}
		if !decode(w, r, &in) {
			return
		}
		res, err := cs.Query(r.Context(), r.PathValue("id"), in.Query, in.Rows, login(r))
		reply(w, http.StatusOK, res, err)
	})

	// Business notes: what the data means, for people and the assistant.
	api("PUT /api/connections/{id}/notes", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Notes string `json:"notes"`
		}
		if !decode(w, r, &in) {
			return
		}
		c, err := cs.SetNotes(r.PathValue("id"), in.Notes, login(r))
		reply(w, http.StatusOK, c, err)
	})

	// Dashboard tiles: saved queries shown as a number, chart or table.
	api("POST /api/connections/{id}/tiles", func(w http.ResponseWriter, r *http.Request) {
		var in connectors.Tile
		if !decode(w, r, &in) {
			return
		}
		t, err := cs.AddTile(r.PathValue("id"), in, login(r))
		reply(w, http.StatusCreated, t, err)
	})
	api("DELETE /api/connections/{id}/tiles/{tile}", func(w http.ResponseWriter, r *http.Request) {
		if err := cs.DeleteTile(r.PathValue("id"), r.PathValue("tile"), login(r)); err != nil {
			reply(w, 0, nil, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	api("POST /api/connections/{id}/tiles/{tile}/run", func(w http.ResponseWriter, r *http.Request) {
		res, err := cs.RunTile(r.Context(), r.PathValue("id"), r.PathValue("tile"), login(r))
		reply(w, http.StatusOK, res, err)
	})

	// The data assistant. Without a model these answer 503 with how to set
	// one up.
	as := o.DataAssistant
	if as == nil {
		as = &ask.Assistant{Data: cs}
	}
	api("POST /api/connections/{id}/ask", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Question string `json:"question"`
		}
		if !decode(w, r, &in) {
			return
		}
		a, err := as.Ask(r.Context(), r.PathValue("id"), in.Question, login(r))
		reply(w, http.StatusOK, a, err)
	})
	api("POST /api/connections/{id}/suggest-tiles", func(w http.ResponseWriter, r *http.Request) {
		l, err := as.SuggestTiles(r.Context(), r.PathValue("id"), login(r))
		reply(w, http.StatusOK, l, err)
	})
	api("POST /api/connections/{id}/describe", func(w http.ResponseWriter, r *http.Request) {
		n, err := as.Describe(r.Context(), r.PathValue("id"))
		reply(w, http.StatusOK, map[string]string{"notes": n}, err)
	})
}
