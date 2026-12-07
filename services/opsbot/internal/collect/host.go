package collect

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Host collects host-level signals by running journalctl and smartctl
// inside the container against bind-mounted host paths.
type Host struct {
	JournalDir  string   // host /var/log/journal, mounted read-only
	SmartDevs   []string // device paths inside the container, e.g. /dev/disk/by-id/ata-...
	DiskPaths   []string // "label=path" per filesystem, e.g. "/=/data" (path inside the container)
	ThermalPath string   // e.g. /sys/class/thermal/thermal_zone0/temp
}

// JournalQuery selects journal entries for one digest.
type JournalQuery struct {
	Name string   // "kernel" | "system"
	Args []string // extra journalctl match/filter args
}

// HostQueries are the two journal views the report reads: kernel warnings
// and above, and errors and above from everything except the kernel (unit
// failures, daemons). Kernel "callbacks suppressed" lines only say that the
// kernel rate-limited itself and are dropped.
var HostQueries = []JournalQuery{
	{Name: "kernel", Args: []string{"-k", "-p", "4"}},
	{Name: "system", Args: []string{"-p", "3"}},
}

// Journal folds journal entries in (since, until] into a digest.
func (h *Host) Journal(ctx context.Context, q JournalQuery, since, until time.Time) (LogDigest, error) {
	args := []string{"--directory", h.JournalDir, "--no-pager", "-o", "json",
		"--since", "@" + strconv.FormatInt(since.Unix(), 10),
		"--until", "@" + strconv.FormatInt(until.Unix(), 10)}
	args = append(args, q.Args...)
	cmd := exec.CommandContext(ctx, "journalctl", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return LogDigest{}, err
	}
	if err := cmd.Start(); err != nil {
		return LogDigest{}, fmt.Errorf("journalctl: %w", err)
	}
	c := NewCompressor()
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 1024*1024), 1024*1024)
	for sc.Scan() {
		var e map[string]any
		if json.Unmarshal(sc.Bytes(), &e) != nil {
			continue
		}
		msg, _ := e["MESSAGE"].(string) // binary messages arrive as arrays; skip them
		if msg == "" {
			continue
		}
		if q.Name == "system" && e["_TRANSPORT"] == "kernel" {
			continue // covered by the kernel view
		}
		if strings.HasSuffix(msg, "callbacks suppressed") {
			continue
		}
		us, _ := strconv.ParseInt(str(e["__REALTIME_TIMESTAMP"]), 10, 64)
		ts := time.UnixMicro(us).UTC()
		if !ts.After(since) {
			continue
		}
		ident := str(e["SYSLOG_IDENTIFIER"])
		if u := str(e["_SYSTEMD_UNIT"]); u != "" && q.Name == "system" {
			ident = u
		}
		line := msg
		if ident != "" && q.Name == "system" {
			line = ident + ": " + msg
		}
		c.Add(ts, line, priorityLevel(str(e["PRIORITY"])))
	}
	scanErr := sc.Err()
	if err := cmd.Wait(); err != nil {
		return LogDigest{}, fmt.Errorf("journalctl: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	if scanErr != nil {
		return LogDigest{}, fmt.Errorf("read journalctl: %w", scanErr)
	}
	return c.Digest(), nil
}

// Boot is one system boot whose first entry falls inside the window.
type Boot struct {
	BootID string    `json:"boot_id"`
	First  time.Time `json:"first"`
	// PrevLast is the previous boot's last journal entry: a large gap to
	// First means the machine was off or hung before this boot.
	PrevLast time.Time `json:"prev_last,omitempty"`
}

// Boots lists boots that started in (since, until].
func (h *Host) Boots(ctx context.Context, since, until time.Time) ([]Boot, error) {
	out, err := exec.CommandContext(ctx, "journalctl", "--directory", h.JournalDir,
		"--list-boots", "--no-pager", "-o", "json").Output()
	if err != nil {
		return nil, fmt.Errorf("journalctl --list-boots: %w", err)
	}
	var raw []struct {
		BootID string `json:"boot_id"`
		First  int64  `json:"first_entry"`
		Last   int64  `json:"last_entry"`
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, fmt.Errorf("decode boots: %w", err)
	}
	boots := []Boot{}
	for i, b := range raw {
		first := time.UnixMicro(b.First).UTC()
		if first.After(since) && !first.After(until) {
			bt := Boot{BootID: b.BootID, First: first}
			if i > 0 {
				bt.PrevLast = time.UnixMicro(raw[i-1].Last).UTC()
			}
			boots = append(boots, bt)
		}
	}
	return boots, nil
}

// Disk is one drive's identity and the SMART values that matter for a
// coarse health check. Drives are named by model and serial, not sdX:
// sdX letters swap between boots.
type Disk struct {
	Device     string           `json:"device"`
	KernelName string           `json:"kernel_name,omitempty"` // current sdX, to match kernel log lines
	Model      string           `json:"model"`
	Serial     string           `json:"serial"`
	Passed     *bool            `json:"smart_passed,omitempty"`
	TempC      int              `json:"temp_c,omitempty"`
	Attributes map[string]int64 `json:"attributes,omitempty"` // raw values by attribute name
	Error      string           `json:"error,omitempty"`
}

// smartKeep are the ATA attributes reported; others are noise for a coarse
// check.
var smartKeep = map[int]bool{
	5: true, 9: true, 12: true, 177: true, 187: true, 188: true, 194: true,
	196: true, 197: true, 198: true, 199: true, 231: true, 233: true,
}

// Smart reads SMART identity, health and key attributes for each device.
// A failing device is reported with Error set rather than aborting the run.
func (h *Host) Smart(ctx context.Context) []Disk {
	var disks []Disk
	for _, dev := range h.SmartDevs {
		d := Disk{Device: dev}
		// smartctl's exit status is a bitmask that is non-zero for many
		// non-fatal conditions; trust the JSON body instead.
		// -d sat: the devices are mapped under neutral names, so smartctl
		// cannot guess the type from the path. Both drives sit on the AHCI
		// SATA controller.
		out, _ := exec.CommandContext(ctx, "smartctl", "-j", "-d", "sat", "-i", "-H", "-A", dev).Output()
		var v struct {
			Smartctl struct {
				Messages []struct{ String string } `json:"messages"`
			} `json:"smartctl"`
			Model  string `json:"model_name"`
			Serial string `json:"serial_number"`
			Status *struct {
				Passed bool `json:"passed"`
			} `json:"smart_status"`
			Temp struct {
				Current int `json:"current"`
			} `json:"temperature"`
			Table struct {
				Table []struct {
					ID   int    `json:"id"`
					Name string `json:"name"`
					Raw  struct {
						Value int64 `json:"value"`
					} `json:"raw"`
				} `json:"table"`
			} `json:"ata_smart_attributes"`
		}
		if err := json.Unmarshal(out, &v); err != nil {
			d.Error = "smartctl output unreadable: " + err.Error()
			disks = append(disks, d)
			continue
		}
		d.Model, d.Serial, d.TempC = v.Model, v.Serial, v.Temp.Current
		d.KernelName = kernelName(d.Model)
		if v.Status != nil {
			p := v.Status.Passed
			d.Passed = &p
		}
		for _, a := range v.Table.Table {
			if smartKeep[a.ID] {
				if d.Attributes == nil {
					d.Attributes = map[string]int64{}
				}
				d.Attributes[a.Name] = a.Raw.Value
			}
		}
		if d.Model == "" {
			var msgs []string
			for _, m := range v.Smartctl.Messages {
				msgs = append(msgs, m.String)
			}
			d.Error = strings.Join(msgs, "; ")
		}
		disks = append(disks, d)
	}
	return disks
}

// FS is one filesystem's usage.
type FS struct {
	Path        string  `json:"path"`
	Device      string  `json:"device,omitempty"` // e.g. sdb1, from mountinfo
	SizeGB      float64 `json:"size_gb"`
	UsedPercent float64 `json:"used_percent"`
	Error       string  `json:"error,omitempty"`
}

// Filesystems reports usage for each configured path.
func (h *Host) Filesystems() []FS {
	var out []FS
	for _, entry := range h.DiskPaths {
		label, p, ok := strings.Cut(entry, "=")
		if !ok {
			label, p = entry, entry
		}
		var st syscall.Statfs_t
		if err := syscall.Statfs(p, &st); err != nil {
			out = append(out, FS{Path: label, Error: err.Error()})
			continue
		}
		total := float64(st.Blocks) * float64(st.Bsize)
		avail := float64(st.Bavail) * float64(st.Bsize)
		free := float64(st.Bfree) * float64(st.Bsize)
		used := total - free
		pct := 0.0
		if used+avail > 0 {
			pct = used / (used + avail) * 100 // same formula as df
		}
		out = append(out, FS{Path: label, Device: mountDevice(p), SizeGB: round1(total / 1e9), UsedPercent: round1(pct)})
	}
	return out
}

// mountDevice returns the block device (without /dev/) backing the mount
// at path, read from /proc/self/mountinfo; bind mounts report their
// source device too.
func mountDevice(path string) string {
	b, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		pre, post, ok := strings.Cut(line, " - ")
		f := strings.Fields(pre)
		if !ok || len(f) < 5 || f[4] != path {
			continue
		}
		if g := strings.Fields(post); len(g) >= 2 {
			return strings.TrimPrefix(g[1], "/dev/")
		}
	}
	return ""
}

// ThermalC returns the SoC temperature in Celsius, or 0 if unavailable.
func (h *Host) ThermalC() float64 {
	if h.ThermalPath == "" {
		return 0
	}
	b, err := os.ReadFile(filepath.Clean(h.ThermalPath))
	if err != nil {
		return 0
	}
	milli, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		return 0
	}
	return round1(float64(milli) / 1000)
}

// kernelName finds the current sdX whose sysfs model matches; sysfs
// truncates the model to 16 characters.
func kernelName(model string) string {
	if model == "" {
		return ""
	}
	paths, _ := filepath.Glob("/sys/block/sd*/device/model")
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if m := strings.TrimSpace(string(b)); m != "" && strings.HasPrefix(model, m) {
			return filepath.Base(filepath.Dir(filepath.Dir(p)))
		}
	}
	return ""
}

func priorityLevel(p string) string {
	switch p {
	case "0", "1", "2", "3":
		return "error"
	case "4":
		return "warn"
	}
	return ""
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func round1(f float64) float64 { return float64(int64(f*10+0.5)) / 10 }
