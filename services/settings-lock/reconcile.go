package main

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Change is one locked field whose live value differs from the lock.
type Change struct {
	Section string // "system", "user:<name>" or "task:<key>"
	Field   string // config / policy field; empty for a task's triggers
	From    string // canonical JSON of the live value
	To      string // canonical JSON of the locked value
	Absent  bool   // the live object has no such field
}

func (c Change) String() string {
	name := c.Section
	if c.Field != "" {
		name += "." + c.Field
	}
	return fmt.Sprintf("%s: %s -> %s", name, short(c.From), short(c.To))
}

func short(s string) string {
	if len(s) > 60 {
		return s[:57] + "..."
	}
	return s
}

// Result of one reconcile pass.
type Result struct {
	Checked  int      // locked fields compared
	Drift    []Change // found on the first read (dry-run: would change; enforce: corrected)
	Unknown  []string // locked fields, users or tasks the server does not have
	Failed   []Change // still different after the last enforce attempt
	ApplyErr error    // last write error, if any
}

// snapshot is the live state of the locked objects.
type snapshot struct {
	system map[string]any
	users  map[string]user // by name, only locked users
	tasks  map[string]task // by key, only locked tasks
}

func read(ctx context.Context, c *Client, l *Lock) (*snapshot, error) {
	s := &snapshot{users: map[string]user{}, tasks: map[string]task{}}
	var err error
	if len(l.System) > 0 {
		if s.system, err = c.systemConfig(ctx); err != nil {
			return nil, err
		}
	}
	if len(l.Users) > 0 {
		us, err := c.users(ctx)
		if err != nil {
			return nil, err
		}
		for _, u := range us {
			if _, ok := l.Users[u.Name]; ok {
				s.users[u.Name] = u
			}
		}
	}
	if len(l.Tasks) > 0 {
		ts, err := c.tasks(ctx)
		if err != nil {
			return nil, err
		}
		for _, t := range ts {
			if _, ok := l.Tasks[t.Key]; ok {
				s.tasks[t.Key] = t
			}
		}
	}
	return s, nil
}

// diffFields compares the locked fields of one JSON object. A missing field
// is a change too: Emby leaves null fields out, so a blank server lacks e.g.
// ServerName until it is set. Fields in skip were written once and still did
// not appear, so this server version does not have them.
func diffFields(section string, want, have map[string]any, skip map[string]bool) (ch []Change, unknown []string, err error) {
	for _, f := range sortedKeys(want) {
		hv, ok := have[f]
		if !ok {
			if skip[section+"."+f] {
				unknown = append(unknown, section+"."+f)
				continue
			}
			w, err := canon(want[f])
			if err != nil {
				return nil, nil, fmt.Errorf("%s.%s: %w", section, f, err)
			}
			ch = append(ch, Change{Section: section, Field: f, From: "<absent>", To: w, Absent: true})
			continue
		}
		w, err := canon(want[f])
		if err != nil {
			return nil, nil, fmt.Errorf("%s.%s: %w", section, f, err)
		}
		h, err := canon(hv)
		if err != nil {
			return nil, nil, fmt.Errorf("%s.%s: %w", section, f, err)
		}
		if w != h {
			ch = append(ch, Change{Section: section, Field: f, From: h, To: w})
		}
	}
	return ch, unknown, nil
}

func diff(l *Lock, s *snapshot) (ch []Change, unknown []string, checked int, err error) {
	add := func(c []Change, u []string) { ch = append(ch, c...); unknown = append(unknown, u...) }

	c, u, err := diffFields("system", l.System, s.system, l.skip)
	if err != nil {
		return nil, nil, 0, err
	}
	add(c, u)
	checked += len(l.System)

	for _, name := range sortedKeys(l.Users) {
		sec := "user:" + name
		usr, ok := s.users[name]
		if !ok {
			unknown = append(unknown, sec)
			continue
		}
		c, u, err := diffFields(sec, l.Users[name], usr.Policy, l.skip)
		if err != nil {
			return nil, nil, 0, err
		}
		add(c, u)
		checked += len(l.Users[name])
	}

	for _, key := range sortedKeys(l.Tasks) {
		sec := "task:" + key
		t, ok := s.tasks[key]
		if !ok {
			unknown = append(unknown, sec)
			continue
		}
		w, err := canon(l.Tasks[key])
		if err != nil {
			return nil, nil, 0, fmt.Errorf("%s: %w", sec, err)
		}
		h, err := canon(t.Triggers)
		if err != nil {
			return nil, nil, 0, fmt.Errorf("%s: %w", sec, err)
		}
		if w != h {
			ch = append(ch, Change{Section: sec, From: h, To: w})
		}
		checked++
	}
	return ch, unknown, checked, nil
}

// apply writes every object that has a change. Each write sends the whole
// object as read, with only the locked fields replaced.
func apply(ctx context.Context, c *Client, l *Lock, s *snapshot, ch []Change) error {
	touched := map[string]bool{}
	for _, x := range ch {
		touched[x.Section] = true
	}
	if touched["system"] {
		for f, v := range l.System {
			jv, err := toJSONValue(v)
			if err != nil {
				return err
			}
			s.system[f] = jv
		}
		if err := c.setSystemConfig(ctx, s.system); err != nil {
			return err
		}
	}
	for _, name := range sortedKeys(l.Users) {
		usr, ok := s.users[name]
		if !ok || !touched["user:"+name] {
			continue
		}
		for f, v := range l.Users[name] {
			jv, err := toJSONValue(v)
			if err != nil {
				return err
			}
			usr.Policy[f] = jv
		}
		if err := c.setPolicy(ctx, usr.ID, usr.Policy); err != nil {
			return fmt.Errorf("user %s: %w", name, err)
		}
	}
	for _, key := range sortedKeys(l.Tasks) {
		t, ok := s.tasks[key]
		if !ok || !touched["task:"+key] {
			continue
		}
		jv, err := toJSONValue(l.Tasks[key])
		if err != nil {
			return err
		}
		if jv == nil {
			jv = []any{}
		}
		if err := c.setTriggers(ctx, t.ID, jv); err != nil {
			return fmt.Errorf("task %s: %w", key, err)
		}
	}
	return nil
}

const attempts = 3

// retryDelay is the base wait before re-reading after a write; tests shorten it.
var retryDelay = 2 * time.Second

// reconcile reads, diffs and, in enforce mode, writes and re-reads until the
// locked fields match or the attempts run out. An error means the server
// could not be read at all.
func reconcile(ctx context.Context, c *Client, l *Lock) (Result, error) {
	s, err := read(ctx, c, l)
	if err != nil {
		return Result{}, err
	}
	ch, unknown, checked, err := diff(l, s)
	if err != nil {
		return Result{}, err
	}
	res := Result{Checked: checked, Drift: ch, Unknown: unknown}
	if l.Mode != "enforce" || len(ch) == 0 {
		return res, nil
	}
	pending := ch
	for i := 1; i <= attempts && len(pending) > 0; i++ {
		if err := apply(ctx, c, l, s, pending); err != nil {
			res.ApplyErr = err
		}
		select {
		case <-ctx.Done():
			return res, ctx.Err()
		case <-time.After(time.Duration(i) * retryDelay):
		}
		if s, err = read(ctx, c, l); err != nil {
			return res, err
		}
		if pending, _, _, err = diff(l, s); err != nil {
			return res, err
		}
	}
	// A field still absent after writing it is unknown to this server
	// version: report it, and stop rewriting the object for it.
	for _, x := range pending {
		if x.Absent {
			if l.skip == nil {
				l.skip = map[string]bool{}
			}
			l.skip[x.Section+"."+x.Field] = true
			res.Unknown = append(res.Unknown, x.Section+"."+x.Field)
			continue
		}
		res.Failed = append(res.Failed, x)
	}
	return res, nil
}

func sortedKeys[V any](m map[string]V) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

func joinChanges(ch []Change) string {
	parts := make([]string, len(ch))
	for i, c := range ch {
		parts[i] = c.String()
	}
	return strings.Join(parts, "; ")
}
