// Command opsbot is the Pi's ops service behind the ops Telegram bot.
// It receives events via HTTP, applies exponential-backoff suppression,
// and pushes notifications to bark and/or Slack. It also collects hourly
// log and host snapshots for the daily report.
package main

import (
	"context"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/CheerChen/telegram-bots/services/opsbot/internal/collect"
	"github.com/CheerChen/telegram-bots/services/opsbot/internal/ingest"
	"github.com/CheerChen/telegram-bots/services/opsbot/internal/notify"
	"github.com/CheerChen/telegram-bots/services/opsbot/internal/report"
	"github.com/CheerChen/telegram-bots/services/opsbot/internal/store"
	"github.com/CheerChen/telegram-bots/services/opsbot/internal/web"
)

func main() {
	addr := flag.String("addr", ":8088", "listen address")
	dbPath := flag.String("db", "/data/opsbot.db", "SQLite database path")
	flag.Parse()

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))

	st, err := store.Open(*dbPath)
	if err != nil {
		logger.Error("failed to open store", "error", err)
		os.Exit(1)
	}
	defer st.Close()
	logger.Info("store opened", "path", *dbPath)

	notifier := notify.New(
		os.Getenv("BARK_KEY"),
		os.Getenv("BARK_URL"),
		os.Getenv("SLACK_WEBHOOK_URL"),
	)
	if os.Getenv("BARK_KEY") != "" {
		logger.Info("bark channel enabled")
	} else {
		logger.Info("bark channel disabled (BARK_KEY not set)")
	}
	if os.Getenv("SLACK_WEBHOOK_URL") != "" {
		logger.Info("slack channel enabled")
	} else {
		logger.Info("slack channel disabled (SLACK_WEBHOOK_URL not set)")
	}

	mux := http.NewServeMux()
	mux.Handle("/api/v1/events", ingest.New(st, notifier, logger))
	col := newCollector(st, logger)
	var interval time.Duration
	if col != nil {
		interval = col.Interval
	}
	web.New(st, logger, interval).Register(mux)
	if col != nil {
		col.Register(mux)
		go col.Loop(context.Background())
		logger.Info("collector enabled", "interval", col.Interval)
	} else {
		logger.Info("collector disabled (COLLECT_INTERVAL=0)")
	}

	hc := &http.Client{Timeout: 5 * time.Minute}
	rep := &report.Reporter{
		Store:    st,
		LLM:      &report.LLM{BaseURL: os.Getenv("LLM_BASE_URL"), APIKey: os.Getenv("LLM_API_KEY"), Model: envOr("LLM_MODEL", "free-llm"), HC: hc},
		TGToken:  os.Getenv("TELEGRAM_BOT_TOKEN"),
		TGChatID: os.Getenv("TELEGRAM_CHAT_ID"),
		HC:       hc,
		Logger:   logger,
	}
	rep.Register(mux)
	rep.KnownFile = envOr("KNOWN_FILE", "/etc/opsbot/known.yaml")

	// Daily report: REPORT_AT (HH:MM in REPORT_TZ), empty disables.
	if at := envOr("REPORT_AT", "17:30"); at != "" {
		loc, err := time.LoadLocation(envOr("REPORT_TZ", "Asia/Tokyo"))
		if err != nil {
			logger.Error("bad REPORT_TZ", "error", err)
			os.Exit(1)
		}
		rep.Loc = loc
		sch := &report.Schedule{Reporter: rep, At: at, Loc: loc, PingURL: os.Getenv("HEALTHCHECK_PING_URL")}
		if col != nil {
			sch.Collect = func(ctx context.Context) error { _, err := col.RunOnce(ctx); return err }
		}
		go sch.Loop(context.Background())
		logger.Info("daily report scheduled", "at", at, "tz", loc.String(), "dead_man", sch.PingURL != "")
	}

	srv := &http.Server{
		Addr:              *addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	logger.Info("listening", "addr", *addr)
	if err := srv.ListenAndServe(); err != nil {
		logger.Error("server failed", "error", err)
		os.Exit(1)
	}
}

// newCollector builds the snapshot collector from the environment, or
// returns nil when COLLECT_INTERVAL is "0".
func newCollector(st *store.Store, logger *slog.Logger) *collect.Collector {
	interval := envDuration("COLLECT_INTERVAL", time.Hour)
	if interval <= 0 {
		return nil
	}
	c := &collect.Collector{
		Store:     st,
		Logger:    logger,
		Interval:  interval,
		Retention: envDuration("COLLECT_RETENTION", 14*24*time.Hour),
		MaxWindow: 24 * time.Hour,
		Host: &collect.Host{
			JournalDir:  envOr("JOURNAL_DIR", "/host/journal"),
			SmartDevs:   envList("SMART_DEVICES"),
			DiskPaths:   envList("DISK_PATHS"),
			ThermalPath: envOr("THERMAL_PATH", "/sys/class/thermal/thermal_zone0/temp"),
		},
	}
	if sock := envOr("DOCKER_SOCKET", "/var/run/docker.sock"); sock != "" {
		c.Docker = collect.NewDocker(sock)
	}
	return c
}

func envOr(k, def string) string {
	if v, ok := os.LookupEnv(k); ok {
		return v
	}
	return def
}

func envList(k string) []string {
	var out []string
	for _, v := range strings.Split(os.Getenv(k), ",") {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func envDuration(k string, def time.Duration) time.Duration {
	v := os.Getenv(k)
	if v == "" {
		return def
	}
	if v == "0" {
		return 0
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return def
	}
	return d
}
