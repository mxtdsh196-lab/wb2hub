#!/usr/bin/env python3
"""pack_apk.py — 按 Android 打包规范重打 APK（替代朴素的 zipfile 打包）。

为什么不能直接用 zipfile.ZIP_DEFLATED 打全部条目：

Android 从 targetSdk 30（R）起对已安装 APK 有两条硬性要求，违反会直接抛
    Failed parse during installPackageLI: Targeting R+ (version 30 and above)
    requires the resources.arsc of installed APKs to be stored uncompressed
    and aligned on a 4-byte boundary

  1. resources.arsc 必须 **STORED（不压缩）**
  2. resources.arsc 的数据必须落在 **4 字节对齐**的偏移上

`--target-sdk-version 34` + aapt2 link 自身不会处理这些约束（aapt2 只负责生成
resources.arsc，不负责最终 zip 布局），所以必须在打包这一步自己保证。

额外做的一件好事（非强制但很值）：
  lib/**/*.so 若以 **未压缩 + 页对齐**（4096）存储，安装时 PackageManager 可以
  直接 mmap 而不必先解压到另一个文件。代价是 APK 变大（我们的 Go 网关 8.2MB
  压缩后 3.0MB），收益是省掉一次安装期的解压与磁盘拷贝。

  但这里有个取舍：`android:extractNativeLibs="true"`（本工程必须为 true，
  否则 so 不会落到 nativeLibraryDir 供 exec）意味着 PackageManager **本来就要**
  把 so 解压到 nativeLibraryDir。此时未压缩存储会让 APK 白胖 5MB 而没有任何收益。
  因此对 lib/ 保持 DEFLATED —— 这是刻意的选择，不是遗漏。

对齐实现：先算出「本地文件头 + 文件名」会占用多少字节，再用 padding 把数据起
始偏移补到 4 字节（resources.arsc）边界上。padding 作为 extra field 写入本地
文件头的 EXTRA 区，读取方会忽略它，因此不影响可读性。
"""

import os
import struct
import sys
import zipfile

# 必须 STORED + 4 字节对齐的条目（Android R+ 硬要求）
ALIGN_STORED = {
    "resources.arsc": 4,
}

# lib/ 下的 so：保持压缩（见文件头注释的取舍说明）
KEEP_DEFLATED_PREFIX = ("lib/",)


def extra_padding(header_len: int, align: int) -> bytes:
    """构造把数据起始偏移补到 align 边界的 extra field。

    zip 的 extra field 结构是一串 (header_id, data_size, data)：
        struct extra_field { u16 header_id; u16 data_size; char data[data_size]; }
    这里用 header_id=0xD935（业界约定的对齐标记，Android 的 zipalign 也用它）。

    偏移关系：数据起始 = 本地头起点 + 30(固定头) + 文件名长度 + extra 总长。
    调用方传入的 header_len 已经是「本地头起点 + 30 + 文件名长度」，因此只需
    让 (header_len + len(extra)) % align == 0。而 len(extra) = 4 + n，
    所以求最小的 n >= 0 满足 (header_len + 4 + n) % align == 0。
    """
    n = (align - (header_len + 4) % align) % align
    return struct.pack("<HH", 0xD935, n) + (b"\x00" * n)


def build(src_files, out_path):
    """按规范写出 APK。

    src_files: [(arcname, local_path), ...]
    """
    with zipfile.ZipFile(out_path, "w") as out:
        for arcname, path in src_files:
            with open(path, "rb") as f:
                data = f.read()

            is_align = arcname in ALIGN_STORED
            is_lib = arcname.startswith(KEEP_DEFLATED_PREFIX)

            if is_align:
                method = zipfile.ZIP_STORED
                align = ALIGN_STORED[arcname]
            else:
                method = zipfile.ZIP_DEFLATED
                align = 0

            # 当前输出文件的写指针 = 即将写入的本地文件头的起始偏移
            header_offset = out.fp.tell() if out.fp else 0
            # 本地文件头固定 30 字节 + 文件名长度（此时 extra 长度未知）
            name_bytes = arcname.encode("utf-8")
            base_len = 30 + len(name_bytes)

            extra = b""
            if align:
                extra = extra_padding(header_offset + base_len, align)

            zi = zipfile.ZipInfo(arcname, date_time=(2026, 1, 1, 0, 0, 0))
            zi.compress_type = method
            zi.external_attr = 0o644 << 16
            if extra:
                zi.extra = extra
            if is_lib:
                # 保留可执行意图的元数据（PackageManager 依 extractNativeLibs 处理）
                zi.external_attr = (0o644 | 0o111) << 16

            out.writestr(zi, data)


def collect(root):
    """遍历解包目录，返回 (arcname, path) 列表（目录在前、顺序稳定）。"""
    items = []
    for base, dirs, files in os.walk(root):
        dirs.sort()
        for fn in sorted(files):
            p = os.path.join(base, fn)
            items.append((os.path.relpath(p, root).replace(os.sep, "/"), p))
    # resources.arsc 放最前更符合工具预期（非必需）
    items.sort(key=lambda kv: (kv[0] != "resources.arsc", kv[0]))
    return items


def verify(apk):
    """校验产物：resources.arsc 必须 STORED 且 4 字节对齐。"""
    ok = True
    with zipfile.ZipFile(apk) as z:
        for info in z.infolist():
            if info.filename == "resources.arsc":
                stored = info.compress_type == zipfile.ZIP_STORED
                # 数据起始偏移：本地文件头 + 文件名 + extra
                with open(apk, "rb") as f:
                    f.seek(info.header_offset)
                    hdr = f.read(30)
                    name_len, extra_len = struct.unpack("<HH", hdr[26:30])
                data_off = info.header_offset + 30 + name_len + extra_len
                aligned = data_off % 4 == 0
                print(f"  resources.arsc: compress_type={info.compress_type} "
                      f"(STORED={stored}) offset={data_off} aligned4={aligned}")
                ok = ok and stored and aligned
    return ok


if __name__ == "__main__":
    args = sys.argv[1:]
    if len(args) == 2 and args[0] == "--verify-only":
        print("  校验安装约束：")
        sys.exit(0 if verify(args[1]) else 1)
    if len(args) != 2:
        print("usage: pack_apk.py <unpacked_dir> <out_apk>", file=sys.stderr)
        print("       pack_apk.py --verify-only <apk>", file=sys.stderr)
        sys.exit(2)
    root, out = args
    build(collect(root), out)
    if not verify(out):
        print("打包校验失败：resources.arsc 未满足 STORED + 4 字节对齐", file=sys.stderr)
        sys.exit(1)
    print("  打包校验通过")
