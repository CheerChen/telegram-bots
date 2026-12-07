package report

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/CheerChen/telegram-bots/services/opsbot/internal/collect"
	"github.com/CheerChen/telegram-bots/services/opsbot/internal/store"
)

// Service is one container's merged view over the report window.
type Service struct {
	Name          string
	Latest        collect.Container
	RestartsInWin int // restart count growth within the window (same container id)
	Recreated     bool
	Logs          collect.LogDigest
	Windows       int
}

// Host is the merged host view over the report window.
type Host struct {
	Kernel      collect.LogDigest
	System      collect.LogDigest
	Boots       []collect.Boot
	Disks       []collect.Disk // latest
	Filesystems []collect.FS   // latest
	MaxSoCC     float64
	Events      []store.EventGroup
}

// Input is everything one report is built from.
type Input struct {
	From, To time.Time
	Runs     int
	Problems []string // collection problems in the window
	Services []Service
	Host     Host
}

// Build merges the snapshots of finished runs in (from, to].
func Build(st *store.Store, from, to time.Time) (Input, error) {
	in := Input{From: from, To: to}
	runs, err := st.ListRuns(from)
	if err != nil {
		return in, err
	}
	lastRun := int64(0)
	for _, r := range runs {
		if r.FinishedAt == nil || r.WindowTo.After(to) {
			continue
		}
		in.Runs++
		in.Problems = append(in.Problems, r.Problems...)
		if r.ID > lastRun {
			lastRun = r.ID
		}
	}
	snaps, err := st.ListSnapshots(store.SnapshotFilter{Since: from, Until: to})
	if err != nil {
		return in, err
	}

	type acc struct {
		svc       Service
		comp      map[string]*collect.Template
		firstID   string
		firstRC   int
		inLastRun bool
	}
	byName := map[string]*acc{}
	var kernel, system []collect.LogDigest
	events := map[string]*store.EventGroup{}
	for _, sn := range snaps {
		switch sn.Kind {
		case collect.KindContainer:
			var p collect.ContainerSnapshot
			if err := json.Unmarshal([]byte(sn.Payload), &p); err != nil {
				return in, fmt.Errorf("decode %s: %w", sn.Subject, err)
			}
			a := byName[sn.Subject]
			if a == nil {
				a = &acc{svc: Service{Name: sn.Subject}, comp: map[string]*collect.Template{},
					firstID: p.Container.ID, firstRC: p.Container.RestartCount}
				byName[sn.Subject] = a
			}
			a.svc.Windows++
			a.svc.Latest = p.Container
			if sn.RunID == lastRun {
				a.inLastRun = true
			}
			if p.Container.ID != a.firstID {
				a.svc.Recreated = true
				a.firstID, a.firstRC = p.Container.ID, p.Container.RestartCount
			}
			a.svc.RestartsInWin = p.Container.RestartCount - a.firstRC
			mergeDigest(&a.svc.Logs, a.comp, p.Logs)
		case collect.KindJournal:
			var d collect.LogDigest
			if json.Unmarshal([]byte(sn.Payload), &d) == nil {
				if sn.Subject == "kernel" {
					kernel = append(kernel, d)
				} else {
					system = append(system, d)
				}
			}
		case collect.KindBoots:
			var b []collect.Boot
			if json.Unmarshal([]byte(sn.Payload), &b) == nil {
				in.Host.Boots = append(in.Host.Boots, b...)
			}
		case collect.KindDisks:
			_ = json.Unmarshal([]byte(sn.Payload), &in.Host.Disks) // latest wins
		case collect.KindFilesystems:
			_ = json.Unmarshal([]byte(sn.Payload), &in.Host.Filesystems)
		case collect.KindThermal:
			var t map[string]float64
			if json.Unmarshal([]byte(sn.Payload), &t) == nil && t["soc_c"] > in.Host.MaxSoCC {
				in.Host.MaxSoCC = t["soc_c"]
			}
		case collect.KindEvents:
			var gs []store.EventGroup
			if json.Unmarshal([]byte(sn.Payload), &gs) == nil {
				for _, g := range gs {
					k := g.Source + "\x00" + g.EventID + "\x00" + g.Severity
					if e := events[k]; e != nil {
						e.Firing += g.Firing
						e.Resolved += g.Resolved
						e.LastMessage, e.LastAt = g.LastMessage, g.LastAt
					} else {
						g := g
						events[k] = &g
					}
				}
			}
		}
	}
	in.Host.Kernel = mergeAll(kernel)
	in.Host.System = mergeAll(system)
	for _, e := range events {
		// Resolved-only groups are a source saying "still fine" (konakore
		// sends one per successful fetch); only groups that fired matter.
		if e.Firing > 0 {
			in.Host.Events = append(in.Host.Events, *e)
		}
	}
	sort.Slice(in.Host.Events, func(i, j int) bool { return in.Host.Events[i].Source < in.Host.Events[j].Source })
	for _, a := range byName {
		// Containers removed before the last run are gone on purpose
		// (compose down, one-shot runs); the report covers current ones.
		if a.inLastRun {
			a.svc.Logs.Templates = sortedTemplates(a.comp)
			in.Services = append(in.Services, a.svc)
		}
	}
	sort.Slice(in.Services, func(i, j int) bool { return in.Services[i].Name < in.Services[j].Name })
	return in, nil
}

func mergeDigest(dst *collect.LogDigest, idx map[string]*collect.Template, src collect.LogDigest) {
	dst.Lines += src.Lines
	dst.Errors += src.Errors
	dst.Warnings += src.Warnings
	dst.Dropped += src.Dropped
	for _, t := range src.Templates {
		if e := idx[t.Key]; e != nil {
			e.Count += t.Count
			if t.First.Before(e.First) {
				e.First = t.First
			}
			if t.Last.After(e.Last) {
				e.Last = t.Last
			}
		} else {
			t := t
			idx[t.Key] = &t
		}
	}
}

func mergeAll(ds []collect.LogDigest) collect.LogDigest {
	var out collect.LogDigest
	idx := map[string]*collect.Template{}
	for _, d := range ds {
		mergeDigest(&out, idx, d)
	}
	out.Templates = sortedTemplates(idx)
	return out
}

func sortedTemplates(idx map[string]*collect.Template) []collect.Template {
	out := make([]collect.Template, 0, len(idx))
	for _, t := range idx {
		out = append(out, *t)
	}
	rank := map[string]int{"error": 0, "warn": 1, "": 2}
	sort.Slice(out, func(i, j int) bool {
		if rank[out[i].Level] != rank[out[j].Level] {
			return rank[out[i].Level] < rank[out[j].Level]
		}
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Key < out[j].Key
	})
	return out
}

// quietFor is how long errors must have stopped before the report treats
// them as over (fixed or transient) instead of a current problem.
const quietFor = 6 * time.Hour

// lastError returns when an error-level template last appeared, or zero.
func lastError(d collect.LogDigest) time.Time {
	var last time.Time
	for _, t := range d.Templates {
		if t.Level == "error" && t.Last.After(last) {
			last = t.Last
		}
	}
	return last
}

// renderDigest formats a digest as the compact text the LLM reads, capped
// at maxBytes (templates are already sorted errors-first). to is the
// window end, used to say whether errors are still happening.
func renderDigest(d collect.LogDigest, to time.Time, maxBytes int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "共 %d 行，%d 个模板，error %d，warn %d\n", d.Lines, len(d.Templates), d.Errors, d.Warnings)
	if le := lastError(d); !le.IsZero() {
		if to.Sub(le) >= quietFor {
			fmt.Fprintf(&b, "最后一次 error 在 %s UTC，之后 %.0f 小时没有再出现\n", hm(le), to.Sub(le).Hours())
		} else {
			fmt.Fprintf(&b, "最后一次 error 在 %s UTC，仍在出现\n", hm(le))
		}
	}
	for i, t := range d.Templates {
		line := fmt.Sprintf("%d× [%s..%s] %s\n", t.Count, hm(t.First), hm(t.Last), t.Sample)
		if b.Len()+len(line) > maxBytes {
			fmt.Fprintf(&b, "（其余 %d 个模板省略）\n", len(d.Templates)-i)
			break
		}
		b.WriteString(line)
	}
	return b.String()
}

func hm(t time.Time) string {
	if t.IsZero() {
		return "?"
	}
	return t.UTC().Format("01-02 15:04")
}
