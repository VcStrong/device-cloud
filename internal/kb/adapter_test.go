package kb

import (
	"testing"

	"github.com/VcStrong/device-cloud/internal/store"
)

func newSvc(t *testing.T) *Service {
	t.Helper()
	return New(&store.DB{}, "", "") // 不可用连接器：仅测试缓存 / 版本治理
}

func TestCacheAndContext(t *testing.T) {
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	s := New(db, "", "")
	if s.Configured() {
		t.Fatal("未配置连接器应为 false")
	}
	if err := s.PutCache("p1", "prd", Doc{DocumentID: "d1", Version: "3", Kind: "prd", Title: "支付流程", Content: "回归 20 条"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutCache("p1", "api", Doc{DocumentID: "d2", Version: "1", Kind: "api", Title: "支付接口"}); err != nil {
		t.Fatal(err)
	}
	ctx, err := s.Context("p1")
	if err != nil {
		t.Fatal(err)
	}
	if ctx["hardGate"].(bool) {
		t.Fatalf("prd+api 齐全不应硬门禁阻断：%v", ctx)
	}
	docs, _ := s.Search("p1", "支付")
	if len(docs) != 2 {
		t.Fatalf("搜索应命中 2 篇，实际 %d", len(docs))
	}
	ctx2, _ := s.Context("empty-project")
	if !ctx2["hardGate"].(bool) {
		t.Fatal("缺 prd/api 应硬门禁阻断")
	}
}

func TestBindAndBase(t *testing.T) {
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	s := New(db, "", "")
	if err := s.Attach(Doc{DocumentID: "doc1", Version: "v2"}, "job", 7, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.CheckBase("job", 7, "v2"); err != nil {
		t.Fatalf("base 一致应通过：%v", err)
	}
	if err := s.CheckBase("job", 7, "v1"); err == nil {
		t.Fatal("base 不一致应报版本冲突")
	}
}

func TestHealth(t *testing.T) {
	if !newSvc(t).Configured() {
		h := New(nil, "", "").Health()
		if h["configured"].(bool) {
			t.Fatal("未配置应为 false")
		}
	}
}
