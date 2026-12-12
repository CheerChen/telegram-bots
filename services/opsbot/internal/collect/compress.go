package collect

import (
	"encoding/json"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Template is one deduplicated log shape: how often it appeared in a window,
// when it first and last appeared, and one raw sample line.
type Template struct {
	Key    string    `json:"key"`
	Level  string    `json:"level,omitempty"` // "error" | "warn" | ""
	Count  int       `json:"count"`
	First  time.Time `json:"first"`
	Last   time.Time `json:"last"`
	Sample string    `json:"sample"`
}

// LogDigest is the compressed form of one source's log lines in a window.
type LogDigest struct {
	Lines     int        `json:"lines"`
	Errors    int        `json:"errors"`
	Warnings  int        `json:"warnings"`
	Dropped   int        `json:"dropped_templates,omitempty"` // lines whose template did not fit maxTemplates
	Templates []Template `json:"templates"`
}

const (
	maxTemplates = 300
	maxKeyLen    = 200
	maxSampleLen = 300
)

var (
	maskUUID  = regexp.MustCompile(`\b[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}\b`)
	maskHex   = regexp.MustCompile(`\b(sha256:)?[0-9a-f]{12,}\b|0x[0-9a-fA-F]+`)
	maskTS    = regexp.MustCompile(`\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}[.\dZ+:-]*`)
	maskURL   = regexp.MustCompile(`https?://\S+`)
	maskNum   = regexp.MustCompile(`\d+(\.\d+)?`)
	leadTime  = regexp.MustCompile(`^time=\S+\s+`)
	levelWord = regexp.MustCompile(`(?i)\b(?:level=|"level":")?(error|err|fatal|panic|crit|critical|warn|warning)\b`)
	// An explicit level: a level=/"level": field, or a level token at the
	// start of the line after up to four timestamp-like or separator tokens
	// (syncthing "2026-12-12 09:51:19 WRN ...", "[INFO] ...", "ERROR: ...").
	levelField = regexp.MustCompile(`(?i)(?:\blevel=|"level":\s*")"?([a-z]+)`)
	levelLead  = regexp.MustCompile(`(?i)^\s*(?:(?:\[?[0-9][^\s\]]*\]?|[-|])\s+){0,4}[\[<(]?(trace|trc|debug|dbg|info|inf|notice|warn|wrn|warning|error|err|eror|fatal|ftl|panic|crit|critical)[\]>)]?(?:[\s:|]|$)`)
)

// Compressor folds log lines into templates. The zero value is not usable;
// call NewCompressor.
type Compressor struct {
	byKey map[string]*Template
	d     LogDigest
}

// NewCompressor returns an empty Compressor.
func NewCompressor() *Compressor {
	return &Compressor{byKey: map[string]*Template{}}
}

// Add folds one log line observed at ts. level, when non-empty, overrides
// level detection from the text (journald PRIORITY, for example).
func (c *Compressor) Add(ts time.Time, line, level string) {
	line = strings.TrimRight(line, "\r\n")
	if strings.TrimSpace(line) == "" {
		return
	}
	c.d.Lines++
	if level == "" {
		level = detectLevel(line)
	}
	switch level {
	case "error":
		c.d.Errors++
	case "warn":
		c.d.Warnings++
	}
	key := templateKey(line)
	t := c.byKey[key]
	if t == nil {
		if len(c.byKey) >= maxTemplates {
			c.d.Dropped++
			return
		}
		t = &Template{Key: key, Level: level, First: ts, Sample: truncate(line, maxSampleLen)}
		c.byKey[key] = t
	}
	t.Count++
	if ts.After(t.Last) {
		t.Last = ts
	}
	if !ts.IsZero() && (t.First.IsZero() || ts.Before(t.First)) {
		t.First = ts
	}
}

// Digest returns the templates, errors and warnings first, then by count.
func (c *Compressor) Digest() LogDigest {
	d := c.d
	d.Templates = make([]Template, 0, len(c.byKey))
	for _, t := range c.byKey {
		d.Templates = append(d.Templates, *t)
	}
	rank := map[string]int{"error": 0, "warn": 1, "": 2}
	sort.Slice(d.Templates, func(i, j int) bool {
		a, b := d.Templates[i], d.Templates[j]
		if rank[a.Level] != rank[b.Level] {
			return rank[a.Level] < rank[b.Level]
		}
		if a.Count != b.Count {
			return a.Count > b.Count
		}
		return a.Key < b.Key
	})
	return d
}

// templateKey masks the variable parts of a line so repeats of the same
// message collapse into one key. JSON lines are reduced to their level,
// message and error fields first.
func templateKey(line string) string {
	body := line
	if strings.HasPrefix(body, "{") {
		var m map[string]any
		if json.Unmarshal([]byte(body), &m) == nil {
			var parts []string
			for _, k := range []string{"level", "msg", "message", "error", "event"} {
				if v, ok := m[k]; ok {
					if s, ok := v.(string); ok {
						parts = append(parts, k+"="+s)
					}
				}
			}
			if len(parts) > 0 {
				body = strings.Join(parts, " ")
			}
		}
	}
	body = leadTime.ReplaceAllString(body, "")
	body = maskUUID.ReplaceAllString(body, "<uuid>")
	body = maskHex.ReplaceAllString(body, "<hex>")
	body = maskTS.ReplaceAllString(body, "<ts>")
	body = maskURL.ReplaceAllString(body, "<url>")
	body = maskNum.ReplaceAllString(body, "N")
	return truncate(body, maxKeyLen)
}

// detectLevel trusts a level the line states explicitly, so an info line
// carrying an error="..." field is not an error. Only lines without one fall
// back to the first error/warn keyword anywhere in the line.
func detectLevel(line string) string {
	head := truncate(line, 200)
	if m := levelLead.FindStringSubmatch(head); m != nil {
		return levelName(m[1])
	}
	if m := levelField.FindStringSubmatch(head); m != nil {
		return levelName(m[1])
	}
	if m := levelWord.FindStringSubmatch(head); m != nil {
		return levelName(m[1])
	}
	return ""
}

func levelName(s string) string {
	switch strings.ToLower(s) {
	case "warn", "wrn", "warning":
		return "warn"
	case "error", "err", "eror", "fatal", "ftl", "panic", "crit", "critical":
		return "error"
	default:
		return ""
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	// Cut on a rune boundary.
	for n > 0 && (s[n]&0xC0) == 0x80 {
		n--
	}
	return s[:n]
}
