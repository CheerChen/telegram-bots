package report

import (
	"fmt"
	"html"
	"sort"
	"strings"
	"time"
)

// Telegram's limit is 4096 characters after entity parsing; leave room.
const maxMessage = 3900

var verdictLabel = map[string]string{
	Down: "挂了", Erroring: "出错", Idle: "没干活", Unknown: "判断失败",
}

var verdictIcon = map[string]string{
	Down: "🔴", Erroring: "🟠", Idle: "🟡", Unknown: "❔",
}

// render builds the Telegram HTML message: a header, then up to three
// sections (services, host, events and collection), each a few summary
// lines plus a collapsed details block. Sections with nothing to report
// are left out; when all are empty the message is one line and is sent
// silently. Details are shortened until the message fits one message.
func render(in Input, res Result, window time.Duration) (text string, allClear bool) {
	var bad []Verdict
	ok, stopped := 0, 0
	for _, v := range res.Verdicts {
		switch {
		case v.Verdict == Working || v.Known:
			ok++
		case v.Verdict == Stopped:
			stopped++
		default:
			bad = append(bad, v)
		}
	}
	order := map[string]int{Down: 0, Erroring: 1, Idle: 2, Unknown: 3}
	sort.SliceStable(bad, func(i, j int) bool { return order[bad[i].Verdict] < order[bad[j].Verdict] })

	shortRuns := in.Runs < int(window.Hours())*5/6
	hostBad := len(res.HostItems) > 0 || res.HostError != ""
	eventsBad := len(in.Host.Events) > 0 || len(in.Problems) > 0 || shortRuns

	head := fmt.Sprintf(`<b>🩺 Pi 日报</b> · <tg-time unix="%d" format="wDt">%s</tg-time>`,
		res.To.Unix(), res.To.In(time.FixedZone("JST", 9*3600)).Format("01-02 15:04"))
	if len(bad) == 0 && !hostBad && !eventsBad {
		line := fmt.Sprintf("%s · ✅ 全部正常 %d", head, ok+stopped)
		if len(res.Recovered) > 0 {
			line += "\n已恢复：" + esc(strings.Join(res.Recovered, "、"))
		}
		return line, true
	}

	for _, limit := range []int{400, 160, 0} {
		var parts []string
		parts = append(parts, head)
		if len(res.Recovered) > 0 {
			parts[0] += "\n✅ 已恢复：" + esc(strings.Join(res.Recovered, "、"))
		}
		if len(bad) > 0 {
			parts = append(parts, serviceSection(bad, ok, stopped, limit))
		}
		if hostBad {
			parts = append(parts, hostSection(in, res, limit))
		}
		if eventsBad {
			parts = append(parts, eventsSection(in, window, shortRuns, limit))
		}
		text = strings.Join(parts, "\n\n")
		if len([]rune(text)) <= maxMessage {
			break
		}
	}
	return text, false
}

func serviceSection(bad []Verdict, ok, stopped, limit int) string {
	counts := map[string]int{}
	for _, v := range bad {
		counts[v.Verdict]++
	}
	var c []string
	for _, k := range []string{Down, Erroring, Idle, Unknown} {
		if counts[k] > 0 {
			c = append(c, fmt.Sprintf("%s %d", verdictIcon[k], counts[k]))
		}
	}
	c = append(c, fmt.Sprintf("✅ %d", ok))
	if stopped > 0 {
		c = append(c, fmt.Sprintf("⏸ %d", stopped))
	}
	var b strings.Builder
	fmt.Fprintf(&b, "<b>📦 服务</b> · %s", strings.Join(c, "  "))
	var details []string
	for _, v := range bad {
		fmt.Fprintf(&b, "\n%s <b>%s</b> %s%s", verdictIcon[v.Verdict], esc(v.Service), verdictLabel[v.Verdict], newMark(v.New))
		if v.Short != "" {
			fmt.Fprintf(&b, " · %s", esc(v.Short))
		}
		if v.Reason != "" {
			details = append(details, esc(v.Service)+"："+esc(clip(v.Reason, limit)))
		}
	}
	b.WriteString(detailsBlock(details, limit))
	return b.String()
}

func hostSection(in Input, res Result, limit int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<b>🖥 主机</b> · %d", len(res.HostItems))
	var details []string
	for _, it := range res.HostItems {
		fmt.Fprintf(&b, "\n• <b>%s</b> %s%s", esc(it.Subject), esc(it.Short), newMark(it.New))
		if it.Detail != "" {
			details = append(details, esc(it.Subject)+"："+esc(clip(it.Detail, limit)))
		}
	}
	if res.HostError != "" {
		b.WriteString("\n• ❔ 主机判断失败")
		details = append(details, "主机判断失败："+esc(clip(res.HostError, limit)))
	}
	var facts []string
	for _, f := range in.Host.Filesystems {
		facts = append(facts, fmt.Sprintf("%s 已用 %.1f%%", esc(f.Path), f.UsedPercent))
	}
	if in.Host.MaxSoCC > 0 {
		facts = append(facts, fmt.Sprintf("SoC 最高 %.1f°C", in.Host.MaxSoCC))
	}
	if n := len(in.Host.Boots); n > 0 {
		facts = append(facts, fmt.Sprintf("窗口内开机 %d 次", n))
	} else {
		facts = append(facts, "窗口内无开机")
	}
	details = append(details, strings.Join(facts, "；"))
	b.WriteString(detailsBlock(details, limit))
	return b.String()
}

func eventsSection(in Input, window time.Duration, shortRuns bool, limit int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<b>📨 事件与采集</b> · %d", len(in.Host.Events))
	var details []string
	for _, e := range in.Host.Events {
		state := fmt.Sprintf("firing ×%d", e.Firing)
		if e.Resolved > 0 {
			state += "，已恢复"
		}
		fmt.Fprintf(&b, "\n• %s · %s [%s] %s", esc(e.Source), esc(e.EventID), esc(e.Severity), state)
		details = append(details, fmt.Sprintf("%s/%s：firing %d，resolved %d；最后一条「%s」",
			esc(e.Source), esc(e.EventID), e.Firing, e.Resolved, esc(clip(e.LastMessage, limit))))
	}
	if shortRuns {
		fmt.Fprintf(&b, "\n• ⚙️ 采集 %d/%.0f 轮", in.Runs, window.Hours())
	}
	if len(in.Problems) > 0 {
		fmt.Fprintf(&b, "\n• ⚙️ 采集或配置问题 %d 条", len(in.Problems))
	}
	coll := fmt.Sprintf("⚙️ 采集 %d/%.0f 轮", in.Runs, window.Hours())
	if shortRuns {
		coll += "，结论只覆盖这些时段"
	}
	coll += fmt.Sprintf("；采集或配置问题 %d 条", len(in.Problems))
	if len(in.Problems) > 0 {
		coll += "，例：" + esc(clip(in.Problems[0], limit))
	}
	details = append(details, coll)
	b.WriteString(detailsBlock(details, limit))
	return b.String()
}

// detailsBlock is the collapsed "详情" quote; limit 0 drops it to fit.
func detailsBlock(lines []string, limit int) string {
	if limit == 0 || len(lines) == 0 {
		return ""
	}
	return "\n<blockquote expandable><b>详情</b>\n" + strings.Join(lines, "\n") + "</blockquote>"
}

func newMark(n bool) string {
	if n {
		return " 🆕"
	}
	return ""
}

func esc(s string) string { return html.EscapeString(s) }

func clip(s string, n int) string {
	if n <= 0 {
		return s
	}
	return truncate(s, n)
}
