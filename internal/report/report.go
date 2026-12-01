package report

import (
	"database/sql"
	"errors"
	"sort"
	"time"

	"github.com/VcStrong/device-cloud/internal/errs"
	"github.com/VcStrong/device-cloud/internal/store"
)

// RunReport Run 详情与报告：指标、兼容性矩阵、逐台结果、证据（REQ-017）。
type RunReport struct {
	ID         int64             `json:"id"`
	JobID      int64             `json:"jobId"`
	JobName    string            `json:"jobName"`
	Trigger    string            `json:"trigger"`
	BuildNo    string            `json:"buildNo"`
	Status     string            `json:"status"`
	Message    string            `json:"message"`
	Params     map[string]string `json:"params"`
	ApkID      int64             `json:"apkId"`
	QueuedAt   time.Time         `json:"queuedAt"`
	StartedAt  *time.Time        `json:"startedAt"`
	FinishedAt *time.Time        `json:"finishedAt"`
	Metrics    Metrics           `json:"metrics"`
	Matrix     Matrix            `json:"matrix"`
	Items      []Item            `json:"items"`
}

type Metrics struct {
	PassRate    float64 `json:"passRate"`
	FailedCases int     `json:"failedCases"`
	DeviceCount int     `json:"deviceCount"`
	DurationSec int     `json:"durationSec"`
	CasesTotal  int     `json:"casesTotal"`
	Passed      int     `json:"passed"`
	Failed      int     `json:"failed"`
}

type Matrix struct {
	Models     []string `json:"models"`
	OSVersions []string `json:"osVersions"`
	Cells      []Cell   `json:"cells"`
}

type Cell struct {
	Model      string  `json:"model"`
	OSVersion  string  `json:"osVersion"`
	Status     string  `json:"status"` // pass | fail | skip | blocked | none
	RunItemIDs []int64 `json:"runItemIds"`
}

type Item struct {
	ID               int64       `json:"id"`
	Slot             int         `json:"slot"`
	DeviceID         int64       `json:"deviceId"`
	DeviceLabel      string      `json:"deviceLabel"`
	Model            string      `json:"model"`
	OSVersion        string      `json:"osVersion"`
	Attempt          int         `json:"attempt"`
	Latest           bool        `json:"latest"`
	Status           string      `json:"status"`
	CasesTotal       int         `json:"casesTotal"`
	CasesFailed      int         `json:"casesFailed"`
	CasesSkipped     int         `json:"casesSkipped"`
	ExitCode         *int        `json:"exitCode"`
	StartedAt        *time.Time  `json:"startedAt"`
	FinishedAt       *time.Time  `json:"finishedAt"`
	FailedAt         *time.Time  `json:"failedAt"`
	Message          string      `json:"message"`
	Artifacts        []*Artifact `json:"artifacts"`
	ArtifactsExpired bool        `json:"artifactsExpired"`
}

type Builder struct {
	db   *store.DB
	arts *Artifacts
}

func NewBuilder(db *store.DB, arts *Artifacts) *Builder { return &Builder{db: db, arts: arts} }

func (b *Builder) Run(id int64) (*RunReport, error) {
	var r RunReport
	var params, q string
	var st, fin sql.NullString
	err := b.db.QueryRow(`SELECT id,job_id,job_name,trigger,build_no,status,message,params,apk_id,queued_at,started_at,finished_at FROM runs WHERE id=?`, id).
		Scan(&r.ID, &r.JobID, &r.JobName, &r.Trigger, &r.BuildNo, &r.Status, &r.Message, &params, &r.ApkID, &q, &st, &fin)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errs.NotFound("Run 不存在")
	}
	if err != nil {
		return nil, err
	}
	r.Params = map[string]string{}
	store.FromJSON(params, &r.Params)
	r.QueuedAt, r.StartedAt, r.FinishedAt = store.P(q), store.PN(st), store.PN(fin)

	rows, err := b.db.Query(`SELECT i.id,i.slot,i.device_id,i.attempt,i.status,i.cases_total,i.cases_failed,i.cases_skipped,i.exit_code,i.started_at,i.finished_at,i.failed_at,i.message,
		COALESCE(NULLIF(d.alias,''),NULLIF(d.model,''),d.serial,''),COALESCE(d.model,''),COALESCE(d.android_version,''),
		i.attempt=(SELECT MAX(attempt) FROM run_items j WHERE j.run_id=i.run_id AND j.slot=i.slot)
		FROM run_items i LEFT JOIN devices d ON d.id=i.device_id WHERE i.run_id=? ORDER BY i.slot, i.attempt`, id)
	if err != nil {
		return nil, err
	}
	r.Items = []Item{}
	for rows.Next() {
		var it Item
		var exit sql.NullInt64
		var s1, f1, fa sql.NullString
		var label, model, osv sql.NullString
		var latest bool
		if err := rows.Scan(&it.ID, &it.Slot, &it.DeviceID, &it.Attempt, &it.Status, &it.CasesTotal, &it.CasesFailed, &it.CasesSkipped, &exit, &s1, &f1, &fa, &it.Message, &label, &model, &osv, &latest); err != nil {
			rows.Close()
			return nil, err
		}
		if exit.Valid {
			v := int(exit.Int64)
			it.ExitCode = &v
		}
		it.StartedAt, it.FinishedAt, it.FailedAt = store.PN(s1), store.PN(f1), store.PN(fa)
		it.DeviceLabel, it.Model, it.OSVersion, it.Latest = label.String, model.String, osv.String, latest
		r.Items = append(r.Items, it)
	}
	rows.Close()
	for i := range r.Items {
		r.Items[i].Artifacts = b.arts.ByOwner("run_item", r.Items[i].ID)
		for _, a := range r.Items[i].Artifacts {
			if a.Expired {
				r.Items[i].ArtifactsExpired = true
			}
		}
	}
	b.aggregate(&r)
	return &r, nil
}

// aggregate 指标和兼容性矩阵按每个槽位的最后一次尝试计算，和逐台结果一致（REQ-017）。
func (b *Builder) aggregate(r *RunReport) {
	devices := map[int64]bool{}
	var passed, failed, finished, cases, casesFailed, casesSkipped int
	type key struct{ m, o string }
	cells := map[key]*Cell{}
	models, oses := map[string]bool{}, map[string]bool{}
	anyJUnit := false
	for _, it := range r.Items {
		if it.Latest && it.CasesTotal > 0 {
			anyJUnit = true
		}
	}
	for _, it := range r.Items {
		if !it.Latest {
			continue
		}
		if it.DeviceID > 0 {
			devices[it.DeviceID] = true
		}
		switch it.Status {
		case "pass":
			passed++
			finished++
		case "fail":
			failed++
			finished++
		case "skip", "blocked", "cancel":
			finished++
		}
		if anyJUnit {
			// 按用例统计；失败但没有失败用例（脚本崩溃 / 没产出 JUnit / 退出码非 0）的设备记 1 个失败用例，
			// 保证指标卡和矩阵、逐台结果一致（REQ-017）
			cases += it.CasesTotal
			casesFailed += it.CasesFailed
			casesSkipped += it.CasesSkipped
			if it.Status == "fail" && it.CasesFailed == 0 {
				cases++
				casesFailed++
			}
		}
		if it.DeviceID == 0 || it.Model == "" {
			continue
		}
		models[it.Model] = true
		oses[it.OSVersion] = true
		k := key{it.Model, it.OSVersion}
		c := cells[k]
		if c == nil {
			c = &Cell{Model: it.Model, OSVersion: it.OSVersion, Status: "none"}
			cells[k] = c
		}
		c.RunItemIDs = append(c.RunItemIDs, it.ID)
		c.Status = worse(c.Status, cellStatus(it.Status))
	}
	m := Metrics{DeviceCount: len(devices), Passed: passed, Failed: failed, CasesTotal: cases}
	if anyJUnit {
		m.FailedCases = casesFailed
		if denom := cases - casesSkipped; denom > 0 {
			m.PassRate = round4(float64(denom-casesFailed) / float64(denom))
		}
	} else {
		m.FailedCases = failed
		if finished > 0 {
			m.PassRate = round4(float64(passed) / float64(finished))
		}
	}
	if r.StartedAt != nil {
		end := time.Now()
		if r.FinishedAt != nil {
			end = *r.FinishedAt
		}
		m.DurationSec = int(end.Sub(*r.StartedAt).Seconds())
	}
	r.Metrics = m
	r.Matrix = Matrix{Models: keys(models), OSVersions: keys(oses), Cells: []Cell{}}
	for _, mo := range r.Matrix.Models {
		for _, o := range r.Matrix.OSVersions {
			if c := cells[key{mo, o}]; c != nil {
				r.Matrix.Cells = append(r.Matrix.Cells, *c)
			} else {
				r.Matrix.Cells = append(r.Matrix.Cells, Cell{Model: mo, OSVersion: o, Status: "none", RunItemIDs: []int64{}})
			}
		}
	}
}

func cellStatus(item string) string {
	switch item {
	case "pass":
		return "pass"
	case "fail":
		return "fail"
	case "skip", "cancel":
		return "skip"
	case "blocked":
		return "blocked"
	}
	return "none" // queued / running：灰
}

var rank = map[string]int{"none": 0, "pass": 1, "skip": 2, "blocked": 3, "fail": 4}

func worse(a, b string) string {
	if a == "none" {
		return b
	}
	if b == "none" {
		return a
	}
	if rank[b] > rank[a] {
		return b
	}
	return a
}

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func round4(v float64) float64 { return float64(int(v*10000+0.5)) / 10000 }
