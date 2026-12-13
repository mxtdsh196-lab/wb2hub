#!/bin/bash
# build.sh — 从零打出 WB2Hub 的 APK（资源 → Java → DEX → 对齐打包 → 签名 → 校验）
#
# ================== 为什么手写而不是 Gradle ==================
# 单 module、零第三方 Java 依赖。Gradle 要拖 wrapper + AGP，这台机器上
# AGP 常拉不下来。aapt2/javac/d8/apksigner 四个串起来就够，离线、几十秒。
#
# ================== 两个容易踩的坑 ==================
# ① **versionCode/versionName 以 AndroidManifest.xml 为准**：
#    manifest 里写了就覆盖命令行参数（实测传 --version-code 99 仍产出 98）。
# ② **resources.arsc 必须 STORED + 4 字节对齐**：
#    targetSdk 30+ 会校验，压成 DEFLATED 直接 INSTALL_PARSE_FAILED。
#    pack_apk.py 专门处理。
#
# ================== 三个"伪装成 .so"的可执行文件 ==================
# libwb2hub.so（Go 网关）、libc2a.so（chatgpt2api）、libmihomo.so（代理内核）
# 都是静态可执行文件，放 lib/arm64-v8a/ 只是**分发手段**；
# extractNativeLibs=true 让系统解包，App 侧 exec 跑。缺任一个只影响对应功能。
#
# 用法：SO_PATH=/path/libwb2hub.so DIST_DIR=/workspace sh build.sh

set -u

PROJ=$(cd "$(dirname "$0")" && pwd)
SDK=/opt/android-sdk
BT=$SDK/build-tools/34.0.0
ANDROID_JAR=$SDK/platforms/android-34/android.jar
OUT=${OUT_DIR:-/tmp/wb2hub_build}
DIST=${DIST_DIR:-$PROJ/dist}
SO=${SO_PATH:-$PROJ/libwb2hub.so}
# ★ 未显式指定 SO_PATH 时，会 fallback 到仓库内的 libwb2hub.so —— 这个文件
#   长期没人更新（3.58 事故：它停在 11-23，装到机上的网关没有 monkeycode 路由，
#   LoadDir 认不出新凭据段，23 个账号只加载出 15 个，表现为"号凭空消失"）。
#   这里至少把来源和时间打出来，别让它再悄悄发生。
if [ -z "${SO_PATH:-}" ]; then
  echo "   WARN: 未传 SO_PATH，改用仓库内 $SO（mtime $(date -r "$SO" +'%F %T' 2>/dev/null)）——确认是最新构建" >&2
fi
TRAE_SO=${TRAE_SO_PATH:-$PROJ/libtrae2api.so}
VERSION=3.86
AAPT2=$(command -v aapt2 || echo $BT/aapt2)
D8=$BT/d8
APKSIGNER=$(command -v apksigner || echo $BT/apksigner)
# ★ javac 必须固定 JDK 17：用 JDK 21 编出来的 class，d8 8.2（build-tools 34
#   自带）解析时会抛内部 NPE（Cannot invoke "String.length()" because
#   "<parameter1>" is null）—— 报错完全指向不了真实原因，只说是某个匿名类。
#   旧版 build.sh 就是钉死 17 的（日志里能看到完整路径），这里保持一致。
JAVAC=${JAVAC_BIN:-/usr/lib/jvm/java-17-openjdk-arm64/bin/javac}
[ -x "$JAVAC" ] || JAVAC=$(command -v javac)
STRIP=$(command -v aarch64-linux-gnu-strip || command -v strip)

echo "== 0. 准备 =="
for f in "$AAPT2" "$D8" "$APKSIGNER" "$JAVAC" "$ANDROID_JAR"; do
  [ -e "$f" ] || { echo "缺少工具: $f" >&2; exit 1; }
done
[ -f "$SO" ] || { echo "缺少网关二进制: $SO（用 SO_PATH= 指定）" >&2; exit 1; }
rm -rf "$OUT"
mkdir -p "$OUT"/res "$OUT"/classes "$OUT"/dex "$OUT/root/lib/arm64-v8a" "$OUT"/gen
echo "   VERSION=$VERSION  OUT=$OUT"

echo "== 1. 资源编译（aapt2 compile + link）=="
"$AAPT2" compile --dir "$PROJ/app/src/main/res" -o "$OUT/res/compiled.zip" || exit 1
"$AAPT2" link \
  -o "$OUT/base.apk" \
  -I "$ANDROID_JAR" \
  --manifest "$PROJ/app/src/main/AndroidManifest.xml" \
  --java "$OUT/gen" \
  --min-sdk-version 28 \
  --target-sdk-version 34 \
  "$OUT/res/compiled.zip" || exit 1
echo "   base.apk: $(stat -c%s "$OUT/base.apk") bytes"

echo "== 2. Java 编译（javac）=="
find "$PROJ/app/src/main/java" "$OUT/gen" -name '*.java' > "$OUT/sources.txt"
echo "   javac: $JAVAC"
# ★ 不能同时用 -bootclasspath 和 -target 11：JDK 9+ 的 javac 会直接报
#   「option --boot-class-path not allowed with target 11」。
#   正确做法是把 android.jar 放 -classpath，让 javac 用当前 JDK 的模块系统，
#   只要 -source/-target 不超过 JDK 支持范围即可（Android 端由 d8 负责降级）。
# ★ 必须用 --release 11 而不是 -source/-target 11：后者只在字节码头里写版本号，
#   class 文件仍然按当前 JDK 的常量池写（JDK 17 出来是 61），d8 解析时
#   会报 NPE（Cannot invoke "String.length()" because "<parameter1>" is null）。
#   --release 会真正按该版本的语言级别与常量池生成。
# ★ 不把 javac 的输出直接接管道：grep|head 会让整条管道的退出码变成 head 的 0，
#   javac 失败也看不见。先落文件，再过滤输出、再单独看 javac 自己的退出码。
#   （不用 PIPESTATUS / pipefail —— 这脚本可能被 sh 调用，不是所有 sh 都支持。）
"$JAVAC" -encoding UTF-8 --release 11 \
  -classpath "$ANDROID_JAR" \
  -d "$OUT/classes" \
  @"$OUT/sources.txt" > "$OUT/javac.log" 2>&1
JRC=$?
grep -vE 'bootstrap class path|system modules path|source value 11|target value 11|deprecat' "$OUT/javac.log" | head -40
[ "$JRC" -eq 0 ] || { echo "javac 失败（exit $JRC），完整日志 $OUT/javac.log" >&2; exit 1; }
echo "   sources: $(wc -l < "$OUT/sources.txt")  classes: $(find "$OUT/classes" -name '*.class' | wc -l)"

echo "== 3. DEX 转换（d8）=="
find "$OUT/classes" -name '*.class' > "$OUT/classlist.txt"
"$D8" --min-api 28 --lib "$ANDROID_JAR" \
  --output "$OUT/dex" \
  @"$OUT/classlist.txt" 2>&1 | head -20
[ -f "$OUT/dex/classes.dex" ] || { echo "d8 失败" >&2; exit 1; }
echo "   classes.dex: $(stat -c%s "$OUT/dex/classes.dex") bytes"

echo "== 4. 组装目录 =="
mkdir -p "$OUT/root"
cd "$OUT/root" || exit 1
unzip -o -q "$OUT/base.apk" -x 'META-INF/*' || exit 1
cp "$OUT/dex/classes.dex" "$OUT/root/classes.dex"

# 网关二进制：strip 省约 4MB（符号表运行时用不到）
cp "$SO" "$OUT/root/lib/arm64-v8a/libwb2hub.so"
if [ -n "$STRIP" ] && [ -x "$STRIP" ]; then
  _before=$(stat -c%s "$OUT/root/lib/arm64-v8a/libwb2hub.so")
  "$STRIP" --strip-all "$OUT/root/lib/arm64-v8a/libwb2hub.so" 2>/dev/null
  _after=$(stat -c%s "$OUT/root/lib/arm64-v8a/libwb2hub.so")
  echo "   strip: $_before → $_after bytes"
fi

# ★ 产物指纹校验（3.58 事故的硬闸门）：仅靠上面那条 WARN 提醒不够，
#   人一眼扫过去就漏了。这里把版本串当指纹，打进去的二进制里没有它就直接
#   中止 —— 宁可打包失败，也不要再产出一个"路由 404 + 账号消失"的包。
# 注意必须 -F：版本串带 '.'，grep 默认按正则解释，'.' 会匹配任意字符，
# 旧二进制里随便一个 "3x58" 就能骗过校验（第一次写这闸门时就踩了这一脚）。
if ! grep -qaF -- "$VERSION" "$OUT/root/lib/arm64-v8a/libwb2hub.so"; then
  echo "FATAL: 网关二进制里没有版本串 '$VERSION'，几乎可以肯定拿了旧 SO（源=$SO）" >&2
  echo "       检查 SO_PATH，或重新编译：见 SO 构建脚本" >&2
  exit 1
fi
echo "   ✓ SO 指纹校验通过（含 $VERSION）"

# 图片上游（chatgpt2api）：CGO_ENABLED=0 静态编译，App 侧直接 exec
if [ -f "$PROJ/libc2a.so" ]; then
  cp "$PROJ/libc2a.so" "$OUT/root/lib/arm64-v8a/libc2a.so"
  echo "   libc2a.so: $(stat -c%s "$OUT/root/lib/arm64-v8a/libc2a.so") bytes"
else
  echo "   WARN: libc2a.so 缺失，图片功能将不可用" >&2
fi

# 内置代理内核（mihomo 裁剪版 34.7MB raw / 约 12.7MB deflate）
if [ -f "$PROJ/libmihomo.so" ]; then
  cp "$PROJ/libmihomo.so" "$OUT/root/lib/arm64-v8a/libmihomo.so"
  echo "   libmihomo.so: $(stat -c%s "$OUT/root/lib/arm64-v8a/libmihomo.so") bytes"
else
  echo "   WARN: libmihomo.so 缺失，内置内核出口将不可用" >&2
fi

# Trae 上游：默认**不打包**（6.2MB，压完约 2.4MB）。旧版就是这样，只有
# 显式给 WITH_TRAE=1 才带上 —— 它托管的是 trae2api，与图片/内核无关，
# 没有理由为它多背 2.4MB。
if [ "${WITH_TRAE:-0}" = "1" ] && [ -f "$TRAE_SO" ]; then
  cp "$TRAE_SO" "$OUT/root/lib/arm64-v8a/libtrae2api.so"
  echo "   libtrae2api.so: $(stat -c%s "$OUT/root/lib/arm64-v8a/libtrae2api.so") bytes"
fi

echo "== 5. 打包（对齐 + STORED 约束）=="
python3 "$PROJ/pack_apk.py" "$OUT/root" "$OUT/unsigned.apk" || exit 1
echo "   unsigned.apk: $(stat -c%s "$OUT/unsigned.apk") bytes"

echo "== 6. 签名 =="
mkdir -p "$DIST"
FINAL="$DIST/WB2Hub-$VERSION.apk"
"$APKSIGNER" sign \
  --ks "$PROJ/debug.keystore" \
  --ks-pass pass:android --key-pass pass:android \
  --ks-key-alias androiddebugkey \
  --min-sdk-version 28 \
  --out "$FINAL" "$OUT/unsigned.apk" || exit 1
echo "   SIGNED: $FINAL ($(stat -c%s "$FINAL") bytes)"

echo "== 7. 验证 =="
"$APKSIGNER" verify --print-certs "$FINAL" 2>&1 | grep -E 'Signer #1 certificate DN|SHA-256' | head -2
"$AAPT2" dump badging "$FINAL" 2>/dev/null | grep -E "^package:|^native-code:" | head -2
echo "APK 内 native lib："
unzip -l "$FINAL" 'lib/arm64-v8a/*' 2>/dev/null | awk '/lib\/arm64/ {printf "  %s %s\n", $1, $4}'

# 安装约束复核：resources.arsc 必须 STORED 且 4 字节对齐
python3 - "$FINAL" <<'PY'
import sys, zipfile
apk = sys.argv[1]
with zipfile.ZipFile(apk) as z:
    i = z.getinfo('resources.arsc')
    ok_store = i.compress_type == zipfile.ZIP_STORED
    off = i.header_offset
    f = open(apk, 'rb'); f.seek(off + 26)
    nlen = int.from_bytes(f.read(2), 'little')
    elen = int.from_bytes(f.read(2), 'little')
    data_off = off + 30 + nlen + elen
    aligned = data_off % 4 == 0
    print("   resources.arsc: STORED=%s aligned4=%s" % (ok_store, aligned))
    if not (ok_store and aligned):
        print("   ！！不满足安装约束"); sys.exit(1)
print("   OK 满足 STORED + 4 字节对齐")
PY

echo "== 完成: $FINAL =="