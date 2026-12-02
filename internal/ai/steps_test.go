package ai

import "testing"

func TestGenerate(t *testing.T) {
	prompt := "点击(0.5,0.3)\n等待2秒\n输入“测试123”\n返回\n截图\n滑动(0.2,0.8,0.2,0.3)"
	r, err := Generate(prompt)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Steps) != 6 {
		t.Fatalf("期望 6 步，实际 %d：%v", len(r.Steps), r.Steps)
	}
	if r.Steps[0].Type != "tap" || *r.Steps[0].X != 0.5 {
		t.Fatalf("首步解析错误：%+v", r.Steps[0])
	}
	if r.Steps[1].Type != "wait" || r.Steps[1].DurationMs != 2000 {
		t.Fatalf("等待解析错误：%+v", r.Steps[1])
	}
	if r.Steps[2].Type != "text" || r.Steps[2].Text != "测试123" {
		t.Fatalf("输入解析错误：%+v", r.Steps[2])
	}
	if r.Steps[3].Type != "key" || r.Steps[3].Key != "back" {
		t.Fatalf("返回解析错误：%+v", r.Steps[3])
	}
	if !r.NeedConfirm {
		t.Fatal("AI 生成必须人工确认")
	}
}

func TestGenerateUnknown(t *testing.T) {
	r, err := Generate("点击(0.1,0.2)\n做一些无法识别的操作")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Unknown) != 1 {
		t.Fatalf("应记录 1 条未识别：%v", r.Unknown)
	}
}

func TestGenerateEmpty(t *testing.T) {
	if _, err := Generate("hello"); err == nil {
		t.Fatal("空结果应报错")
	}
}

func TestCluster(t *testing.T) {
	out := Cluster([]ClusterItem{
		{DeviceLabel: "Pixel", OSVersion: "14", Message: "按钮 12 点击无响应"},
		{DeviceLabel: "小米", OSVersion: "15", Message: "按钮 34 点击无响应"},
		{DeviceLabel: "OPPO", OSVersion: "11", Message: "超时"},
	})
	if len(out) != 2 {
		t.Fatalf("期望 2 组，实际 %d：%v", len(out), out)
	}
}
