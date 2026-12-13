#!/usr/bin/env bash
# build-env.sh — 本机（aarch64 / proot Ubuntu）构建 WB2Hub APK 所需的全部环境。
# 用法：  source build-env.sh  然后 cd apk-src && bash build.sh
#
# 本机与「标准 x86_64 Linux」的差异，以及每条的绕法：
#   1) 本机是 aarch64，而 Google 的 build-tools 只发 x86_64 ELF（aapt2/zipalign 等）。
#      → 已用 qemu-user-static 做透明 wrapper（见 /opt/android-sdk/build-tools/34.0.0/*.x86_64）。
#        依赖 libc6-amd64-cross / libgcc-s1-amd64-cross / libstdc++6-amd64-cross，
#        解释器 sysroot = /usr/x86_64-linux-gnu。
#   2) **必须用 JDK 17 编 Java**。JDK 21 会在 class 里写入 MethodParameters 属性，
#      而 d8 8.2.2 解析该属性时抛 NullPointerException（参数名 null → String.length()）
#      → "Compilation failed with an internal error"。JDK 17 不写该属性，d8 正常。
#   3) sdcard 是 FUSE，不支持 flock → 源码必须拷到 /tmp 再构建，否则
#      `go: RLock go.mod: function not implemented`。
export ANDROID_SDK_ROOT=/opt/android-sdk
export JAVA_HOME=/usr/lib/jvm/java-17-openjdk-arm64
export PATH="$JAVA_HOME/bin:$PATH"
# 构建产物默认落在 /workspace（本机不存在，故显式指定可写目录）
export DIST_DIR=${DIST_DIR:-/tmp/apkdist}
export OUT_DIR=${OUT_DIR:-/tmp/apkout}
