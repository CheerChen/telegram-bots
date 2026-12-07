package report

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/CheerChen/telegram-bots/services/opsbot/internal/collect"
)

func TestKnownHidesUntilWorseOrExpired(t *testing.T) {
	now := time.Date(2026, 12, 6, 17, 30, 0, 0, time.UTC)
	f := filepath.Join(t.TempDir(), "known.yaml")
	os.WriteFile(f, []byte(`
- key: smart:WD1:Current_Pending_Sector
  max: 1
  note: sample
  until: 2027-01-31
- key: service:x-sync:idle
  until: 2026-12-05
- key: smart:WD1:temp
  until: 2027-12-31
- key: nodate
`), 0o644)
	kl := LoadKnown(f, now)
	if len(kl.Problems) != 2 { // over 90 days; missing until
		t.Fatalf("problems = %q", kl.Problems)
	}
	if hide, _ := kl.match("smart:WD1:Current_Pending_Sector", 1, true, now); !hide {
		t.Error("same value should be hidden")
	}
	if hide, note := kl.match("smart:WD1:Current_Pending_Sector", 2, true, now); hide || !strings.Contains(note, "1 → 2") {
		t.Errorf("worse value: hide=%v note=%q", hide, note)
	}
	if hide, note := kl.match("service:x-sync:idle", 0, false, now); hide || !strings.Contains(note, "到期") {
		t.Errorf("expired: hide=%v note=%q", hide, note)
	}
	if hide, note := kl.match("smart:WD1:temp", 60, true, now); hide || note != "" {
		t.Error("invalid entry must not apply")
	}
	if kl2 := LoadKnown(filepath.Join(t.TempDir(), "none.yaml"), now); len(kl2.ByKey) != 0 || len(kl2.Problems) != 0 {
		t.Error("missing file should be an empty list")
	}
}

func TestDiskProblemsByRule(t *testing.T) {
	ok := true
	items := diskProblems([]collect.Disk{
		{Model: "WDC WD40EFRX-68WT0N0", Serial: "WD1", KernelName: "sda", Passed: &ok, TempC: 31,
			Attributes: map[string]int64{"Current_Pending_Sector": 1, "Reallocated_Sector_Ct": 0}},
		{Model: "KINGBANK KP320", Serial: "KB1", KernelName: "sdb", Passed: &ok, TempC: 39,
			Attributes: map[string]int64{"Current_Pending_Sector": 0}},
	})
	if len(items) != 1 || items[0].Key != "smart:WD1:Current_Pending_Sector" || items[0].Value != 1 ||
		items[0].Subject != "WDC WD40EFRX-68WT0N0 (sda)" {
		t.Errorf("items = %+v", items)
	}
}

func TestSuppressedIsNotRecovered(t *testing.T) {
	prev := Result{HostItems: []HostItem{{Subject: "WD (sda)"}}, Verdicts: []Verdict{{Service: "zot", Verdict: Erroring}}}
	res := Result{SuppressedSubjects: []string{"WD (sda)"}, Verdicts: []Verdict{{Service: "zot", Verdict: Working}}}
	compareResults(&res, prev)
	if len(res.Recovered) != 1 || res.Recovered[0] != "zot" {
		t.Errorf("recovered = %q, want only zot", res.Recovered)
	}
}
