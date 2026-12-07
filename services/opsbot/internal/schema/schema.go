// Package schema defines the unified event schema that all alert sources
// (services reporting over HTTP) must produce.
package schema

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Severity levels ordered from least to most urgent.
type Severity string

const (
	SeverityInfo     Severity = "info"
	SeverityWarning  Severity = "warning"
	SeverityError    Severity = "error"
	SeverityCritical Severity = "critical"
)

// Status of an alert event.
type Status string

const (
	StatusFiring   Status = "firing"
	StatusResolved Status = "resolved"
)

// Event is the unified alert event schema. Every source must produce this.
// The center never interprets service semantics — it relies on Source and
// Fingerprint provided by the origin for aggregation.
type Event struct {
	Source      string            `json:"source"`                // service identifier, e.g. "konakore-worker"
	EventID     string            `json:"event_id"`              // event type, e.g. "cf_clearance_expired"
	Severity    Severity         `json:"severity"`              // info | warning | error | critical
	Fingerprint string            `json:"fingerprint"`           // aggregation key, computed by source
	Status      Status           `json:"status"`                // firing | resolved
	Message     string            `json:"message"`               // human-readable summary
	Context     map[string]any    `json:"context,omitempty"`     // optional free-form metadata
	Timestamp   time.Time         `json:"timestamp"`             // event time (RFC3339)
}

// Validate returns an error if required fields are missing or invalid.
func (e *Event) Validate() error {
	if strings.TrimSpace(e.Source) == "" {
		return fmt.Errorf("source is required")
	}
	if strings.TrimSpace(e.EventID) == "" {
		return fmt.Errorf("event_id is required")
	}
	if strings.TrimSpace(e.Fingerprint) == "" {
		return fmt.Errorf("fingerprint is required")
	}
	switch e.Severity {
	case SeverityInfo, SeverityWarning, SeverityError, SeverityCritical:
	default:
		return fmt.Errorf("invalid severity %q", e.Severity)
	}
	switch e.Status {
	case StatusFiring, StatusResolved:
	default:
		return fmt.Errorf("invalid status %q", e.Status)
	}
	if strings.TrimSpace(e.Message) == "" {
		return fmt.Errorf("message is required")
	}
	if e.Timestamp.IsZero() {
		return fmt.Errorf("timestamp is required")
	}
	return nil
}

// ContextJSON returns the context as a JSON string, or empty if nil.
func (e *Event) ContextJSON() string {
	if e.Context == nil {
		return ""
	}
	b, err := json.Marshal(e.Context)
	if err != nil {
		return ""
	}
	return string(b)
}
