// TraeGateway.java — 托管第二个 Go 网关（trae2api）的进程管理器。
//
// ── 为什么是"第二个网关"而不是并进我们的 Go 代码 ──────────────────────
//
// Trae（字节的 AI IDE）与我们的三个现有上游（CodeBuddy / WorkBuddy /
// CodeArts）在**登录方式**上根本不同：它走手机号 / Web 授权回调，而我们是
// 浏览器 OAuth / AK-SK。把 Trae 并进现有 Go 网关意味着重写一整套登录 +
// 会话 + 加密封装（逆向 sealedbox / NaCL / X-Cloudide-Session），风险极高。
//
// 而 trae2api 本身就是一个**功能完整、自带 Web 面板与登录回调**的独立网关
// （MIT，见下方"来源"）。因此采用**进程级聚合**：
//
//   · 本类负责：启动 / 探活 / 重启 / 停止 那个独立进程
//   · 它负责：自己的账号登录（Web 面板）、签到、模型转发
//   · 用户体验上两者都由本 App 的前台服务保活，面板统一展示
//
// ── 来源与许可（再分发前提）─────────────────────────────────────────
//
// 二进制 libtrae2api.so 来自 MIT 许可的 trae2api 项目，启动 banner 为
// "trae2api-web listening on ..."。MIT 允许再分发，要求保留版权与许可声明
// —— 本仓库根目录的 THIRD-PARTY-NOTICES 记录出处与完整 MIT 文本。
//
// ── 与主网关的差异（为什么不能复用 GatewayService）──────────────────
//
//   1) **ELF 类型不同**：主网关是我们自己 CGO_ENABLED=0 静态编译的 ET_EXEC，
//      可在 files/bin 直接 exec；trae2api 是 **ET_DYN 动态链接**，必须由
//      Android 的 linker64 加载（或经 nativeLibraryDir 由系统正常 exec）。
//      两条路都保留，运行时实测哪个通 —— 与 GatewayService 同一套哲学：
//      不靠"我认为哪个对"，让设备自己说话。
//
//   2) **它是"可失败的可选组件"**：Trae 没配账号 / 二进制缺失时，主网关必须
//      照常工作。因此本类任何失败都只记状态、不抛异常、不影响主链路。
//
//   3) **端口固定不跟随用户配置**：主网关允许改 listen；Trae 侧保持
//      127.0.0.1:7874 固定，因为它是内部组件，用户不需要也不会去改它。
//
// ── 保活 ─────────────────────────────────────────────────────────────
//
// 本类**不自建线程**：它由 GatewayService 的探针线程（已有）周期性驱动
// （tick 方法），复用同一个 Handler 与同一个 WakeLock 判定。这样：
//   · 不增加常驻线程（手机端每个线程都是内存与调度开销）
//   · "有请求在跑"的判据天然统一：主网关 in_flight > 0 时唤醒锁已持，
//     Trae 进程同样受保护；空闲时两者一起放锁睡觉
package com.wb2hub.app;

import android.content.Context;
import android.content.SharedPreferences;

import java.io.BufferedReader;
import java.io.File;
import java.io.InputStreamReader;
import java.net.HttpURLConnection;
import java.net.URL;

public final class TraeGateway {

    /** Trae 侧网关的固定监听端口（内部组件，不跟随用户 config.json）。 */
    public static final int PORT = 7874;
    /** 它自己的 Web 面板（账号登录 / 签到 / 用量都在这里操作）。 */
    public static final String CONSOLE_PATH = "/admin";
    /** 二进制文件名：与主网关同放在 APK 的 lib/arm64-v8a/ 下。 */
    private static final String BIN_NAME = "libtrae2api.so";
    /** 它自己的 OAuth 回调端口（Trae 登录用）。 */
    private static final int CALLBACK_PORT = 18080;
    /** 偏好文件名（API key 持久化）。与主网关的存储刻意分开，互不覆盖。 */
    private static final String PREF = "wb2hub_trae";
    /** 每日签到小时。8 = 北京时间早八点；上游默认是 9，这里显式指定。 */
    private static final int CHECKIN_HOUR = 8;
    /** 探活响应体上限（只要判断"能不能连上"，不解析内容）。 */
    private static final int PROBE_TIMEOUT_MS = 2000;

    /** 动态链接器的候选位置（ET_DYN 二进制靠它加载）。 */
    private static final String[] LINKERS = {
        "/system/bin/linker64",
        "/apex/com.android.runtime/bin/linker64",
    };

    private final Context ctx;
    private final SharedPreferences prefs;

    /** process 当前 Trae 子进程；null = 未启动。 */
    private volatile Process process;
    /** running 最近一次探活结论（tcp 可达且 HTTP 200）。由 tick 更新。 */
    public volatile boolean running = false;
    /** lastError 最近一次启动/运行错误（面板可见）。空 = 无错误。 */
    public volatile String lastError = "";
    /** startAttempts 启动尝试次数（诊断用：>0 无进程说明起来就崩）。 */
    public volatile int startAttempts = 0;
    /** lastArgv 最近一次实际执行的命令行（诊断用，直载 linker 时首项是 linker64）。 */
    public volatile String lastArgv = "";
    /** binaryPresent 二进制是否随 APK 正确解出（缺了就是打包问题）。 */
    public volatile boolean binaryPresent = false;

    public TraeGateway(Context ctx) {
        this.ctx = ctx.getApplicationContext();
        this.prefs = this.ctx.getSharedPreferences(PREF, Context.MODE_PRIVATE);
    }

    // ── 对外状态 ──────────────────────────────────────────────────────────

    public String baseUrl() {
        return "http://127.0.0.1:" + PORT;
    }

    public String consoleUrl() {
        return baseUrl() + CONSOLE_PATH;
    }

    /** apiKey 本机 Trae 网关的 Bearer 密钥（首次生成并持久化）。 */
    public String apiKey() {
        String k = prefs.getString("api_key", "");
        if (k != null && !k.isEmpty()) {
            return k;
        }
        k = generateKey();
        prefs.edit().putString("api_key", k).apply();
        return k;
    }

    /**
     * generateKey 生成一个本机密钥。
     *
     * 为什么不用 SecureRandom：这是**本机回环**服务的密钥（只绑 127.0.0.1），
     * 威胁模型是"同机其它 App 不该随便调"，不是"防暴力破解"。
     * java.util.UUID 的随机源在 Android 上同样来自 /dev/urandom，够用。
     */
    private static String generateKey() {
        return "sk-trae-" + java.util.UUID.randomUUID().toString().replace("-", "");
    }

    /** isProcessAlive 进程句柄是否还活着（不看 HTTP，只看进程）。 */
    public boolean isProcessAlive() {
        Process p = process;
        if (p == null) {
            return false;
        }
        try {
            return p.isAlive();
        } catch (Throwable t) {
            return false;
        }
    }

    // ── 生命周期 ──────────────────────────────────────────────────────────

    /**
     * tick 由 GatewayService 的探针线程周期性调用：负责"该起就起、起了就探"。
     *
     * @param mainGatewayReady 主网关是否已就绪。**false 时不起 Trae** ——
     *        避免主网关还没起来就抢 CPU/内存，也避免两个进程同时冷启动把
     *        老机器（R17，3.8G 可用）压出 swap 抖动。
     * @return 当前 Trae 是否可服务
     */
    public boolean tick(boolean mainGatewayReady) {
        if (!mainGatewayReady) {
            running = false;
            return false;
        }
        // 进程不在 → 尝试拉起（start 自身幂等，失败只记 lastError）。
        if (!isProcessAlive()) {
            start();
        }
        running = probe();
        return running;
    }

    /**
     * start 启动 Trae 子进程。幂等：已有存活进程直接返回 true。
     *
     * 不阻塞等待就绪（就绪由随后的 probe 在下一轮探针里确认）——原因：
     * 本方法跑在主网关的探针线程上，阻塞会把主网关的探活一起拖住。
     * 两者共用一条线程是**有意**的（见类头注释"保活"节）。
     */
    public synchronized boolean start() {
        if (isProcessAlive()) {
            return true;
        }
        startAttempts++;

        File bin = binaryFile();
        binaryPresent = bin != null && bin.exists();
        if (!binaryPresent) {
            lastError = "Trae 二进制缺失（APK 未正确打包 lib/arm64-v8a/" + BIN_NAME + "）";
            return false;
        }

        try {
            File authDir = new File(ctx.getFilesDir(), "trae/auths");
            File dataDir = new File(ctx.getFilesDir(), "trae/data");
            if (!authDir.exists() && !authDir.mkdirs()) {
                android.util.Log.w("WB2Hub", "trae authDir 创建失败");
            }
            if (!dataDir.exists() && !dataDir.mkdirs()) {
                android.util.Log.w("WB2Hub", "trae dataDir 创建失败");
            }

            // 先试直接 exec（nativeLibraryDir 的文件由系统解压，通常可执行）。
            Process p = tryExec(null, bin, authDir, dataDir);
            if (p == null) {
                // 直接 exec 被拒 → 换 linker64 显式加载（ET_DYN 的正规加载方式）。
                // 两条路都试遍还不行才认输，与 GatewayService 的候选哲学一致。
                String linker = firstExistingLinker();
                if (linker != null) {
                    lastArgv = linker + " " + bin.getAbsolutePath();
                    p = tryExec(linker, bin, authDir, dataDir);
                }
            }
            if (p == null) {
                lastError = "Trae 启动失败：直接 exec 与 linker64 加载均被拒";
                return false;
            }

            process = p;
            lastError = "";
            drainAsync(p);
            android.util.Log.i("WB2Hub", "trae gateway started: " + lastArgv);
            return true;
        } catch (Throwable t) {
            // 用 Throwable：某些 ROM 的 exec 失败会抛 Error 子类。
            lastError = "Trae 启动异常: " + t.getClass().getSimpleName() + ": " + t.getMessage();
            android.util.Log.e("WB2Hub", "trae start failed", t);
            return false;
        }
    }

    /** tryExec 按给定 linker（可 null）尝试起进程；失败返回 null 而不抛。 */
    private Process tryExec(String linker, File bin, File authDir, File dataDir) {
        try {
            java.util.List<String> argv = new java.util.ArrayList<>();
            if (linker != null) {
                argv.add(linker);
            }
            argv.add(bin.getAbsolutePath());
            if (linker == null) {
                lastArgv = bin.getAbsolutePath();
            }

            ProcessBuilder pb = new ProcessBuilder(argv);
            pb.directory(ctx.getFilesDir());
            pb.redirectErrorStream(true);

            java.util.Map<String, String> env = pb.environment();
            // 监听地址固定回环：Trae 是内部组件，不对外开放。
            env.put("TW2A_LISTEN", "127.0.0.1:" + PORT);
            env.put("TW2A_API_KEY", apiKey());
            env.put("TW2A_AUTH_DIR", authDir.getAbsolutePath());
            env.put("TW2A_STATE_FILE", new File(dataDir, "state.json").getAbsolutePath());
            env.put("TW2A_CALLBACK_PORT", String.valueOf(CALLBACK_PORT));
            // ★ 自动签到小时（上游默认 9，这里显式配 8）。
            env.put("TW2A_CHECKIN_HOUR", String.valueOf(CHECKIN_HOUR));
            // Android 的 app 环境是残缺的：TMPDIR/HOME 缺失会让 Go 的
            // os.TempDir() 回落 /tmp 而 ENOENT（与主网关同样的坑）。
            env.put("TMPDIR", ctx.getCacheDir().getAbsolutePath());
            env.put("HOME", ctx.getFilesDir().getAbsolutePath());

            return pb.start();
        } catch (Throwable t) {
            android.util.Log.w("WB2Hub", "trae exec attempt failed (linker=" + linker + "): " + t);
            return null;
        }
    }

    /** firstExistingLinker 返回第一个存在的 linker64 路径，都没有返回 null。 */
    private static String firstExistingLinker() {
        for (String s : LINKERS) {
            if (new File(s).exists()) {
                return s;
            }
        }
        return null;
    }

    /**
     * drainAsync 后台吃掉子进程输出。
     *
     * **必须做**：Go 进程往 stdout 写日志，管道缓冲区（约 64KB）写满后
     * 进程会阻塞在 write 上 —— 表现为"网关跑着但不再响应"。这是所有
     * 前台服务托管子进程的经典坑。
     *
     * 只写 logcat，不落盘：Trae 有自己的日志（data 目录），我们这里
     * 只为排障留一份，避免双写占空间。
     */
    private void drainAsync(final Process p) {
        Thread t = new Thread(new Runnable() {
            @Override
            public void run() {
                try {
                    BufferedReader r = new BufferedReader(
                        new InputStreamReader(p.getInputStream(), "UTF-8"));
                    String line;
                    while ((line = r.readLine()) != null) {
                        android.util.Log.i("WB2Hub", "[trae] " + line);
                    }
                } catch (Exception ignored) {
                    // 进程退出时流关闭：正常路径。
                }
                // 流结束 = 该进程已退出。不在这里重启 —— 由 tick 下一轮发现
                // isProcessAlive()==false 再拉起，避免与 tick 双线重启互相打架。
                android.util.Log.w("WB2Hub", "trae gateway exited");
            }
        }, "trae-drain");
        t.setDaemon(true);
        t.start();
    }

    /** stop 停止子进程（幂等）。Service 销毁时调用，确保不残留孤儿进程。 */
    public synchronized void stop() {
        Process p = process;
        process = null;
        running = false;
        if (p == null) {
            return;
        }
        try {
            p.destroy();
        } catch (Throwable ignored) {
        }
    }

    // ── 探活 ──────────────────────────────────────────────────────────────

    /**
     * probe 打它的 /healthz。只判"能不能连上 + 2xx/3xx"，不解析内容 ——
     * Trae 侧的状态详情在它自己的 Web 面板里，我们不需要复刻一份。
     */
    public boolean probe() {
        HttpURLConnection conn = null;
        try {
            conn = (HttpURLConnection) new URL(baseUrl() + "/healthz").openConnection();
            conn.setConnectTimeout(PROBE_TIMEOUT_MS);
            conn.setReadTimeout(PROBE_TIMEOUT_MS);
            int code = conn.getResponseCode();
            return code >= 200 && code < 400;
        } catch (Throwable t) {
            return false;
        } finally {
            if (conn != null) {
                try {
                    conn.disconnect();
                } catch (Throwable ignored) {
                }
            }
        }
    }

    /** binaryFile 二进制路径（nativeLibraryDir，与主网关同一落点策略）。 */
    private File binaryFile() {
        try {
            return new File(ctx.getApplicationInfo().nativeLibraryDir, BIN_NAME);
        } catch (Throwable t) {
            return null;
        }
    }
}