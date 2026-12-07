package report

import (
	"fmt"
	"strings"

	"github.com/CheerChen/telegram-bots/services/opsbot/internal/collect"
)

// smartChecks are the SMART counters that should stay at zero, with the
// name the report uses.
var smartChecks = []struct{ attr, name string }{
	{"Current_Pending_Sector", "待处理扇区"},
	{"Reallocated_Sector_Ct", "重映射扇区"},
	{"Offline_Uncorrectable", "离线不可纠正"},
	{"Reported_Uncorrect", "报告不可纠正"},
	{"UDMA_CRC_Error_Count", "接口 CRC 错误"},
}

// maxDiskTempC flags a drive running hot.
const maxDiskTempC = 55

// diskProblems checks SMART by rule: the values are exact, so the model is
// not needed, and each problem gets a stable key that known.yaml can match.
func diskProblems(disks []collect.Disk) []HostItem {
	var out []HostItem
	for _, d := range disks {
		subject := diskName(d)
		id := d.Serial
		if id == "" {
			id = d.Device
		}
		if d.Error != "" {
			out = append(out, HostItem{Subject: subject, Short: "SMART 读取失败", Detail: d.Error,
				Key: "smart:" + id + ":read"})
			continue
		}
		if d.Passed != nil && !*d.Passed {
			out = append(out, HostItem{Subject: subject, Short: "SMART 健康检查 FAILED",
				Detail: "smartctl 整体健康自评为 FAILED", Key: "smart:" + id + ":health"})
		}
		for _, c := range smartChecks {
			v, ok := d.Attributes[c.attr]
			if !ok || v == 0 {
				continue
			}
			out = append(out, HostItem{
				Subject: subject, Short: fmt.Sprintf("%s %d", c.name, v),
				Detail: fmt.Sprintf("SMART %s = %d（应为 0）", c.attr, v),
				Key:    "smart:" + id + ":" + c.attr, Value: float64(v), HasValue: true,
			})
		}
		if d.TempC > maxDiskTempC {
			out = append(out, HostItem{Subject: subject, Short: fmt.Sprintf("温度 %d°C", d.TempC),
				Detail: fmt.Sprintf("温度 %d°C，超过 %d°C", d.TempC, maxDiskTempC),
				Key:    "smart:" + id + ":temp", Value: float64(d.TempC), HasValue: true})
		}
	}
	return out
}

// diskName is "model (sdX)", the way the report names a drive.
func diskName(d collect.Disk) string {
	name := strings.TrimSpace(d.Model)
	if name == "" {
		name = d.Device
	}
	if d.KernelName != "" {
		name += " (" + d.KernelName + ")"
	}
	return name
}

// isSmartLog says whether a journal template comes from smartd; SMART is
// checked by rule above, so these lines would only make the model repeat it.
func isSmartLog(t collect.Template) bool {
	return strings.HasPrefix(t.Sample, "smartmontools.service:") || strings.HasPrefix(t.Sample, "smartd")
}
