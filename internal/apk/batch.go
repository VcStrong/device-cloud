package apk

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/VcStrong/device-cloud/internal/audit"
	"github.com/VcStrong/device-cloud/internal/auth"
	"github.com/VcStrong/device-cloud/internal/device"
	"github.com/VcStrong/device-cloud/internal/devops"
	"github.com/VcStrong/device-cloud/internal/errs"
	"github.com/VcStrong/device-cloud/internal/events"
	"github.com/VcStrong/device-cloud/internal/lease"
	"github.com/VcStrong/device-cloud/internal/store"
)

// 批量项状态。
const (
	ItemQueued     = "queued"
	ItemInstalling = "installing"
	ItemSuccess    = "success"
	ItemFailed     = "failed"
	ItemSkipped    = "skipped"
)

type Batch struct {
	ID         int64          `json:"id"`
	Type       string         `json:"type"`
	ApkID      int64          `json:"apkId"`
	Apk        *Apk           `json:"apk,omitempty"`
	Status     string         `json:"status"` // running | done
	CreatedBy  string         `json:"createdBy"`
	CreatedAt  time.Time      `json:"createdAt"`
	FinishedAt *time.Time     `json:"finishedAt"`
	Counts     map[string]int `json:"counts"`
	Items      []BatchItem    `json:"items"`
}

type BatchItem struct {
	DeviceID    int64     `json:"deviceId"`
	DeviceLabel string    `json:"deviceLabel"`
	Status      string    `json:"status"`
	Message     string    `json:"message"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

type BatchService struct {
	db     *store.DB
	lib    *Library
	dev    *device.Service
	leases *lease.Service
	ops    *devops.Service
	bus    *events.Bus
	audit  *audit.Service
	wg     sync.WaitGroup
}

func NewBatch(db *store.DB, lib *Library, dev *device.Service, leases *lease.Service, ops *devops.Service, bus *events.Bus, au *audit.Service) *BatchService {
	return &BatchService{db: db, lib: lib, dev: dev, leases: leases, ops: ops, bus: bus, audit: au}
}

// Install 批量安装：自动租约、并发上限、单台失败隔离（REQ-012）。
func (b *BatchService) Install(p *auth.Principal, deviceIDs []int64, apkID int64, concurrency int, reinstall bool, ip string) (int64, error) {
	if len(deviceIDs) == 0 {
		return 0, errs.BadRequest("deviceIds 不能为空")
	}
	if concurrency <= 0 {
		concurrency = 10
	}
	if concurrency > 30 {
		return 0, errs.BadRequest("concurrency 最大 30")
	}
	a, err := b.lib.Get(apkID)
	if err != nil {
		return 0, err
	}
	b.lib.Touch(apkID)
	now := store.Now()
	res, err := b.db.Exec(`INSERT INTO batch_ops(type,apk_id,status,created_by,created_at) VALUES('install',?,'running',?,?)`, apkID, p.HolderName(), now)
	if err != nil {
		return 0, err
	}
	id, _ := res.LastInsertId()
	seen := map[int64]bool{}
	var ids []int64
	for _, d := range deviceIDs {
		if seen[d] {
			continue
		}
		seen[d] = true
		ids = append(ids, d)
		_, _ = b.db.Exec(`INSERT INTO batch_op_items(batch_id,device_id,status,updated_at) VALUES(?,?,?,?)`, id, d, ItemQueued, now)
	}
	b.audit.Log(p, ip, "apk.batch_install", 0, fmt.Sprintf("batchId=%d apk=%s(%s) devices=%v", id, a.Package, a.VersionName, ids), "accepted")
	b.wg.Add(1)
	go func() {
		defer b.wg.Done()
		b.run(p, id, ids, a, concurrency, reinstall, ip)
	}()
	return id, nil
}

func (b *BatchService) setItem(batchID, deviceID int64, status, msg string) {
	_, _ = b.db.Exec(`UPDATE batch_op_items SET status=?, message=?, updated_at=? WHERE batch_id=? AND device_id=?`, status, msg, store.Now(), batchID, deviceID)
	b.bus.Publish("batch.progress", map[string]any{"batchId": batchID, "deviceId": deviceID, "status": status, "message": msg})
}

func (b *BatchService) run(p *auth.Principal, id int64, ids []int64, a *Apk, concurrency int, reinstall bool, ip string) {
	sem := make(chan struct{}, concurrency)
	var wg sync.WaitGroup
	for _, did := range ids {
		wg.Add(1)
		sem <- struct{}{}
		go func(did int64) {
			defer wg.Done()
			defer func() { <-sem }()
			defer func() {
				if r := recover(); r != nil {
					b.setItem(id, did, ItemFailed, fmt.Sprintf("内部错误：%v", r))
				}
			}()
			lr, err := b.leases.Acquire(p, []int64{did}, lease.AcquireOpts{Purpose: lease.PurposeBatch, TTL: 30 * time.Minute, RefID: id, IP: ip})
			if err != nil {
				e := errs.As(err)
				msg := "被占用，已跳过"
				if e.Code != errs.CodeLeaseConflict {
					msg = e.Msg + "，已跳过"
				}
				b.setItem(id, did, ItemSkipped, msg)
				return
			}
			l := lr.Granted[0]
			defer b.leases.ReleaseSystem(l.ID, lease.ReasonDone)
			b.setItem(id, did, ItemInstalling, "")
			_, err = b.ops.Install(context.Background(), did, a.Path, reinstall)
			if err != nil {
				b.setItem(id, did, ItemFailed, errs.As(err).Msg)
				b.audit.Log(p, ip, "apk.install", did, fmt.Sprintf("batchId=%d apk=%s", id, a.Package), "失败："+errs.As(err).Msg)
				return
			}
			b.setItem(id, did, ItemSuccess, "安装成功")
			b.audit.Log(p, ip, "apk.install", did, fmt.Sprintf("batchId=%d apk=%s", id, a.Package), "ok")
		}(did)
	}
	wg.Wait()
	_, _ = b.db.Exec(`UPDATE batch_ops SET status='done', finished_at=? WHERE id=?`, store.Now(), id)
	b.bus.Publish("batch.done", map[string]any{"batchId": id})
}

// Wait 测试用：等所有批量任务结束。
func (b *BatchService) Wait() { b.wg.Wait() }

func (b *BatchService) Get(id int64) (*Batch, error) {
	var x Batch
	var c string
	var fin sql.NullString
	err := b.db.QueryRow(`SELECT id,type,apk_id,status,created_by,created_at,finished_at FROM batch_ops WHERE id=?`, id).Scan(&x.ID, &x.Type, &x.ApkID, &x.Status, &x.CreatedBy, &c, &fin)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errs.NotFound("批量操作不存在")
	}
	if err != nil {
		return nil, err
	}
	x.CreatedAt, x.FinishedAt = store.P(c), store.PN(fin)
	x.Apk, _ = b.lib.Get(x.ApkID)
	x.Counts = map[string]int{}
	rows, err := b.db.Query(`SELECT i.device_id,i.status,i.message,i.updated_at,COALESCE(NULLIF(d.alias,''),NULLIF(d.model,''),d.serial,'') FROM batch_op_items i LEFT JOIN devices d ON d.id=i.device_id WHERE i.batch_id=? ORDER BY i.id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	x.Items = []BatchItem{}
	for rows.Next() {
		var it BatchItem
		var u string
		var label sql.NullString
		if rows.Scan(&it.DeviceID, &it.Status, &it.Message, &u, &label) == nil {
			it.UpdatedAt = store.P(u)
			it.DeviceLabel = label.String
			x.Items = append(x.Items, it)
			x.Counts[it.Status]++
		}
	}
	return &x, nil
}
