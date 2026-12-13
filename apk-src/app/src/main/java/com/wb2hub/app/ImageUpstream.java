// ImageUpstream.java — 托管图片上游进程（chatgpt2api）。
//
// ── 为什么是"第二个进程"而不是并进主网关 ──────────────────────────────
//
// ChatGPT 网页版反代要做两件主网关里没有的事：**Sentinel PoW 求解** 与
// **图片落盘缓存**（网页版回的是 file-service:// 引用，不能直用）。
// 社区已有的 chatgpt2api（Go，MIT）把这两件做对了，且自带 token 池与冷却。
// 因此进程级聚合：
//
//   · 本类：启动 / 探活 / 重启 / 停止 那个进程，并确保它和主网关**同 UID**
//     （不同 UID 在 Android 上互相访问不了 127.0.0.1 端口 —— 实测过）
//   · 它：拿 ChatGPT token、解 PoW、生图、缓存图片
//   · 主网关：把 /v1/images/* 反代过去（见 server/images_handler.go）
//
// ── 与 TraeGateway 的差异 ─────────────────────────────────────────────
//
//   1) 它没有 /healthz，探活用 GET /v1/models（无鉴权，200 即就绪）
//   2) 它读**工作目录下的 config.defaults.toml**（首次启动由本类写入）
//   3) 它要用 HTTP_PROXY 才能走 Clash —— 环境变量在 start时按设置注入
//   4) 它是 CGO_ENABLED=0 静态二进制，可直接 exec（linker64 兜底仍保留）

package com.wb2hub.app;

import android.content.Context;
import android.content.SharedPreferences;

import java.io.BufferedReader;
import java.io.File;
import java.io.FileOutputStream;
import java.io.InputStreamReader;
import java.net.HttpURLConnection;
import java.net.URL;

public final class ImageUpstream {

    /**
     * 上游监听端口（内部组件，固定回环）。主网关按这个地址反代。
     *
     * ★ 为什么不是 8080：实测 8080 被系统的 IPv6 监听（[::]:8080）占着，
     * 上游绑 0.0.0.0:8080 会直接 bind: address already in use 退出。
     * 18090 是随手挑的高位端口，避开常见服务。
     */
    public static final int PORT = 18090;
    /** 二进制文件名（与主网关同在 lib/arm64-v8a/）。 */
    private static final String BIN_NAME = "libc2a.so";
    /** 上游的管理密钥：主网关反代时用它换掉客户端的 key。 */
    public static final String APP_KEY = "chatgpt2api";
    /**
     * API_KEY 业务密钥（/v1/images/* 用）。
     *
     * ★ 与 APP_KEY 是**两个不同的键**（实测踩过）：上游 router 里
     *   /v1/images/* 挂 VerifyAPIKeyFunc(app.api_key)
     *   /v1/admin/*  挂 VerifyAppKey(app.app_key)
     * api_key 留空时中间件“无 key 即放行”，但带任何 key 反而 401；
     * 而 401 在网关侧只表现为 EOF（连接被上游提前关闭），极难定位。
     * 所以这里显式写死，并与网关 cmd/server 的 images.api_key 保持一致。
     */
    public static final String API_KEY = "wb2hub-images";
    /** 偏好文件名（网络出口等设置）。与主网关/拖车分开，互不覆盖。 */
    private static final String PREF = "wb2hub_image";
    /** 探活超时。 */
    private static final int PROBE_TIMEOUT_MS = 2500;

    private static final String[] LINKERS = {
        "/system/bin/linker64",
        "/apex/com.android.runtime/bin/linker64",
    };

    /**
     * DEFAULT_CONFIG 上游的默认配置。
     *
     * image_format 用 b64_json 而不是 url：上游的 url 指向它自己
     * （http://127.0.0.1:8080/v1/files/...），客户端拿不到这个地址；
     * b64_json 直接把图内联在响应里，最省事也最不容易错。
     *
     * model 是网页版聊天里触发画图用的 slug；gpt-5-3 实测能出图
     * （清单里已换成 gpt-5.6/gpt-6 系列，但服务端仍接受这个值）。
     */
    private static final String DEFAULT_CONFIG =
        "# 由 WB2Hub 生成；改动会在下次启动被覆盖，请改设置页\n" +
        "[app]\n" +
        "api_key = \"" + API_KEY + "\"\n" +
        "app_key = \"" + APP_KEY + "\"\n" +
        "image_format = \"b64_json\"\n" +
        "\n" +
        "[chatgpt]\n" +
        "model = \"gpt-5-3\"\n" +
        "sse_timeout = 300\n" +
        "poll_interval = 3\n" +
        "poll_max_wait = 180\n" +
        "\n" +
        "[token]\n" +
        "fail_threshold = 5\n" +
        "\n" +
        "[log]\n" +
        "log_all_requests = false\n";

    private final Context ctx;
    private final SharedPreferences prefs;

    private volatile Process process;
    /** running 最近一次探活结论。 */
    public volatile boolean running = false;
    /** lastError 最近一次启动/运行错误（面板可见）。 */
    public volatile String lastError = "";
    /** startAttempts 启动尝试次数（诊断用）。 */
    public volatile int startAttempts = 0;
    /**
     * onEgressFail 出站失败回调（由 GatewayService 注入，驱动内核自动重载）。
     *
     * ★ 为什么由这里上报：图片上游是**唯一真正打外网**的组件（经内核到
     *   chatgpt.com）。“节点全挂”表现为它这里失败，而内核自己探活是正常的
     *   （进程活着、端口在听）。所以在这一层计数才准。
     */
    public volatile Runnable onEgressFail;
    /** onEgressOk 出站成功回调（用于清零失败计数）。 */
    public volatile Runnable onEgressOk;

    /**
     * usedProxy 当前子进程实际带上的代理地址（空串 = 直连）。
     *
     * ★ 为什么要存：proxyUrl() 是**动态求值**的（会探 7890 是否在听），
     *   而环境变量只在 exec 那一刻注入。App 往往比 Clash 先起来：
     *   开机自启时 7890 还没监听 → 子进程拿到空代理 → 之后 Clash 起来了，
     *   但进程已经带着错误的环境变量在跑，tick() 只判断「活着就返回 true」，
     *   于是永远不重启。实测症状就是：装机后 /proc/<pid>/environ 里没有 PROXY。
     *   修法：记录启动时用上的代理，与当前期望不一致就重启子进程。
     */
    private volatile String usedProxy = null;

    public ImageUpstream(Context ctx) {
        this.ctx = ctx.getApplicationContext();
        this.prefs = this.ctx.getSharedPreferences(PREF, Context.MODE_PRIVATE);
    }

    public String baseUrl() {
        return "http://127.0.0.1:" + PORT;
    }

    /**
     * proxyUrl 上游实际要用的出口（空 = 直连）。
     *
     * ★★ 这里有一层「自动退回」，是踩出来的：
     * 设置页可以选「内置内核」，但内核能不能用取决于**节点是否还活着** ——
     * 免费节点域名是分钟级轮换的，节点全挂时内核进程活着、端口在听，
     * 可上游一个请求都发不出去，而用户看到的是「生图失败」。
     *
     * 所以：配的是内核端口但那个端口连不通时，**自动退到外部 Clash 的 7890**
     * （如果它在）。这样「有 Clash 就一定能用」，不会因为节点失效就整条链路瘫。
     *
     * 探测结果缓存 10 秒：每次启动子进程只探一次，但也不会把死状态记太久。
     */
    public String proxyUrl() {
        String v = prefs.getString("proxy", null);
        // ★ 空串也可能是「历史版本默认写成直连」留下的：老代码把默认值定为 ""，
        //   一旦有人点过「直连」就会永久存成空串。所以「null 或空串」都当未配置，
        //   走默认出口；只有非空的显式值才尊重用户选择。
        if (v == null || v.trim().isEmpty()) {
            // ★ 从未设置过：**默认优先外部 Clash**。
            //
            // 为什么默认不是“直连”也不是“内核”：
            //   · 直连在国内必然失败（chatgpt.com 被墙 + DNS 投毒）；
            //   · 内核要先有可用节点，而节点来源不由我们控制；
            //   · 外部 Clash 是**用户自己配好的、一定可用的出口**（实测 200）。
            // 选它作默认，用户装完就能出图；之后想换内核再去设置页切。
            if (portAlive(clashPort())) {
                return clashProxyUrl();
            }
            return "";
        }
        v = v.trim();
        if (!v.contains(String.valueOf(ProxyKernel.MIXED_PORT))) {
            return v; // 不是内核端口（外部 Clash / 自定义），原样用
        }
        // 配的是内置内核：先看它通不通
        if (portAlive(ProxyKernel.MIXED_PORT)) {
            return v;
        }
        // 内核不通 → 退回外部 Clash
        if (portAlive(clashPort())) {
            android.util.Log.i("WB2Hub", "kernel proxy unreachable, fallback to clash " + clashPort());
            return clashProxyUrl();
        }
        return v; // 两个都不通：保持原样（错误信息更有针对性）
    }

    /** 外部 Clash 的混合端口（mihomo/clash 默认）。 */
    public static final int EXTERNAL_CLASH_PORT = 7890;

    /**
     * clashPort 用户实际配置的外部代理端口（3.63）。
     *
     * ★ 为什么必须可配：7890 只是 mihomo/Clash 的**默认**混合端口，不是协议规定。
     *   用户的 Clash 完全可能开在 7891 / 7897 / 1080 / 2080，也可能自己改过。
     *   写死常量的后果是「Clash 明明开着，App 却一直说找不到出口」——
     *   而错误信息只会说「连不上」，完全指不到端口这一层。
     *
     * 存 prefs 的 "clashPort"（与 egress/proxy 同一个 wb2hub_image 文件）。
     * 缺省 7890 保持既有行为；非法值（<1 或 >65535）也回落到 7890，
     * 避免用户填错一个字符就让整条链路瘫掉。
     */
    public int clashPort() {
        int p = prefs.getInt("clashPort", EXTERNAL_CLASH_PORT);
        if (p < 1 || p > 65535) {
            return EXTERNAL_CLASH_PORT;
        }
        return p;
    }

    /**
     * clashPortStatic 读端口的静态入口（设置页在还没拿到实例时用）。
     *
     * 为什么需要：端口是**全局配置**，而设置页可能在内核/上游实例未创建时就要
     * 显示它（比如用户一进来就点端口按钮）。用实例方法会逼调用方先拿实例，
     * 拿不到就 NPE —— 这正是第一次编译失败的原因。
     * 同一份存储、同一套校验，不另立真源。
     */
    public static int clashPortStatic(Context ctx) {
        android.content.SharedPreferences p = ctx.getApplicationContext()
            .getSharedPreferences("wb2hub_image", Context.MODE_PRIVATE);
        int v = p.getInt("clashPort", EXTERNAL_CLASH_PORT);
        if (v < 1 || v > 65535) {
            return EXTERNAL_CLASH_PORT;
        }
        return v;
    }
/** setClashPortStatic 静态写入口（设置页用），语义与实例版一致。 */
    public static void setClashPortStatic(Context ctx, int port) {
        if (port < 1 || port > 65535) {
            return;
        }
        ctx.getApplicationContext()
            .getSharedPreferences("wb2hub_image", Context.MODE_PRIVATE)
            .edit().putInt("clashPort", port).commit();
    }

    /**
     * kernelEnabledStatic 读内核开关的静态入口（3.64）。
     *
     * ★ 为什么必须有不依赖实例的读法：设置页原来写的是
     *   `kk == null || kk.isEnabled()` —— `||` 短路，kk 为 null 时压根不调
     *   isEnabled()，于是「网关服务还没起」被当成「内核已启用」显示。
     *   用户明明关了，重开 App 却看到开关在「启用」，以为没保存。
     *
     * 注意存储位置是 **wb2hub_kernel**（ProxyKernel.PREF），不是 wb2hub_image。
     * 两者不能混：混了就变成两个真源，改一处另一处不生效。
     */
    public static boolean kernelEnabledStatic(Context ctx) {
        return ctx.getApplicationContext()
            .getSharedPreferences("wb2hub_kernel", Context.MODE_PRIVATE)
            .getBoolean("enabled", true);
    }

    /** setClashPort 保存用户填的外部代理端口；非法值忽略。 */
    public void setClashPort(int p) {
        if (p < 1 || p > 65535) {
            return;
        }
        // 与 enabled 同理用 commit：这是「改完必须活到下次启动」的设置。
        prefs.edit().putInt("clashPort", p).commit();
    }

    /** clashProxyUrl 按当前端口拼出外部代理地址。 */
    public String clashProxyUrl() {
        return "http://127.0.0.1:" + clashPort();
    }

    /**
     * portAlive 探测本机端口是否可连（TCP 建连，不读数据）。
     *
     * 用 Socket 而不是 HTTP：内核/Clash 的端口对任意 GET 的响应码各不相同，
     * 「能建 TCP」已经足够判断「它在监听」。超时给 400ms —— 本机回环正常是亚毫秒级。
     */
    static boolean portAlive(int port) {
        java.net.Socket s = null;
        try {
            s = new java.net.Socket();
            s.connect(new java.net.InetSocketAddress("127.0.0.1", port), 400);
            return true;
        } catch (Throwable t) {
            return false;
        } finally {
            if (s != null) {
                try { s.close(); } catch (Throwable ignored) { }
            }
        }
    }

    public void setProxyUrl(String v) {
        prefs.edit().putString("proxy", v == null ? "" : v.trim()).apply();
    }

    /** isProcessAlive 只看进程句柄，不看 HTTP。 */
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

    /**
     * tick 由 GatewayService 的探针线程周期性驱动：该起就起、起了就探。
     *
     * @param mainGatewayReady 主网关未就绪时不起（避免冷启动互抢内存）。
     */
    public boolean tick(boolean mainGatewayReady) {
        if (!mainGatewayReady) {
            running = false;
            return false;
        }
        if (!isProcessAlive()) {
            start();
        } else {
            // ★ 代理出口变了（典型场景：Clash 比 App 晚启动）→ 必须重启子进程，
            //   否则它带着启动那一刻的（可能为空的）环境变量一直跑到底。
            String want = proxyUrl();
            if (usedProxy != null && !want.equals(usedProxy)) {
                android.util.Log.i("WB2Hub", "image upstream proxy changed [" + usedProxy
                        + "] -> [" + want + "], restarting");
                stop();
                start();
            }
        }
        running = probe();
        return running;
    }

    /** start 启动上游进程（幂等）。 */
    public synchronized boolean start() {
        if (isProcessAlive()) {
            return true;
        }
        startAttempts++;

        File bin = binaryFile();
        if (bin == null || !bin.exists()) {
            lastError = "图片上游二进制缺失（APK 未打包 lib/arm64-v8a/" + BIN_NAME + "）";
            return false;
        }
        try {
            File work = new File(ctx.getFilesDir(), "c2a");
            if (!work.exists() && !work.mkdirs()) {
                lastError = "无法创建 c2a 工作目录";
                return false;
            }
            writeConfigIfNeeded(work);

            Process p = tryExec(null, bin, work);
            if (p == null) {
                String linker = firstExistingLinker();
                if (linker != null) {
                    p = tryExec(linker, bin, work);
                }
            }
            if (p == null) {
                lastError = "图片上游启动被拒（直接 exec 与 linker64 均失败）";
                return false;
            }
            process = p;
            lastError = "";
            drainAsync(p);
            android.util.Log.i("WB2Hub", "image upstream started (proxy=" + proxyUrl() + ")");
            return true;
        } catch (Throwable t) {
            lastError = "图片上游启动异常: " + t.getClass().getSimpleName() + ": " + t.getMessage();
            android.util.Log.e("WB2Hub", "image upstream start failed", t);
            return false;
        }
    }

    /** writeConfigIfNeeded 首次（或内容不符）时写默认配置。 */
    private void writeConfigIfNeeded(File work) {
        File cfg = new File(work, "config.defaults.toml");
        if (cfg.exists() && cfg.length() > 0) {
            // ★ 幂等升级：老版本写下的配置里 api_key 为空（那时还没发现
            // /v1/images/* 用的是 api_key 而不是 app_key），空值会让网关
            // 拿着 key 去调反被 401。这里只在**确实为空**时补写，不动用户其它改动。
            try {
                String cur = new String(java.nio.file.Files.readAllBytes(cfg.toPath()), "UTF-8");
                if (cur.contains("api_key = \"\"")) {
                    String fixed = cur.replace("api_key = \"\"",
                        "api_key = \"" + API_KEY + "\"");
                    try (FileOutputStream out = new FileOutputStream(cfg)) {
                        out.write(fixed.getBytes("UTF-8"));
                    }
                    android.util.Log.i("WB2Hub", "c2a 配置补写 api_key（老配置升级）");
                }
            } catch (Throwable t) {
                android.util.Log.w("WB2Hub", "读 c2a 配置失败: " + t);
            }
            return;
        }
        try (FileOutputStream out = new FileOutputStream(cfg)) {
            out.write(DEFAULT_CONFIG.getBytes("UTF-8"));
        } catch (Throwable t) {
            android.util.Log.w("WB2Hub", "写 c2a 配置失败: " + t);
        }
    }

    private Process tryExec(String linker, File bin, File work) {
        try {
            java.util.List<String> argv = new java.util.ArrayList<>();
            if (linker != null) {
                argv.add(linker);
            }
            argv.add(bin.getAbsolutePath());

            ProcessBuilder pb = new ProcessBuilder(argv);
            pb.directory(work);
            pb.redirectErrorStream(true);

            java.util.Map<String, String> env = pb.environment();
            // ★ 端口必须由这里指定：上游代码是 envInt("SERVER_PORT", 8080)，
            // 默认 8080，而系统里 8080 已被 IPv6 监听占着 —— 不覆盖就 bind 失败。
            env.put("SERVER_PORT", String.valueOf(PORT));
            // 只绑回环：它是内部组件，不对外。
            env.put("SERVER_HOST", "127.0.0.1");
            // Android 的 app 环境残缺：TMPDIR/HOME 缺失会让 Go 的 TempDir() 回落 /tmp
            env.put("TMPDIR", ctx.getCacheDir().getAbsolutePath());
            env.put("HOME", ctx.getFilesDir().getAbsolutePath());
            // ★ 出站代理：Clash 的混合端口。Go 的 http.Client 默认读这两个变量。
            String proxy = proxyUrl();
            usedProxy = proxy;
            if (!proxy.isEmpty()) {
                env.put("HTTP_PROXY", proxy);
                env.put("HTTPS_PROXY", proxy);
                env.put("http_proxy", proxy);
                env.put("https_proxy", proxy);
            }
            return pb.start();
        } catch (Throwable t) {
            android.util.Log.w("WB2Hub", "c2a exec failed (linker=" + linker + "): " + t);
            return null;
        }
    }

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
     * 必须做：Go 往 stdout 写日志，管道缓冲（约 64KB）满了进程会阻塞在 write，
     * 表现为"进程活着但不再响应"。这是托管子进程的经典坑。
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
                        android.util.Log.i("WB2Hub", "[c2a] " + line);
                    }
                } catch (Exception ignored) {
                }
                android.util.Log.w("WB2Hub", "image upstream exited");
            }
        }, "c2a-drain");
        t.setDaemon(true);
        t.start();
    }

    public synchronized void stop() {
        Process p = process;
        process = null;
        running = false;
        if (p == null) {
            return;
        }
        try {
            p.destroy();
            // ★ 必须等它真死。只 destroy() 就 return，紧接着 start() 会撞上旧进程
            //   还没释放的 18090，Go 侧报 "bind: address already in use" 却仍打印
            //   "listening"（它不把 listen 错误当致命），结果新进程活着但没监听。
            for (int i = 0; i < 40 && p.isAlive(); i++) {
                Thread.sleep(50);
            }
            if (p.isAlive()) {
                p.destroyForcibly();
                for (int i = 0; i < 20 && p.isAlive(); i++) {
                    Thread.sleep(50);
                }
            }
        } catch (Throwable ignored) {
        }
    }

    /**
     * ★ 必须带 API_KEY。旧注释写「这个端点无鉴权」，**那是错的**：
     *   实测不带 Authorization 返回 **401**，带上 `Bearer wb2hub-images` 才 200。
     *   而探活只认 2xx/3xx，于是 401 被当成「未就绪」—— 上游明明跑得好好的，
     *   界面却永远「上游启动中…」。这类“探活与真实接口要求不一致”的假阴性
     *   比真故障更难查：进程、端口、日志全都正常。
     */
    public boolean probe() {
        HttpURLConnection conn = null;
        try {
            conn = (HttpURLConnection) new URL(baseUrl() + "/v1/models").openConnection();
            conn.setConnectTimeout(PROBE_TIMEOUT_MS);
            conn.setReadTimeout(PROBE_TIMEOUT_MS);
            conn.setRequestProperty("Authorization", "Bearer " + API_KEY);
            int code = conn.getResponseCode();
            // ★ 401/403 也算**就绪**：能回 HTTP 状态就说明进程已经在监听。
            //   之前只看 2xx/3xx，一旦 api_key 与配置不一致就永远显示
            //   「上游启动中…」，把「鉴权失败」误报成「没起来」，极难排查。
            return code > 0;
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

    private File binaryFile() {
        try {
            return new File(ctx.getApplicationInfo().nativeLibraryDir, BIN_NAME);
        } catch (Throwable t) {
            return null;
        }
    }
}