package report

import (
	"testing"
	"time"
)

func TestScheduleNext(t *testing.T) {
	jst := time.FixedZone("JST", 9*3600)
	s := &Schedule{At: "17:30", Loc: jst}
	cases := map[string]string{
		"2026-12-06T10:00:00+09:00": "2026-12-06T17:30:00+09:00",
		"2026-12-06T17:30:00+09:00": "2026-12-07T17:30:00+09:00", // exactly at the slot: next day
		"2026-12-06T23:59:00+09:00": "2026-12-07T17:30:00+09:00",
		"2026-12-06T00:10:00Z":      "2026-12-06T17:30:00+09:00", // UTC input, JST slot
	}
	for in, want := range cases {
		tm, _ := time.Parse(time.RFC3339, in)
		got, err := s.next(tm)
		w, _ := time.Parse(time.RFC3339, want)
		if err != nil || !got.Equal(w) {
			t.Errorf("next(%s) = %s, %v; want %s", in, got, err, want)
		}
	}
	if _, err := (&Schedule{At: "5pm", Loc: jst}).next(time.Now()); err == nil {
		t.Error("bad REPORT_AT accepted")
	}
}
