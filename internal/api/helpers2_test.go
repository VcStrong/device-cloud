package api

import "github.com/VcStrong/device-cloud/internal/apk/apktest"

func apktestBuild(pkg string) []byte { return apktest.Build(pkg, 1, "1.0", "CI", "ci") }
