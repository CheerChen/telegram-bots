package collect

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Docker is a minimal read-only client for the Docker Engine API over a
// unix socket. Only the calls the collector needs: list, inspect, logs.
type Docker struct {
	hc *http.Client
}

// NewDocker returns a client for the socket at path.
func NewDocker(path string) *Docker {
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", path)
		},
	}
	return &Docker{hc: &http.Client{Transport: tr}}
}

// Container is the per-container state the report needs.
type Container struct {
	ID            string            `json:"id"`
	Name          string            `json:"name"`
	Image         string            `json:"image"`
	State         string            `json:"state"` // running | exited | restarting | ...
	ExitCode      int               `json:"exit_code"`
	RestartCount  int               `json:"restart_count"`
	RestartPolicy string            `json:"restart_policy,omitempty"` // no | always | unless-stopped | on-failure
	StartedAt     time.Time         `json:"started_at"`
	FinishedAt    time.Time         `json:"finished_at"`
	Health        string            `json:"health,omitempty"`
	Labels        map[string]string `json:"labels,omitempty"` // doctor.* labels only
	Project       string            `json:"project,omitempty"`
}

func (d *Docker) get(ctx context.Context, path string, q url.Values) (*http.Response, error) {
	u := "http://docker" + path
	if q != nil {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := d.hc.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		resp.Body.Close()
		return nil, fmt.Errorf("docker %s: %s: %s", path, resp.Status, strings.TrimSpace(string(b)))
	}
	return resp, nil
}

// Containers lists all containers (running and stopped) with inspect details.
func (d *Docker) Containers(ctx context.Context) ([]Container, error) {
	resp, err := d.get(ctx, "/containers/json", url.Values{"all": {"1"}})
	if err != nil {
		return nil, err
	}
	var list []struct {
		ID string `json:"Id"`
	}
	err = json.NewDecoder(resp.Body).Decode(&list)
	resp.Body.Close()
	if err != nil {
		return nil, fmt.Errorf("decode container list: %w", err)
	}
	out := make([]Container, 0, len(list))
	for _, c := range list {
		ct, err := d.inspect(ctx, c.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, ct)
	}
	return out, nil
}

func (d *Docker) inspect(ctx context.Context, id string) (Container, error) {
	resp, err := d.get(ctx, "/containers/"+id+"/json", nil)
	if err != nil {
		return Container{}, err
	}
	defer resp.Body.Close()
	var v struct {
		ID           string `json:"Id"`
		Name         string
		RestartCount int
		State        struct {
			Status     string
			ExitCode   int
			StartedAt  time.Time
			FinishedAt time.Time
			Health     *struct{ Status string }
		}
		Config struct {
			Image  string
			Labels map[string]string
		}
		HostConfig struct {
			RestartPolicy struct{ Name string }
		}
	}
	if err := json.NewDecoder(resp.Body).Decode(&v); err != nil {
		return Container{}, fmt.Errorf("decode inspect %s: %w", id, err)
	}
	c := Container{
		ID:            v.ID,
		Name:          strings.TrimPrefix(v.Name, "/"),
		Image:         v.Config.Image,
		State:         v.State.Status,
		ExitCode:      v.State.ExitCode,
		RestartCount:  v.RestartCount,
		RestartPolicy: v.HostConfig.RestartPolicy.Name,
		StartedAt:     v.State.StartedAt,
		FinishedAt:    v.State.FinishedAt,
		Project:       v.Config.Labels["com.docker.compose.project"],
	}
	if v.State.Health != nil {
		c.Health = v.State.Health.Status
	}
	for k, val := range v.Config.Labels {
		if strings.HasPrefix(k, "doctor.") {
			if c.Labels == nil {
				c.Labels = map[string]string{}
			}
			c.Labels[k] = val
		}
	}
	return c, nil
}

// Logs streams the container's stdout and stderr lines with timestamps in
// (since, until] to fn. Containers started with a TTY are not supported
// (their stream has no multiplexing header); none on this host use one.
func (d *Docker) Logs(ctx context.Context, id string, since, until time.Time, fn func(ts time.Time, line string)) error {
	q := url.Values{
		"stdout":     {"1"},
		"stderr":     {"1"},
		"timestamps": {"1"},
		"since":      {strconv.FormatInt(since.Unix(), 10)},
		"until":      {strconv.FormatInt(until.Unix(), 10)},
	}
	resp, err := d.get(ctx, "/containers/"+id+"/logs", q)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return demux(resp.Body, func(line string) {
		ts, rest := splitTimestamp(line)
		// since is inclusive at second granularity; drop lines the previous
		// window already counted.
		if !ts.IsZero() && !ts.After(since) {
			return
		}
		fn(ts, rest)
	})
}

// demux reads Docker's multiplexed log stream (8-byte frame headers) and
// calls fn once per line. Lines split across frames are joined.
func demux(r io.Reader, fn func(string)) error {
	br := bufio.NewReaderSize(r, 64*1024)
	var hdr [8]byte
	var pending strings.Builder
	for {
		if _, err := io.ReadFull(br, hdr[:]); err != nil {
			if err == io.EOF || err == io.ErrUnexpectedEOF {
				if pending.Len() > 0 {
					fn(pending.String())
				}
				return nil
			}
			return err
		}
		n := binary.BigEndian.Uint32(hdr[4:])
		buf := make([]byte, n)
		if _, err := io.ReadFull(br, buf); err != nil {
			return err
		}
		for _, b := range strings.SplitAfter(string(buf), "\n") {
			if b == "" {
				continue
			}
			if strings.HasSuffix(b, "\n") {
				pending.WriteString(strings.TrimSuffix(b, "\n"))
				fn(pending.String())
				pending.Reset()
			} else {
				pending.WriteString(b)
			}
		}
	}
}

// splitTimestamp splits the RFC3339Nano prefix Docker adds with timestamps=1.
func splitTimestamp(line string) (time.Time, string) {
	i := strings.IndexByte(line, ' ')
	if i <= 0 {
		return time.Time{}, line
	}
	ts, err := time.Parse(time.RFC3339Nano, line[:i])
	if err != nil {
		return time.Time{}, line
	}
	return ts, line[i+1:]
}
