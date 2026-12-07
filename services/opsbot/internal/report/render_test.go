package report

import (
	"strings"
	"testing"
	"time"

	"github.com/CheerChen/telegram-bots/services/opsbot/internal/store"
)

func TestRenderAllClear(t *testing.T) {
	res := Result{To: time.Date(2026, 12, 6, 23, 0, 0, 0, time.UTC),
		Verdicts: []Verdict{{Service: "a", Verdict: Working}, {Service: "b", Verdict: Stopped}}}
	text, clear := render(Input{Runs: 24}, res, 24*time.Hour)
	if !clear || strings.Contains(text, "\n") || !strings.Contains(text, "全部正常 2") {
		t.Errorf("all-clear render = %v %q", clear, text)
	}
	if !strings.Contains(text, "12-07 08:00") {
		t.Errorf("fallback time should be JST: %q", text)
	}
}

func TestRenderSectionsAndEscaping(t *testing.T) {
	res := Result{
		Verdicts: []Verdict{
			{Service: "x-sync", Verdict: Idle, Short: "0 页", Reason: "a<b & c"},
			{Service: "zot", Verdict: Erroring, Short: "bad message ×9", Reason: "r"},
			{Service: "ok", Verdict: Working},
		},
		HostItems: []HostItem{{Subject: "WDC (sda)", Short: "待处理扇区 1", Detail: "d"}},
	}
	text, clear := render(Input{Runs: 24}, res, 24*time.Hour)
	if clear {
		t.Fatal("not all clear")
	}
	for _, want := range []string{"📦 服务", "🟠 1  🟡 1  ✅ 1", "🖥 主机", "a&lt;b &amp; c", "<blockquote expandable>"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in\n%s", want, text)
		}
	}
	if strings.Contains(text, "事件与采集") {
		t.Error("events section should be absent with no events, problems or missing runs")
	}
	if strings.Index(text, "zot") > strings.Index(text, "x-sync") {
		t.Error("erroring should come before idle")
	}
}

func TestRenderShrinksToFit(t *testing.T) {
	var vs []Verdict
	for i := 0; i < 60; i++ {
		vs = append(vs, Verdict{Service: "svc", Verdict: Erroring, Short: "x", Reason: strings.Repeat("长", 400)})
	}
	in := Input{Runs: 3, Host: Host{Events: []store.EventGroup{{Source: "s", EventID: "e", Severity: "error", Firing: 1}}}}
	text, _ := render(in, Result{Verdicts: vs}, 24*time.Hour)
	if n := len([]rune(text)); n > maxMessage && strings.Contains(text, "blockquote") {
		t.Errorf("len %d over limit with details still present", n)
	}
	if !strings.Contains(text, "采集 3/24 轮") {
		t.Error("short collection should be flagged")
	}
}
