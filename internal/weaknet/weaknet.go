// Package weaknet 弱网自适应：按 RTT / 丢包 / 链路切换次数算链路健康分，给出媒体降级策略（REQ-022 M3）。
// 与前端 ReconnectingWS 的退避、Screen 的降码率配合：分低时转快照 / 降画质，分高恢复实时。
package weaknet

// Sample 一次链路采样（由前端上报或 Provider 心跳统计）。
type Sample struct {
	RTTMS     int `json:"rttMs"`
	LossPct   int `json:"lossPct"`
	Switches  int `json:"switches"`
	Reconnect int `json:"reconnect"`
}

// Score 链路健康分 0～100（越高越好）。阈值参考方案第十章：RTT>300ms、丢包>5%、切换频繁即降级。
func Score(s Sample) int {
	score := 100
	// RTT：100ms 内满分，每超 50ms 扣 8 分，最低扣到 40
	if s.RTTMS > 100 {
		d := (s.RTTMS - 100) / 50
		score -= d * 8
		if score < 40 {
			score = 40
		}
	}
	// 丢包：每 1% 扣 6 分
	score -= s.LossPct * 6
	// 链路切换：每次扣 5 分
	score -= s.Switches * 5
	// 重连：每次扣 4 分
	score -= s.Reconnect * 4
	if score < 0 {
		return 0
	}
	if score > 100 {
		return 100
	}
	return score
}

// Policy 媒体策略。
type Policy struct {
	Mode       string `json:"mode"`       // live | snapshot
	Quality    string `json:"quality"`    // high | medium | low
	SnapshotFPS int   `json:"snapshotFps"`
	Reason     string `json:"reason"`
}

// Decide 按健康分与 WebCodecs 支持给媒体策略。
// 分 <35 转快照；35～60 实时低画质；>60 实时高画质。
func Decide(score int, webCodecs bool) Policy {
	switch {
	case score < 35:
		return Policy{Mode: "snapshot", Quality: "low", SnapshotFPS: 2, Reason: "链路差，转快照轮询"}
	case score < 60:
		if !webCodecs {
			return Policy{Mode: "snapshot", Quality: "low", SnapshotFPS: 2, Reason: "不支持 WebCodecs，快照模式"}
		}
		return Policy{Mode: "live", Quality: "medium", SnapshotFPS: 2, Reason: "链路一般，降码率"}
	default:
		if !webCodecs {
			return Policy{Mode: "snapshot", Quality: "low", SnapshotFPS: 2, Reason: "不支持 WebCodecs，快照模式"}
		}
		return Policy{Mode: "live", Quality: "high", SnapshotFPS: 2, Reason: "链路良好"}
	}
}

// Grade 中文等级。
func Grade(score int) string {
	switch {
	case score >= 80:
		return "优"
	case score >= 60:
		return "良"
	case score >= 35:
		return "一般"
	default:
		return "差"
	}
}
