// Package collect gathers what the daily report reads: per-container log
// digests and state, host journal digests, SMART, filesystem usage,
// temperature and opsbot's own events. It runs hourly and stores
// compressed snapshots, because the raw sources do not keep a day of
// history on this host (container re-creation drops docker logs; journald
// rotates within a day once its size cap is reached).
package collect

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/CheerChen/telegram-bots/services/opsbot/internal/store"
)

// Snapshot kinds.
const (
	KindContainer   = "container"   // subject: container name
	KindJournal     = "journal"     // subject: "kernel" | "system"
	KindBoots       = "boots"       // subject: "host"
	KindDisks       = "disks"       // subject: "host"
	KindFilesystems = "filesystems" // subject: "host"
	KindThermal     = "thermal"     // subject: "host"
	KindEvents      = "events"      // subject: "opsbot"
)

// ContainerSnapshot is the payload of a KindContainer snapshot.
type ContainerSnapshot struct {
	Container Container `json:"container"`
	Logs      LogDigest `json:"logs"`
}

// Collector runs collection windows and stores their snapshots.
type Collector struct {
	Store     *store.Store
	Docker    *Docker
	Host      *Host
	Logger    *slog.Logger
	Interval  time.Duration // window length, e.g. 1h
	Retention time.Duration // how long snapshots are kept
	MaxWindow time.Duration // cap on catch-up after downtime

	mu sync.Mutex // one window at a time (ticker vs manual trigger)
}

// Loop collects one window per Interval until ctx is done. After a restart
// it resumes from the last stored window end, capped at MaxWindow.
func (c *Collector) Loop(ctx context.Context) {
	for {
		if _, err := c.RunOnce(ctx); err != nil {
			c.Logger.Error("collect failed", "error", err)
		}
		next := time.Now().Truncate(c.Interval).Add(c.Interval)
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Until(next)):
		}
	}
}

// RunOnce collects the window from the last stored window end to now.
func (c *Collector) RunOnce(ctx context.Context) (store.CollectRun, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	until := time.Now().UTC().Truncate(time.Second)
	since, err := c.Store.LastWindowEnd()
	if err != nil {
		return store.CollectRun{}, err
	}
	switch {
	case since.IsZero():
		since = until.Add(-c.Interval)
	case until.Sub(since) > c.MaxWindow:
		since = until.Add(-c.MaxWindow)
	}
	if !until.After(since) {
		return store.CollectRun{}, fmt.Errorf("empty window %s..%s", since, until)
	}
	return c.run(ctx, since, until)
}

func (c *Collector) run(ctx context.Context, since, until time.Time) (store.CollectRun, error) {
	start := time.Now()
	runID, err := c.Store.InsertRun(since, until)
	if err != nil {
		return store.CollectRun{}, err
	}
	var problems []string
	save := func(kind, subject string, payload any) {
		b, err := json.Marshal(payload)
		if err == nil {
			err = c.Store.InsertSnapshot(runID, kind, subject, string(b))
		}
		if err != nil {
			problems = append(problems, fmt.Sprintf("save %s/%s: %v", kind, subject, err))
		}
	}

	if c.Docker != nil {
		cts, err := c.Docker.Containers(ctx)
		if err != nil {
			problems = append(problems, "docker list: "+err.Error())
		}
		for _, ct := range cts {
			comp := NewCompressor()
			// Containers that exited before the window have no new lines;
			// their state alone goes into the snapshot.
			err := c.Docker.Logs(ctx, ct.ID, since, until, func(ts time.Time, line string) {
				comp.Add(ts, line, "")
			})
			if err != nil {
				problems = append(problems, fmt.Sprintf("logs %s: %v", ct.Name, err))
			}
			save(KindContainer, ct.Name, ContainerSnapshot{Container: ct, Logs: comp.Digest()})
		}
	}

	if c.Host != nil {
		for _, q := range HostQueries {
			d, err := c.Host.Journal(ctx, q, since, until)
			if err != nil {
				problems = append(problems, fmt.Sprintf("journal %s: %v", q.Name, err))
				continue
			}
			save(KindJournal, q.Name, d)
		}
		if boots, err := c.Host.Boots(ctx, since, until); err != nil {
			problems = append(problems, "boots: "+err.Error())
		} else {
			save(KindBoots, "host", boots)
		}
		save(KindDisks, "host", c.Host.Smart(ctx))
		save(KindFilesystems, "host", c.Host.Filesystems())
		save(KindThermal, "host", map[string]float64{"soc_c": c.Host.ThermalC()})
	}

	if ev, err := c.Store.EventSummary(since, until); err != nil {
		problems = append(problems, "events: "+err.Error())
	} else {
		save(KindEvents, "opsbot", ev)
	}

	if c.Retention > 0 {
		if err := c.Store.PruneRuns(until.Add(-c.Retention)); err != nil {
			problems = append(problems, "prune: "+err.Error())
		}
	}

	run, err := c.Store.FinishRun(runID, problems)
	if err != nil {
		return store.CollectRun{}, err
	}
	c.Logger.Info("collect finished", "run", runID, "from", since, "to", until,
		"took", time.Since(start).Round(time.Millisecond), "problems", len(problems))
	for _, p := range problems {
		c.Logger.Warn("collect problem", "run", runID, "problem", p)
	}
	return run, nil
}
