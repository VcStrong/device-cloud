package api

import (
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/VcStrong/device-cloud/internal/errs"
	"github.com/VcStrong/device-cloud/internal/lease"
)

func holderFilter(c *Ctx) (string, int64) {
	switch c.P.Type {
	case "token":
		return "token", c.P.TokenID
	default:
		return "user", c.P.ID
	}
}

func (s *Server) listLeases(c *Ctx) (any, error) {
	q := c.R.URL.Query()
	mine := true
	if v := q.Get("mine"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return nil, errs.BadRequest("mine 必须是 true / false")
		}
		mine = b
	}
	did, err := queryInt(c.R, "deviceId")
	if err != nil {
		return nil, err
	}
	f := lease.ListFilter{DeviceID: did, ActiveOnly: q.Get("all") != "true"}
	if mine {
		f.HolderType, f.HolderID = holderFilter(c)
	}
	return s.Leases.List(f)
}

func (s *Server) acquire(c *Ctx) (any, error) {
	var in struct {
		DeviceIDs  []int64 `json:"deviceIds"`
		Purpose    string  `json:"purpose"`
		TTLSeconds int     `json:"ttlSeconds"`
		Mode       string  `json:"mode"`
	}
	if err := decode(c.R, &in); err != nil {
		return nil, err
	}
	if in.Purpose == lease.PurposeJob {
		return nil, errs.BadRequest("purpose 只能是 manual / group / batch")
	}
	if in.TTLSeconds < 0 || in.TTLSeconds > 28800 {
		return nil, errs.BadRequest("ttlSeconds 最大 28800")
	}
	return s.Leases.Acquire(c.P, in.DeviceIDs, lease.AcquireOpts{Purpose: in.Purpose, TTL: time.Duration(in.TTLSeconds) * time.Second, Mode: in.Mode, IP: c.IP})
}

func (s *Server) renew(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	var in struct {
		TTLSeconds int `json:"ttlSeconds"`
	}
	if err := decodeOptional(c.R, &in); err != nil {
		return nil, err
	}
	if in.TTLSeconds < 0 || in.TTLSeconds > 28800 {
		return nil, errs.BadRequest("ttlSeconds 最大 28800")
	}
	return s.Leases.Renew(c.P, id, time.Duration(in.TTLSeconds)*time.Second)
}

func (s *Server) release(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	l, err := s.Leases.Release(c.P, id, c.IP)
	if err != nil {
		if errs.Is(err, errs.CodeForbidden) {
			s.Audit.Log(c.P, c.IP, "denied:lease.force_release", 0, fmt.Sprintf("leaseId=%d", id), "403")
		}
		return nil, err
	}
	return l, nil
}

func (s *Server) listReservations(c *Ctx) (any, error) {
	did, err := queryInt(c.R, "deviceId")
	if err != nil {
		return nil, err
	}
	from, err := queryTime(c.R, "from")
	if err != nil {
		return nil, err
	}
	to, err := queryTime(c.R, "to")
	if err != nil {
		return nil, err
	}
	return s.Leases.ListReservations(did, from, to), nil
}

func (s *Server) reserve(c *Ctx) (any, error) {
	var in struct {
		DeviceID int64     `json:"deviceId"`
		StartAt  time.Time `json:"startAt"`
		EndAt    time.Time `json:"endAt"`
	}
	if err := decode(c.R, &in); err != nil {
		return nil, err
	}
	if in.DeviceID <= 0 {
		return nil, errs.BadRequest("deviceId 必填")
	}
	return s.Leases.Reserve(c.P, in.DeviceID, in.StartAt, in.EndAt, c.IP)
}

func (s *Server) cancelReservation(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	return s.Leases.CancelReservation(c.P, id, c.IP)
}

// --- APK ---

func (s *Server) listApks(c *Ctx) (any, error) {
	page, size, off, err := pageParams(c.R)
	if err != nil {
		return nil, err
	}
	items, total, err := s.Apks.List(c.R.URL.Query().Get("package"), off, size)
	if err != nil {
		return nil, err
	}
	return Page{Items: items, Total: total, Page: page, PageSize: size}, nil
}

func (s *Server) uploadApk(c *Ctx) (any, error) {
	c.R.Body = http.MaxBytesReader(c.W, c.R.Body, s.Apks.MaxSize()+(8<<20))
	mr, err := c.R.MultipartReader()
	if err != nil {
		return nil, errs.InvalidFile("需要 multipart/form-data 上传 file")
	}
	for {
		part, err := mr.NextPart()
		if err != nil {
			if asMaxBytes(err, new(*http.MaxBytesError)) {
				return nil, errs.InvalidFile("APK 超过 1 GB")
			}
			return nil, errs.InvalidFile("缺少 file")
		}
		if part.FormName() != "file" {
			continue
		}
		a, err := s.Apks.Upload(part)
		if err != nil {
			return nil, uploadErr(err)
		}
		c.AuditParams = fmt.Sprintf("apkId=%d package=%s version=%s sha256=%s reused=%v", a.ID, a.Package, a.VersionName, a.Sha256, a.Reused)
		return a, nil
	}
}

func (s *Server) deleteApk(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	c.AuditParams = fmt.Sprintf("apkId=%d", id)
	return s.Apks.Delete(id)
}

func (s *Server) batchInstall(c *Ctx) (any, error) {
	var in struct {
		DeviceIDs   []int64 `json:"deviceIds"`
		ApkID       int64   `json:"apkId"`
		Concurrency int     `json:"concurrency"`
		Reinstall   *bool   `json:"reinstall"`
	}
	if err := decode(c.R, &in); err != nil {
		return nil, err
	}
	re := true
	if in.Reinstall != nil {
		re = *in.Reinstall
	}
	id, err := s.Batch.Install(c.P, in.DeviceIDs, in.ApkID, in.Concurrency, re, c.IP)
	if err != nil {
		return nil, err
	}
	c.Status = http.StatusAccepted
	return map[string]any{"batchId": id}, nil
}

func (s *Server) getBatch(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	return s.Batch.Get(id)
}
