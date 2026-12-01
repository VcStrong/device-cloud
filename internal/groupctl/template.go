package groupctl

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/VcStrong/device-cloud/internal/errs"
	"github.com/VcStrong/device-cloud/internal/store"
)

type TemplateInput struct {
	Name       string    `json:"name"`
	Steps      []Step    `json:"steps"`
	Settings   *Settings `json:"settings"`
	RollbackTo int       `json:"rollbackTo"`
}

type TemplateVersion struct {
	Version   int       `json:"version"`
	Name      string    `json:"name"`
	CreatedBy string    `json:"createdBy"`
	CreatedAt time.Time `json:"createdAt"`
}

type Template struct {
	ID             int64             `json:"id"`
	Name           string            `json:"name"`
	CurrentVersion int               `json:"currentVersion"`
	Version        int               `json:"version"`
	Steps          []Step            `json:"steps"`
	Settings       Settings          `json:"settings"`
	CreatedBy      string            `json:"createdBy"`
	CreatedAt      time.Time         `json:"createdAt"`
	UpdatedAt      time.Time         `json:"updatedAt"`
	Deleted        bool              `json:"deleted,omitempty"`
	Versions       []TemplateVersion `json:"versions,omitempty"`
}

func (s *Service) CreateTemplate(by string, in TemplateInput) (*Template, error) {
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" {
		return nil, errs.BadRequest("模板名不能为空")
	}
	st, err := in.Settings.Normalized()
	if err != nil {
		return nil, err
	}
	if err := ValidateSteps(in.Steps, st); err != nil {
		return nil, err
	}
	now := store.Now()
	var id int64
	err = s.db.Tx(context.Background(), func(tx *sql.Tx) error {
		res, err := tx.Exec(`INSERT INTO templates(name,current_version,created_by,created_at,updated_at) VALUES(?,1,?,?,?)`, in.Name, by, now, now)
		if err != nil {
			return err
		}
		id, _ = res.LastInsertId()
		_, err = tx.Exec(`INSERT INTO template_versions(template_id,version,name,steps,settings,created_by,created_at) VALUES(?,1,?,?,?,?,?)`, id, in.Name, store.JSON(in.Steps), store.JSON(st), by, now)
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.GetTemplate(id, 0, false)
}

// UpdateTemplate 保存新版本；rollbackTo>0 时以该历史版本内容生成新版本（REQ-014）。
func (s *Service) UpdateTemplate(by string, id int64, in TemplateInput) (*Template, error) {
	cur, err := s.GetTemplate(id, 0, false)
	if err != nil {
		return nil, err
	}
	if cur.Deleted {
		return nil, errs.NotFound("模板不存在")
	}
	var name string
	var steps []Step
	var st Settings
	if in.RollbackTo > 0 {
		old, err := s.GetTemplate(id, in.RollbackTo, false)
		if err != nil {
			return nil, err
		}
		name, steps, st = old.Name, old.Steps, old.Settings
	} else {
		name = strings.TrimSpace(in.Name)
		if name == "" {
			name = cur.Name
		}
		steps = in.Steps
		if steps == nil {
			steps = cur.Steps
		}
		base := in.Settings
		if base == nil {
			base = &cur.Settings
		}
		if st, err = base.Normalized(); err != nil {
			return nil, err
		}
		if err := ValidateSteps(steps, st); err != nil {
			return nil, err
		}
	}
	now := store.Now()
	v := cur.CurrentVersion + 1
	err = s.db.Tx(context.Background(), func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO template_versions(template_id,version,name,steps,settings,created_by,created_at) VALUES(?,?,?,?,?,?,?)`, id, v, name, store.JSON(steps), store.JSON(st), by, now); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE templates SET name=?, current_version=?, updated_at=? WHERE id=?`, name, v, now, id)
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.GetTemplate(id, 0, false)
}

// GetTemplate version=0 取当前版本；includeDeleted 用于执行记录回看。
func (s *Service) GetTemplate(id int64, version int, withVersions bool) (*Template, error) {
	var t Template
	var c, u string
	var del sql.NullString
	err := s.db.QueryRow(`SELECT id,name,current_version,created_by,created_at,updated_at,deleted_at FROM templates WHERE id=?`, id).
		Scan(&t.ID, &t.Name, &t.CurrentVersion, &t.CreatedBy, &c, &u, &del)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errs.NotFound("模板不存在")
	}
	if err != nil {
		return nil, err
	}
	t.CreatedAt, t.UpdatedAt, t.Deleted = store.P(c), store.P(u), del.Valid
	if version <= 0 {
		version = t.CurrentVersion
	}
	var steps, settings, vname string
	err = s.db.QueryRow(`SELECT name,steps,settings FROM template_versions WHERE template_id=? AND version=?`, id, version).Scan(&vname, &steps, &settings)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errs.NotFound("模板版本 %d 不存在", version)
	}
	if err != nil {
		return nil, err
	}
	t.Version = version
	t.Name = vname
	t.Steps = []Step{}
	store.FromJSON(steps, &t.Steps)
	store.FromJSON(settings, &t.Settings)
	if withVersions {
		rows, err := s.db.Query(`SELECT version,name,created_by,created_at FROM template_versions WHERE template_id=? ORDER BY version DESC`, id)
		if err == nil {
			defer rows.Close()
			for rows.Next() {
				var v TemplateVersion
				var c string
				if rows.Scan(&v.Version, &v.Name, &v.CreatedBy, &c) == nil {
					v.CreatedAt = store.P(c)
					t.Versions = append(t.Versions, v)
				}
			}
		}
	}
	return &t, nil
}

func (s *Service) ListTemplates() ([]*Template, error) {
	rows, err := s.db.Query(`SELECT id FROM templates WHERE deleted_at IS NULL ORDER BY updated_at DESC`)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	out := []*Template{}
	for _, id := range ids {
		if t, err := s.GetTemplate(id, 0, false); err == nil {
			out = append(out, t)
		}
	}
	return out, nil
}

// DeleteTemplate 软删除：已有执行记录仍能看到当时的步骤（REQ-014）。
func (s *Service) DeleteTemplate(id int64) (*Template, error) {
	t, err := s.GetTemplate(id, 0, false)
	if err != nil || t.Deleted {
		return nil, errs.NotFound("模板不存在")
	}
	_, err = s.db.Exec(`UPDATE templates SET deleted_at=? WHERE id=?`, store.Now(), id)
	return t, err
}
