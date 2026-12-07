// Package report builds the daily coarse-screening report from collector
// snapshots: one verdict per service (rules first, the LLM only when the
// rules cannot decide), a short list of host problems, and opsbot's
// events; then sends it to Telegram. Root-cause analysis is out of scope:
// the report only points at what needs a look.
package report

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/CheerChen/telegram-bots/services/opsbot/internal/store"
)

// Reporter builds and sends reports.
type Reporter struct {
	Store     *store.Store
	LLM       *LLM
	TGToken   string
	TGChatID  string
	KnownFile string         // known.yaml; re-read on every report
	Loc       *time.Location // for known.yaml dates
	HC        *http.Client
	Logger    *slog.Logger

	mu sync.Mutex
}

// Result is one built report.
type Result struct {
	From       time.Time  `json:"from"`
	To         time.Time  `json:"to"`
	Verdicts   []Verdict  `json:"verdicts"`
	HostItems  []HostItem `json:"host_items"`
	HostError  string     `json:"host_error,omitempty"`
	Suppressed []string   `json:"suppressed,omitempty"` // known problems left out of the text
	// Subjects/services of suppressed problems: still present, so never "recovered".
	SuppressedSubjects []string `json:"suppressed_subjects,omitempty"`
	Recovered          []string `json:"recovered,omitempty"` // services or host subjects flagged in the previous report, fine now
	Text               string   `json:"text"`                // Telegram HTML
	AllClear           bool     `json:"all_clear"`
	Sent               bool     `json:"sent"`
}

// Run builds the report for the window ending now (normally 24h), stores
// it, and sends it when send is true.
func (r *Reporter) Run(ctx context.Context, window time.Duration, send bool) (Result, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	to := time.Now().UTC()
	from := to.Add(-window)
	in, err := Build(r.Store, from, to)
	if err != nil {
		return Result{}, err
	}
	res := Result{From: from, To: to}
	for _, s := range in.Services {
		res.Verdicts = append(res.Verdicts, r.LLM.JudgeService(ctx, s, to))
	}
	res.HostItems = diskProblems(in.Host.Disks)
	if items, err := r.LLM.JudgeHost(ctx, in.Host, to); err != nil {
		res.HostError = err.Error()
	} else {
		res.HostItems = append(res.HostItems, items...)
	}
	r.applyKnown(&res, &in)
	r.compareWithPrevious(&res)
	res.Text, res.AllClear = render(in, res, window)

	if send {
		// An all-clear day arrives silently.
		if err := r.sendTelegram(ctx, res.Text, res.AllClear); err != nil {
			r.save(res)
			return res, err
		}
		res.Sent = true
	}
	r.save(res)
	return res, nil
}

// applyKnown drops problems acknowledged in known.yaml, and notes known
// problems that got worse or whose entry expired.
func (r *Reporter) applyKnown(res *Result, in *Input) {
	loc := r.Loc
	if loc == nil {
		loc = time.UTC
	}
	now := time.Now().In(loc)
	kl := LoadKnown(r.KnownFile, now)
	in.Problems = append(in.Problems, kl.Problems...)
	var items []HostItem
	for _, it := range res.HostItems {
		hide, note := kl.match(it.Key, it.Value, it.HasValue, now)
		if hide {
			res.Suppressed = append(res.Suppressed, it.Key)
			res.SuppressedSubjects = append(res.SuppressedSubjects, it.Subject)
			continue
		}
		if note != "" {
			it.Short += " · " + note
		}
		items = append(items, it)
	}
	res.HostItems = items
	for i, v := range res.Verdicts {
		if v.Verdict == Working || v.Verdict == Stopped {
			continue
		}
		key := "service:" + v.Service + ":" + v.Verdict
		hide, note := kl.match(key, 0, false, now)
		if hide {
			// Counted as normal in the text; the stored result keeps the truth.
			res.Suppressed = append(res.Suppressed, key)
			res.SuppressedSubjects = append(res.SuppressedSubjects, v.Service)
			res.Verdicts[i].Known = true
			continue
		}
		if note != "" {
			res.Verdicts[i].Short += " · " + note
		}
	}
}

// compareWithPrevious marks problems that were not in the last sent
// report as new, and lists what that report flagged but is fine now.
func (r *Reporter) compareWithPrevious(res *Result) {
	payload, _, err := r.Store.LastSentReport()
	if err != nil || payload == "" {
		return
	}
	var prev Result
	if json.Unmarshal([]byte(payload), &prev) != nil {
		return
	}
	compareResults(res, prev)
}

// compareResults fills New and Recovered from the previous result.
func compareResults(res *Result, prev Result) {
	prevBad := map[string]bool{}
	for _, v := range prev.Verdicts {
		if v.Verdict != Working && v.Verdict != Stopped && !v.Known {
			prevBad[v.Service] = true
		}
	}
	prevHost := map[string]bool{}
	for _, h := range prev.HostItems {
		prevHost[h.Subject] = true
	}
	nowBad, nowHost := map[string]bool{}, map[string]bool{}
	// Suppressed problems are hidden, not gone: never "recovered" while
	// hidden, and not "new" when they come back.
	for _, s := range prev.SuppressedSubjects {
		prevBad[s], prevHost[s] = true, true
	}
	for _, s := range res.SuppressedSubjects {
		nowBad[s], nowHost[s] = true, true
	}
	for i, v := range res.Verdicts {
		if v.Verdict != Working && v.Verdict != Stopped && !v.Known {
			nowBad[v.Service] = true
			res.Verdicts[i].New = !prevBad[v.Service]
		}
	}
	for i, h := range res.HostItems {
		nowHost[h.Subject] = true
		res.HostItems[i].New = !prevHost[h.Subject]
	}
	for _, v := range prev.Verdicts {
		if prevBad[v.Service] && !nowBad[v.Service] {
			res.Recovered = append(res.Recovered, v.Service)
		}
	}
	// Host subjects are model-written and may be reworded between days;
	// a reworded subject shows as new + recovered, which is harmless.
	if res.HostError == "" {
		for _, h := range prev.HostItems {
			if !nowHost[h.Subject] {
				res.Recovered = append(res.Recovered, h.Subject)
			}
		}
	}
}

func (r *Reporter) save(res Result) {
	b, _ := json.Marshal(res)
	if err := r.Store.InsertReport(res.From, res.To, res.Sent, string(b)); err != nil {
		r.Logger.Error("save report failed", "error", err)
	}
}

func (r *Reporter) sendTelegram(ctx context.Context, text string, silent bool) error {
	if r.TGToken == "" || r.TGChatID == "" {
		return fmt.Errorf("telegram not configured (TELEGRAM_BOT_TOKEN / TELEGRAM_CHAT_ID)")
	}
	form := url.Values{
		"chat_id":              {r.TGChatID},
		"text":                 {text},
		"parse_mode":           {"HTML"},
		"link_preview_options": {`{"is_disabled":true}`},
		"disable_notification": {strconv.FormatBool(silent)},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		"https://api.telegram.org/bot"+r.TGToken+"/sendMessage", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := r.HC.Do(req)
	if err != nil {
		// The URL holds the token; don't let it reach logs.
		return fmt.Errorf("telegram send failed: %s", strings.ReplaceAll(err.Error(), r.TGToken, "<token>"))
	}
	defer resp.Body.Close()
	var v struct {
		OK          bool   `json:"ok"`
		Description string `json:"description"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&v)
	if !v.OK {
		return fmt.Errorf("telegram: %s %s", resp.Status, v.Description)
	}
	return nil
}

// Register mounts POST /api/v1/report: ?send=0 builds without sending,
// ?hours=N narrows the window (for tests).
func (r *Reporter) Register(mux *http.ServeMux) {
	mux.HandleFunc("/api/v1/report", func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		send := req.URL.Query().Get("send") != "0"
		window := 24 * time.Hour
		if h, err := time.ParseDuration(req.URL.Query().Get("hours") + "h"); err == nil && h > 0 {
			window = h
		}
		res, err := r.Run(req.Context(), window, send)
		w.Header().Set("Content-Type", "application/json")
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": err.Error(), "result": res})
			return
		}
		_ = json.NewEncoder(w).Encode(res)
	})
}
