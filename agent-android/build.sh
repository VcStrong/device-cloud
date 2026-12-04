#!/usr/bin/env bash
# 用本机 Android SDK 编译「群测控制程序」APK（不依赖 Gradle），产物 assets/agent/device-cloud-agent.apk。
# 需要 ANDROID_HOME（默认 ~/Documents/android-sdk）、JDK 的 javac/keytool、zip。
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
SDK="${ANDROID_HOME:-$HOME/Documents/android-sdk}"
BT="$SDK/build-tools/35.0.0"
PLATFORM="$SDK/platforms/android-35"
OUT="$ROOT/agent-android/build"
APK="$ROOT/assets/agent/device-cloud-agent.apk"

for f in "$BT/aapt2" "$BT/d8" "$BT/apksigner" "$BT/zipalign" "$PLATFORM/android.jar"; do
  [ -e "$f" ] || { echo "缺少 Android SDK 组件：$f" >&2; exit 1; }
done
command -v javac >/dev/null && command -v keytool >/dev/null && command -v zip >/dev/null || { echo "缺少 javac/keytool/zip" >&2; exit 1; }

# 签名密钥要固定：换了密钥，手机上已装的旧版就覆盖安装不了（INSTALL_FAILED_UPDATE_INCOMPATIBLE）
mkdir -p "$OUT" "$(dirname "$APK")"
find "$OUT" -mindepth 1 ! -name agent.jks -delete
mkdir -p "$OUT/classes"

echo "▸ javac"
javac -nowarn -source 8 -target 8 -bootclasspath "$PLATFORM/android.jar" -d "$OUT/classes" \
  $(find "$ROOT/agent-android/src" -name '*.java')

echo "▸ d8"
"$BT/d8" --lib "$PLATFORM/android.jar" --output "$OUT" $(find "$OUT/classes" -name '*.class')

echo "▸ aapt2 link"
"$BT/aapt2" link -o "$OUT/base.apk" -I "$PLATFORM/android.jar" \
  --manifest "$ROOT/agent-android/AndroidManifest.xml" \
  --min-sdk-version 24 --target-sdk-version 35 --version-code 2 --version-name 1.1

(cd "$OUT" && zip -q base.apk classes.dex)
"$BT/zipalign" -f 4 "$OUT/base.apk" "$OUT/aligned.apk"

echo "▸ apksigner"
[ -f "$OUT/agent.jks" ] || keytool -genkeypair -keystore "$OUT/agent.jks" -storepass android -keypass android \
  -alias dcagent -keyalg RSA -keysize 2048 -validity 10000 -dname "CN=DeviceCloud Agent" >/dev/null 2>&1
"$BT/apksigner" sign --ks "$OUT/agent.jks" --ks-pass pass:android --key-pass pass:android \
  --out "$APK" "$OUT/aligned.apk"

rm -f "$APK.idsig"
cp "$APK" "$ROOT/internal/agentapk/device-cloud-agent.apk"
echo "✓ $APK ($(du -h "$APK" | cut -f1))"
