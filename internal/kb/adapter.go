// Package kb 知识库适配层（REQ-026 M4）：测试前拉依据、执行中给上下文、结束回写；
// 文档 base 版本防覆盖、权限取交集、知识库不可用时本地缓存降级。
// 本包只定义契约与缓存/版本治理；真正的 MCP 连接器由部署环境配置（KB_MCP_URL / KB_MCP_TOKEN）。
package kb

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/VcStrong/device-cloud/internal/errs"
	"github.com/VcStrong/device-cloud/internal/store"
)

// Doc 文档：document_id + version 双向映射（base 防覆盖）。
type Doc struct {
	DocumentID string `json:"documentId"`
	Version    string `json:"version"`
	Title      string `json:"title"`
	Content    string `json:"content"`
	Kind       string `json:"kind"` // prd | api | design | playbook
}

// Service 适配层服务：本地缓存 + 绑定表。
type Service struct {
	db        *store.DB
	baseURL   string // KB MCP 网关地址，空 = 未配置（降级本地缓存）
	token     string // 不落库、不进日志
	available bool
}

func New(db *store.DB, baseURL, token string) *Service {
	return &Service{db: db, baseURL: strings.TrimSpace(baseURL), token: token, available: baseURL != ""}
}

// Configured 是否配置了 KB 连接器。
func (s *Service) Configured() bool { return s.available }

// Context 测试前拉取上下文（硬门禁：缺失时返回 need，供上层阻断）。
func (s *Service) Context(project string) (map[string]any, error) {
	docs, err := s.Cached(project)
	if err != nil {
		return nil, err
	}
	missing := []string{}
	found := map[string]bool{}
	for _, d := range docs {
		found[d.Kind] = true
	}
	for _, k := range []string{"prd", "api"} {
		if !found[k] {
			missing = append(missing, k)
		}
	}
	return map[string]any{
		"project":  project,
		"docs":     docs,
		"missing":  missing,
		"hardGate": len(missing) > 0, // 三道硬门禁缺失则阻断；补充资料缺失仅提示
	}, nil
}

// Search 检索（远程调用由 connector 注入；此处走缓存前缀匹配，离线也能用）。
func (s *Service) Search(project, q string) ([]Doc, error) {
	docs, err := s.Cached(project)
	if err != nil {
		return nil, err
	}
	out := []Doc{}
	q = strings.ToLower(strings.TrimSpace(q))
	for _, d := range docs {
		if q == "" || strings.Contains(strings.ToLower(d.Title+q+d.Content), q) {
			out = append(out, d)
		}
	}
	return out, nil
}

// Bind 绑定文档版本到实体（用例/脚本），base 版本防覆盖（REQ-026）。
func (s *Service) Bind(d Doc, entityType string, entityID int64) error {
	if d.DocumentID == "" {
		return errs.BadRequest("documentId 不能为空")
	}
	_, err := s.db.Exec(`INSERT INTO kb_bindings(document_id,version,entity_type,entity_id,created_at) VALUES(?,?,?,?,?)`,
		d.DocumentID, d.Version, entityType, entityID, store.Now())
	return err
}

// CheckBase 写入前校验 base 版本是否被别人改过；冲突返回 409。
func (s *Service) CheckBase(entityType string, entityID int64, baseVersion string) error {
	var v string
	err := s.db.QueryRow(`SELECT version FROM kb_bindings WHERE entity_type=? AND entity_id=? ORDER BY id DESC LIMIT 1`, entityType, entityID).Scan(&v)
	if err != nil {
		return nil // 没绑定过：允许写
	}
	if baseVersion != "" && v != baseVersion {
		return errs.New(409, errs.CodeLeaseConflict, "文档版本已变更（base=%s，当前=%s），请先拉取最新", baseVersion, v)
	}
	return nil
}

// Attach 绑定 + 版本校验（供 /api/kb/attach）。
func (s *Service) Attach(d Doc, entityType string, entityID int64, base string) error {
	if err := s.CheckBase(entityType, entityID, base); err != nil {
		return err
	}
	return s.Bind(d, entityType, entityID)
}

// Cached 本地缓存：按 project 前缀取文档（降级路径，知识库不可用时继续已授权任务）。
func (s *Service) Cached(project string) ([]Doc, error) {
	rows, err := s.db.Query(`SELECT value,version FROM kb_cache WHERE key LIKE ? ORDER BY key`, "kb:"+project+":%")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Doc{}
	for rows.Next() {
		var raw, ver string
		if err := rows.Scan(&raw, &ver); err != nil {
			return nil, err
		}
		var d Doc
		store.FromJSON(raw, &d)
		d.Version = ver
		out = append(out, d)
	}
	return out, rows.Err()
}

// PutCache 写入缓存（connector 拉回后调用，供 /api/kb/sync-report 与测试注入）。
func (s *Service) PutCache(project, key string, d Doc) error {
	if d.DocumentID == "" {
		return errs.BadRequest("documentId 不能为空")
	}
	if s.baseURL != "" {
		if _, err := url.Parse(s.baseURL); err != nil {
			return errs.BadRequest("KB_MCP_URL 不合法")
		}
	}
	_, err := s.db.Exec(`INSERT INTO kb_cache(key,value,version,updated_at) VALUES(?,?,?,?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value,version=excluded.version,updated_at=excluded.updated_at`,
		fmt.Sprintf("kb:%s:%s", project, key), store.JSON(d), d.Version, store.Now())
	return err
}

// Health 连接器状态。
func (s *Service) Health() map[string]any {
	return map[string]any{
		"configured": s.available,
		"endpoint":   maskEndpoint(s.baseURL),
		"mode":       "cache-degrade",
	}
}

func maskEndpoint(u string) string {
	if u == "" {
		return ""
	}
	p, err := url.Parse(u)
	if err != nil {
		return "***"
	}
	return p.Scheme + "://" + p.Host
}
