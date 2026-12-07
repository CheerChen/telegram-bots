// Package ingest implements the HTTP ingest endpoint POST /api/v1/events.
package ingest

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/CheerChen/telegram-bots/services/opsbot/internal/notify"
	"github.com/CheerChen/telegram-bots/services/opsbot/internal/schema"
	"github.com/CheerChen/telegram-bots/services/opsbot/internal/store"
	"github.com/CheerChen/telegram-bots/services/opsbot/internal/suppress"
)

// Handler is the HTTP handler for event ingestion.
type Handler struct {
	store    *store.Store
	notifier *notify.Notifier
	logger   *slog.Logger
}

// New creates an ingest Handler.
func New(s *store.Store, n *notify.Notifier, logger *slog.Logger) *Handler {
	if logger == nil {
		logger = slog.Default()
	}
	return &Handler{store: s, notifier: n, logger: logger}
}

// ServeHTTP handles POST /api/v1/events.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// Read the body first so we can handle both single object and array.
	bodyBytes, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "read body failed", http.StatusBadRequest)
		return
	}
	h.logger.Debug("ingest request received", "body_len", len(bodyBytes), "body_preview", string(bodyBytes[:min(len(bodyBytes), 256)]))
	var e schema.Event
	trimmed := bytes.TrimSpace(bodyBytes)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		// Vector http sink may send a JSON array — take the first element.
		var arr []schema.Event
		if err := json.Unmarshal(trimmed, &arr); err != nil {
			h.logger.Error("JSON array decode failed", "error", err, "body_preview", string(trimmed[:min(len(trimmed), 512)]))
			http.Error(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
			return
		}
		if len(arr) == 0 {
			http.Error(w, "empty array", http.StatusBadRequest)
			return
		}
		e = arr[0]
	} else {
		if err := json.Unmarshal(trimmed, &e); err != nil {
			h.logger.Error("JSON decode failed", "error", err, "body_preview", string(trimmed[:min(len(trimmed), 512)]))
			http.Error(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
			return
		}
	}
	if e.Timestamp.IsZero() {
		e.Timestamp = time.Now().UTC()
	}
	if err := e.Validate(); err != nil {
		h.logger.Error("validation failed", "error", err, "source", e.Source, "fingerprint", e.Fingerprint)
		http.Error(w, "validation error: "+err.Error(), http.StatusBadRequest)
		return
	}

	// Always persist the raw event.
	if err := h.store.InsertEvent(&e); err != nil {
		h.logger.Error("failed to insert event", "error", err, "fingerprint", e.Fingerprint)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	// Evaluate suppression against existing state.
	existing, err := h.store.GetState(e.Fingerprint)
	if err != nil {
		h.logger.Error("failed to get state", "error", err, "fingerprint", e.Fingerprint)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	decision := suppress.Evaluate(&e, existing, time.Now().UTC())
	// Only critical events push in real time; everything else is read
	// from the events table by the daily report. State is still tracked,
	// so a later resolved event is matched correctly.
	realtime := e.Severity == schema.SeverityCritical

	// Persist updated state.
	if decision.Event.Status == schema.StatusResolved {
		if err := h.store.DeleteState(e.Fingerprint); err != nil {
			h.logger.Error("failed to delete resolved state", "error", err)
		}
	} else {
		if err := h.store.UpsertState(&decision.NewState); err != nil {
			h.logger.Error("failed to upsert state", "error", err)
		}
	}

	if decision.Push && realtime {
		errs := h.notifier.Send(e)
		for _, err := range errs {
			h.logger.Error("notification failed", "error", err, "fingerprint", e.Fingerprint)
		}
		h.logger.Info("alert pushed",
			"source", e.Source, "event_id", e.EventID,
			"status", e.Status, "fingerprint", e.Fingerprint,
		)
	} else {
		h.logger.Debug("event suppressed",
			"source", e.Source, "fingerprint", e.Fingerprint,
		)
	}

	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"pushed":      decision.Push && realtime,
		"fingerprint": e.Fingerprint,
	})
}
