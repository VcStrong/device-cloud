package api

import (
	"fmt"

	"github.com/VcStrong/device-cloud/internal/errs"
	"github.com/VcStrong/device-cloud/internal/weaknet"
)

// linkHealth POST 上报链路采样 → 返回媒体降级策略（REQ-022）。
func (s *Server) linkHealth(c *Ctx) (any, error) {
	var in struct {
		DeviceID  int64 `json:"deviceId"`
		RTTMS     int   `json:"rttMs"`
		LossPct   int   `json:"lossPct"`
		Switches  int   `json:"switches"`
		Reconnect int   `json:"reconnect"`
		WebCodecs bool  `json:"webCodecs"`
	}
	if err := decode(c.R, &in); err != nil {
		return nil, err
	}
	if in.LossPct < 0 || in.LossPct > 100 {
		return nil, errs.BadRequest("lossPct 应在 0～100")
	}
	sample := weaknet.Sample{RTTMS: in.RTTMS, LossPct: in.LossPct, Switches: in.Switches, Reconnect: in.Reconnect}
	score := weaknet.Score(sample)
	policy := weaknet.Decide(score, in.WebCodecs)
	c.DeviceID = in.DeviceID
	c.AuditParams = fmt.Sprintf("deviceId=%d score=%d", in.DeviceID, score)
	return map[string]any{
		"score": score, "grade": weaknet.Grade(score), "policy": policy,
	}, nil
}

// providerNodes 节点列表（REQ-023）。
func (s *Server) providerNodes(c *Ctx) (any, error) {
	return map[string]any{"nodes": s.Hub.Nodes()}, nil
}

// evictProvider 摘除节点（REQ-023）。
func (s *Server) evictProvider(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	if err := s.Hub.Evict(id); err != nil {
		return nil, err
	}
	c.AuditAction = "provider.evict"
	c.AuditParams = fmt.Sprintf("id=%d", id)
	return map[string]any{"id": id}, nil
}
