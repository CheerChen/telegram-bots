// Package web serves the health check and the JSON API for browsing
// events. There is no HTML page: the daily report is the human view.
package web

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/CheerChen/telegram-bots/services/opsbot/internal/store"
)

// Handler serves /healthz and the event JSON API.
type Handler struct {
	store  *store.Store
	logger *slog.Logger
	// CollectInterval is the collector's interval; 0 means the collector
	// is disabled and /healthz does not check collection freshness.
	CollectInterval time.Duration
	started         time.Time
	now             func() time.Time
}

// New creates a web Handler.
func New(s *store.Store, logger *slog.Logger, collectInterval time.Duration) *Handler {
	if logger == nil {
		logger = slog.Default()
	}
	return &Handler{store: s, logger: logger, CollectInterval: collectInterval, started: time.Now(), now: time.Now}
}

// Register mounts the routes on the given mux.
func (h *Handler) Register(mux *http.ServeMux) {
	mux.HandleFunc("/healthz", h.handleHealth)
	mux.HandleFunc("/api/v1/firing", h.handleFiringJSON)
	mux.HandleFunc("/api/v1/history", h.handleHistoryJSON)
}

// Health is the /healthz body.
type Health struct {
	Status      string     `json:"status"` // ok | stale
	LastCollect *time.Time `json:"last_collect"`
	LastReport  *time.Time `json:"last_report"`
	Firing      int        `json:"firing"`
}

// handleHealth returns 503 when the collector has not finished a window
// for two intervals, so a stuck collector shows as down, not only a dead
// process.
func (h *Handler) handleHealth(w http.ResponseWriter, r *http.Request) {
	var out Health
	lastCollect, err := h.store.LastWindowEnd()
	if err != nil {
		h.fail(w, "last collect", err)
		return
	}
	_, lastReport, err := h.store.LastSentReport()
	if err != nil {
		h.fail(w, "last report", err)
		return
	}
	firing, err := h.store.ListFiring()
	if err != nil {
		h.fail(w, "list firing", err)
		return
	}
	if !lastCollect.IsZero() {
		out.LastCollect = &lastCollect
	}
	if !lastReport.IsZero() {
		out.LastReport = &lastReport
	}
	out.Firing = len(firing)
	out.Status = "ok"
	if h.CollectInterval > 0 {
		limit := 2 * h.CollectInterval
		since := lastCollect
		if since.IsZero() {
			since = h.started // fresh database: give the first run time
		}
		if h.now().Sub(since) > limit {
			out.Status = "stale"
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if out.Status != "ok" {
		w.WriteHeader(http.StatusServiceUnavailable)
	}
	_ = json.NewEncoder(w).Encode(out)
}

func (h *Handler) fail(w http.ResponseWriter, what string, err error) {
	h.logger.Error("healthz: "+what+" failed", "error", err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}

func (h *Handler) handleFiringJSON(w http.ResponseWriter, r *http.Request) {
	firing, err := h.store.ListFiring()
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(firing)
}

func (h *Handler) handleHistoryJSON(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	f := store.EventFilter{
		Source:      q.Get("source"),
		Severity:    q.Get("severity"),
		Fingerprint: q.Get("fingerprint"),
		Limit:       limit,
		Offset:      offset,
	}
	events, total, err := h.store.ListEvents(f)
	if err != nil {
		h.logger.Error("list events failed", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"events": events,
		"total":  total,
		"limit":  limit,
		"offset": offset,
	})
}
