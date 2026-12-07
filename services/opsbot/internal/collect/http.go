package collect

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/CheerChen/telegram-bots/services/opsbot/internal/store"
)

// Register mounts the collection API:
//
//	POST /api/v1/collect            collect the window since the last run now
//	GET  /api/v1/collect/runs       runs of the last 24h (?hours=N)
//	GET  /api/v1/snapshots          snapshots of the last 24h (?hours=N&kind=&subject=)
func (c *Collector) Register(mux *http.ServeMux) {
	mux.HandleFunc("/api/v1/collect", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		run, err := c.RunOnce(r.Context())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, run)
	})
	mux.HandleFunc("/api/v1/collect/runs", func(w http.ResponseWriter, r *http.Request) {
		runs, err := c.Store.ListRuns(sinceParam(r))
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		writeJSON(w, runs)
	})
	mux.HandleFunc("/api/v1/snapshots", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		snaps, err := c.Store.ListSnapshots(store.SnapshotFilter{
			Since: sinceParam(r), Kind: q.Get("kind"), Subject: q.Get("subject"),
		})
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		// Payloads are already JSON; embed them instead of double-encoding.
		type out struct {
			store.Snapshot
			Payload json.RawMessage `json:"payload"`
		}
		res := make([]out, len(snaps))
		for i, s := range snaps {
			res[i] = out{Snapshot: s, Payload: json.RawMessage(s.Payload)}
		}
		writeJSON(w, res)
	})
}

func sinceParam(r *http.Request) time.Time {
	hours := 24
	if h, err := time.ParseDuration(r.URL.Query().Get("hours") + "h"); err == nil && h > 0 {
		hours = int(h.Hours())
	}
	return time.Now().Add(-time.Duration(hours) * time.Hour)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
