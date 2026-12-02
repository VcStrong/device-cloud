// Package agentapk 内置手机端控制程序安装包：编进 Hub 二进制，任何工作目录下都能下载/安装。
package agentapk

import _ "embed"

//go:embed device-cloud-agent.apk
var APK []byte
