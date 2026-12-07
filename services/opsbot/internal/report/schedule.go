package report

import (
	"context"
	"fmt"
	"net/http"
	"time"
)

// Schedule sends the report once a day at a wall-clock time. Before each
// report it collects the partial window since the last hourly run, so the
// report ends at send time. After each run it pings a dead-man switch
// (healthchecks.io): success URL on a sent report, URL + "/fail" otherwise.
type Schedule struct {
	Reporter *Reporter
	Collect  func(context.Context) error // may be nil
	At       string                      // "HH:MM" in Loc
	Loc      *time.Location
	PingURL  string // optional
}

// next returns the first At strictly after t.
func (s *Schedule) next(t time.Time) (time.Time, error) {
	hm, err := time.ParseInLocation("15:04", s.At, s.Loc)
	if err != nil {
		return time.Time{}, fmt.Errorf("REPORT_AT %q: %w", s.At, err)
	}
	lt := t.In(s.Loc)
	n := time.Date(lt.Year(), lt.Month(), lt.Day(), hm.Hour(), hm.Minute(), 0, 0, s.Loc)
	if !n.After(t) {
		n = n.AddDate(0, 0, 1)
	}
	return n, nil
}

// Loop runs until ctx is done. If today's slot has passed and no report
// was sent since it (opsbot was down or restarting at the time), it
// sends one right away.
func (s *Schedule) Loop(ctx context.Context) {
	log := s.Reporter.Logger
	if n, err := s.next(time.Now()); err != nil {
		log.Error("report schedule disabled", "error", err)
		return
	} else if last := n.AddDate(0, 0, -1); time.Since(last) < 20*time.Hour {
		_, sentTo, err := s.Reporter.Store.LastSentReport()
		if err == nil && sentTo.Before(last) {
			log.Info("report slot missed, sending now", "slot", last)
			s.fire(ctx)
		}
	}
	for {
		n, _ := s.next(time.Now())
		log.Info("next report", "at", n)
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Until(n)):
		}
		s.fire(ctx)
	}
}

func (s *Schedule) fire(ctx context.Context) {
	log := s.Reporter.Logger
	if s.Collect != nil {
		if err := s.Collect(ctx); err != nil {
			log.Warn("pre-report collect failed", "error", err)
		}
	}
	res, err := s.Reporter.Run(ctx, 24*time.Hour, true)
	if err != nil {
		log.Error("scheduled report failed", "error", err)
		// Say so in the chat too; a silent miss is what the dead-man
		// switch is for, but a loud failure is quicker to act on.
		if !res.Sent {
			_ = s.Reporter.sendTelegram(ctx, "❔ Pi 日报生成或发送失败："+esc(truncate(err.Error(), 300)), false)
		}
		s.ping(ctx, "/fail")
		return
	}
	log.Info("scheduled report sent", "all_clear", res.AllClear)
	s.ping(ctx, "")
}

func (s *Schedule) ping(ctx context.Context, suffix string) {
	if s.PingURL == "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.PingURL+suffix, nil)
	if err == nil {
		var resp *http.Response
		if resp, err = s.Reporter.HC.Do(req); err == nil {
			resp.Body.Close()
		}
	}
	if err != nil {
		s.Reporter.Logger.Warn("dead-man ping failed", "error", err)
	}
}
