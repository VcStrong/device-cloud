package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/VcStrong/device-cloud/internal/errs"
)

const junitScript = `mkdir -p "$DC_ARTIFACT_DIR"; cat > "$DC_ARTIFACT_DIR/junit.xml" <<'X'
<testsuites><testsuite name="s"><testcase name="a"/><testcase name="b"><failure/></testcase><testcase name="c"><skipped/></testcase><testcase name="d"/></testsuite></testsuites>
X
echo "udid=$DC_UDID params=$DC_PARAMS appium=[$DC_APPIUM_URL]"; echo err >&2; exit 0`

type runJSON struct {
	ID      int64
	Status  string
	Message string
	Metrics struct {
		PassRate    float64
		FailedCases int
		DeviceCount int
		DurationSec int
		CasesTotal  int
	}
	Matrix struct {
		Models     []string
		OSVersions []string
		Cells      []struct {
			Model, OSVersion, Status string
			RunItemIDs               []int64
		}
	}
	Items []struct {
		ID          int64
		DeviceID    int64
		DeviceLabel string
		Attempt     int
		Latest      bool
		Status      string
		CasesTotal  int
		CasesFailed int
		FailedAt    *time.Time
		Message     string
		Artifacts   []struct {
			ID   int64
			Kind string
			Name string
			URL  string
		}
	}
}

func (e *env) run(id int64) runJSON {
	e.t.Helper()
	r := e.do("GET", fmt.Sprintf("/api/v1/runs/%d", id), e.member, nil)
	e.ok(r)
	var x runJSON
	r.into(e.t, &x)
	return x
}

func (e *env) waitRun(id int64, status string) runJSON {
	e.t.Helper()
	var x runJSON
	e.waitFor("run "+status, func() bool {
		x = e.run(id)
		return x.Status == status
	})
	return x
}

func (e *env) createJob(body map[string]any) int64 {
	e.t.Helper()
	r := e.do("POST", "/api/v1/jobs", e.admin, body)
	e.ok(r)
	return int64(r.m()["id"].(float64))
}

func (e *env) trigger(token string, jobID int64, body any) int64 {
	e.t.Helper()
	r := e.do("POST", fmt.Sprintf("/api/v1/jobs/%d/runs", jobID), token, body)
	e.ok(r)
	if r.Status != 202 {
		e.t.Fatal(r.Status)
	}
	return int64(r.m()["runId"].(float64))
}

// REQ-015 自动化任务、REQ-017 报告
func TestJobsAndRuns(t *testing.T) {
	e := newEnv(t)
	d1, d2 := e.deviceID("S1"), e.deviceID("S2")
	e.ok(e.do("PATCH", fmt.Sprintf("/api/v1/devices/%d", d1), e.admin, map[string]any{"tags": []string{"5G"}}))

	t.Run("任务 CRUD 与权限", func(t *testing.T) {
		body := map[string]any{"key": "crud", "name": "增删改", "command": "true", "match": map[string]any{"tags": []string{"5G"}}, "cron": "0 3 * * *"}
		e.fail(e.do("POST", "/api/v1/jobs", e.member, body), 403, errs.CodeForbidden)
		if !e.auditHas("denied:job.create", "403") {
			t.Fatal("member 建任务应写审计")
		}
		id := e.createJob(body)
		e.fail(e.do("POST", "/api/v1/jobs", e.admin, body), 409, errs.CodeBadRequest)
		e.fail(e.do("POST", "/api/v1/jobs", e.admin, map[string]any{"key": "bad cron", "name": "x", "command": "true"}), 400, errs.CodeBadRequest)
		e.fail(e.do("POST", "/api/v1/jobs", e.admin, map[string]any{"key": "k2", "name": "x", "command": "true", "cron": "nope"}), 400, errs.CodeBadRequest)
		e.fail(e.do("POST", "/api/v1/jobs", e.admin, map[string]any{"key": "k3", "name": "x", "command": "true", "priority": 9}), 400, errs.CodeBadRequest)
		e.fail(e.do("POST", "/api/v1/jobs", e.admin, map[string]any{"key": "k4", "name": "x", "command": "true", "workdir": "/no/such/dir"}), 400, errs.CodeBadRequest)
		r := e.do("GET", fmt.Sprintf("/api/v1/jobs/%d", id), e.member, nil)
		e.ok(r)
		if r.m()["nextRunAt"] == nil || r.m()["priority"].(float64) != 3 || r.m()["timeoutSec"].(float64) != 1800 {
			t.Fatal("cron 应注册、默认值应填上", string(r.Data))
		}
		r = e.do("PUT", fmt.Sprintf("/api/v1/jobs/%d", id), e.admin, map[string]any{"key": "crud", "name": "改名", "command": "true", "match": map[string]any{}})
		e.ok(r)
		if r.m()["name"] != "改名" || r.m()["nextRunAt"] != nil {
			t.Fatal(string(r.Data))
		}
		e.fail(e.do("PUT", fmt.Sprintf("/api/v1/jobs/%d", id), e.member, map[string]any{"key": "crud", "name": "x", "command": "true"}), 403, errs.CodeForbidden)
		e.fail(e.do("PUT", "/api/v1/jobs/999", e.admin, map[string]any{"key": "crud", "name": "x", "command": "true"}), 404, errs.CodeNotFound)
		r = e.do("GET", "/api/v1/jobs?pageSize=5", e.member, nil)
		e.ok(r)
		if r.m()["total"].(float64) != 1 {
			t.Fatal(string(r.Data))
		}
		e.fail(e.do("DELETE", fmt.Sprintf("/api/v1/jobs/%d", id), e.member, nil), 403, errs.CodeForbidden)
		e.ok(e.do("DELETE", fmt.Sprintf("/api/v1/jobs/%d", id), e.admin, nil))
		e.fail(e.do("GET", fmt.Sprintf("/api/v1/jobs/%d", id), e.member, nil), 404, errs.CodeNotFound)
		if !e.auditHas("job.create", "crud") || !e.auditHas("job.update", "crud") || !e.auditHas("job.delete", "id=") {
			t.Fatal("任务建 / 改 / 删应写审计")
		}
	})

	t.Run("触发：多台并行、JUnit 统计、证据、矩阵和指标一致", func(t *testing.T) {
		id := e.createJob(map[string]any{"key": "junit", "name": "JUnit", "command": junitScript, "match": map[string]any{}, "params": map[string]string{"env": "test"}})
		rid := e.trigger(e.member, id, map[string]any{"params": map[string]string{"env": "prod"}})
		x := e.waitRun(rid, "passed")
		if len(x.Items) != 2 || x.Metrics.DeviceCount != 2 || x.Metrics.CasesTotal != 8 || x.Metrics.FailedCases != 2 {
			t.Fatalf("%+v", x)
		}
		if x.Metrics.PassRate < 0.66 || x.Metrics.PassRate > 0.67 {
			t.Fatal(x.Metrics.PassRate)
		}
		if len(x.Matrix.Models) != 2 || len(x.Matrix.Cells) != 4 {
			t.Fatalf("%+v", x.Matrix)
		}
		pass := 0
		for _, c := range x.Matrix.Cells {
			if c.Status == "pass" {
				pass++
			}
		}
		if pass != 2 {
			t.Fatal("矩阵应和逐台结果一致", x.Matrix)
		}
		kinds := map[string]bool{}
		var stdoutURL string
		for _, a := range x.Items[0].Artifacts {
			kinds[a.Kind] = true
			if a.Name == "stdout.txt" {
				stdoutURL = a.URL
			}
		}
		if !kinds["stdout"] || !kinds["logcat"] || !kinds["junit"] {
			t.Fatal(kinds)
		}
		out := e.do("GET", stdoutURL, e.member, nil)
		if !strings.Contains(string(out.Raw), `params={"env":"prod"}`) || !strings.Contains(string(out.Raw), "udid=S") {
			t.Fatal(string(out.Raw))
		}
		if !e.auditHas("job.trigger", fmt.Sprintf("runId=%d", rid)) {
			t.Fatal("触发应写审计")
		}
		if e.getDev(d1).Status != "idle" {
			t.Fatal("跑完应释放租约")
		}
	})

	t.Run("失败重试：每次尝试都记下，失败截图", func(t *testing.T) {
		id := e.createJob(map[string]any{"key": "flaky", "name": "失败", "command": "exit 3", "retries": 1, "match": map[string]any{"deviceIds": []int64{d2}}})
		rid := e.trigger(e.member, id, nil)
		x := e.waitRun(rid, "failed")
		if len(x.Items) != 2 || x.Items[0].Attempt != 1 || x.Items[1].Attempt != 2 || !x.Items[1].Latest || x.Items[1].FailedAt == nil || x.Items[1].Message != "脚本退出码 3" {
			t.Fatalf("%+v", x.Items)
		}
		shot := false
		for _, a := range x.Items[0].Artifacts {
			if a.Name == "failure.png" {
				shot = true
			}
		}
		if !shot {
			t.Fatal("失败时要截图")
		}
		if x.Matrix.Cells[0].Status != "fail" {
			t.Fatal(x.Matrix)
		}
	})

	t.Run("设备被占用时排队，空出来自动开跑；维护设备不参加匹配", func(t *testing.T) {
		l := e.lease(e.admin, d1)
		id := e.createJob(map[string]any{"key": "queue", "name": "排队", "command": "true", "match": map[string]any{"tags": []string{"5G"}, "count": 1}})
		rid := e.trigger(e.member, id, nil)
		time.Sleep(2500 * time.Millisecond)
		if st := e.run(rid).Status; st != "queued" {
			t.Fatal(st)
		}
		e.ok(e.do("DELETE", fmt.Sprintf("/api/v1/leases/%d", l), e.admin, nil))
		e.waitRun(rid, "passed")

		e.ok(e.do("PATCH", fmt.Sprintf("/api/v1/devices/%d", d2), e.admin, map[string]any{"maintenance": true}))
		id2 := e.createJob(map[string]any{"key": "all", "name": "全部", "command": "true", "match": map[string]any{}})
		x := e.waitRun(e.trigger(e.member, id2, nil), "passed")
		if len(x.Items) != 1 || x.Items[0].DeviceID != d1 {
			t.Fatal("维护中的设备不参加匹配", x.Items)
		}
		e.ok(e.do("PATCH", fmt.Sprintf("/api/v1/devices/%d", d2), e.admin, map[string]any{"maintenance": false}))
		// 没有匹配的设备
		id3 := e.createJob(map[string]any{"key": "none", "name": "无", "command": "true", "match": map[string]any{"brands": []string{"Nokia"}}})
		x = e.waitRun(e.trigger(e.member, id3, nil), "failed")
		if x.Message != "没有匹配的设备" {
			t.Fatal(x.Message)
		}
	})

	t.Run("取消：10 秒内停掉进程、释放租约", func(t *testing.T) {
		id := e.createJob(map[string]any{"key": "long", "name": "长任务", "command": "sleep 60", "match": map[string]any{"deviceIds": []int64{d1}}})
		rid := e.trigger(e.member, id, nil)
		e.waitRun(rid, "running")
		e.waitFor("执行中", func() bool { return e.getDev(d1).Status == "running" })
		start := time.Now()
		r := e.do("POST", fmt.Sprintf("/api/v1/runs/%d/cancel", rid), e.member, nil)
		e.ok(r)
		if r.m()["status"] != "canceled" || time.Since(start) > 10*time.Second {
			t.Fatal(string(r.Data), time.Since(start))
		}
		e.waitFor("释放", func() bool { return e.getDev(d1).Status == "idle" })
		if e.run(rid).Items[0].Status != "cancel" {
			t.Fatal("item 应是 cancel")
		}
		e.fail(e.do("POST", "/api/v1/runs/999/cancel", e.member, nil), 404, errs.CodeNotFound)
	})

	t.Run("执行中手工不能租；反过来手工占着时任务排队", func(t *testing.T) {
		id := e.createJob(map[string]any{"key": "busy", "name": "占用", "command": "sleep 5", "match": map[string]any{"deviceIds": []int64{d2}}})
		rid := e.trigger(e.member, id, nil)
		e.waitFor("执行中", func() bool { return e.getDev(d2).Status == "running" })
		r := e.do("POST", "/api/v1/leases", e.member, map[string]any{"deviceIds": []int64{d2}, "purpose": "manual"})
		e.fail(r, 409, errs.CodeLeaseConflict)
		if !strings.Contains(r.Msg, "自动化任务") {
			t.Fatal(r.Msg)
		}
		e.do("POST", fmt.Sprintf("/api/v1/runs/%d/cancel", rid), e.member, nil)
	})

	t.Run("Run 列表与筛选", func(t *testing.T) {
		r := e.do("GET", "/api/v1/runs?status=passed&pageSize=100", e.member, nil)
		e.ok(r)
		if r.m()["total"].(float64) < 3 {
			t.Fatal(string(r.Data))
		}
		r = e.do("GET", "/api/v1/runs?status=canceled", e.member, nil)
		if r.m()["total"].(float64) < 1 {
			t.Fatal(string(r.Data))
		}
		r = e.do("GET", "/api/v1/runs?to=2000-01-01T00:00:00Z", e.member, nil)
		if r.m()["total"].(float64) != 0 {
			t.Fatal(string(r.Data))
		}
		e.fail(e.do("GET", "/api/v1/runs?status=bad", e.member, nil), 400, errs.CodeBadRequest)
		e.fail(e.do("GET", "/api/v1/runs/999", e.member, nil), 404, errs.CodeNotFound)
		e.fail(e.do("POST", "/api/v1/jobs/999/runs", e.member, nil), 404, errs.CodeNotFound)
	})
}

// REQ-016 CI Webhook
func TestCIHook(t *testing.T) {
	e := newEnv(t)
	r := e.do("POST", "/api/v1/tokens", e.admin, map[string]any{"name": "jenkins"})
	ci := r.m()["token"].(string)
	e.createJob(map[string]any{"key": "ci-smoke", "name": "CI 冒烟", "command": "echo $DC_PARAMS", "match": map[string]any{"count": 1}})

	var mu sync.Mutex
	var got []map[string]any
	fails := 1
	cb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if fails > 0 { // 第一次失败，验证重试
			fails--
			w.WriteHeader(500)
			return
		}
		b, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		got = append(got, m)
	}))
	defer cb.Close()

	t.Run("合法 Token + jobKey 返回 202 和 runId，结束后回调（失败重试）", func(t *testing.T) {
		r := e.do("POST", "/api/v1/hooks/ci", ci, map[string]any{"jobKey": "ci-smoke", "buildNo": "#42", "params": map[string]string{"branch": "main"}, "callbackUrl": cb.URL})
		e.ok(r)
		if r.Status != 202 || r.m()["runId"] == nil || !strings.Contains(r.m()["reportUrl"].(string), "/api/v1/runs/") {
			t.Fatal(r.Status, string(r.Data))
		}
		rid := int64(r.m()["runId"].(float64))
		x := e.waitRun(rid, "passed")
		_ = x
		e.waitFor("回调", func() bool {
			mu.Lock()
			defer mu.Unlock()
			return len(got) == 1
		})
		mu.Lock()
		if got[0]["status"] != "passed" || got[0]["buildNo"] != "#42" || got[0]["jobKey"] != "ci-smoke" {
			t.Fatal(got[0])
		}
		mu.Unlock()
		r = e.do("GET", fmt.Sprintf("/api/v1/runs/%d", rid), ci, nil)
		e.ok(r)
		if r.m()["trigger"] != "ci" {
			t.Fatal(string(r.Data))
		}
	})
	t.Run("Token 不对 401；jobKey 不存在 404；缺 jobKey 400", func(t *testing.T) {
		e.fail(e.do("POST", "/api/v1/hooks/ci", "dct_wrong", map[string]any{"jobKey": "ci-smoke"}), 401, errs.CodeUnauthorized)
		e.fail(e.do("POST", "/api/v1/hooks/ci", "", map[string]any{"jobKey": "ci-smoke"}), 401, errs.CodeUnauthorized)
		e.fail(e.do("POST", "/api/v1/hooks/ci", ci, map[string]any{"jobKey": "nope"}), 404, errs.CodeNotFound)
		e.fail(e.do("POST", "/api/v1/hooks/ci", ci, map[string]any{}), 400, errs.CodeBadRequest)
	})
	t.Run("apkUrl：下载存库后执行；下载失败 Run 标失败「APK 下载失败」", func(t *testing.T) {
		apkSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/ok.apk" {
				_, _ = w.Write(apkBytes())
				return
			}
			w.WriteHeader(404)
		}))
		defer apkSrv.Close()
		r := e.do("POST", "/api/v1/hooks/ci", ci, map[string]any{"jobKey": "ci-smoke", "apkUrl": apkSrv.URL + "/ok.apk"})
		e.ok(r)
		x := e.waitRun(int64(r.m()["runId"].(float64)), "passed")
		_ = x
		if !e.fake.Called("install ") {
			t.Fatal("应先装包")
		}
		var n int
		_ = e.srv.DB.QueryRow(`SELECT COUNT(*) FROM apks WHERE package='com.ci.app'`).Scan(&n)
		if n != 1 {
			t.Fatal("APK 应存进库")
		}
		r = e.do("POST", "/api/v1/hooks/ci", ci, map[string]any{"jobKey": "ci-smoke", "apkUrl": apkSrv.URL + "/missing.apk"})
		e.ok(r)
		x = e.waitRun(int64(r.m()["runId"].(float64)), "failed")
		if !strings.HasPrefix(x.Message, "APK 下载失败") {
			t.Fatal(x.Message)
		}
	})
}
