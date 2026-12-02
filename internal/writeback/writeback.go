// Package writeback 报告回写禅道 / Jenkins（REQ-027 M4）。
// 出站走 netguard 客户端（SSRF 防护）；每次回写记 writeback_log；失败不影响 Run 成功。
package writeback

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/VcStrong/device-cloud/internal/errs"
	"github.com/VcStrong/device-cloud/internal/netguard"
	"github.com/VcStrong/device-cloud/internal/store"
)

type Target struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	URL  string `json:"url"`
	Kind string `json:"kind"` // zentao | jenkins
}

type Service struct {
	db     *store.DB
	client *http.Client
	targets []Target
}

func New(db *store.DB, allowPrivate bool, zentaoURL, jenkinsURL string) *Service {
	s := &Service{db: db, client: netguard.Client(allowPrivate, 10*time.Second)}
	if strings.TrimSpace(zentaoURL) != "" {
		s.targets = append(s.targets, Target{ID: "zentao", Name: "禅道", URL: strings.TrimRight(zentaoURL, "/"), Kind: "zentao"})
	}
	if strings.TrimSpace(jenkinsURL) != "" {
		s.targets = append(s.targets, Target{ID: "jenkins", Name: "Jenkins", URL: strings.TrimRight(jenkinsURL, "/"), Kind: "jenkins"})
	}
	return s
}

func (s *Service) Targets() []Target {
	if len(s.targets) == 0 {
		return []Target{}
	}
	return s.targets
}

// Send 回写一条 Run 结果到目标；记录日志（成功 / 失败都留痕）。
func (s *Service) Send(runID int64, targetID, title, detail string) error {
	var t Target
	found := false
	for _, x := range s.targets {
		if x.ID == targetID {
			t = x
			found = true
			break
		}
	}
	if !found {
		return errs.BadRequest("回写目标不存在：%s", targetID)
	}
	payload := map[string]any{"runId": runID, "title": title, "detail": detail, "kind": t.Kind, "at": time.Now().UTC().Format(time.RFC3339)}
	b, _ := json.Marshal(payload)
	url := t.URL
	switch t.Kind {
	case "zentao":
		url += "/api.php?m=bug&f=create"
	case "jenkins":
		url += "/job/device-cloud/buildWithParameters?RUN_ID=" + fmt.Sprint(runID)
	}
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		s.log(runID, targetID, url, "failed", err.Error())
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		s.log(runID, targetID, url, "failed", err.Error())
		return err
	}
	defer resp.Body.Close()
	status := "ok"
	if resp.StatusCode >= 400 {
		status = "failed"
	}
	s.log(runID, targetID, url, status, fmt.Sprintf("HTTP %d", resp.StatusCode))
	if status == "failed" {
		return errs.DeviceFailed("回写失败：对方返回 HTTP %d", resp.StatusCode)
	}
	return nil
}

func (s *Service) log(runID int64, targetID, url, status, detail string) {
	if s.db == nil {
		return
	}
	_, _ = s.db.Exec(`INSERT INTO writeback_log(run_id,target,url,status,detail,created_at) VALUES(?,?,?,?,?,?)`,
		runID, targetID, url, status, detail, store.Now())
}

func (s *Service) Logs(runID int64) ([]map[string]any, error) {
	rows, err := s.db.Query(`SELECT target,url,status,detail,created_at FROM writeback_log WHERE run_id=? ORDER BY id DESC`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var target, url, status, detail, at string
		if err := rows.Scan(&target, &url, &status, &detail, &at); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{"target": target, "url": url, "status": status, "detail": detail, "at": store.P(at)})
	}
	return out, rows.Err()
}
