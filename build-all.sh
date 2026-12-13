#!/usr/bin/env bash
# build-all.sh — 从零一键构建 WB2Hub 2.18 APK
#
# 用法：
#   export ANDROID_SDK_ROOT=/opt/android-sdk
#   ./build-all.sh              # 输出到 /workspace
#   DIST_DIR=/tmp/out ./build-all.sh
#
# 依赖：go 1.22.5+ / JDK 11+ / Android build-tools 34 + platform android-34 / python3
set -uo pipefail

ROOT=$(cd "$(dirname "$0")" && pwd)

# ── 版本（改这里 = 一次交付，同时要改 apk-src/build.sh 与 AndroidManifest.xml）──
VERSION=2.89
VERSION_CODE=91

# 官方二进制的期望哈希，用于校验构建参数是否与交付版一致
EXPECTED_SO_SHA=0b6b2bf9e89469de8fa5295b1fbd4a04b65fa264886d754772316ae1b9870b4c

echo "=============================================="
echo " WB2Hub $VERSION (code $VERSION_CODE) 从源码构建"
echo "=============================================="

# ── 环境检查 ──────────────────────────────────
command -v go >/dev/null || { echo "❌ 找不到 go"; exit 1; }
command -v javac >/dev/null || { echo "❌ 找不到 javac"; exit 1; }
command -v python3 >/dev/null || { echo "❌ 找不到 python3"; exit 1; }
SDK=${ANDROID_SDK_ROOT:-/opt/android-sdk}
[ -d "$SDK/build-tools" ] || { echo "❌ 找不到 Android SDK：$SDK"; exit 1; }

echo "go      : $(go version)"
echo "javac   : $(javac -version 2>&1)"
echo "sdk     : $SDK"
echo ""

# ── 第 1 步：交叉编译 Go 网关 ──────────────────
#
# ⚠️ 参数不能改。GOOS 是 linux（不是 android），且不能加 -trimpath / -ldflags。
#    详见《构建说明.md》第 1 步——那里列了想做到"逐字节一致"所需的全部 4 个条件。
#    若你只关心功能一致，那么用任意 Go 1.22.5 都能编出等效的二进制。
echo "== 第 1 步：编译 Go 网关 =="
( cd "$ROOT/src" && CGO_ENABLED=0 GOOS=linux GOARCH=arm64 \
    go build -o "$ROOT/apk-src/libwb2hub.so" ./cmd/server ) || {
  echo "❌ Go 编译失败"; exit 1; }

SO_SHA=$(sha256sum "$ROOT/apk-src/libwb2hub.so" | awk '{print $1}')
SO_SIZE=$(stat -c%s "$ROOT/apk-src/libwb2hub.so")
echo "   libwb2hub.so: $SO_SIZE bytes"
echo "   sha256: $SO_SHA"
if [ "$SO_SHA" = "$EXPECTED_SO_SHA" ]; then
  echo "   ✅ 与交付版二进制逐字节一致"
else
  echo "   ℹ️  与交付版不一致（期望 $EXPECTED_SO_SHA）"
  echo "      这**不影响功能**。要复现完全相同的哈希，需同时满足《构建说明.md》"
  echo "      第 1 步的 4 个条件（源码路径 / Go 工具链来源都会编进二进制）。"
fi
echo ""

# ── 第 2 步：构建 APK ─────────────────────────
echo "== 第 2 步：构建 APK =="
DIST=${DIST_DIR:-/workspace}
( cd "$ROOT/apk-src" && DIST_DIR="$DIST" ./build.sh ) || {
  echo "❌ APK 构建失败"; exit 1; }

# ── 第 3 步：结果核对 ─────────────────────────
APK="$DIST/WB2Hub-$VERSION.apk"
echo ""
echo "== 第 3 步：结果核对 =="
[ -f "$APK" ] || { echo "❌ 没有产出 $APK"; exit 1; }

BT=$(ls -d "$SDK"/build-tools/* 2>/dev/null | sort -V | tail -1)
echo "APK   : $APK"
echo "大小  : $(stat -c%s "$APK") bytes"
echo "sha256: $(sha256sum "$APK" | awk '{print $1}')"

VER=$("$BT/aapt2" dump badging "$APK" 2>/dev/null | head -1)
echo "版本  : $(echo "$VER" | grep -o "versionCode='[0-9]*' versionName='[^']*'")"
echo ""
echo "✅ 构建完成。安装前请核对版本号与文件名一致。"
