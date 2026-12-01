#!/bin/sh
# 环境自检：adb / appium（uiautomator2）/ Java / 已连接设备
ok() { printf '  [OK] %s\n' "$1"; }
bad() { printf '  [!!] %s\n' "$1"; }
echo "device-cloud 环境自检"
command -v adb >/dev/null && ok "adb: $(adb version | head -1)" || bad "没找到 adb（安装 Android platform-tools）"
command -v appium >/dev/null && ok "appium: $(appium -v 2>/dev/null)" || bad "没找到 appium（npm i -g appium && appium driver install uiautomator2）；不装也能跑脚本，但 DC_APPIUM_URL 为空"
command -v appium >/dev/null && (appium driver list --installed 2>&1 | grep -q uiautomator2 && ok "uiautomator2 driver" || bad "appium 没装 uiautomator2 driver")
command -v java >/dev/null && ok "java: $(java -version 2>&1 | head -1)" || bad "没找到 Java（uiautomator2 需要）"
[ -n "$ANDROID_HOME" ] && ok "ANDROID_HOME=$ANDROID_HOME" || bad "ANDROID_HOME 未设置（Appium 需要）"
[ -f assets/scrcpy/scrcpy-server-v3.3.3 ] && ok "scrcpy-server v3.3.3" || bad "缺少 assets/scrcpy/scrcpy-server-v3.3.3"
command -v adb >/dev/null && echo "已连接设备：" && adb devices -l | tail -n +2
