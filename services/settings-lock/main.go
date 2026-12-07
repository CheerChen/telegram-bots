// settings-lock keeps an Emby or Jellyfin server's custom settings pinned.
// It runs as a sidecar in the server's network namespace, compares the
// locked fields with the live ones, writes them back in enforce mode, and
// reports to opsbot.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

const readyTimeout = 10 * time.Minute

func main() {
	cfg := flag.String("config", "/etc/settings-lock/lock.yaml", "lock file")
	once := flag.Bool("once", false, "run one pass and exit (non-zero on failure)")
	flag.Parse()
	log.SetFlags(0)

	l, err := loadLock(*cfg)
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	token := os.Getenv("MEDIA_TOKEN")
	if token == "" {
		log.Fatal("MEDIA_TOKEN is not set")
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	c := newClient(l.URL, l.Flavor, token)
	r := &reporter{url: l.Report.URL, source: l.Report.Source}
	log.Printf("settings-lock: %s at %s, mode %s, every %s", l.Flavor, l.URL, l.Mode, l.Interval)

	for {
		ok := pass(ctx, c, l, r)
		if *once {
			if !ok {
				os.Exit(1)
			}
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(l.Interval):
		}
	}
}

// pass runs one reconcile and reports it. It exits the process when the
// server stays unreachable: the server may have restarted into a new network
// namespace, and only a restart of this container joins the new one.
func pass(ctx context.Context, c *Client, l *Lock, r *reporter) bool {
	if !waitReady(ctx, c) {
		if ctx.Err() != nil {
			os.Exit(0)
		}
		msg := fmt.Sprintf("%s not answering at %s for %s", l.Flavor, l.URL, readyTimeout)
		log.Print(msg)
		r.send("unreachable", "error", true, msg)
		os.Exit(1)
	}
	r.send("unreachable", "error", false, "reachable")

	res, err := reconcile(ctx, c, l)
	if err != nil {
		if ctx.Err() != nil {
			os.Exit(0)
		}
		log.Printf("api error: %v", err)
		r.send("api_error", "error", true, err.Error())
		return false
	}
	r.send("api_error", "error", false, "ok")

	verb := "would change"
	if l.Mode == "enforce" {
		verb = "corrected"
	}
	log.Printf("checked %d locked fields: %d drift, %d unknown, %d failed",
		res.Checked, len(res.Drift), len(res.Unknown), len(res.Failed))
	for _, ch := range res.Drift {
		log.Printf("  %s %s", verb, ch)
	}

	r.send("drift", "warning", len(res.Drift) > 0, verb+": "+joinChanges(res.Drift))
	r.send("unknown_field", "error", len(res.Unknown) > 0,
		"locked but not on this server version: "+strings.Join(res.Unknown, ", "))

	failed := len(res.Failed) > 0
	msg := "still different after enforce: " + joinChanges(res.Failed)
	if res.ApplyErr != nil {
		msg += fmt.Sprintf(" (last write error: %v)", res.ApplyErr)
		log.Printf("write error: %v", res.ApplyErr)
	}
	r.send("apply_failed", "error", failed, msg)
	return !failed && len(res.Unknown) == 0
}

func waitReady(ctx context.Context, c *Client) bool {
	deadline := time.Now().Add(readyTimeout)
	for {
		if c.ready(ctx) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(10 * time.Second):
		}
	}
}

// reporter posts events to opsbot (docs: services/opsbot/docs/spec.md).
// Firing is sent on every pass (opsbot suppresses repeats); resolved only on
// the first pass of this process (clearing what a previous run left firing)
// and when a condition clears.
type reporter struct {
	url    string
	source string
	last   map[string]bool // event id -> firing, as last sent
}

func (r *reporter) send(eventID, severity string, firing bool, msg string) {
	if r.url == "" {
		return
	}
	if was, sent := r.last[eventID]; sent && !was && !firing {
		return
	}
	if r.last == nil {
		r.last = map[string]bool{}
	}
	r.last[eventID] = firing
	status := "resolved"
	if firing {
		status = "firing"
	} else {
		msg = "ok"
	}
	body, _ := json.Marshal(map[string]string{
		"source":      r.source,
		"event_id":    eventID,
		"severity":    severity,
		"fingerprint": r.source + ":" + eventID,
		"status":      status,
		"message":     msg,
		"timestamp":   time.Now().UTC().Format(time.RFC3339),
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.url, bytes.NewReader(body))
	if err != nil {
		log.Printf("report %s: %v", eventID, err)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		log.Printf("report %s: %v", eventID, err)
		return
	}
	resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		log.Printf("report %s: HTTP %d", eventID, resp.StatusCode)
	}
}
