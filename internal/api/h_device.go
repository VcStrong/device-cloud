package api

import (
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/VcStrong/device-cloud/internal/apk"
	"github.com/VcStrong/device-cloud/internal/auth"
	"github.com/VcStrong/device-cloud/internal/device"
	"github.com/VcStrong/device-cloud/internal/devops"
	"github.com/VcStrong/device-cloud/internal/errs"
)

func (s *Server) listDevices(c *Ctx) (any, error) {
	page, size, off, err := pageParams(c.R)
	if err != nil {
		return nil, err
	}
	q := c.R.URL.Query()
	f := device.Filter{Status: q.Get("status"), Brand: q.Get("brand"), AndroidVersion: q.Get("androidVersion"), Tag: q.Get("tag"), Q: strings.TrimSpace(q.Get("q"))}
	if f.Status != "" {
		if _, ok := device.StatusText[f.Status]; !ok {
			return nil, errs.BadRequest("status 不合法")
		}
	}
	if f.GroupID, err = queryInt(c.R, "groupId"); err != nil {
		return nil, err
	}
	items, total, err := s.Devices.List(f, off, size)
	if err != nil {
		return nil, err
	}
	maskSerials(c.P, items)
	return Page{Items: items, Total: total, Page: page, PageSize: size}, nil
}

func (s *Server) getDevice(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	d, err := s.Devices.Get(id)
	if err != nil {
		return nil, err
	}
	maskSerials(c.P, []*device.Device{d})
	return d, nil
}

// maskSerials 非设备管理员隐藏完整 serial / adbSerial（REQ-021 标识脱敏）。
func maskSerials(p *auth.Principal, items []*device.Device) {
	if p != nil && auth.CanSeeSerial(p.Role) {
		return
	}
	for _, it := range items {
		if it == nil {
			continue
		}
		it.Serial = auth.MaskSerial(it.Serial)
		it.AdbSerial = auth.MaskSerial(it.AdbSerial)
	}
}

func (s *Server) patchDevice(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	c.DeviceID = id
	var p device.Patch
	if err := decode(c.R, &p); err != nil {
		return nil, err
	}
	b, _ := json.Marshal(p)
	c.AuditParams = string(b)
	if p.Maintenance != nil {
		c.AuditAction = "device.maintenance"
	}
	return s.Devices.Update(c.R.Context(), id, p, c.P.IsAdmin())
}

func (s *Server) snapshot(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	w, err := queryInt(c.R, "w")
	if err != nil {
		return nil, err
	}
	if _, err := s.Devices.Get(id); err != nil {
		return nil, err
	}
	jpg, err := s.Devices.Snapshot(c.R.Context(), id, int(w))
	if err != nil {
		return nil, err
	}
	c.written = true
	c.W.Header().Set("Content-Type", "image/jpeg")
	c.W.Header().Set("Cache-Control", "private, max-age=5")
	_, _ = c.W.Write(jpg)
	return nil, nil
}

func (s *Server) screenshot(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	c.DeviceID = id
	if _, err := s.leaseFor(c, id); err != nil {
		return nil, err
	}
	return s.Stream.Screenshot(c.R.Context(), id)
}

func (s *Server) recording(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	c.DeviceID = id
	var in struct {
		Action string `json:"action"`
	}
	if err := decode(c.R, &in); err != nil {
		return nil, err
	}
	c.AuditParams = "action=" + in.Action
	l, err := s.leaseFor(c, id)
	if err != nil {
		return nil, err
	}
	switch in.Action {
	case "start":
		return s.Stream.StartRecording(id, l.ID)
	case "stop":
		return s.Stream.StopRecording(id, l.ID)
	}
	return nil, errs.BadRequest("action 只能是 start 或 stop")
}

func (s *Server) recordingState(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	return s.Stream.Recording(id), nil
}

func (s *Server) listApps(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	return s.Ops.Apps(c.R.Context(), id)
}

// appAction multipart：action / package / apkId / file（≤1 GB）（REQ-011）。
func (s *Server) appAction(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	c.DeviceID = id
	if _, err := s.leaseFor(c, id); err != nil {
		return nil, err
	}
	fields := map[string]string{}
	var uploaded *apk.Apk
	ct := c.R.Header.Get("Content-Type")
	mt, _, _ := mime.ParseMediaType(ct)
	switch mt {
	case "multipart/form-data":
		c.R.Body = http.MaxBytesReader(c.W, c.R.Body, s.Apks.MaxSize()+(8<<20))
		mr, err := c.R.MultipartReader()
		if err != nil {
			return nil, errs.BadRequest("multipart 格式错误")
		}
		for {
			part, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, uploadErr(err)
			}
			if part.FormName() == "file" {
				uploaded, err = s.Apks.Upload(part)
				if err != nil {
					return nil, uploadErr(err)
				}
				continue
			}
			b, _ := io.ReadAll(io.LimitReader(part, 4096))
			fields[part.FormName()] = strings.TrimSpace(string(b))
		}
	case "application/json":
		var in map[string]any
		if err := decode(c.R, &in); err != nil {
			return nil, err
		}
		for k, v := range in {
			fields[k] = fmt.Sprint(v)
		}
	default:
		if err := c.R.ParseForm(); err == nil {
			for k := range c.R.PostForm {
				fields[k] = c.R.PostForm.Get(k)
			}
		}
	}
	action, pkg := fields["action"], fields["package"]
	c.AuditAction = "app." + action
	c.AuditParams = "package=" + pkg
	switch action {
	case "install":
		a := uploaded
		if a == nil {
			apkID, _ := strconv.ParseInt(fields["apkId"], 10, 64)
			if apkID <= 0 {
				return nil, errs.BadRequest("install 需要上传 file 或指定 apkId")
			}
			if a, err = s.Apks.Get(apkID); err != nil {
				return nil, err
			}
		}
		c.AuditParams = fmt.Sprintf("apkId=%d package=%s version=%s", a.ID, a.Package, a.VersionName)
		out, err := s.Ops.Install(c.R.Context(), id, a.Path, true)
		if err != nil {
			return nil, err
		}
		return map[string]any{"action": action, "apk": a, "output": strings.TrimSpace(out)}, nil
	case "uninstall", "clear", "start", "stop":
		out, err := s.Ops.AppAction(c.R.Context(), id, action, pkg)
		if err != nil {
			return nil, err
		}
		return map[string]any{"action": action, "package": pkg, "output": out}, nil
	}
	c.AuditAction = "app.action"
	return nil, errs.BadRequest("action 只能是 install / uninstall / clear / start / stop")
}

func uploadErr(err error) error {
	var mbe *http.MaxBytesError
	if ok := asMaxBytes(err, &mbe); ok {
		return errs.InvalidFile("文件超过 1 GB")
	}
	if e := errs.As(err); e.Code != errs.CodeInternal {
		return e
	}
	return errs.InvalidFile("上传失败：%v", err)
}

func asMaxBytes(err error, target **http.MaxBytesError) bool {
	for err != nil {
		if m, ok := err.(*http.MaxBytesError); ok {
			*target = m
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return strings.Contains(err.Error(), "request body too large")
		}
		err = u.Unwrap()
	}
	return false
}

func (s *Server) files(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	q := c.R.URL.Query()
	p := q.Get("path")
	if p == "" {
		return nil, errs.BadRequest("path 必填")
	}
	if dl, _ := strconv.ParseBool(q.Get("download")); dl {
		c.DeviceID = id
		c.AuditAction = "file.download"
		c.AuditParams = "path=" + p
		local, err := s.Ops.Pull(c.R.Context(), id, p)
		if err != nil {
			return nil, err
		}
		defer os.Remove(local)
		f, err := os.Open(local)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		st, _ := f.Stat()
		c.written = true
		c.W.Header().Set("Content-Type", "application/octet-stream")
		c.W.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(p)}))
		http.ServeContent(c.W, c.R, path.Base(p), st.ModTime(), f)
		return nil, nil
	}
	entries, err := s.Ops.ListDir(c.R.Context(), id, p)
	if err != nil {
		return nil, err
	}
	sp, _ := devops.SafePath(p)
	return map[string]any{"path": sp, "items": entries}, nil
}

func (s *Server) uploadFile(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	c.DeviceID = id
	if _, err := s.leaseFor(c, id); err != nil {
		return nil, err
	}
	c.R.Body = http.MaxBytesReader(c.W, c.R.Body, (1<<30)+(8<<20))
	mr, err := c.R.MultipartReader()
	if err != nil {
		return nil, errs.BadRequest("需要 multipart/form-data")
	}
	var dst, name, tmp string
	defer func() {
		if tmp != "" {
			os.Remove(tmp)
		}
	}()
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, uploadErr(err)
		}
		switch part.FormName() {
		case "path":
			b, _ := io.ReadAll(io.LimitReader(part, 4096))
			dst = strings.TrimSpace(string(b))
		case "file":
			name = filepath.Base(part.FileName())
			f, err := os.CreateTemp(s.Cfg.Path("tmp"), "upload-*")
			if err != nil {
				return nil, err
			}
			tmp = f.Name()
			_, err = io.Copy(f, part)
			f.Close()
			if err != nil {
				return nil, uploadErr(err)
			}
		}
	}
	if tmp == "" {
		return nil, errs.BadRequest("缺少 file")
	}
	if dst == "" {
		dst = "/sdcard/Download/"
	}
	c.AuditParams = fmt.Sprintf("path=%s name=%s", dst, name)
	if strings.HasSuffix(dst, "/") {
		dst += name
	}
	final, err := s.Ops.Push(c.R.Context(), id, tmp, dst, name)
	if err != nil {
		return nil, err
	}
	c.AuditParams = "path=" + final
	return map[string]any{"path": final, "name": name}, nil
}

func (s *Server) shell(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	c.DeviceID = id
	var in struct {
		Cmd string `json:"cmd"`
	}
	if err := decode(c.R, &in); err != nil {
		return nil, err
	}
	c.AuditParams = in.Cmd // 含命令原文（REQ-011）
	if _, err := s.leaseFor(c, id); err != nil {
		return nil, err
	}
	return s.Ops.Shell(c.R.Context(), id, in.Cmd)
}

func (s *Server) perf(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	m, err := queryInt(c.R, "minutes")
	if err != nil {
		return nil, err
	}
	if m > 1440 {
		return nil, errs.BadRequest("minutes 最大 1440")
	}
	return s.Ops.Perf(id, int(m))
}

// --- groups ---

func (s *Server) listGroups(c *Ctx) (any, error) { return s.Devices.Groups() }

func (s *Server) createGroup(c *Ctx) (any, error) {
	var in struct {
		Name string `json:"name"`
	}
	if err := decode(c.R, &in); err != nil {
		return nil, err
	}
	c.AuditParams = "name=" + in.Name
	return s.Devices.CreateGroup(in.Name)
}

func (s *Server) renameGroup(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	var in struct {
		Name string `json:"name"`
	}
	if err := decode(c.R, &in); err != nil {
		return nil, err
	}
	c.AuditParams = fmt.Sprintf("id=%d name=%s", id, in.Name)
	return s.Devices.RenameGroup(id, in.Name)
}

func (s *Server) deleteGroup(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	c.AuditParams = fmt.Sprintf("id=%d", id)
	return map[string]any{"id": id}, s.Devices.DeleteGroup(id)
}

var _ = time.Now
