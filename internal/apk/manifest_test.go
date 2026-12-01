package apk

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/VcStrong/device-cloud/internal/apk/apktest"
)

func TestParseAPK(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.apk")
	_ = os.WriteFile(p, apktest.Build("com.example.demo", 42, "1.2.3", "演示", "x"), 0o644)
	info, err := ParseAPK(p)
	if err != nil {
		t.Fatal(err)
	}
	if info.Package != "com.example.demo" || info.VersionCode != 42 || info.VersionName != "1.2.3" || info.Label != "演示" {
		t.Fatalf("%+v", info)
	}
	bad := filepath.Join(t.TempDir(), "b.apk")
	_ = os.WriteFile(bad, []byte("not a zip"), 0o644)
	if _, err := ParseAPK(bad); err == nil {
		t.Fatal("want error")
	}
}
