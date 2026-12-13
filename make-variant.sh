#!/usr/bin/env bash
#
# make-variant.sh —— 生成「共存版」源码树（改包名 + 换 App 名）。
#
# ── 为什么需要它 ──────────────────────────────────────────────────────
#
# 要让 Trae 版与现有版**并存**（可同时安装），Android 要求包名不同。
# 本脚本把工作区源码复制一份并做最小改名，其余逻辑逐字不动 —— 这样
# Trae 版出任何问题都不影响已装的老版（用户可随时切回）。
#
# ── 幂等性（重要）────────────────────────────────────────────────────
#
# 脚本从 **工作区原始树** 复制（不是从上一个变体复制），因此可以反复跑、
# 结果一致。若从变体再复制，`com.wb2hub.app` 会被替换两次、变成
# `com.wb2hub.trae.trae` 这类灾难 —— 故必须固定源为工作区。
#
# ── 用法 ──────────────────────────────────────────────────────────────
#
#   bash make-variant.sh <工作区根> <输出目录>
#   例：bash make-variant.sh /sdcard/.../wb2hub /tmp/variant31
#
# 产出：<输出目录>/{src,apk-src,build-env.sh,build-all.sh}，可直接构建。
set -uo pipefail

WS=${1:?用法: make-variant.sh <工作区根> <输出目录>}
OUT=${2:?用法: make-variant.sh <工作区根> <输出目录>}

# 原包名 / 变体包名 / 变体 App 名 / 版本
OLD_PKG=com.wb2hub.app
NEW_PKG=com.wb2hub.trae
OLD_LABEL=WB2Hub
NEW_LABEL="WB2Hub·Trae"
VERSION=2.42
VERSION_CODE=44

echo "== 1. 复制工作区原始树 =="
rm -rf "$OUT"
mkdir -p "$OUT"
cp -r "$WS/src" "$OUT/src"
# apk-src：只取构建必需项，**不带 out/ 残留**（上一次构建的 classes.dex 留着会污染）
mkdir -p "$OUT/apk-src"
cp -r "$WS/apk-src/app" "$OUT/apk-src/app"
for f in build.sh pack_apk.py debug.keystore libwb2hub.so; do
  [ -e "$WS/apk-src/$f" ] && cp "$WS/apk-src/$f" "$OUT/apk-src/"
done
cp "$WS/build-env.sh" "$WS/build-all.sh" "$OUT/" 2>/dev/null
chmod +x "$OUT/build.sh" "$OUT/apk-src/build.sh" 2>/dev/null
echo "   src=$(find "$OUT/src" -name '*.go' | wc -l) 个 .go"

echo "== 2. 改包名（package 声明 / import / Manifest / 目录结构）=="
# 2a. Java 源码内的包名文本（package 声明 + import）
find "$OUT/apk-src/app/src/main/java" -name '*.java' -print0 \
  | xargs -0 sed -i "s/\b${OLD_PKG}\b/${NEW_PKG}/g"

# 2b. 目录结构：目录名本身也是包名的一部分，必须跟着移动
#     （Java 要求源码路径与 package 声明一致，不让 javac 找不到类）
JAVA_ROOT="$OUT/apk-src/app/src/main/java"
mkdir -p "$JAVA_ROOT/com/wb2hub/trae"
# 顶层 *.java（com.wb2hub.app 下的 5 个）
if [ -d "$JAVA_ROOT/com/wb2hub/app" ]; then
  find "$JAVA_ROOT/com/wb2hub/app" -maxdepth 1 -name '*.java' -exec mv {} "$JAVA_ROOT/com/wb2hub/trae/" \;
fi
# 子包：net / ui（保持名字，只挂到新父目录下）
for sub in net ui; do
  if [ -d "$JAVA_ROOT/com/wb2hub/app/$sub" ]; then
    mkdir -p "$JAVA_ROOT/com/wb2hub/trae/$sub"
    find "$JAVA_ROOT/com/wb2hub/app/$sub" -maxdepth 1 -name '*.java' -exec mv {} "$JAVA_ROOT/com/wb2hub/trae/$sub/" \;
  fi
done
# 清掉空的旧目录（用 rm -rf 而非 rmdir：后者多参数时一个失败就全不删，
# 实测会留下空的 com/wb2hub/app/{net,ui}。空目录虽不影响 javac，但会让
# 后来的人以为包还在，徒增困惑）。
rm -rf "$JAVA_ROOT/com/wb2hub/app"

# 2c. Manifest：包名 + App 名（两个 App 图标文字要能区分）
MANIFEST="$OUT/apk-src/app/src/main/AndroidManifest.xml"
sed -i "s/package=\"${OLD_PKG}\"/package=\"${NEW_PKG}\"/" "$MANIFEST"
sed -i "s/android:label=\"${OLD_LABEL}\"/android:label=\"${NEW_LABEL}\"/" "$MANIFEST"

# 2d. 主界面标题（App 内标题栏也是硬编码的 "WB2Hub"）
sed -i "s/Ui.text(this, \"${OLD_LABEL}\"/Ui.text(this, \"${NEW_LABEL}\"/" \
  "$JAVA_ROOT/com/wb2hub/trae/MainActivity.java" 2>/dev/null

# 2e. build.sh 的 VERSION
sed -i "s/^VERSION=.*/VERSION=${VERSION}/; s/^VERSION_CODE=.*/VERSION_CODE=${VERSION_CODE}/" \
  "$OUT/apk-src/build.sh"
sed -i "s/^VERSION=.*/VERSION=${VERSION}/; s/^VERSION_CODE=.*/VERSION_CODE=${VERSION_CODE}/" \
  "$OUT/build-all.sh" 2>/dev/null

# 2f. ★ Manifest 的版本号也必须改（这是本工程的一个坑）★
#
# aapt2 的 --version-code/--version-name 语义是「**若 Manifest 未声明**才注入」。
# 本工程的 AndroidManifest.xml 里**硬编码**了这两项，于是 build.sh 的 VERSION
# 会被静默覆盖 —— 只改 build.sh 的话，APK 实际版本号仍是 Manifest 里那个，
# 而文件名却按 build.sh 命名，出现「文件名 2.31、装上去是 2.30」的不一致。
# （实测：变体 build.sh=2.31/33 而 Manifest=32/2.30 → APK 报 32/2.30。）
sed -i "s/android:versionCode=\"[0-9]*\"/android:versionCode=\"${VERSION_CODE}\"/; \
        s/android:versionName=\"[^\"]*\"/android:versionName=\"${VERSION}\"/" "$MANIFEST"

echo "== 3. 校验（改错了立刻失败，不要构建一个坏包）=="
fail=0
# 3a. 旧包名必须绝迹（残留 = 装出来的还是老包，两个 App 会互相覆盖）
if grep -rq "$OLD_PKG" "$OUT/apk-src/app/src/main/" 2>/dev/null; then
  echo "   ❌ 仍存在旧包名 $OLD_PKG："
  grep -rn "$OLD_PKG" "$OUT/apk-src/app/src/main/" | head -5
  fail=1
else
  echo "   ✅ 旧包名已全部替换"
fi
# 3b. 新包名必须出现在 Manifest 与源码里
grep -q "package=\"$NEW_PKG\"" "$MANIFEST" && echo "   ✅ Manifest 包名=$NEW_PKG" || { echo "   ❌ Manifest 包名未改"; fail=1; }
grep -rq "^package $NEW_PKG;" "$JAVA_ROOT" && echo "   ✅ 源码 package 声明已改" || { echo "   ❌ 源码 package 未改"; fail=1; }
# 3c. 目录结构必须与包名一致（否则 javac 报 "class not found"）
for sub in "" "/net" "/ui"; do
  d="$JAVA_ROOT/com/wb2hub/trae$sub"
  [ -d "$d" ] || { echo "   ❌ 缺失目录 $d"; fail=1; }
done
[ -d "$JAVA_ROOT/com/wb2hub/trae" ] && echo "   ✅ 目录结构已对齐"
# 3d. 老目录不该残留 java 文件
if find "$JAVA_ROOT/com/wb2hub/app" -name '*.java' 2>/dev/null | grep -q .; then
  echo "   ❌ 旧目录仍有 java 文件"
  fail=1
else
  echo "   ✅ 旧目录已清空"
fi
# 3e. 构建产物残留检查（out/ 里有旧 dex 会污染新包）
if [ -d "$OUT/apk-src/out" ]; then
  echo "   ❌ apk-src/out 残留（会污染构建）"
  fail=1
else
  echo "   ✅ 无构建残留"
fi
# 3f. ★ 版本号一致性：build.sh 与 Manifest 必须一致 ★
#
# 只改一处的话，APK 文件名与安装后的实际版本号会不符（aapt2 被 Manifest 覆盖），
# 表现为「装了新包却显示旧版本」—— 用户以为没生效。故在此硬校验。
SH_V=$(grep -m1 '^VERSION=' "$OUT/apk-src/build.sh" | cut -d= -f2)
SH_C=$(grep -m1 '^VERSION_CODE=' "$OUT/apk-src/build.sh" | cut -d= -f2)
MF_V=$(grep -m1 -o 'android:versionName="[^"]*"' "$MANIFEST" | cut -d'"' -f2)
MF_C=$(grep -m1 -o 'android:versionCode="[^"]*"' "$MANIFEST" | cut -d'"' -f2)
if [ "$SH_V" = "$MF_V" ] && [ "$SH_C" = "$MF_C" ]; then
  echo "   ✅ 版本一致: $MF_V ($MF_C)"
else
  echo "   ❌ 版本不一致：build.sh=$SH_V/$SH_C 但 Manifest=$MF_V/$MF_C"
  echo "      （aapt2 会用 Manifest 的值，导致文件名与实际版本号不符）"
  fail=1
fi

if [ "$fail" -ne 0 ]; then
  echo "== 失败：变体树不干净，未产出 =="
  exit 1
fi

echo
echo "== 完成 =="
echo "  变体树：$OUT"
echo "  包名  ：$NEW_PKG"
echo "  App 名：$NEW_LABEL"
echo "  版本  ：$VERSION ($VERSION_CODE)"
echo
echo "构建： cd $OUT && source ./build-env.sh && \\"
echo "         DIST_DIR=/tmp/apkdist-variant OUT_DIR=/tmp/apkout-variant bash build-all.sh"
