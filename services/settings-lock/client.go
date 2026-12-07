package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Client talks to the Emby / Jellyfin REST API. Both share the endpoints used
// here; they differ only in the auth header.
type Client struct {
	base   string
	flavor string
	token  string
	http   *http.Client
}

func newClient(base, flavor, token string) *Client {
	return &Client{base: strings.TrimRight(base, "/"), flavor: flavor, token: token,
		http: &http.Client{Timeout: 20 * time.Second}}
}

func (c *Client) do(ctx context.Context, method, path string, body any, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.flavor == "jellyfin" {
		// Jellyfin accepts API keys only in this header (legacy auth is off).
		req.Header.Set("Authorization", fmt.Sprintf(`MediaBrowser Token="%s"`, c.token))
	} else {
		req.Header.Set("X-Emby-Token", c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s %s: HTTP %d: %.200s", method, path, resp.StatusCode, data)
	}
	if out == nil || len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber() // keep tick counts and ids exactly as sent
	return d.Decode(out)
}

// ready reports whether the server answers its public info endpoint. During
// Jellyfin's startup migrations a temporary setup server answers /health and
// then resets connections, so /System/Info/Public is the reliable signal.
func (c *Client) ready(ctx context.Context) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/System/Info/Public", nil)
	if err != nil {
		return false
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

type user struct {
	ID     string         `json:"Id"`
	Name   string         `json:"Name"`
	Policy map[string]any `json:"Policy"`
}

type task struct {
	ID       string `json:"Id"`
	Key      string `json:"Key"`
	Name     string `json:"Name"`
	Triggers any    `json:"Triggers"`
}

func (c *Client) systemConfig(ctx context.Context) (map[string]any, error) {
	var m map[string]any
	return m, c.do(ctx, http.MethodGet, "/System/Configuration", nil, &m)
}

func (c *Client) setSystemConfig(ctx context.Context, m map[string]any) error {
	return c.do(ctx, http.MethodPost, "/System/Configuration", m, nil)
}

func (c *Client) users(ctx context.Context) ([]user, error) {
	var us []user
	return us, c.do(ctx, http.MethodGet, "/Users", nil, &us)
}

func (c *Client) setPolicy(ctx context.Context, id string, p map[string]any) error {
	return c.do(ctx, http.MethodPost, "/Users/"+id+"/Policy", p, nil)
}

func (c *Client) tasks(ctx context.Context) ([]task, error) {
	var ts []task
	return ts, c.do(ctx, http.MethodGet, "/ScheduledTasks", nil, &ts)
}

func (c *Client) setTriggers(ctx context.Context, id string, triggers any) error {
	return c.do(ctx, http.MethodPost, "/ScheduledTasks/"+id+"/Triggers", triggers, nil)
}
