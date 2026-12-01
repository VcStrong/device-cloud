package api

import (
	"github.com/VcStrong/device-cloud/internal/adb/adbtest"
	"github.com/VcStrong/device-cloud/internal/apk"
)

func newSmallLib(e *env) *apk.Library {
	return apk.NewLibrary(e.srv.DB, e.cfg.Path("apks-small"), 1024, 50)
}

func devS3() adbtest.Dev {
	return adbtest.Dev{Serial: "S3", Brand: "OPPO", Model: "Find X", SDK: 33, Rel: "13"}
}

func apkBytes() []byte { return apktestBuild("com.ci.app") }
