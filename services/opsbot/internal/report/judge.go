package report

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// Verdicts, in report order.
const (
	Down     = "down"     // 挂了
	Erroring = "erroring" // 活着但出错
	Idle     = "idle"     // 活着但没干活
	Unknown  = "unknown"  // 判断失败
	Working  = "working"  // 正常
	Stopped  = "stopped"  // 手动停的（restart policy no），不算问题
)

// Verdict is the coarse result for one service.
type Verdict struct {
	Service string `json:"service"`
	Verdict string `json:"verdict"`
	Short   string `json:"short,omitempty"`  // one key piece of evidence for the summary line
	Reason  string `json:"reason,omitempty"` // full sentence for the details block
	ByLLM   bool   `json:"by_llm"`
	New     bool   `json:"new,omitempty"`   // not flagged in the previous report
	Known   bool   `json:"known,omitempty"` // acknowledged in known.yaml: left out of the text
}

// HostItem is one host problem.
type HostItem struct {
	Subject string `json:"subject"` // e.g. "WDC WD40EFRX (sda)"
	Short   string `json:"short"`
	Detail  string `json:"detail"`
	New     bool   `json:"new,omitempty"`
	// Set for rule-made items (SMART); known.yaml matches on Key/Value.
	Key      string  `json:"key,omitempty"`
	Value    float64 `json:"value,omitempty"`
	HasValue bool    `json:"has_value,omitempty"`
}

// LLM is an OpenAI-compatible chat endpoint (new-api).
type LLM struct {
	BaseURL, APIKey, Model string
	HC                     *http.Client
}

const servicePrompt = `你是家用服务器的巡检员，只做粗筛，不做根因分析。根据一个容器过去 一段时间（通常 24 小时）的状态和日志摘要（按模板去重，时间为 UTC），判断它属于哪一档：
- working：正常（作业型服务有实际产出；被动型服务活着且无实质报错）
- idle：活着但没干活（进程在、心跳在，但说明里该做的活没做）
- erroring：活着但出错（持续或大量报错，影响正常工作）
- down：挂了（进程退出、反复重启或完全无输出）
给了"该服务应该做什么"时以说明为准；没给时按被动型服务处理，只看是否活着、报错是否实质。日志被容器重建截断不算异常。
报错如果已经停止（摘要写着"之后 N 小时没有再出现"，N ≥ 6），说明已修好或是一过性的：只要服务现在在干活，就判 working，short 写"报错已于 HH:MM 停止"。
只输出 JSON：{"verdict":"working|idle|erroring|down","short":"一条关键证据，20 字以内，如 readdirent bad message ×17.8 万","reason":"一句中文证据，引用日志模板和次数"}。引用日志时用「」，不要用双引号。`

const hostPrompt = `你是家用服务器的巡检员，只做粗筛，不做根因分析，也不给修复建议。根据主机一段时间（通常 24 小时）的信号（时间为 UTC），列出需要人去看的问题，每条一句中文，带上证据（次数或数值）。
磁盘一律用型号称呼并在括号里注明当前 sdX，例如 "WDC WD40EFRX (sda)"；内核日志里的 sdX1 是对应磁盘的分区，挂载点以"文件系统用量"里给出的设备对应关系为准，不要猜。
SMART 计数已由规则另行检查，这里不要再列 SMART 问题；磁盘信息只用来把内核日志里的 sdX 对应到型号。温度正常、没有报错的项目不要列出。日志报错如果已经停止（摘要写着"之后 N 小时没有再出现"，N ≥ 6），视为已处理，不要列出。没有问题时 items 为空数组。
每个问题一个对象：subject 是对象名（磁盘问题用磁盘型号加 sdX；只有用量问题才用"文件系统 挂载点"；systemd 服务用"系统服务 xxx"），short 是一条关键证据（20 字以内，如 待处理扇区 1、EXT4 目录校验错误 ×1.6 万），detail 是一句完整说明。
只输出 JSON：{"items":[{"subject":"...","short":"...","detail":"..."}]}。引用日志时用「」，不要用双引号。`

func (l *LLM) chat(ctx context.Context, system, user string) (string, error) {
	body, _ := json.Marshal(map[string]any{
		"model": l.Model, "temperature": 0,
		"messages": []map[string]string{{"role": "system", "content": system}, {"role": "user", "content": user}},
	})
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(l.BaseURL, "/")+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+l.APIKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := l.HC.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("llm %s: %s", resp.Status, truncate(string(raw), 200))
	}
	var v struct {
		Choices []struct {
			Message struct{ Content string } `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &v); err != nil || len(v.Choices) == 0 {
		return "", fmt.Errorf("llm: unreadable response: %s", truncate(string(raw), 200))
	}
	return stripFence(v.Choices[0].Message.Content), nil
}

// stripFence removes the ```json ... ``` wrapper some models add.
func stripFence(s string) string {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "```") {
		s = strings.TrimPrefix(s, "```json")
		s = strings.TrimPrefix(s, "```")
		s = strings.TrimSuffix(strings.TrimSpace(s), "```")
	}
	return strings.TrimSpace(s)
}

// JudgeService applies the cheap rules first and asks the LLM only when
// the rules cannot decide.
func (l *LLM) JudgeService(ctx context.Context, s Service, to time.Time) Verdict {
	c := s.Latest
	v := Verdict{Service: s.Name}
	expect := c.Labels["doctor.expect"]
	switch {
	case c.State != "running" && (c.RestartPolicy == "no" || c.RestartPolicy == ""):
		v.Verdict, v.Short = Stopped, fmt.Sprintf("%s，exit %d", c.State, c.ExitCode)
		v.Reason = v.Short + "，restart policy 为 no"
		return v
	case c.State != "running":
		v.Verdict, v.Short = Down, fmt.Sprintf("%s，exit %d", c.State, c.ExitCode)
		v.Reason = fmt.Sprintf("%s，停止于 %s UTC，restart policy %s", v.Short, hm(c.FinishedAt), c.RestartPolicy)
		return v
	case expect == "" && s.Logs.Errors == 0 && s.RestartsInWin == 0 && c.Health != "unhealthy":
		v.Verdict = Working
		return v
	case expect == "" && s.RestartsInWin == 0 && c.Health != "unhealthy" && to.Sub(lastError(s.Logs)) >= quietFor:
		// Passive service whose errors stopped hours ago: over, not current.
		v.Verdict = Working
		v.Short = "报错已于 " + hm(lastError(s.Logs)) + " UTC 停止"
		return v
	}
	var b strings.Builder
	fmt.Fprintf(&b, "服务：%s\n", s.Name)
	fmt.Fprintf(&b, "容器状态：%s，健康检查 %s，窗口内重启 %d 次，启动于 %s", c.State, orDash(c.Health), s.RestartsInWin, hm(c.StartedAt))
	if s.Recreated {
		b.WriteString("，窗口内被重建过")
	}
	b.WriteString("\n")
	if expect != "" {
		fmt.Fprintf(&b, "该服务应该做什么：%s\n", expect)
	} else {
		b.WriteString("该服务应该做什么：（未提供，按被动型服务处理）\n")
	}
	b.WriteString("日志摘要：\n")
	b.WriteString(renderDigest(s.Logs, to, 24000))
	out, err := l.chat(ctx, servicePrompt, b.String())
	v.ByLLM = true
	if err == nil {
		var p parsed
		if p, err = parseVerdict(out); err == nil {
			v.Verdict, v.Short, v.Reason = p.Verdict, p.Short, p.Reason
			return v
		}
	}
	v.Verdict, v.Short, v.Reason = Unknown, "模型输出无法解析", truncate(err.Error(), 150)
	return v
}

// JudgeHost returns the host problems worth a look, or an error.
func (l *LLM) JudgeHost(ctx context.Context, h Host, to time.Time) ([]HostItem, error) {
	var b strings.Builder
	b.WriteString("## 磁盘（型号与当前 sdX）\n")
	for _, d := range h.Disks {
		fmt.Fprintf(&b, "%s\n", diskName(d))
	}
	b.WriteString("## 文件系统用量（最新一次）\n")
	for _, f := range h.Filesystems {
		fmt.Fprintf(&b, "%s（设备 %s）：%.0f GB，已用 %.1f%% %s\n", f.Path, orDash(f.Device), f.SizeGB, f.UsedPercent, f.Error)
	}
	fmt.Fprintf(&b, "## SoC 最高温度：%.1f°C\n", h.MaxSoCC)
	b.WriteString("## 开机记录\n")
	if len(h.Boots) == 0 {
		b.WriteString("无\n")
	}
	for _, bt := range h.Boots {
		fmt.Fprintf(&b, "开机于 %s，上一次启动的最后一条日志 %s\n", hm(bt.First), hm(bt.PrevLast))
	}
	b.WriteString("## 内核日志（warning 及以上）\n")
	b.WriteString(renderDigest(h.Kernel, to, 12000))
	b.WriteString("## 系统日志（error 及以上，不含内核）\n")
	sys := h.System
	sys.Templates = nil
	for _, t := range h.System.Templates {
		if !isSmartLog(t) {
			sys.Templates = append(sys.Templates, t)
		}
	}
	b.WriteString(renderDigest(sys, to, 8000))
	out, err := l.chat(ctx, hostPrompt, b.String())
	if err != nil {
		return nil, err
	}
	var r struct{ Items []HostItem }
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		return nil, fmt.Errorf("host verdict unreadable: %s", truncate(out, 150))
	}
	return r.Items, nil
}

var (
	verdictField = regexp.MustCompile(`"verdict"\s*:\s*"(\w+)"`)
	shortField   = regexp.MustCompile(`"short"\s*:\s*"([^"]*)"`)
	reasonField  = regexp.MustCompile(`(?s)"reason"\s*:\s*"(.*)"\s*\}?\s*$`)
)

type parsed struct{ Verdict, Short, Reason string }

// parseVerdict reads the model's JSON. Models sometimes put unescaped
// double quotes inside reason, which breaks strict JSON; fall back to
// pulling the fields out by pattern (reason is the last field).
func parseVerdict(out string) (parsed, error) {
	var p parsed
	if err := json.Unmarshal([]byte(out), &p); err != nil {
		m := verdictField.FindStringSubmatch(out)
		if m == nil {
			return p, fmt.Errorf("unreadable verdict: %s", truncate(out, 120))
		}
		p.Verdict = m[1]
		if m := shortField.FindStringSubmatch(out); m != nil {
			p.Short = m[1]
		}
		if m := reasonField.FindStringSubmatch(out); m != nil {
			p.Reason = m[1]
		}
	}
	switch p.Verdict {
	case Working, Idle, Erroring, Down:
		return p, nil
	}
	return p, fmt.Errorf("unexpected verdict %q", p.Verdict)
}

func orDash(s string) string {
	if s == "" {
		return "无"
	}
	return s
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
