// Package notify sends alert notifications to configured channels.
// Currently supports bark (iOS push) and Slack (incoming webhook).
// If a channel's credentials are empty, it is silently skipped.
package notify

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/CheerChen/telegram-bots/services/opsbot/internal/schema"
)

// Notifier holds channel configuration and sends notifications.
type Notifier struct {
	barkKey       string
	barkURL       string // bark server base, default https://api.day.app
	slackWebhook  string
	client        *http.Client
}

// New creates a Notifier. Empty barkKey or slackWebhook disables that channel.
func New(barkKey, barkURL, slackWebhook string) *Notifier {
	if barkURL == "" {
		barkURL = "https://api.day.app"
	}
	barkURL = strings.TrimRight(barkURL, "/")
	return &Notifier{
		barkKey:      strings.TrimSpace(barkKey),
		barkURL:      barkURL,
		slackWebhook: strings.TrimSpace(slackWebhook),
		client:       &http.Client{Timeout: 10 * time.Second},
	}
}

// Send pushes an event to all enabled channels. Errors from individual
// channels are collected but don't stop the others.
func (n *Notifier) Send(e schema.Event) []error {
	var errs []error
	if n.barkKey != "" {
		if err := n.sendBark(e); err != nil {
			errs = append(errs, fmt.Errorf("bark: %w", err))
		}
	}
	if n.slackWebhook != "" {
		if err := n.sendSlack(e); err != nil {
			errs = append(errs, fmt.Errorf("slack: %w", err))
		}
	}
	return errs
}

func (n *Notifier) sendBark(e schema.Event) error {
	title := fmt.Sprintf("[%s] %s %s", e.Severity, e.Source, e.Status)
	body := cleanMessage(e.Message)
	if e.Status == schema.StatusResolved {
		title = fmt.Sprintf("[RESOLVED] %s", e.Source)
		body = fmt.Sprintf("%s — recovered", cleanMessage(e.Message))
	}
	// Use bark JSON API for richer payload.
	payload := map[string]any{
		"title":     truncate(title, 100),
		"body":      truncate(body, 200),
		"category":  e.Source,
		"sound":     barkSound(e.Severity, e.Status),
		"group":     "opsbot",
		"level":     barkLevel(e.Severity),
		"timestamp": e.Timestamp.Unix(),
	}
	b, _ := json.Marshal(payload)
	url := fmt.Sprintf("%s/%s", n.barkURL, n.barkKey)
	resp, err := n.client.Post(url, "application/json; charset=utf-8", bytes.NewReader(b))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("bark returned %d", resp.StatusCode)
	}
	return nil
}

func (n *Notifier) sendSlack(e schema.Event) error {
	color := slackColor(e.Severity, e.Status)
	emoji := slackEmoji(e.Status)
	title := fmt.Sprintf("%s %s — %s", emoji, e.Source, e.EventID)
	fields := []map[string]any{
		{"title": "Severity", "value": string(e.Severity), "short": true},
		{"title": "Status", "value": string(e.Status), "short": true},
		{"title": "Fingerprint", "value": fmt.Sprintf("`%s`", e.Fingerprint), "short": false},
		{"title": "Time", "value": e.Timestamp.Format(time.RFC3339), "short": true},
	}
	payload := map[string]any{
		"attachments": []map[string]any{
			{
				"color":  color,
				"title":  title,
				"text":   cleanMessage(e.Message),
				"fields": fields,
				"ts":     e.Timestamp.Unix(),
			},
		},
	}
	b, _ := json.Marshal(payload)
	resp, err := n.client.Post(n.slackWebhook, "application/json; charset=utf-8", bytes.NewReader(b))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("slack returned %d", resp.StatusCode)
	}
	return nil
}

func truncate(s string, n int) string {
	if len([]rune(s)) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

// cleanMessage strips embedded HTML (e.g. Cloudflare challenge pages) from
// alert messages so push notifications stay readable. If the message contains
// an HTML tag, everything from the first "<" is discarded.
func cleanMessage(s string) string {
	if i := strings.Index(s, "<"); i >= 0 {
		s = strings.TrimRight(s[:i], " :")
	}
	return s
}

func barkSound(sev schema.Severity, status schema.Status) string {
	if status == schema.StatusResolved {
		return "clear"
	}
	switch sev {
	case schema.SeverityCritical:
		return "alarm"
	case schema.SeverityError:
		return "error"
	case schema.SeverityWarning:
		return "warning"
	default:
		return "bell"
	}
}

// barkLevel maps severity to bark interruption level (active | timeSensitive | critical).
func barkLevel(sev schema.Severity) string {
	switch sev {
	case schema.SeverityCritical:
		return "critical"
	case schema.SeverityError:
		return "timeSensitive"
	default:
		return "active"
	}
}

func slackColor(sev schema.Severity, status schema.Status) string {
	if status == schema.StatusResolved {
		return "good"
	}
	switch sev {
	case schema.SeverityCritical:
		return "danger"
	case schema.SeverityError:
		return "danger"
	case schema.SeverityWarning:
		return "warning"
	default:
		return "#36a64f"
	}
}

func slackEmoji(status schema.Status) string {
	if status == schema.StatusResolved {
		return ":white_check_mark:"
	}
	return ":rotating_light:"
}
