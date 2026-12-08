package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/CheerChen/telegram-bots/services/opsbot/internal/store"
)

func health(t *testing.T, h *Handler) (int, Health) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.handleHealth(rec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	var out Health
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return rec.Code, out
}

func TestHealth(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	h := New(st, nil, time.Hour)
	now := time.Now()

	// Fresh database: ok until two intervals after start.
	if code, out := health(t, h); code != 200 || out.Status != "ok" || out.LastCollect != nil {
		t.Fatalf("fresh: %d %+v", code, out)
	}
	h.now = func() time.Time { return now.Add(3 * time.Hour) }
	if code, _ := health(t, h); code != 503 {
		t.Fatalf("fresh, never collected: want 503, got %d", code)
	}

	// A finished run within two intervals is ok; older is stale.
	end := now.Add(-30 * time.Minute).Truncate(time.Second)
	id, err := st.InsertRun(end.Add(-time.Hour), end)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.FinishRun(id, nil); err != nil {
		t.Fatal(err)
	}
	h.now = func() time.Time { return now }
	code, out := health(t, h)
	if code != 200 || out.LastCollect == nil || !out.LastCollect.Equal(end) {
		t.Fatalf("recent run: %d %+v", code, out)
	}
	h.now = func() time.Time { return end.Add(2*time.Hour + time.Minute) }
	if code, out := health(t, h); code != 503 || out.Status != "stale" {
		t.Fatalf("old run: %d %+v", code, out)
	}

	// Collector disabled: never stale.
	h.CollectInterval = 0
	if code, _ := health(t, h); code != 200 {
		t.Fatalf("collector disabled: want 200, got %d", code)
	}
}
