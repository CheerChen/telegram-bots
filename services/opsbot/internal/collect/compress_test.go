package collect

import (
	"bytes"
	"encoding/binary"
	"strings"
	"testing"
	"time"
)

func TestCompressorFoldsRepeats(t *testing.T) {
	c := NewCompressor()
	t0 := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	// zot-style JSON: same message, different timestamps and callers.
	for i := 0; i < 1000; i++ {
		c.Add(t0.Add(time.Duration(i)*time.Second),
			`{"time":"2026-12-05T12:04:32.87Z","level":"error","message":"failed to get next digest","error":"local: readdirent /var/lib/zot/x-media-sync/blobs/sha256: bad message","caller":"common.go:1023"}`, "")
	}
	// logfmt-style: numbers vary.
	c.Add(t0, `time=2026-12-05T10:21:17.422Z level=INFO msg="[INCR ] item new ok" gid=3712345 latency=1.23s`, "")
	c.Add(t0.Add(time.Minute), `time=2026-12-05T10:22:17.422Z level=INFO msg="[INCR ] item new ok" gid=3712399 latency=0.81s`, "")
	c.Add(t0, "", "")

	d := c.Digest()
	if d.Lines != 1002 {
		t.Fatalf("lines = %d, want 1002", d.Lines)
	}
	if len(d.Templates) != 2 {
		t.Fatalf("templates = %d, want 2: %+v", len(d.Templates), d.Templates)
	}
	if d.Errors != 1000 {
		t.Errorf("errors = %d, want 1000", d.Errors)
	}
	top := d.Templates[0]
	if top.Level != "error" || top.Count != 1000 {
		t.Errorf("first template = %+v, want the error one with 1000", top)
	}
	if !top.Last.Equal(t0.Add(999 * time.Second)) {
		t.Errorf("last = %v", top.Last)
	}
	if d.Templates[1].Count != 2 {
		t.Errorf("logfmt template count = %d, want 2", d.Templates[1].Count)
	}
}

func TestCompressorCapsTemplates(t *testing.T) {
	c := NewCompressor()
	for i := 0; i < maxTemplates+5; i++ {
		// Letters, not digits, so each line is its own template.
		c.Add(time.Time{}, "line "+string(rune('a'+i%26))+string(rune('a'+i/26)), "")
	}
	d := c.Digest()
	if len(d.Templates) != maxTemplates || d.Dropped != 5 || d.Lines != maxTemplates+5 {
		t.Errorf("templates=%d dropped=%d lines=%d", len(d.Templates), d.Dropped, d.Lines)
	}
}

func TestDetectLevel(t *testing.T) {
	cases := map[string]string{
		`level=ERROR msg="x"`:                              "error",
		`{"level":"warn","msg":"x"}`:                       "warn",
		`[pipeline] fetch: {'downloaded': 0, 'errors': 0}`: "",
		`EXT4-fs error (device sdb1): htree_dirblock`:      "error",
		`all good`: "",
		// An explicit level wins over an error= field later in the line.
		`2026-12-12 09:51:19 WRN Failed to exchange Hello messages (device=X error="connection reset by peer")`: "warn",
		`2026-12-12 09:42:33 INF Connection closed (device=X error="read timeout")`:                             "",
		`2026-12-12 09:42:33 ERR Folder "x" isn't making sync progress`:                                         "error",
		`time=2026-12-12T09:50:38Z level=INFO msg="retry" error="timeout"`:                                      "",
		`{"level":"info","msg":"x","error":"boom"}`:                                                             "",
		`[12:00:01] [WRN] [12] Rating not found`:                                                                "warn",
		`ERROR: relation "x" does not exist`:                                                                    "error",
	}
	for in, want := range cases {
		if got := detectLevel(in); got != want {
			t.Errorf("detectLevel(%q) = %q, want %q", in, got, want)
		}
	}
}

func frame(stream byte, s string) []byte {
	h := make([]byte, 8)
	h[0] = stream
	binary.BigEndian.PutUint32(h[4:], uint32(len(s)))
	return append(h, s...)
}

func TestDemuxJoinsSplitLines(t *testing.T) {
	var buf bytes.Buffer
	buf.Write(frame(1, "2026-12-05T12:00:00.5Z one\n2026-12-05T12:00:01Z tw"))
	buf.Write(frame(2, "o\n"))
	buf.Write(frame(1, "2026-12-05T12:00:02Z three"))
	var got []string
	if err := demux(&buf, func(l string) { got = append(got, l) }); err != nil {
		t.Fatal(err)
	}
	want := []string{"2026-12-05T12:00:00.5Z one", "2026-12-05T12:00:01Z two", "2026-12-05T12:00:02Z three"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("got %q", got)
	}
	ts, rest := splitTimestamp(got[0])
	if rest != "one" || ts.Nanosecond() != 500000000 {
		t.Errorf("split = %v %q", ts, rest)
	}
}
