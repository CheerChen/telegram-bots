package store

import (
	"database/sql"
	"fmt"
	"strings"
	"time"
)

const snapshotSchema = `
CREATE TABLE IF NOT EXISTS collect_runs (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	window_from TEXT NOT NULL,
	window_to   TEXT NOT NULL,
	started_at  TEXT NOT NULL,
	finished_at TEXT,
	problems    TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_collect_runs_to ON collect_runs(window_to);
CREATE TABLE IF NOT EXISTS snapshots (
	id      INTEGER PRIMARY KEY AUTOINCREMENT,
	run_id  INTEGER NOT NULL REFERENCES collect_runs(id) ON DELETE CASCADE,
	kind    TEXT NOT NULL,
	subject TEXT NOT NULL,
	payload TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_snapshots_run ON snapshots(run_id);
CREATE INDEX IF NOT EXISTS idx_snapshots_kind_subject ON snapshots(kind, subject);
CREATE TABLE IF NOT EXISTS reports (
	id          INTEGER PRIMARY KEY AUTOINCREMENT,
	created_at  TEXT NOT NULL,
	window_from TEXT NOT NULL,
	window_to   TEXT NOT NULL,
	sent        INTEGER NOT NULL,
	payload     TEXT NOT NULL
);
`

// CollectRun is one collection window.
type CollectRun struct {
	ID         int64      `json:"id"`
	WindowFrom time.Time  `json:"window_from"`
	WindowTo   time.Time  `json:"window_to"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	Problems   []string   `json:"problems,omitempty"`
}

// Snapshot is one stored payload of a run.
type Snapshot struct {
	RunID      int64     `json:"run_id"`
	WindowFrom time.Time `json:"window_from"`
	WindowTo   time.Time `json:"window_to"`
	Kind       string    `json:"kind"`
	Subject    string    `json:"subject"`
	Payload    string    `json:"payload"` // JSON
}

func fmtTime(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// LastWindowEnd returns the end of the newest finished run, or zero.
func (s *Store) LastWindowEnd() (time.Time, error) {
	var v sql.NullString
	err := s.db.QueryRow(`SELECT MAX(window_to) FROM collect_runs WHERE finished_at IS NOT NULL`).Scan(&v)
	if err != nil {
		return time.Time{}, fmt.Errorf("last window: %w", err)
	}
	if !v.Valid {
		return time.Time{}, nil
	}
	return parseTimeStr(v.String), nil
}

// InsertRun records the start of a collection window.
func (s *Store) InsertRun(from, to time.Time) (int64, error) {
	res, err := s.db.Exec(`INSERT INTO collect_runs (window_from, window_to, started_at) VALUES (?,?,?)`,
		fmtTime(from), fmtTime(to), fmtTime(time.Now()))
	if err != nil {
		return 0, fmt.Errorf("insert run: %w", err)
	}
	return res.LastInsertId()
}

// InsertSnapshot stores one payload for a run.
func (s *Store) InsertSnapshot(runID int64, kind, subject, payload string) error {
	_, err := s.db.Exec(`INSERT INTO snapshots (run_id, kind, subject, payload) VALUES (?,?,?,?)`,
		runID, kind, subject, payload)
	if err != nil {
		return fmt.Errorf("insert snapshot: %w", err)
	}
	return nil
}

// FinishRun marks a run finished with the problems it hit, and returns it.
func (s *Store) FinishRun(runID int64, problems []string) (CollectRun, error) {
	_, err := s.db.Exec(`UPDATE collect_runs SET finished_at = ?, problems = ? WHERE id = ?`,
		fmtTime(time.Now()), strings.Join(problems, "\n"), runID)
	if err != nil {
		return CollectRun{}, fmt.Errorf("finish run: %w", err)
	}
	runs, err := s.listRuns(`WHERE id = ?`, runID)
	if err != nil || len(runs) == 0 {
		return CollectRun{}, fmt.Errorf("read run %d: %v", runID, err)
	}
	return runs[0], nil
}

// ListRuns returns runs whose window ends after since, oldest first.
func (s *Store) ListRuns(since time.Time) ([]CollectRun, error) {
	return s.listRuns(`WHERE window_to > ? ORDER BY window_to`, fmtTime(since))
}

func (s *Store) listRuns(where string, args ...any) ([]CollectRun, error) {
	rows, err := s.db.Query(`SELECT id, window_from, window_to, started_at, finished_at, problems FROM collect_runs `+where, args...)
	if err != nil {
		return nil, fmt.Errorf("list runs: %w", err)
	}
	defer rows.Close()
	out := []CollectRun{}
	for rows.Next() {
		var r CollectRun
		var from, to, started, problems string
		var finished sql.NullString
		if err := rows.Scan(&r.ID, &from, &to, &started, &finished, &problems); err != nil {
			return nil, fmt.Errorf("scan run: %w", err)
		}
		r.WindowFrom, r.WindowTo, r.StartedAt = parseTimeStr(from), parseTimeStr(to), parseTimeStr(started)
		if finished.Valid {
			t := parseTimeStr(finished.String)
			r.FinishedAt = &t
		}
		if problems != "" {
			r.Problems = strings.Split(problems, "\n")
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// SnapshotFilter selects snapshots of finished runs by window and kind.
type SnapshotFilter struct {
	Since   time.Time // window_to > Since
	Until   time.Time // window_to <= Until; zero means no bound
	Kind    string
	Subject string
}

// ListSnapshots returns matching snapshots, oldest window first.
func (s *Store) ListSnapshots(f SnapshotFilter) ([]Snapshot, error) {
	where := []string{"r.finished_at IS NOT NULL", "r.window_to > ?"}
	args := []any{fmtTime(f.Since)}
	if !f.Until.IsZero() {
		where = append(where, "r.window_to <= ?")
		args = append(args, fmtTime(f.Until))
	}
	if f.Kind != "" {
		where = append(where, "s.kind = ?")
		args = append(args, f.Kind)
	}
	if f.Subject != "" {
		where = append(where, "s.subject = ?")
		args = append(args, f.Subject)
	}
	rows, err := s.db.Query(`SELECT s.run_id, r.window_from, r.window_to, s.kind, s.subject, s.payload
		FROM snapshots s JOIN collect_runs r ON r.id = s.run_id
		WHERE `+strings.Join(where, " AND ")+` ORDER BY r.window_to, s.kind, s.subject`, args...)
	if err != nil {
		return nil, fmt.Errorf("list snapshots: %w", err)
	}
	defer rows.Close()
	out := []Snapshot{}
	for rows.Next() {
		var sn Snapshot
		var from, to string
		if err := rows.Scan(&sn.RunID, &from, &to, &sn.Kind, &sn.Subject, &sn.Payload); err != nil {
			return nil, fmt.Errorf("scan snapshot: %w", err)
		}
		sn.WindowFrom, sn.WindowTo = parseTimeStr(from), parseTimeStr(to)
		out = append(out, sn)
	}
	return out, rows.Err()
}

// PruneRuns deletes runs (and their snapshots) whose window ended before t.
func (s *Store) PruneRuns(before time.Time) error {
	_, err := s.db.Exec(`DELETE FROM snapshots WHERE run_id IN (SELECT id FROM collect_runs WHERE window_to < ?)`, fmtTime(before))
	if err == nil {
		_, err = s.db.Exec(`DELETE FROM collect_runs WHERE window_to < ?`, fmtTime(before))
	}
	if err != nil {
		return fmt.Errorf("prune runs: %w", err)
	}
	return nil
}

// EventGroup counts opsbot events of one kind in a window.
type EventGroup struct {
	Source      string `json:"source"`
	EventID     string `json:"event_id"`
	Severity    string `json:"severity"`
	Firing      int    `json:"firing"`
	Resolved    int    `json:"resolved"`
	LastMessage string `json:"last_message"`
	LastAt      string `json:"last_at"`
}

// EventSummary groups the events received in (from, to].
func (s *Store) EventSummary(from, to time.Time) ([]EventGroup, error) {
	rows, err := s.db.Query(`
		SELECT source, event_id, severity,
		       SUM(status = 'firing'), SUM(status = 'resolved'),
		       (SELECT message FROM events e2 WHERE e2.source = e.source AND e2.event_id = e.event_id
		          AND e2.received_at > ? AND e2.received_at <= ? ORDER BY e2.id DESC LIMIT 1),
		       MAX(received_at)
		FROM events e
		WHERE received_at > ? AND received_at <= ?
		GROUP BY source, event_id, severity
		ORDER BY source, event_id`,
		sqliteTime(from), sqliteTime(to), sqliteTime(from), sqliteTime(to))
	if err != nil {
		return nil, fmt.Errorf("event summary: %w", err)
	}
	defer rows.Close()
	out := []EventGroup{}
	for rows.Next() {
		var g EventGroup
		if err := rows.Scan(&g.Source, &g.EventID, &g.Severity, &g.Firing, &g.Resolved, &g.LastMessage, &g.LastAt); err != nil {
			return nil, fmt.Errorf("scan event group: %w", err)
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// sqliteTime matches the format of received_at, which SQLite's datetime('now') fills.
func sqliteTime(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05") }

// InsertReport stores one built report (JSON payload); the next day's
// report reads it to compare.
func (s *Store) InsertReport(from, to time.Time, sent bool, payload string) error {
	_, err := s.db.Exec(`INSERT INTO reports (created_at, window_from, window_to, sent, payload) VALUES (?,?,?,?,?)`,
		fmtTime(time.Now()), fmtTime(from), fmtTime(to), sent, payload)
	if err != nil {
		return fmt.Errorf("insert report: %w", err)
	}
	return nil
}

// LastSentReport returns the payload and window end of the newest report
// that was sent, or "" if none.
func (s *Store) LastSentReport() (string, time.Time, error) {
	var payload, to string
	err := s.db.QueryRow(`SELECT payload, window_to FROM reports WHERE sent = 1 ORDER BY id DESC LIMIT 1`).Scan(&payload, &to)
	if err == sql.ErrNoRows {
		return "", time.Time{}, nil
	}
	if err != nil {
		return "", time.Time{}, fmt.Errorf("last report: %w", err)
	}
	return payload, parseTimeStr(to), nil
}
