package report

import (
	"errors"
	"fmt"
	"os"
	"time"

	"gopkg.in/yaml.v3"
)

// maxKnownFor caps how long an acknowledged problem may stay hidden, so an
// entry cannot be forgotten forever.
const maxKnownFor = 90 * 24 * time.Hour

// Known is one acknowledged problem from known.yaml. While the problem's
// value stays at or below Max and Until has not passed, the report leaves
// it out entirely; when it gets worse or the entry expires, it is reported
// again with a note saying so.
type Known struct {
	Key   string  `yaml:"key"`   // e.g. smart:<serial>:Current_Pending_Sector, service:<name>:<verdict>
	Max   float64 `yaml:"max"`   // highest value still considered "known"; ignored for service keys
	Note  string  `yaml:"note"`  // why it is acknowledged
	Until string  `yaml:"until"` // YYYY-MM-DD, required, at most 90 days ahead
}

// KnownList is the parsed file plus entry problems worth surfacing.
type KnownList struct {
	ByKey    map[string]Known
	Problems []string
}

// LoadKnown reads path; a missing file is an empty list. It is re-read on
// every report, so edits apply without a restart.
func LoadKnown(path string, now time.Time) KnownList {
	kl := KnownList{ByKey: map[string]Known{}}
	if path == "" {
		return kl
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return kl
	}
	if err != nil {
		kl.Problems = append(kl.Problems, "known.yaml 读取失败："+err.Error())
		return kl
	}
	var entries []Known
	if err := yaml.Unmarshal(b, &entries); err != nil {
		kl.Problems = append(kl.Problems, "known.yaml 解析失败："+err.Error())
		return kl
	}
	for _, e := range entries {
		if e.Key == "" {
			kl.Problems = append(kl.Problems, "known.yaml 有一条缺 key")
			continue
		}
		until, err := time.ParseInLocation("2006-01-02", e.Until, now.Location())
		if err != nil {
			kl.Problems = append(kl.Problems, fmt.Sprintf("known.yaml %s：until 必须是 YYYY-MM-DD", e.Key))
			continue
		}
		if until.Sub(now) > maxKnownFor {
			kl.Problems = append(kl.Problems, fmt.Sprintf("known.yaml %s：until 超过 90 天，未生效", e.Key))
			continue
		}
		kl.ByKey[e.Key] = e
	}
	return kl
}

// match says what to do with a problem that has key and value: hide it,
// or show it with a note (empty note: not a known problem).
func (kl KnownList) match(key string, value float64, hasValue bool, now time.Time) (hide bool, note string) {
	k, ok := kl.ByKey[key]
	if !ok || key == "" {
		return false, ""
	}
	until, _ := time.ParseInLocation("2006-01-02", k.Until, now.Location())
	if !now.Before(until.AddDate(0, 0, 1)) {
		return false, "已知问题已到期（" + k.Until + "）"
	}
	if hasValue && value > k.Max {
		return false, fmt.Sprintf("已知问题恶化：%g → %g", k.Max, value)
	}
	return true, ""
}
