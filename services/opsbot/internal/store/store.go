// Package store is the SQLite persistence layer for opsbot.
// It stores raw events and per-fingerprint alert state (firing/resolved,
// backoff count, last push time).
package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/CheerChen/telegram-bots/services/opsbot/internal/schema"

	_ "modernc.org/sqlite"
)

// Store wraps the SQLite database handle.
type Store struct {
	db *sql.DB
}

// Open opens (or creates) the SQLite database at path and runs migrations.
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1) // SQLite single-writer
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate() error {
	migrations := []string{
		`CREATE TABLE IF NOT EXISTS events (
			id           INTEGER PRIMARY KEY AUTOINCREMENT,
			source       TEXT    NOT NULL,
			event_id     TEXT    NOT NULL,
			severity     TEXT    NOT NULL,
			fingerprint  TEXT    NOT NULL,
			status       TEXT    NOT NULL,
			message      TEXT    NOT NULL,
			context      TEXT    NOT NULL DEFAULT '',
			timestamp    TEXT    NOT NULL,
			received_at  TEXT    NOT NULL DEFAULT (datetime('now'))
		)`,
		`CREATE INDEX IF NOT EXISTS idx_events_fingerprint ON events(fingerprint)`,
		`CREATE INDEX IF NOT EXISTS idx_events_source      ON events(source)`,
		`CREATE INDEX IF NOT EXISTS idx_events_severity    ON events(severity)`,
		`CREATE INDEX IF NOT EXISTS idx_events_timestamp   ON events(timestamp)`,
		`CREATE TABLE IF NOT EXISTS alert_state (
			fingerprint    TEXT PRIMARY KEY,
			source         TEXT    NOT NULL,
			event_id       TEXT    NOT NULL,
			severity       TEXT    NOT NULL,
			status         TEXT    NOT NULL,
			message        TEXT    NOT NULL,
			backoff_count  INTEGER NOT NULL DEFAULT 0,
			last_push_at   TEXT,
			first_fired_at TEXT    NOT NULL,
			updated_at     TEXT    NOT NULL DEFAULT (datetime('now'))
		)`,
	}
	for _, stmt := range strings.Split(snapshotSchema, ";") {
		if strings.TrimSpace(stmt) != "" {
			migrations = append(migrations, stmt)
		}
	}
	for _, m := range migrations {
		if _, err := s.db.Exec(m); err != nil {
			return fmt.Errorf("migration: %w", err)
		}
	}
	return nil
}

// InsertEvent persists a raw event.
func (s *Store) InsertEvent(e *schema.Event) error {
	_, err := s.db.Exec(
		`INSERT INTO events (source, event_id, severity, fingerprint, status, message, context, timestamp)
		 VALUES (?,?,?,?,?,?,?,?)`,
		e.Source, e.EventID, string(e.Severity), e.Fingerprint,
		string(e.Status), e.Message, e.ContextJSON(), e.Timestamp.UTC().Format(time.RFC3339),
	)
	if err != nil {
		return fmt.Errorf("insert event: %w", err)
	}
	return nil
}

// AlertStateRow is the persisted state for one fingerprint.
type AlertStateRow struct {
	Fingerprint  string
	Source       string
	EventID      string
	Severity     schema.Severity
	Status       schema.Status
	Message      string
	BackoffCount int
	LastPushAt   *time.Time
	FirstFiredAt time.Time
	UpdatedAt    time.Time
}

// GetState returns the alert state for a fingerprint, or nil if not found.
func (s *Store) GetState(fp string) (*AlertStateRow, error) {
	row := s.db.QueryRow(
		`SELECT fingerprint, source, event_id, severity, status, message,
		        backoff_count, last_push_at, first_fired_at, updated_at
		 FROM alert_state WHERE fingerprint = ?`, fp,
	)
	var r AlertStateRow
	var lastPush sql.NullString
	var severity, status, firstFired, updatedAt string
	err := row.Scan(&r.Fingerprint, &r.Source, &r.EventID, &severity, &status, &r.Message,
		&r.BackoffCount, &lastPush, &firstFired, &updatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get state: %w", err)
	}
	r.Severity = schema.Severity(severity)
	r.Status = schema.Status(status)
	if lastPush.Valid {
		t, err := time.Parse(time.RFC3339, lastPush.String)
		if err == nil {
			r.LastPushAt = &t
		}
	}
	r.FirstFiredAt = parseTimeStr(firstFired)
	r.UpdatedAt = parseTimeStr(updatedAt)
	return &r, nil
}

// UpsertState inserts or updates the alert state for a fingerprint.
func (s *Store) UpsertState(r *AlertStateRow) error {
	var lastPush any
	if r.LastPushAt != nil {
		lastPush = r.LastPushAt.UTC().Format(time.RFC3339)
	}
	_, err := s.db.Exec(
		`INSERT INTO alert_state
		   (fingerprint, source, event_id, severity, status, message, backoff_count, last_push_at, first_fired_at, updated_at)
		 VALUES (?,?,?,?,?,?,?,?,?,datetime('now'))
		 ON CONFLICT(fingerprint) DO UPDATE SET
		   source=excluded.source, event_id=excluded.event_id, severity=excluded.severity,
		   status=excluded.status, message=excluded.message, backoff_count=excluded.backoff_count,
		   last_push_at=excluded.last_push_at, updated_at=datetime('now')`,
		r.Fingerprint, r.Source, r.EventID, string(r.Severity), string(r.Status), r.Message,
		r.BackoffCount, lastPush, r.FirstFiredAt.UTC().Format(time.RFC3339),
	)
	if err != nil {
		return fmt.Errorf("upsert state: %w", err)
	}
	return nil
}

// DeleteState removes the alert state for a fingerprint (used on resolved).
func (s *Store) DeleteState(fp string) error {
	_, err := s.db.Exec(`DELETE FROM alert_state WHERE fingerprint = ?`, fp)
	return err
}

// ListFiring returns all alert states currently in firing status.
func (s *Store) ListFiring() ([]AlertStateRow, error) {
	return s.queryStates(`SELECT fingerprint, source, event_id, severity, status, message,
	        backoff_count, last_push_at, first_fired_at, updated_at
	 FROM alert_state WHERE status = 'firing' ORDER BY first_fired_at DESC`)
}

// ListEvents returns paginated events with optional filters.
type EventFilter struct {
	Source      string
	Severity    string
	Fingerprint string
	Limit       int
	Offset      int
}

// EventRow is a stored event with its DB id and received time.
type EventRow struct {
	ID         int64
	Event      schema.Event
	ReceivedAt time.Time
}

// ListEvents returns events matching the filter, newest first.
func (s *Store) ListEvents(f EventFilter) ([]EventRow, int, error) {
	where := []string{"1=1"}
	args := []any{}
	if f.Source != "" {
		where = append(where, "source = ?")
		args = append(args, f.Source)
	}
	if f.Severity != "" {
		where = append(where, "severity = ?")
		args = append(args, f.Severity)
	}
	if f.Fingerprint != "" {
		where = append(where, "fingerprint = ?")
		args = append(args, f.Fingerprint)
	}
	whereSQL := joinStrings(where, " AND ")

	// count
	var total int
	countArgs := make([]any, len(args))
	copy(countArgs, args)
	err := s.db.QueryRow("SELECT COUNT(*) FROM events WHERE "+whereSQL, countArgs...).Scan(&total)
	if err != nil {
		return nil, 0, fmt.Errorf("count events: %w", err)
	}

	if f.Limit <= 0 {
		f.Limit = 50
	}
	query := "SELECT id, source, event_id, severity, fingerprint, status, message, context, timestamp, received_at " +
		"FROM events WHERE " + whereSQL + " ORDER BY timestamp DESC LIMIT ? OFFSET ?"
	args = append(args, f.Limit, f.Offset)
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("list events: %w", err)
	}
	defer rows.Close()

	var out []EventRow = []EventRow{}
	for rows.Next() {
		var r EventRow
		var severity, status, ts, recv, ctxStr string
		err := rows.Scan(&r.ID, &r.Event.Source, &r.Event.EventID, &severity, &r.Event.Fingerprint,
			&status, &r.Event.Message, &ctxStr, &ts, &recv)
		if err != nil {
			return nil, 0, fmt.Errorf("scan event: %w", err)
		}
		r.Event.Severity = schema.Severity(severity)
		r.Event.Status = schema.Status(status)
		r.Event.Timestamp = parseTimeStr(ts)
		r.ReceivedAt = parseTimeStr(recv)
		if ctxStr != "" {
			_ = json.Unmarshal([]byte(ctxStr), &r.Event.Context)
		}
		out = append(out, r)
	}
	return out, total, nil
}

func (s *Store) queryStates(query string, args ...any) ([]AlertStateRow, error) {
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("query states: %w", err)
	}
	defer rows.Close()
	var out []AlertStateRow = []AlertStateRow{}
	for rows.Next() {
		var r AlertStateRow
		var lastPush sql.NullString
		var severity, status, firstFired, updatedAt string
		err := rows.Scan(&r.Fingerprint, &r.Source, &r.EventID, &severity, &status, &r.Message,
			&r.BackoffCount, &lastPush, &firstFired, &updatedAt)
		if err != nil {
			return nil, fmt.Errorf("scan state: %w", err)
		}
		r.Severity = schema.Severity(severity)
		r.Status = schema.Status(status)
		if lastPush.Valid {
			t, _ := time.Parse(time.RFC3339, lastPush.String)
			r.LastPushAt = &t
		}
		r.FirstFiredAt = parseTimeStr(firstFired)
		r.UpdatedAt = parseTimeStr(updatedAt)
		out = append(out, r)
	}
	return out, nil
}

func parseTimeStr(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		// try SQLite default format
		t, err = time.Parse("2006-01-02 15:04:05", s)
	}
	if err != nil {
		return time.Time{}
	}
	return t
}

func joinStrings(ss []string, sep string) string {
	out := ""
	for i, s := range ss {
		if i > 0 {
			out += sep
		}
		out += s
	}
	return out
}
