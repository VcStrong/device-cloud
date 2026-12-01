// Package groupctl 群控会话（同步广播 / 编排执行 / 失败策略）与模板版本（REQ-013、REQ-014）。
package groupctl

import (
	"fmt"
	"math"

	"github.com/VcStrong/device-cloud/internal/errs"
)

type Settings struct {
	Concurrency    int    `json:"concurrency"`
	Normalize      *bool  `json:"normalize"`
	FailPolicy     string `json:"failPolicy"`
	StepTimeoutSec int    `json:"stepTimeoutSec"`
}

// Normalized 默认值：并发 10、坐标归一化开、隔离继续、单步超时 10 秒。
func (s *Settings) Normalized() (Settings, error) {
	out := Settings{Concurrency: 10, FailPolicy: "isolate", StepTimeoutSec: 10}
	t := true
	out.Normalize = &t
	if s == nil {
		return out, nil
	}
	if s.Concurrency != 0 {
		if s.Concurrency < 1 || s.Concurrency > 30 {
			return out, errs.BadRequest("并发上限 1~30")
		}
		out.Concurrency = s.Concurrency
	}
	if s.Normalize != nil {
		v := *s.Normalize
		out.Normalize = &v
	}
	if s.FailPolicy != "" {
		if s.FailPolicy != "isolate" && s.FailPolicy != "stopAll" {
			return out, errs.BadRequest("failPolicy 只能是 isolate 或 stopAll")
		}
		out.FailPolicy = s.FailPolicy
	}
	if s.StepTimeoutSec != 0 {
		if s.StepTimeoutSec < 1 || s.StepTimeoutSec > 600 {
			return out, errs.BadRequest("单步超时 1~600 秒")
		}
		out.StepTimeoutSec = s.StepTimeoutSec
	}
	return out, nil
}

type Step struct {
	Type       string   `json:"type"`
	X          *float64 `json:"x,omitempty"`
	Y          *float64 `json:"y,omitempty"`
	X2         *float64 `json:"x2,omitempty"`
	Y2         *float64 `json:"y2,omitempty"`
	DurationMs int      `json:"durationMs,omitempty"`
	Text       string   `json:"text,omitempty"`
	Key        string   `json:"key,omitempty"`
	Package    string   `json:"package,omitempty"`
	ApkID      int64    `json:"apkId,omitempty"`
	// 同步模式可选：不在样机上执行（样机已经通过远程控制操作过）
	ExcludeMaster bool `json:"excludeMaster,omitempty"`
}

var keyCodes = map[string]int{"back": 4, "home": 3, "recents": 187, "power": 26, "volumeUp": 24, "volumeDown": 25, "enter": 66, "delete": 67}

func round4(v float64) float64 { return math.Round(v*10000) / 10000 }

// Validate 校验并规整步骤（归一化坐标保留 4 位小数）。
func (s *Step) Validate(normalize bool) error {
	need := func(ps ...*float64) error {
		for _, p := range ps {
			if p == nil {
				return errs.BadRequest("%s 步骤缺少坐标", s.Type)
			}
			if normalize {
				if *p < 0 || *p > 1 {
					return errs.BadRequest("归一化坐标必须在 0~1 之间")
				}
				*p = round4(*p)
			} else if *p < 0 {
				return errs.BadRequest("坐标不能为负")
			}
		}
		return nil
	}
	switch s.Type {
	case "tap", "longPress":
		return need(s.X, s.Y)
	case "swipe":
		return need(s.X, s.Y, s.X2, s.Y2)
	case "text":
		if s.Text == "" {
			return errs.BadRequest("text 步骤缺少文本")
		}
	case "key":
		if _, ok := keyCodes[s.Key]; !ok {
			return errs.BadRequest("key 只能是 back / home / recents / power / volumeUp / volumeDown")
		}
	case "wait":
		if s.DurationMs <= 0 || s.DurationMs > 600000 {
			return errs.BadRequest("wait 步骤 durationMs 1~600000")
		}
	case "screenshot":
	case "launchApp":
		if s.Package == "" {
			return errs.BadRequest("launchApp 步骤缺少 package")
		}
	case "install":
		if s.ApkID <= 0 {
			return errs.BadRequest("install 步骤缺少 apkId")
		}
	default:
		return errs.BadRequest("不支持的步骤类型 %q", s.Type)
	}
	return nil
}

func ValidateSteps(steps []Step, st Settings) error {
	if len(steps) == 0 {
		return errs.BadRequest("步骤不能为空")
	}
	if len(steps) > 500 {
		return errs.BadRequest("步骤最多 500 个")
	}
	for i := range steps {
		if err := steps[i].Validate(*st.Normalize); err != nil {
			e := errs.As(err)
			return errs.BadRequest("第 %d 步：%s", i+1, e.Msg)
		}
	}
	return nil
}

func describe(s Step) string {
	switch s.Type {
	case "tap", "longPress":
		return fmt.Sprintf("%s(%v,%v)", s.Type, *s.X, *s.Y)
	case "text":
		return "text"
	default:
		return s.Type
	}
}
