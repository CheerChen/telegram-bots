package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"gopkg.in/yaml.v3"
)

// Lock is the desired state of one media server: only the fields that differ
// from the server's defaults. Fields not listed are never touched.
type Lock struct {
	Flavor   string        `yaml:"flavor"` // emby | jellyfin
	URL      string        `yaml:"url"`
	Mode     string        `yaml:"mode"` // enforce | dry-run
	Interval time.Duration `yaml:"interval"`
	Report   struct {
		URL    string `yaml:"url"`
		Source string `yaml:"source"`
	} `yaml:"report"`

	System map[string]any            `yaml:"system"` // /System/Configuration
	Users  map[string]map[string]any `yaml:"users"`  // user name -> Policy fields
	Tasks  map[string]any            `yaml:"tasks"`  // task Key -> Triggers

	skip map[string]bool // fields found unknown at runtime; see diffFields
}

func loadLock(path string) (*Lock, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	l := &Lock{URL: "http://localhost:8096", Mode: "dry-run", Interval: time.Hour}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(l); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	switch l.Flavor {
	case "emby", "jellyfin":
	default:
		return nil, fmt.Errorf("%s: flavor must be emby or jellyfin, got %q", path, l.Flavor)
	}
	switch l.Mode {
	case "enforce", "dry-run":
	default:
		return nil, fmt.Errorf("%s: mode must be enforce or dry-run, got %q", path, l.Mode)
	}
	if l.Interval < time.Minute {
		return nil, fmt.Errorf("%s: interval %s is below 1m", path, l.Interval)
	}
	return l, nil
}

// canon turns any YAML- or JSON-decoded value into canonical JSON, so a YAML
// int and a JSON number compare equal and map key order does not matter.
func canon(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	var n any
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if err := d.Decode(&n); err != nil {
		return "", err
	}
	b, err = json.Marshal(n)
	return string(b), err
}

// toJSONValue converts a YAML value into the form json.Unmarshal would give,
// so it can be written back into a JSON document.
func toJSONValue(v any) (any, error) {
	s, err := canon(v)
	if err != nil {
		return nil, err
	}
	var out any
	d := json.NewDecoder(bytes.NewReader([]byte(s)))
	d.UseNumber()
	err = d.Decode(&out)
	return out, err
}
