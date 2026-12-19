package server

import (
	"net/http"
	"time"

	"github.com/SmartTarun/OpsReport.ai/core/pkg/lease"
)

// lockView is one state or deploy lock as the pipeline page shows it.
type lockView struct {
	Key        string    `json:"key"` // tfstate/<workspace> or deploy/<repo>/<env>
	Holder     string    `json:"holder"`
	Token      uint64    `json:"token"` // fencing token
	State      string    `json:"state"` // held | expired (its holder died; the next run takes it over)
	TTL        string    `json:"ttl"`
	AcquiredAt time.Time `json:"acquiredAt"`
	RenewedAt  time.Time `json:"renewedAt"`
	ExpiresAt  time.Time `json:"expiresAt"`
}

// locks lists the locks that are not released: held by a live runner, or
// expired and waiting for the next run to take them over.
//
//	GET /api/pipeline/locks
func (o Options) locks(w http.ResponseWriter, r *http.Request) {
	now := time.Now().UTC()
	out := struct {
		Now   time.Time  `json:"now"`
		Locks []lockView `json:"locks"`
	}{Now: now, Locks: []lockView{}}
	if l, ok := o.Engine.Leases().(lease.Lister); ok {
		all, err := l.List(r.Context())
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, errBody(err.Error()))
			return
		}
		for _, x := range all {
			if x.Holder == "" {
				continue // released
			}
			st := "held"
			if x.Free(now) {
				st = "expired"
			}
			out.Locks = append(out.Locks, lockView{Key: x.Key, Holder: x.Holder, Token: x.Token, State: st, TTL: x.TTL.String(),
				AcquiredAt: x.AcquiredAt, RenewedAt: x.RenewedAt, ExpiresAt: x.ExpiresAt})
		}
	}
	writeJSON(w, http.StatusOK, out)
}
