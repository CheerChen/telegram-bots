package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func init() { retryDelay = time.Millisecond }

// fakeServer mimics the whole-object replace semantics of Emby / Jellyfin.
type fakeServer struct {
	mu     sync.Mutex
	system map[string]any
	policy map[string]any
	trig   []any
	writes int
	ignore string          // a system field the server silently refuses to change
	schema map[string]bool // system fields this server version knows
}

func (f *fakeServer) handler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Header.Get("X-Emby-Token") != "tok" && r.URL.Path != "/System/Info/Public" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		write := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		decode := func(v any) {
			if err := json.NewDecoder(r.Body).Decode(v); err != nil {
				t.Errorf("%s: bad body: %v", r.URL.Path, err)
			}
			f.writes++
		}
		switch {
		case r.URL.Path == "/System/Info/Public":
			write(map[string]any{"Version": "test"})
		case r.URL.Path == "/System/Configuration" && r.Method == http.MethodGet:
			write(f.system)
		case r.URL.Path == "/System/Configuration":
			var m map[string]any
			decode(&m)
			if f.ignore != "" {
				m[f.ignore] = f.system[f.ignore]
			}
			for k := range m {
				if !f.schema[k] {
					delete(m, k) // unknown to this version: dropped silently
				}
			}
			f.system = m
		case r.URL.Path == "/Users":
			write([]map[string]any{{"Id": "u1", "Name": "pi", "Policy": f.policy}})
		case r.URL.Path == "/Users/u1/Policy":
			var m map[string]any
			decode(&m)
			f.policy = m
		case r.URL.Path == "/ScheduledTasks":
			write([]map[string]any{{"Id": "t1", "Key": "DownloadSubtitles", "Name": "Download subtitles", "Triggers": f.trig}})
		case r.URL.Path == "/ScheduledTasks/t1/Triggers":
			var a []any
			decode(&a)
			f.trig = a
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

func newFake() *fakeServer {
	return &fakeServer{
		// SetLater is known but null, so the server leaves it out, like Emby's
		// ServerName on a blank instance.
		system: map[string]any{"EnableUPnP": true, "CacheSize": 400, "ServerName": "x", "Untouched": "keep"},
		schema: map[string]bool{"EnableUPnP": true, "CacheSize": true, "ServerName": true, "Untouched": true, "SetLater": true},
		policy: map[string]any{"EnableLiveTvAccess": true, "IsAdministrator": true},
		trig:   []any{map[string]any{"Type": "IntervalTrigger", "IntervalTicks": 864000000000}},
	}
}

func writeLock(t *testing.T, mode string) *Lock {
	t.Helper()
	p := filepath.Join(t.TempDir(), "lock.yaml")
	body := `flavor: emby
mode: ` + mode + `
system:
  EnableUPnP: false
  CacheSize: 200
  SetLater: "set"
  GoneInThisVersion: true
users:
  pi:
    EnableLiveTvAccess: false
  nobody:
    EnableLiveTvAccess: false
tasks:
  DownloadSubtitles: []
  NoSuchTask: []
`
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := loadLock(p)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func run(t *testing.T, f *fakeServer, l *Lock) Result {
	t.Helper()
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()
	res, err := reconcile(context.Background(), newClient(srv.URL, "emby", "tok"), l)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestDryRunReportsWithoutWriting(t *testing.T) {
	f := newFake()
	res := run(t, f, writeLock(t, "dry-run"))
	if f.writes != 0 {
		t.Fatalf("dry-run wrote %d times", f.writes)
	}
	// UPnP, CacheSize, the two absent fields, policy, triggers.
	if len(res.Drift) != 6 {
		t.Fatalf("want 6 drifts, got %v", res.Drift)
	}
	want := []string{"user:nobody", "task:NoSuchTask"}
	if strings.Join(res.Unknown, ",") != strings.Join(want, ",") {
		t.Fatalf("unknown = %v, want %v", res.Unknown, want)
	}
}

func TestEnforceConvergesAndKeepsOtherFields(t *testing.T) {
	f := newFake()
	l := writeLock(t, "enforce")
	res := run(t, f, l)
	if len(res.Failed) != 0 || res.ApplyErr != nil {
		t.Fatalf("failed = %v, err = %v", res.Failed, res.ApplyErr)
	}
	if f.system["EnableUPnP"] != false || f.system["Untouched"] != "keep" || f.system["ServerName"] != "x" {
		t.Fatalf("system after enforce: %v", f.system)
	}
	if f.system["SetLater"] != "set" {
		t.Fatalf("an absent but known field was not set: %v", f.system)
	}
	want := []string{"user:nobody", "task:NoSuchTask", "system.GoneInThisVersion"}
	if strings.Join(res.Unknown, ",") != strings.Join(want, ",") {
		t.Fatalf("unknown = %v, want %v", res.Unknown, want)
	}
	if f.policy["EnableLiveTvAccess"] != false || f.policy["IsAdministrator"] != true {
		t.Fatalf("policy after enforce: %v", f.policy)
	}
	if len(f.trig) != 0 {
		t.Fatalf("triggers after enforce: %v", f.trig)
	}
	// Second pass with the same lock: the unknown field is remembered, so
	// nothing is left to do and nothing is written.
	before := f.writes
	res = run(t, f, l)
	if len(res.Drift) != 0 || f.writes != before {
		t.Fatalf("second pass drift = %v, writes %d -> %d", res.Drift, before, f.writes)
	}
}

func TestEnforceGivesUpOnRefusedField(t *testing.T) {
	f := newFake()
	f.ignore = "EnableUPnP"
	res := run(t, f, writeLock(t, "enforce"))
	if len(res.Failed) != 1 || res.Failed[0].Field != "EnableUPnP" {
		t.Fatalf("failed = %v, want only EnableUPnP", res.Failed)
	}
}

func TestCanonNumbers(t *testing.T) {
	a, _ := canon(200)                // from YAML
	b, _ := canon(json.Number("200")) // from JSON
	if a != b {
		t.Fatalf("%s != %s", a, b)
	}
	x, _ := canon(map[string]any{"b": 1, "a": 2})
	y, _ := canon(map[string]any{"a": 2, "b": 1})
	if x != y {
		t.Fatalf("%s != %s", x, y)
	}
}

func TestLoadLockRejectsTypos(t *testing.T) {
	p := filepath.Join(t.TempDir(), "lock.yaml")
	_ = os.WriteFile(p, []byte("flavor: emby\nsytem:\n  EnableUPnP: false\n"), 0o600)
	if _, err := loadLock(p); err == nil {
		t.Fatal("a misspelled section must be rejected")
	}
}

func TestReporterSendsResolvedOnlyOnChange(t *testing.T) {
	var mu sync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var e map[string]string
		_ = json.NewDecoder(r.Body).Decode(&e)
		mu.Lock()
		got = append(got, e["status"])
		mu.Unlock()
	}))
	defer srv.Close()
	r := &reporter{url: srv.URL, source: "t"}
	for _, firing := range []bool{false, false, true, true, false, false} {
		r.send("drift", "warning", firing, "m")
	}
	want := "resolved,firing,firing,resolved"
	if strings.Join(got, ",") != want {
		t.Fatalf("sent %v, want %s", got, want)
	}
}
