package report

import (
	"context"
	"testing"
	"time"

	"github.com/CheerChen/telegram-bots/services/opsbot/internal/collect"
)

func TestParseVerdict(t *testing.T) {
	cases := []struct{ in, verdict, short, reason string }{
		{`{"verdict":"idle","short":"0 次同步","reason":"没有「recent sync completed」"}`, Idle, "0 次同步", "没有「recent sync completed」"},
		// Unescaped quotes inside reason: strict JSON fails, the fallback reads it.
		{`{"verdict": "working", "short": "同步 4 次", "reason": "出现 "recent sync completed" 4 次"}`, Working, "同步 4 次", `出现 "recent sync completed" 4 次`},
		{stripFence("```json\n{\"verdict\":\"down\",\"reason\":\"exit 2\"}\n```"), Down, "", "exit 2"},
	}
	for _, c := range cases {
		p, err := parseVerdict(c.in)
		if err != nil || p.Verdict != c.verdict || p.Short != c.short || p.Reason != c.reason {
			t.Errorf("parseVerdict(%q) = %+v, %v", c.in, p, err)
		}
	}
	if _, err := parseVerdict(`{"verdict":"fine"}`); err == nil {
		t.Error("unknown verdict accepted")
	}
}

func TestJudgeServiceStoppedErrorsByRule(t *testing.T) {
	to := time.Date(2026, 12, 6, 8, 30, 0, 0, time.UTC)
	s := Service{Name: "zot", Latest: collect.Container{State: "running", RestartPolicy: "unless-stopped"},
		Logs: collect.LogDigest{Errors: 5, Templates: []collect.Template{
			{Level: "error", Count: 5, Last: to.Add(-17 * time.Hour)}}}}
	// No LLM configured: the rule must decide without calling it.
	v := (&LLM{}).JudgeService(context.Background(), s, to)
	if v.Verdict != Working || v.ByLLM || v.Short == "" {
		t.Errorf("stopped errors = %+v", v)
	}
}
