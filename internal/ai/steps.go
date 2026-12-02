// Package ai M4 AI 辅助：自然语言生成测试步骤（人工确认后执行）、失败聚类（REQ-025）。
// 不接外部模型：用可解释的规则解析中文/英文指令；生成结果只存为待确认，必须人工确认才可执行。
package ai

import (
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/VcStrong/device-cloud/internal/groupctl"
	"github.com/VcStrong/device-cloud/internal/errs"
)

// GenerateResult 生成结果（待确认）。
type GenerateResult struct {
	ID          int64           `json:"id,omitempty"`
	Steps      []groupctl.Step `json:"steps"`
	Recognized []string        `json:"recognized"`
	Unknown    []string        `json:"unknown"`
	NeedConfirm bool           `json:"needConfirm"`
}

var (
	reWait = regexp.MustCompile(`(?:等待|等|sleep|wait)\s*(\d+(?:\.\d+)?)\s*(秒|s|毫秒|ms)?`)
	reKey  = regexp.MustCompile(`(返回|back|home|主屏|最近任务|recents|电源|power|音量加|volumeUp|音量减|volumeDown)`)
	reTap  = regexp.MustCompile(`(?:点击|单击|tap)\s*[（(]?\s*(\d+(?:\.\d+)?)\s*[,，\s]\s*(\d+(?:\.\d+)?)\s*[)）]?`)
	reSwipe = regexp.MustCompile(`(?:滑动|swipe)\s*[（(]?\s*(\d+(?:\.\d+)?)\s*[,，\s]\s*(\d+(?:\.\d+)?)\s*[,，\s]\s*(\d+(?:\.\d+)?)\s*[,，\s]\s*(\d+(?:\.\d+)?)\s*[)）]?`)
)

var keyMap = map[string]string{
	"返回": "back", "back": "back", "home": "home", "主屏": "home",
	"最近任务": "recents", "recents": "recents", "电源": "power", "power": "power",
	"音量加": "volumeUp", "volumeup": "volumeUp", "音量减": "volumeDown", "volumedown": "volumeDown",
}

// Generate 自然语言 → 步骤（归一化坐标 0~1）。每行一条指令。
func Generate(prompt string) (*GenerateResult, error) {
	lines := strings.Split(prompt, "\n")
	r := &GenerateResult{NeedConfirm: true}
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		matched := false
		for _, m := range reSwipe.FindAllStringSubmatch(line, -1) {
			x, _ := strconv.ParseFloat(m[1], 64); y, _ := strconv.ParseFloat(m[2], 64)
			x2, _ := strconv.ParseFloat(m[3], 64); y2, _ := strconv.ParseFloat(m[4], 64)
			r.Steps = append(r.Steps, groupctl.Step{Type: "swipe", X: &x, Y: &y, X2: &x2, Y2: &y2})
			r.Recognized = append(r.Recognized, line); matched = true
		}
		if matched { continue }
		for _, m := range reTap.FindAllStringSubmatch(line, -1) {
			x, _ := strconv.ParseFloat(m[1], 64); y, _ := strconv.ParseFloat(m[2], 64)
			r.Steps = append(r.Steps, groupctl.Step{Type: "tap", X: &x, Y: &y})
			r.Recognized = append(r.Recognized, line); matched = true
		}
		if matched { continue }
		if m := reWait.FindStringSubmatch(line); m != nil {
			v, _ := strconv.ParseFloat(m[1], 64)
			ms := int(v * 1000)
			if strings.HasPrefix(m[2], "毫秒") || m[2] == "ms" { ms = int(v) }
			r.Steps = append(r.Steps, groupctl.Step{Type: "wait", DurationMs: ms})
			r.Recognized = append(r.Recognized, line); matched = true
		}
		if matched { continue }
		if m := reKey.FindStringSubmatch(line); m != nil {
			if k, ok := keyMap[strings.ToLower(m[1])]; ok {
				r.Steps = append(r.Steps, groupctl.Step{Type: "key", Key: k})
				r.Recognized = append(r.Recognized, line); matched = true
			}
		}
		if matched { continue }
		if strings.Contains(line, "截图") || strings.Contains(strings.ToLower(line), "screenshot") {
			r.Steps = append(r.Steps, groupctl.Step{Type: "screenshot"})
			r.Recognized = append(r.Recognized, line); matched = true
		}
		if matched { continue }
		if strings.Contains(line, "输入") || strings.Contains(strings.ToLower(line), "text") {
			txt := ""
			for _, pair := range [][2]string{{"“", "”"}, {"‘", "’"}, {"\"", "\""}, {"'", "'"}} {
				if i := strings.Index(line, pair[0]); i >= 0 {
					if j := strings.LastIndex(line, pair[1]); j > i { txt = line[i+len(pair[0]):j]; break }
				}
			}
			if txt == "" { txt = strings.TrimSpace(strings.Trim(strings.TrimPrefix(strings.TrimPrefix(line, "输入"), "text"), " ：:")) }
			if txt != "" {
				r.Steps = append(r.Steps, groupctl.Step{Type: "text", Text: txt})
				r.Recognized = append(r.Recognized, line); matched = true
			}
		}
		if !matched {
			r.Unknown = append(r.Unknown, line)
		}
	}
	if len(r.Steps) == 0 {
		return nil, errs.BadRequest("没有识别到可执行步骤；支持：点击(x,y)、滑动(x1,y1,x2,y2)、等待N秒、返回/home、截图、输入“文本”")
	}
	if len(r.Steps) > 500 {
		return nil, errs.BadRequest("步骤最多 500 个")
	}
	return r, nil
}

// ConfirmRequest 人工确认请求（确认前不入执行队列）。
type ConfirmRequest struct {
	Prompt string          `json:"prompt"`
	Steps  []groupctl.Step `json:"steps"`
}

// ClusterItem 失败项（聚类输入）。
type ClusterItem struct {
	DeviceLabel string `json:"deviceLabel"`
	OSVersion   string `json:"osVersion"`
	Message     string `json:"message"`
}

// Cluster 失败聚类：按消息（去数字/路径）归类，给出每组设备与时间建议（REQ-025）。
func Cluster(items []ClusterItem) []map[string]any {
	var reNum = regexp.MustCompile(`\d+`)
	groups := map[string][]string{}
	for _, it := range items {
		key := reNum.ReplaceAllString(it.Message, "#")
		key = strings.TrimSpace(key)
		groups[key] = append(groups[key], it.DeviceLabel+" ("+it.OSVersion+")")
	}
	out := []map[string]any{}
	for k, devs := range groups {
		out = append(out, map[string]any{"message": k, "count": len(devs), "devices": devs, "at": time.Now().UTC().Format(time.RFC3339)})
	}
	return out
}
