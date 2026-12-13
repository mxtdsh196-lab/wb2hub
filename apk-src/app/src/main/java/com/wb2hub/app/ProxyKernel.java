        // ProxyKernel.java
        // 内置代理内核（mihomo 裁剪版）的进程托管。
        //
        // ================== 为什么需要这个东西 ==================
        // 用户要求「不用装 Clash、应用自带代理」，且「要轻量」。方案定为把 mihomo
        // 裁剪版（34.7MB，只保留 vmess/http/socks 拨号能力）打进 APK，由本类托管成
        // 常驻子进程，图片上游（chatgpt2api）通过 HTTP_PROXY 指向它的混合端口。
        //
        // ================== 实测过的关键事实 ==================
        // ① **必须同 UID**：不同 UID 互相访问不了 127.0.0.1 端口（proot 里访问不到
        //    App 的 7863，反向同理）。所以内核必须由本 App exec 起来。
        // ② **geo 文件一个都不要**：只要配置里不出现 GEOIP/GEOSITE/IP-ASN 规则，
        //    内核就完全不碰 geodata。反之（实测复现 3 次）它会去 github.com 下载
        //    geoip.metadb，而本机 github.com 直连不通 —— 日志停在
        //    「Can't find MMDB, start download」再也不动，端口永不监听。所以本类
        //    生成的配置**只用 DOMAIN-SUFFIX 规则**。
        // ③ **订阅里的 9904 行配置不能直接用**：那是给整机代理的（9018 条规则 +
        //    GEOIP）。我们只需要让 openai/chatgpt 走代理，2~4 条规则足够，启动 4ms。
        // ④ 节点域名**分钟级轮换**：每次拉订阅 server 都变，旧快照的节点必然失效。
        //    所以订阅必须支持「填在设置页、启动时现拉」。
        //
        // ================== 端口约定 ==================
        //   混合代理  127.0.0.1:17910   （HTTP_PROXY 指这里）
        //   管理接口  127.0.0.1:19110   （切换节点、测速用）
        // 挑高位是为了避开 7890（用户自己的 Clash）、8080（系统 IPv6 占用）、
        // 18090（图片上游）。

package com.wb2hub.app;

import android.content.Context;
import android.content.SharedPreferences;
import android.util.Log;

import java.io.BufferedReader;
import java.io.File;
import java.io.FileOutputStream;
import java.io.InputStream;
import java.io.InputStreamReader;
import java.io.OutputStream;
import java.net.HttpURLConnection;
import java.net.URL;
import java.net.URLEncoder;
import java.util.ArrayList;
import java.util.List;

public final class ProxyKernel {

    /** 混合端口（HTTP + SOCKS 同端口）。图片上游的 HTTP_PROXY 指这里。 */
    public static final int MIXED_PORT = 17910;
    /** 管理接口端口（只用回环）。 */
    public static final int API_PORT = 19110;

    /**
     * EGRESS_FAILS_BEFORE_RELOAD 连续多少次真实出站失败后自动热重载配置。
     *
     * 取 2 的理由：1 会把偶发的一次网络抖动也当成“节点挂了”，每次抖都拉订阅；
     * 3 以上则要等更久才发现（节点轮换是分钟级，生图又要 20 秒，拖太久）。
     */
    private static final int EGRESS_FAILS_BEFORE_RELOAD = 2;
    /**
     * 失败换节点阈值。
     *
     * 为什么不是 1：偶发单次失败（TUN 抖动、DNS 瞬时错）换节点会让
     * 当前连接白白重建、还可能从好节点换到坏节点。2 次能排除瞬时抖动。
     */
    private static final int EGRESS_FAILS_BEFORE_ROTATE = 2;
    /** 两次换节点之间的最小间隔（毫秒）。免费节点分钟级波动，太频会刷上游。 */
    private static final long ROTATE_MIN_INTERVAL_MS = 60_000L;
    /**
     * 探测单个节点的上游超时（毫秒）。比默认 5000 短，失败早点放弃。
     *
     * 注意别和类里已有的 PROBE_TIMEOUT_MS 混了：那个是「和内核 API 说话」
     * 的超时（2000ms），这里是「让节点去探 chatgpt.com」的超时。
     */
    private static final int NODE_PROBE_TIMEOUT_MS = 3000;
    /** 延迟低于这个值就算够用，不再继续探剩下的。 */
    private static final int GOOD_ENOUGH_MS = 1500;
    /** delayOf 默认上游超时。 */
    private static final int DELAY_TIMEOUT_MS = 5000;
    /** 内核二进制名（与其它可执行文件同在 lib/arm64-v8a/）。 */
    private static final String BIN_NAME = "libmihomo.so";
    /** 偏好文件名。 */
    private static final String PREF = "wb2hub_kernel";
    /** 探活 / 拉配置的超时。 */
    private static final int PROBE_TIMEOUT_MS = 2000;
    private static final int FETCH_TIMEOUT_MS = 20000;
    /** 停进程时等待其真正退出的上限（3.63）。超时则 destroyForcibly。 */
    private static final long STOP_WAIT_MS = 3000L;

    /**
     * 走代理的域名后缀。
     *
     * ★ 只列真正需要的：每多一条就多一次判断，而且太多会让「哪些走代理」
     * 变得不可预期。chatgpt.com 是网页版反代的目标；oaistatic/oaiusercontent
     * 是它的静态资源与图片存储；openai.com 是 API。
     */
    private static final String[] PROXY_SUFFIXES = {
        "openai.com",
        "chatgpt.com",
        "chatgpt.livekit.cloud",
        "oaistatic.com",
        "oaiusercontent.com",
    };

    private static final String[] LINKERS = {
        "/system/bin/linker64",
        "/apex/com.android.runtime/bin/linker64",
    };

    private final Context ctx;
    private final SharedPreferences prefs;

    private volatile Process process;
    /** running 最近一次探活结论。 */
    public volatile boolean running = false;
    /** lastError 最近一次启动/运行错误（面板可见）。 */
    public volatile String lastError = "";
    /** startAttempts 启动尝试次数（诊断用）。 */
    public volatile int startAttempts = 0;
    /** nodeCount 本次配置里的节点数。 */
    public volatile int nodeCount = 0;
    /** activeNode 当前选中的节点名。 */
    public volatile String activeNode = "";
    /** lastDelayMs 最近一次对当前节点的测速结果（-1 未知）。 */
    public volatile int lastDelayMs = -1;
    /**
     * autoPickEnabled 是否允许「自动测速选最快」这个动作。
     *
     * ★ 为什么要给开关：自动测速会**主动改变**当前节点。而免费节点在
     *   分钟级轮换，“最快”和“能用”不是一回事（实测 7 个节点里 2 个延迟
     *   正常但到不了 chatgpt）。想自己盯一个节点的人，被自动改掉会以为是 bug。
     *   默认开（首次使用省事），关掉后只在用户手动点选时才切。
     */
    public boolean autoPickEnabled() {
        return prefs.getBoolean("autoPick", true);
    }

    public void setAutoPickEnabled(boolean v) {
        prefs.edit().putBoolean("autoPick", v).apply();
    }

    /**
     * starting 进程已拉起但管理接口还没应答（正在拉订阅 / 解析配置）。
     *
     * ★ 为什么需要单独一个状态：从 exec 到端口可监听要 1~3 秒（现拉订阅 +
     *   写配置 + 解析）。这段窗口里进程是活的但 probe() 必然失败，UI 若只
     *   分「就绪/未就绪」就会在这 1~3 秒里把界面染成警告色，看着像坏了。
     *   有它就能显示「启动中…」而不是「未就绪」。
     */
    public volatile boolean starting = false;
    /** lastProbeAt 上次探活时间（诊断用）。 */
    public volatile long lastProbeAt = 0;
    /**
     * speedTesting 自动测速正在进行中（去重标记）。
     *
     * ★ 为什么必须有：探针每 5 秒一轮，测速要十几秒；没有这个标记，
     *   每一轮探针都会再开一个测速线程，线程越堆越多、把内核的
     *   /proxies/{name}/delay 接口打满。
     */
    public volatile boolean speedTesting = false;
    /**
     * egressFails 连续出站失败计数（由 GatewayService 在真实请求失败时累加）。
     *
     * ★ 为什么用「真实请求失败」而不是「探活失败」：探活只证明内核在跑，
     *   证明不了**节点能用**。节点域名分钟级轮换，内核活着但全节点失效是常态，
     *   那才是需要重载的时刻。
     */
    public volatile int egressFails = 0;
    /** lastReloadAt 上次自动重载的时间戳（毫秒），用于节流。 */
    public volatile long lastReloadAt = 0;
    /** 上次换节点的时间戳（毫秒），用于节流。 */
    public volatile long lastRotateAt = 0;

    public ProxyKernel(Context ctx) {
        this.ctx = ctx.getApplicationContext();
        this.prefs = this.ctx.getSharedPreferences(PREF, Context.MODE_PRIVATE);
    }

    public String apiBase() {
        return "http://127.0.0.1:" + API_PORT;
    }

    /** proxyUrl 给图片上游用的代理地址。 */
    public String proxyUrl() {
        return "http://127.0.0.1:" + MIXED_PORT;
    }

    /**
     * 订阅项：一条 Clash 订阅 + 可选备注。
     *
     * ★ 为什么要存多份：免费机场的节点分钟级轮换，一条订阅挂了就得换；
     *   而不同机场的节点质量差异很大（有的能到 chatgpt、有的不能），
     *   留几条并排手动切，比每次重新找订阅快。
     */
    public static final class Sub {
        public String url;
        public String name;
        Sub(String url, String name) { this.url = url; this.name = name; }
    }

    /**
     * subs() 返回订阅列表。
     *
     * 存储格式：一行一条 `名称	链接`。为什么不用 JSON：这里只有两个字段，
     * 而且**名称和链接都不允许含制表符/换行**（保存时会清洗），手写一行
     * 解析比引 JSON 依赖轻得多，出问题也肉眼可查。
     */
    public java.util.List<Sub> subs() {
        java.util.List<Sub> out = new java.util.ArrayList<>();
        String raw = prefs.getString("subs", "");
        if (raw == null) return out;
        for (String line : raw.split("\n")) {
            int t = line.indexOf('\t');
            if (t <= 0) continue;
            String nm = line.substring(0, t);
            String u = line.substring(t + 1).trim();
            if (!u.isEmpty()) out.add(new Sub(u, nm));
        }
        return out;
    }

    private void saveSubs(java.util.List<Sub> list) {
        StringBuilder sb = new StringBuilder();
        for (Sub s : list) {
            if (sb.length() > 0) sb.append('\n');
            sb.append(clean(s.name)).append('\t').append(clean(s.url));
        }
        prefs.edit().putString("subs", sb.toString()).apply();
    }

    /** addSub 追加一条订阅（同链接不重复加）。 */
    public void addSub(String name, String url) {
        String u = url == null ? "" : url.trim();
        if (u.isEmpty()) return;
        java.util.List<Sub> list = subs();
        for (Sub s : list) {
            if (s.url.equals(u)) return;
        }
        list.add(new Sub(u, name == null || name.trim().isEmpty() ? autoName(u) : name.trim()));
        saveSubs(list);
    }

    /** removeSub 按链接删一条。 */
    public void removeSub(String url) {
        java.util.List<Sub> list = subs();
        for (int i = 0; i < list.size(); i++) {
            if (list.get(i).url.equals(url)) { list.remove(i); break; }
        }
        saveSubs(list);
    }

    /** autoName 从链接里取一个可读的默认名（域名首段）。 */
    public static String autoName(String url) {
        try {
            java.net.URL u = new java.net.URL(url);
            String h = u.getHost();
            if (h != null && h.contains(".")) return h.substring(0, h.indexOf('.'));
        } catch (Throwable ignored) { }
        return "订阅";
    }

    /** clean 去掉会破坏存储格式的字符。 */
    private static String clean(String v) {
        if (v == null) return "";
        return v.replace("\t", " ").replace("\n", " ").replace("\r", " ").trim();
    }

    /** subscribeUrl 兼容旧接口：返回第一条订阅（无则空）。 */
    public String subscribeUrl() {
        java.util.List<Sub> l = subs();
        return l.isEmpty() ? "" : l.get(0).url;
    }

    /**
     * activeSub 当前选中的订阅链接（空 = 用第一条）。
     *
     * 用途：测速与列表展示都只跑当前这条，避免一次拉三份订阅把启动拖慢。
     */
    public String activeSub() {
        String v = prefs.getString("activeSub", "");
        if (v != null && !v.trim().isEmpty()) return v.trim();
        return subscribeUrl();
    }

    public void setActiveSub(String url) {
        prefs.edit().putString("activeSub", url == null ? "" : url.trim()).apply();
    }

    /**
     * manualNode 用户手动指定的节点名（空 = 不指定，走自动测速）。
     *
     * ★ 为什么“手动”要能压过“自动”：自动测速只反映**当时**的连通性，
     *   而免费节点随时在变；用户可能已经知道某个节点能出图（别的不行），
     *   这时每次启动都被改成“最快那个”反而是错的。所以手动选了就永久生效，
     *   直到用户换掉或者那个节点在订阅里消失。
     */
    public String manualNode() {
        String v = prefs.getString("manualNode", "");
        return v == null ? "" : v.trim();
    }

    public void setManualNode(String node) {
        prefs.edit().putString("manualNode", node == null ? "" : node.trim()).apply();
    }

    /** isEnabled 是否启用内置内核（关掉就走「直连/外部 Clash」）。 */
    public boolean isEnabled() {
        boolean v = prefs.getBoolean("enabled", true);
        // ★ 启动时打一行（3.63）：排查「明明关了，重启又自己开了」时，
        //   必须先知道**读到的值是什么**——是写入没落盘（apply 的坑），
        //   还是别处又把它写回 true。不打这一行就只能靠猜。
        //   只在值变化时打，避免 tick 每轮刷屏。
        if (lastLoggedEnabled == null || v != lastLoggedEnabled.booleanValue()) {
            lastLoggedEnabled = Boolean.valueOf(v);
            Log.i("WB2Hub", "kernel isEnabled=" + v
                + "（来自 " + PREF + "/enabled，缺省 true）");
        }
        return v;
    }

    /** lastLoggedEnabled 上次打日志的 enabled 值，避免刷屏。 */
    private volatile Boolean lastLoggedEnabled = null;

    public void setEnabled(boolean v) {
        // ★ 必须用 commit() 而不是 apply()（3.63 修）。
        //
        // apply() 只把改动排进内存队列、由后台线程异步落盘。用户点完开关
        // 立刻杀进程/关机时，这次写入可能**根本没落盘** —— 重启后读到的还是
        // 旧值 true，表现就是「每次打开都要重新关一次」。
        //
        // 这是全项目唯一一个「用户改了必须活到下次启动」的开关，且写入是
        // 单键布尔、耗时在毫秒级，同步落盘的代价完全可以接受。
        prefs.edit().putBoolean("enabled", v).commit();
    }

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
     * tick 由 GatewayService 探针线程驱动：该起就起、起了就探。
     *
     * @param mainGatewayReady 主网关未就绪时不起（避免冷启动互抢内存）。
     */
    public boolean tick(boolean mainGatewayReady) {
        // ★ 判据必须是 activeSub() 而不是 subscribeUrl()：
        //   subscribeUrl() 只返回**第一条**订阅（老单订阅接口的兼容壳），
        //   而 UI 用的是 activeSub()。用户选第二条订阅时，这里会判成
        //   「没配订阅」直接 return false，内核永远不起、界面永远「未就绪」。
        //   同一逻辑只能有一条真源，统一按 activeSub() 判。
        // ★ 关闭开关必须**真的停进程**，不能只置 running=false。
        //   只置标志会让 mihomo 继续占着混合端口、继续吃内存，
        //   用户看到「已关闭」，ps 里进程还活着 —— 那不叫开关。
        if (!isEnabled()) {
            if (isProcessAlive()) {
                stop();
                Log.i("WB2Hub", "kernel stopped: 开关已关闭（enabled=false）");
            }
            running = false;
            starting = false;
            return false;
        }
        if (!mainGatewayReady || activeSub() == null || activeSub().isEmpty()) {
            running = false;
            starting = false;
            // 日志要打出**每个判据的实际值**：只说「没就绪」查不出是哪个条件拦的
            Log.i("WB2Hub", "kernel tick skipped: ready=" + mainGatewayReady
                + " enabled=" + isEnabled()
                + " activeSub=" + (activeSub().isEmpty() ? "(空)" : "ok"));
            return false;
        }
        if (!isProcessAlive()) {
            starting = true;   // 进程起来了但还没监听
            start();
        }
        running = probe();
        lastProbeAt = System.currentTimeMillis();
        if (running) {
            starting = false;
            // 对账：内核可能自己改了选择（select 组默认取第一项 / 自动测速），
            // 不同步就会出现「内核在用日本1、界面写未选节点」。
            syncActiveNode();
        }
        if (running && activeNode.isEmpty()) {
            // ① 先按用户的手动选择应用；该节点不在本次订阅里就退回②。
            String want = manualNode();
            if (!want.isEmpty() && nodes().contains(want) && selectNode(want)) {
                lastDelayMs = delayOf(want);
                Log.i("WB2Hub", "kernel applied manual node: " + want);
            }
        }
        // ★ 两级自愈：便宜的先做，贵的后做。
        //
        //   ① 换节点（rotateOnFail）：改 selector，几十毫秒。绝大多数失败
        //      只是「选到了刚坏的那个节点」——实测日本1 挂、其余 6 个都通。
        //   ② 换完还失败才重载：拉订阅 + 解析 + 重建，1~3 秒。只有「整批
        //      节点都过期」（订阅域名轮换）才走到这一步。
        //
        // 这样做的电量意义：旧实现一旦失败就直接重载，等于每次网络抖动都
        // 付一次订阅拉取的代价。现在只有真的整批失效才拉。
        if (running && egressFails >= EGRESS_FAILS_BEFORE_ROTATE) {
            egressFails = 0;
            String swapped = rotateOnFail();
            if (swapped != null) {
                Log.i("WB2Hub", "kernel self-heal: rotated (cheap path)");
            } else if (System.currentTimeMillis() - lastReloadAt > 90_000L) {
                lastReloadAt = System.currentTimeMillis();
                Log.i("WB2Hub", "kernel self-heal: reload config (expensive path)");
                reload();
            }
        }
        return running;
    }

    /** start 启动内核（幂等）。 */
    public synchronized boolean start() {
        if (isProcessAlive()) {
            return true;
        }
        // ★ 开关关闭时**不许起**：这是「内核开关」的唯一真源。
        //   此前 tick 只拿 isEnabled() 做提前返回，start() 完全不看它，
        //   于是 setEnabled(false) 之后任何 restartProxyKernel() 都能把进程
        //   重新拉起来 —— 用户关了等于没关。守卫必须放在 start 入口，
        //   因为调用方不止一处（tick / 设置页 / restart），堵漏要堵在最低层。
        if (!isEnabled()) {
            lastError = "内核已在设置里关闭";
            running = false;
            starting = false;
            return false;
        }
        startAttempts++;

        File bin = binaryFile();
        if (bin == null || !bin.exists()) {
            lastError = "内核二进制缺失（APK 未打包 lib/arm64-v8a/" + BIN_NAME + "）";
            return false;
        }
        try {
            File work = new File(ctx.getFilesDir(), "kernel");
            if (!work.exists() && !work.mkdirs()) {
                lastError = "无法创建内核工作目录";
                return false;
            }

            // ① 现拉订阅 → 生成极简配置。拉不到就复用上一次写好的配置
            //    （节点可能已失效，但至少内核能起来、UI 能显示状态）。
            boolean fresh = fetchAndWriteConfig(work);
            if (!fresh && !new File(work, "config.yaml").exists()) {
                lastError = "订阅拉取失败且无历史配置";
                return false;
            }

            Process p = tryExec(null, bin, work);
            if (p == null) {
                String linker = firstExistingLinker();
                if (linker != null) {
                    p = tryExec(linker, bin, work);
                }
            }
            if (p == null) {
                lastError = "内核启动被拒（直接 exec 与 linker64 均失败）";
                return false;
            }
            process = p;
            lastError = "";
            drainAsync(p);
            Log.i("WB2Hub", "proxy kernel started (nodes=" + nodeCount
                + ", fresh=" + fresh + ")");
            return true;
        } catch (Throwable t) {
            lastError = "内核启动异常: " + t.getClass().getSimpleName() + ": " + t.getMessage();
            Log.e("WB2Hub", "proxy kernel start failed", t);
            return false;
        }
    }

    /**
     * fetchAndWriteConfig 拉订阅 → 抽出 proxies 段 → 拼极简配置。
     *
     * ★ 为什么不直接把订阅内容丢给内核：订阅里带 GEOIP 规则会触发 geodata
     * 下载（见类注释②），而且 9018 条规则对「只代理 openai」毫无必要。
     * 这里做的是**裁剪**：只保留 proxies 段，自己写 proxy-groups 和 rules。
     *
     * @return 是否成功拉到并写盘
     */
    private boolean fetchAndWriteConfig(File work) {
        // 只拉当前选中的那条：一次拉三份会把启动拖慢好几秒。
        String sub = activeSub();
        String raw = httpGet(sub, FETCH_TIMEOUT_MS);
        if (raw == null || raw.length() < 50) {
            Log.w("WB2Hub", "订阅拉取失败（长度=" + (raw == null ? -1 : raw.length()) + "）");
            return false;
        }
        List<String> nodeLines = extractProxies(raw);
        if (nodeLines.isEmpty()) {
            Log.w("WB2Hub", "订阅里没解析出节点（格式变了？）");
            return false;
        }
        List<String> names = new ArrayList<>();
        for (String ln : nodeLines) {
            String n = extractName(ln);
            if (n != null && !n.isEmpty()) {
                names.add(n);
            }
        }
        if (names.isEmpty()) {
            return false;
        }
        nodeCount = names.size();

        StringBuilder sb = new StringBuilder();
        sb.append("# 由 WB2Hub 生成，每次启动重写；改订阅请去设置页\n");
        sb.append("mixed-port: ").append(MIXED_PORT).append('\n');
        sb.append("external-controller: 127.0.0.1:").append(API_PORT).append('\n');
        sb.append("allow-lan: false\n");
        sb.append("mode: rule\n");
        sb.append("log-level: info\n");
        sb.append("ipv6: false\n");
        // ★ proxies: 这个 key 必须写。extractProxies() 只收缩进的节点行，
        //   把 key 那行 continue 掉了（它靠顶格 key 判断段结束）。漏写的话
        //   生成的 YAML 就是一串缩进序列直接接在顶层 key 后面，内核解析报
        //   「mapping values are not allowed in this context」并直接退出。
        sb.append("proxies:\n");
        for (String ln : nodeLines) {
            sb.append(ln).append('\n');
        }
        sb.append("proxy-groups:\n");
        sb.append("  - name: PROXY\n");
        sb.append("    type: select\n");
        sb.append("    proxies:\n");
        for (String n : names) {
            sb.append("      - \"").append(n.replace("\"", "")).append("\"\n");
        }
        sb.append("rules:\n");
        for (String s : PROXY_SUFFIXES) {
            sb.append("  - DOMAIN-SUFFIX,").append(s).append(",PROXY\n");
        }
        // ★ 最后必须是 MATCH,DIRECT 而不是 PROXY：只让上面几个域名走代理，
        //   其它全部直连。否则全局流量都过节点，慢且浪费。
        sb.append("  - MATCH,DIRECT\n");

        File cfg = new File(work, "config.yaml");
        try (FileOutputStream out = new FileOutputStream(cfg)) {
            out.write(sb.toString().getBytes("UTF-8"));
        } catch (Throwable t) {
            Log.w("WB2Hub", "写内核配置失败: " + t);
            return false;
        }
        saveNodes(sub, names);
        return true;
    }

    /**
     * extractProxies 从订阅 YAML 里抽出 proxies 段（到下一个顶层 key 为止）。
     *
     * ★ 只看行首有没有缩进：订阅是 `proxies:` 顶格 + 节点行带缩进，下一个
     * 顶格 key（proxy-groups/rules/...）就是段的结束。
     */
    private static List<String> extractProxies(String yaml) {
        List<String> out = new ArrayList<>();
        String[] lines = yaml.split("\n");
        boolean in = false;
        for (String ln : lines) {
            if (!in) {
                if (ln.startsWith("proxies:")) {
                    in = true;
                }
                continue;
            }
            // 顶格且不是空行 → 该段结束
            if (!ln.isEmpty() && !Character.isWhitespace(ln.charAt(0))) {
                break;
            }
            if (ln.trim().isEmpty()) {
                continue;
            }
            out.add(ln);
        }
        return out;
    }

    /** extractName 从一行节点定义里取 name 字段。 */
    private static String extractName(String line) {
        int i = line.indexOf("name:");
        if (i < 0) {
            return null;
        }
        int start = i + 5;
        int end = line.length();
        // 值可能被引号包住
        while (start < end && (line.charAt(start) == ' ')) {
            start++;
        }
        if (start < end && (line.charAt(start) == '"' || line.charAt(start) == '\'')) {
            start++;
        }
        for (int k = start; k < end; k++) {
            char ch = line.charAt(k);
            if (ch == ',' || ch == '}' || ch == '"' || ch == '\'') {
                end = k;
                break;
            }
        }
        return line.substring(start, end).trim();
    }

    /**
     * speedTest 用一个真实目标给所有节点测延迟，返回「最快的节点名」。
     *
     * ★ 测 chatgpt.com 而不是 google.com：我们要的就是「能到 chatgpt」，
     * 测别的域名会出现「延迟很低但打不开目标站」的假阳性（实测存在）。
     *
     * @return 最快节点名；全部失败返回 null
     */
    public String speedTest() {
        return speedTest(nodes());
    }

    /**
     * speedTest 在给定清单里找一个「够用」的节点。
     *
     * ★ 从「全局最快」改成「够用就停」，是为了省电和缩短卡顿：
     *   旧实现把 7 个节点全探一遍（每个 5s 上游超时 + 12s 本地超时），
     *   最坏 80 秒；而这批免费节点延迟差异对聊天/生图根本没区别。
     *   现在探到第一个低于 GOOD_ENOUGH_MS 的就直接返回，其余不碰。
     *
     * 顺序很重要：先探**当前节点**和手动指定的节点，它们本来就在用，
     * 探测成功等于零成本（不用切换、不用重建连接）。
     */
    public String speedTest(List<String> nodes) {
        if (nodes == null || nodes.isEmpty()) {
            return null;
        }
        // 候选顺序：当前在用的 → 手动指定的 → 其余。
        List<String> order = new ArrayList<>();
        if (activeNode != null && !activeNode.isEmpty() && nodes.contains(activeNode)) {
            order.add(activeNode);
        }
        String manual = manualNode();
        if (manual != null && !manual.isEmpty() && nodes.contains(manual) && !order.contains(manual)) {
            order.add(manual);
        }
        for (String n : nodes) {
            if (!order.contains(n)) {
                order.add(n);
            }
        }

        String best = null;
        int bestMs = Integer.MAX_VALUE;
        for (String n : order) {
            int ms = delayOf(n, NODE_PROBE_TIMEOUT_MS);
            if (ms <= 0) {
                continue; // 死的，继续看下一个
            }
            if (ms < bestMs) {
                bestMs = ms;
                best = n;
            }
            // 够用就停：不再探剩下的（省电、省时）。
            if (ms <= GOOD_ENOUGH_MS) {
                break;
            }
        }
        lastDelayMs = bestMs == Integer.MAX_VALUE ? -1 : bestMs;
        return best;
    }

    /**
     * nodes 当前订阅的节点名清单。
     *
     * ★ 不硬编码、也不共用一份全局缓存：节点清单**按订阅链接分键存**
     *   （prefs key = "nodes:" + 链接）。切换订阅后读的是那条订阅自己的
     *   节点，不会把 A 订阅的节点名当成 B 订阅的（那样 selectNode 会
     *   永远失败，因为在 B 的 PROXY 组里根本不存在这个名字）。
     */
    public List<String> nodes() {
        return nodesOf(activeSub());
    }

    /** nodesOf 指定订阅的节点名清单（节点按订阅隔离存储）。 */
    public List<String> nodesOf(String subUrl) {
        List<String> out = new ArrayList<>();
        String key = "nodes:" + (subUrl == null ? "" : subUrl.trim());
        String v = prefs.getString(key, "");
        if (v == null || v.isEmpty()) {
            return out;
        }
        for (String s : v.split("\n")) {
            if (!s.trim().isEmpty()) {
                out.add(s.trim());
            }
        }
        return out;
    }

    /**
     * refreshNodesFor 现拉指定订阅，只解析节点名列表（不落配置、不重启内核）。
     *
     * ★ 为什么要有它：节点弹窗要展示的必须是**这条订阅真实有的节点**。
     *   缓存只在「内核真正用这条订阅启动过」时才会写，而用户可能刚添加
     *   一条还没应用过的订阅 —— 这时缓存是空的，弹窗就只能显示「没有节点」。
     *   所以打开弹窗前先按需拉一次（约 0.5~2 秒），拿到就是最新的。
     *
     * @return 节点名列表（拉不到返回空，不会覆盖已有缓存）
     */
    public List<String> refreshNodesFor(String subUrl) {
        String u = subUrl == null ? "" : subUrl.trim();
        if (u.isEmpty()) {
            return new ArrayList<>();
        }
        String raw = httpGet(u, FETCH_TIMEOUT_MS);
        if (raw == null || raw.length() < 50) {
            return nodesOf(u); // 拉失败就退回缓存（可能是上次成功的）
        }
        List<String> lines = extractProxies(raw);
        List<String> names = new ArrayList<>();
        for (String ln : lines) {
            String n = extractName(ln);
            if (n != null && !n.isEmpty()) {
                names.add(n);
            }
        }
        if (!names.isEmpty()) {
            saveNodes(u, names);
        }
        return names;
    }



    /**
     * openKernelLog 打开内核 stdout 的落盘文件（每次启动截断覆盖）。
     *
     * 位置优先外部私有目录，其次内部私有目录：
     *   ① `/sdcard/Android/data/<pkg>/files/kernel-out.log` —— 不用任何权限，
     *      root / 文件管理器 / adb 都能直接读，**取证首选**
     *   ② `getFilesDir()/kernel-out.log` —— 外部不可用时兜底（但真机上常读不到）
     *
     * 为什么要落盘：logcat 对子进程 stdout **会丢**（实测 `logcat -s WB2Hub |
     * grep '\[kernel\]'` 抓到空，而进程确实在跑）。没有这份文件就只能靠猜。
     *
     * 返回 null 表示两个位置都写不了 —— 调用方要能容忍（不能因此崩掉 drain 线程）。
     */
    private java.io.PrintWriter openKernelLog() {
        java.io.File[] cands = new java.io.File[2];
        try {
            java.io.File ext = ctx.getExternalFilesDir(null);
            if (ext != null) {
                cands[0] = new java.io.File(ext, "kernel-out.log");
            }
        } catch (Throwable ignored) {
        }
        cands[1] = new java.io.File(ctx.getFilesDir(), "kernel-out.log");
        for (java.io.File f : cands) {
            if (f == null) {
                continue;
            }
            try {
                // 上限 512KB：这是诊断日志，不是数据。超过就截断重写，
                // 不让它无限增长（长时间跑 + 内核话多时能到几 MB）。
                if (f.exists() && f.length() > 512 * 1024) {
                    //noinspection ResultOfMethodCallIgnored
                    f.delete();
                }
                return new java.io.PrintWriter(new java.io.BufferedWriter(
                    new java.io.OutputStreamWriter(
                        new java.io.FileOutputStream(f, false), "UTF-8")));
            } catch (Throwable t) {
                Log.w("WB2Hub", "open kernel log failed: " + f + " -> " + t);
            }
        }
        return null;
    }

    /** kernelLogFile 当前内核日志的路径（给设置页/诊断展示用，不存在时返回 null）。 */
    public String kernelLogPath() {
        try {
            java.io.File ext = ctx.getExternalFilesDir(null);
            if (ext != null) {
                java.io.File f = new java.io.File(ext, "kernel-out.log");
                if (f.exists()) {
                    return f.getAbsolutePath();
                }
            }
        } catch (Throwable ignored) {
        }
        java.io.File f2 = new java.io.File(ctx.getFilesDir(), "kernel-out.log");
        return f2.exists() ? f2.getAbsolutePath() : null;
    }

    /**
     * reload 热重载配置：重新拉订阅 → 生成完整 YAML → 用 payload 推给内核。
     *
     * ================== 为什么不用「重启进程」 ==================
     * 重启一次要 1~3 秒（拉订阅 + 解析），期间所有请求失败；而节点域名是
     * **分钟级轮换**的，重启频率会很高。mihomo 的 `PUT /configs` 支持
     * `payload` 字段传**内联 YAML**，会就地换掉运行中的配置、进程不重启、
     * 端口不断 —— 实测返回 204。
     *
     * ================== 为什么不用 proxy-providers ==================
     * 原版 Clash 靠 `proxy-providers` + `interval` 让内核自己定时拉订阅。
     * 但我们的内核是 CGO_ENABLED=0 静态二进制，**在 Android 上读不到系统
     * 根证书池**（/system/etc/security/cacerts 是按 subject hash 命名的 DER
     * 散文件），于是拉 HTTPS 订阅必报：
     *
     *     tls: failed to verify certificate: x509: certificate signed by unknown authority
     *
     * （实测：provider 注册成功但 updatedAt 永远是 0001-01-01，proxies 为 0）
     *
     * 所以改由 **App（Java）负责下载** —— 它能用系统证书 —— 再把完整 YAML
     * 内联推给内核。效果等价于 proxy-providers 的 interval 刷新，只是
     * 拉取那一端换成了 App。
     *
     * @return true 表示内核已接受新配置
     */
    public boolean reload() {
        if (!isProcessAlive()) {
            // 进程没起：直接走完整启动（它自己会拉订阅写 config.yaml）。
            return start();
        }
        String sub = activeSub();
        if (sub == null || sub.isEmpty()) {
            lastError = "未选订阅";
            return false;
        }
        String raw = httpGet(sub, FETCH_TIMEOUT_MS);
        if (raw == null || raw.length() < 50) {
            lastError = "重新拉订阅失败（网络或链接失效）";
            Log.w("WB2Hub", "kernel reload: fetch sub failed");
            return false;
        }
        List<String> body = extractProxies(raw);
        if (body.isEmpty()) {
            lastError = "订阅里没解析出节点";
            return false;
        }
        List<String> names = new ArrayList<>();
        for (String ln : body) {
            String n = extractName(ln);
            if (n != null && !n.isEmpty()) {
                names.add(n);
            }
        }
        if (names.isEmpty()) {
            lastError = "订阅节点名为空";
            return false;
        }

        // 生成完整 YAML（与 fetchAndWriteConfig 同构，但这次是推而不是写盘）。
        StringBuilder sb = new StringBuilder();
        sb.append("mixed-port: ").append(MIXED_PORT).append('\n');
        sb.append("external-controller: 127.0.0.1:").append(API_PORT).append('\n');
        sb.append("allow-lan: false\n");
        sb.append("mode: rule\n");
        sb.append("log-level: info\n");
        sb.append("ipv6: false\n");
        sb.append("proxies:\n");
        for (String ln : body) {
            sb.append(ln).append('\n');
        }
        sb.append("proxy-groups:\n");
        sb.append("  - name: PROXY\n");
        sb.append("    type: select\n");
        sb.append("    proxies:\n");
        for (String n : names) {
            sb.append("      - \"").append(n.replace("\"", "")).append("\"\n");
        }
        sb.append("rules:\n");
        for (String s : PROXY_SUFFIXES) {
            sb.append("  - DOMAIN-SUFFIX,").append(s).append(",PROXY\n");
        }
        sb.append("  - MATCH,DIRECT\n");

        String payload = sb.toString();
        int code = httpSendJson(apiBase() + "/configs?force=true", "PUT",
            "{\"payload\":" + jsonString(payload) + "}", 8000);
        if (code < 200 || code >= 300) {
            lastError = "内核拒绝新配置（HTTP " + code + "）";
            Log.w("WB2Hub", "kernel reload rejected: code=" + code);
            return false;
        }
        nodeCount = names.size();
        saveNodes(sub, names);
        // 配置换了之后 PROXY 组会回到第一项；activeNode 已失效，清掉让上层重选。
        activeNode = "";
        lastError = "";
        Log.i("WB2Hub", "kernel reloaded: nodes=" + names.size());
        return true;
    }

    /** jsonString 把一个字符串转成 JSON 字面量（转义引号/换行/反斜杠）。 */
    private static String jsonString(String s) {
        StringBuilder b = new StringBuilder(s.length() + 16);
        b.append('"');
        for (int i = 0; i < s.length(); i++) {
            char ch = s.charAt(i);
            switch (ch) {
                case '"': b.append("\\\""); break;
                case '\\': b.append("\\\\"); break;
                case '\n': b.append("\\n"); break;
                case '\r': b.append("\\r"); break;
                case '\t': b.append("\\t"); break;
                default:
                    if (ch < 0x20) {
                        b.append(String.format("\\u%04x", (int) ch));
                    } else {
                        b.append(ch);
                    }
            }
        }
        b.append('"');
        return b.toString();
    }

    /**
     * httpSendJson 发一个 JSON 请求（比 httpSend 多给一点超时，配置大时更慢）。
     *
     * 单独一个方法而不是复用 httpSend：两个用途的最优超时差一个数量级 ——
     * 切节点 2 秒足够，推配置 8 秒才稳（订阅大的时候 payload 能到几十 KB）。
     */
    private static int httpSendJson(String url, String method, String body, int timeoutMs) {
        HttpURLConnection conn = null;
        try {
            conn = (HttpURLConnection) new URL(url).openConnection();
            conn.setConnectTimeout(timeoutMs);
            conn.setReadTimeout(timeoutMs);
            conn.setRequestMethod(method);
            conn.setDoOutput(true);
            conn.setRequestProperty("Content-Type", "application/json");
            OutputStream os = conn.getOutputStream();
            os.write(body.getBytes("UTF-8"));
            os.flush();
            os.close();
            return conn.getResponseCode();
        } catch (Throwable t) {
            return -1;
        } finally {
            if (conn != null) {
                try { conn.disconnect(); } catch (Throwable ignored) { }
            }
        }
    }

    /**
     * syncActiveNode 从内核读回它当前真正选中的节点（PROXY 组的 "now"）。
     *
     * ★ 为什么必须有这一步：activeNode 是**纯内存态**，只在「用户点选」时
     *   赋值。而内核会在两处自己改选择：① 配置里的 select 组默认取第一项；
     *   ② 自动测速 pickFastest 成功时也会改。App 若不同步，界面上就会
     *   出现「内核明明在用日本1，界面却写未选节点」—— 用户以为功能坏了。
     *   每次探活成功后对一次账，是唯一不会跑偏的做法。
     */
    public void syncActiveNode() {
        if (!running) {
            return;
        }
        String body = httpGet(apiBase() + "/proxies/PROXY", PROBE_TIMEOUT_MS);
        if (body == null) {
            return;
        }
        int i = body.indexOf("\"now\"");
        if (i < 0) {
            return;
        }
        int q1 = body.indexOf('"', i + 4);
        if (q1 < 0) {
            return;
        }
        int q2 = body.indexOf('"', q1 + 1);
        if (q2 < 0) {
            return;
        }
        String now = body.substring(q1 + 1, q2);
        if (!now.isEmpty()) {
            activeNode = now;
        }
    }
    /**
     * nodesFromKernel 直接从内核读当前 PROXY 组的节点名（**唯一真源**）。
     *
     * ★ 为什么还要这条路：本地缓存 nodesOf() 是「拉订阅时解析出的名字」，
     *   而内核里实际生效的组可能因为名字转义/配置裁剪与缓存不一致。
     *   切节点用的是**内核里的名字**，所以能读到就以内核为准，读不到才退回缓存。
     *   这样“弹窗里列出的”与“真能切过去的”永远是同一批。
     */
    public List<String> nodesFromKernel() {
        List<String> out = new ArrayList<>();
        String body = httpGet(apiBase() + "/proxies/PROXY", PROBE_TIMEOUT_MS);
        if (body == null) {
            return out;
        }
        int i = body.indexOf("\"all\"");
        if (i < 0) {
            return out;
        }
        int lb = body.indexOf('[', i);
        int rb = body.indexOf(']', lb);
        if (lb < 0 || rb < 0) {
            return out;
        }
        String arr = body.substring(lb + 1, rb);
        int p = 0;
        while (true) {
            int q1 = arr.indexOf('"', p);
            if (q1 < 0) {
                break;
            }
            int q2 = q1 + 1;
            StringBuilder sb = new StringBuilder();
            while (q2 < arr.length()) {
                char ch = arr.charAt(q2);
                if (ch == '\\' && q2 + 1 < arr.length()) {
                    sb.append(arr.charAt(q2 + 1));
                    q2 += 2;
                    continue;
                }
                if (ch == '"') {
                    break;
                }
                sb.append(ch);
                q2++;
            }
            if (sb.length() > 0) {
                out.add(sb.toString());
            }
            p = q2 + 1;
        }
        return out;
    }

    /** saveNodes 按订阅存节点清单。 */
    private void saveNodes(String subUrl, List<String> names) {
        StringBuilder sb = new StringBuilder();
        for (String n : names) {
            if (sb.length() > 0) sb.append('\n');
            sb.append(n);
        }
        prefs.edit().putString("nodes:" + (subUrl == null ? "" : subUrl.trim()),
            sb.toString()).apply();
    }

    /**
     * delayOf 单节点延迟（毫秒），失败返回 -1。
     *
     * 走内核自带的 RESTful 接口：GET /proxies/{name}/delay?url=...&timeout=...
     * 这条路径由内核自己拨号，比「切过去再 curl」快得多，也互不干扰。
     */
    public int delayOf(String node) {
        return delayOf(node, DELAY_TIMEOUT_MS);
    }

    /** delayOf 带自定义上游超时。探测场景要用更短的（见 pickFastest）。 */
    public int delayOf(String node, int timeoutMs) {
        try {
            // ★ URLEncoder 是按 form 编码的，会把空格编成 '+'；而这是**路径段**
            //   （/proxies/{name}），服务端按路径解码，'+' 不会被还原成空格，
            //   于是查不到节点、永远返回 -1（实测踩过：手动 curl 用 %20 就 200）。
            //   所以这里统一把 '+' 换回 %20。
            String u = apiBase() + "/proxies/" + URLEncoder.encode(node, "UTF-8").replace("+", "%20")
                + "/delay?url=" + URLEncoder.encode("https://chatgpt.com", "UTF-8")
                + "&timeout=" + timeoutMs;
            String body = httpGet(u, 12000);
            if (body == null) {
                return -1;
            }
            int i = body.indexOf("\"delay\"");
            if (i < 0) {
                return -1;
            }
            int c = body.indexOf(':', i);
            if (c < 0) {
                return -1;
            }
            StringBuilder num = new StringBuilder();
            for (int k = c + 1; k < body.length(); k++) {
                char ch = body.charAt(k);
                if (ch >= '0' && ch <= '9') {
                    num.append(ch);
                } else if (num.length() > 0) {
                    break;
                }
            }
            return num.length() == 0 ? -1 : Integer.parseInt(num.toString());
        } catch (Throwable t) {
            return -1;
        }
    }

    /**
     * selectNode 切换 PROXY 组的选中节点（内核接口，立即生效）。
     *
     * ★ 失败一定要能说清原因，否则 UI 只能猜「节点不在订阅里」：
     *   实测失败有三种：① 内核没起（连接被拒）；② 节点名不对（404/400）；
     *   ③ PROXY 组不存在（配置写错）。旧实现在这三种情况下**都返回 false**，
     *   界面统一提示「该节点不在当前订阅里」—— 最常见的「内核没就绪」被
     *   误报成节点问题，用户会一直换节点也没用。
     */
    public boolean selectNode(String node) {
        lastSelectError = "";
        if (node == null || node.trim().isEmpty()) {
            lastSelectError = "节点名为空";
            return false;
        }
        // ★ 不要凭 running 这个缓存位直接拒绝：它是**探针线程**写的，
        //   最长可能落后一个探针周期（5 秒）。实测就出现过“内核 204 好好的、
        //   界面点节点却提示未就绪”—— 因为 running 还没被刷新。
        //   这里改为**当场探一次**（2 秒超时），以真实连通性为准。
        if (!running) {
            running = probe();
            if (!running) {
                lastSelectError = "内核未就绪（管理接口连不上），先应用订阅";
                return false;
            }
        }
        try {
            String u = apiBase() + "/proxies/PROXY";
            String body = "{\"name\":\"" + node.replace("\"", "") + "\"}";
            // ★★ 必须是 PUT：**实测 mihomo 只接受 PUT**
            //     PUT   → 204，且 "now" 真的变了
            //     PATCH → 405
            //     POST + X-HTTP-Method-Override: PATCH → 405
            //   Android 的 HttpURLConnection（OkHttp 实现）本身支持 PUT，
            //   不需要任何额外开关 —— 之前“内核拒绝（HTTP 405）”就是因为
            //   一度改用了 PATCH。PUT 与 setDoOutput 在 Android 上不冲突
            //   （那条限制只存在于 JDK 的 sun.net 实现）。
            int code = httpSend(u, "PUT", body, PROBE_TIMEOUT_MS);
            if (code >= 200 && code < 300) {
                activeNode = node;
                return true;
            }
            lastSelectError = "内核拒绝（HTTP " + code + "）—— 该节点可能不在当前 PROXY 组";
            return false;
        } catch (Throwable t) {
            lastSelectError = "切换异常: " + t.getClass().getSimpleName();
            return false;
        }
    }

    /** lastSelectError 最近一次切节点失败的原因（给 UI 直接展示）。 */
    public volatile String lastSelectError = "";

    /** pickFastest 测速 → 切到最快节点。返回选中的节点名（全失败返回 null）。 */
    /**
     * rotateOnFail 连续出站失败后换一个节点。
     *
     * ★ 为什么不直接重载配置：重载要拉订阅（网络请求 + 解析 + 重建内核），
     *   通常要 1~3 秒；而「当前节点坏了」只需要改一个 selector，几十毫秒。
     *   所以先换节点（便宜），换完还不行才走重载（贵）。这是省电的关键：
     *   绝大多数失败只是选到了刚坏的单节点，不必惊动内核。
     *
     * 返回换到的节点名；没有换（没得换 / 被节流）返回 null。
     */
    public String rotateOnFail() {
        if (!running) {
            return null;
        }
        long now = System.currentTimeMillis();
        if (now - lastRotateAt < ROTATE_MIN_INTERVAL_MS) {
            return null;
        }
        List<String> all = nodes();
        if (all.size() <= 1) {
            return null; // 只有一个节点，换了也没意义
        }
        // 排除当前节点，避免“换到自己”。
        List<String> others = new ArrayList<>();
        for (String n : all) {
            if (activeNode == null || !n.equals(activeNode)) {
                others.add(n);
            }
        }
        if (others.isEmpty()) {
            return null;
        }
        String pick = speedTest(others);
        if (pick == null) {
            Log.w("WB2Hub", "kernel rotate: no healthy node among " + others.size());
            return null;
        }
        if (!selectNode(pick)) {
            Log.w("WB2Hub", "kernel rotate: select failed for " + pick);
            return null;
        }
        lastRotateAt = now;
        activeNode = pick;
        Log.i("WB2Hub", "kernel rotated to " + pick + " after egress failures");
        return pick;
    }

    public String pickFastest() {
        String best = speedTest();
        if (best != null && selectNode(best)) {
            return best;
        }
        return null;
    }

    private Process tryExec(String linker, File bin, File work) {
        try {
            List<String> argv = new ArrayList<>();
            if (linker != null) {
                argv.add(linker);
            }
            argv.add(bin.getAbsolutePath());
            argv.add("-d");
            argv.add(work.getAbsolutePath());

            ProcessBuilder pb = new ProcessBuilder(argv);
            pb.directory(work);
            pb.redirectErrorStream(true);

            java.util.Map<String, String> env = pb.environment();
            // Android 的 app 环境残缺：TMPDIR/HOME 缺失会让 Go 的
            // TempDir()/UserHomeDir() 回落到不可写的位置。
            env.put("TMPDIR", ctx.getCacheDir().getAbsolutePath());
            env.put("HOME", ctx.getFilesDir().getAbsolutePath());
            return pb.start();
        } catch (Throwable t) {
            Log.w("WB2Hub", "kernel exec failed (linker=" + linker + "): " + t);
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

    /** drainAsync 后台吃掉子进程输出（管道写满会让进程卡在 write）。 */
    private void drainAsync(final Process p) {
        Thread t = new Thread(new Runnable() {
            @Override
            public void run() {
                try {
                    BufferedReader r = new BufferedReader(
                        new InputStreamReader(p.getInputStream(), "UTF-8"));
                    String line;
                    // ★ 同时落盘一份：logcat 对子进程输出有丢失（实测
                    //   `logcat -s WB2Hub | grep \[kernel\]` 抓到的是空，
                    //   而进程确实在跑）。出问题时要能拿到内核原话，
                    //   否则只能靠猜。文件很小（几 KB），滚动覆盖。
                    // ★ 落到**外部**私有目录：`/sdcard/Android/data/<pkg>/files/`。
                    //   放在 getFilesDir()（/data/user/0/...）里在真机上读不出来 ——
                    //   包不是 debuggable，run-as 用不了；FBE 下 root 也可能被拦。
                    //   外部私有目录不需要任何存储权限，root/文件管理器都能直接看。
                    java.io.PrintWriter fw = openKernelLog();
                    while ((line = r.readLine()) != null) {
                        Log.i("WB2Hub", "[kernel] " + line);
                        if (fw != null) { fw.println(line); fw.flush(); }
                    }
                    if (fw != null) fw.close();
                } catch (Exception ignored) {
                }
                Log.w("WB2Hub", "proxy kernel exited");
            }
        }, "kernel-drain");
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
            // ★ 等它真的退出（3.63）。destroy() 只是发信号，立即返回；
            //   紧接着 start() 会撞上旧进程还占着的端口 —— 症状是
            //   「新进程起来了但没监听」，Go 侧报 bind: address already in use
            //   却仍打印 listening，排查时极具误导性。
            //   3.56 在图片上游（ImageUpstream）修过同一处，内核这里漏了。
            //
            //   用 waitFor(timeout) 而不是无参 waitFor：进程若卡在不可中断的
            //   状态（被系统冻结、或 Go 侧死循环），无参版会把调用线程一起挂死，
            //   而调用方是 tick 探针线程 —— 挂了就再也不会自愈。
            if (!p.waitFor(STOP_WAIT_MS, java.util.concurrent.TimeUnit.MILLISECONDS)) {
                Log.w("WB2Hub", "kernel stop: 进程 " + STOP_WAIT_MS + "ms 未退出，强制 destroyForcibly");
                p.destroyForcibly();
            }
        } catch (InterruptedException ie) {
            Thread.currentThread().interrupt();
        } catch (Throwable ignored) {
        }
    }

    /** probe 探活：GET /version（管理接口，不需鉴权）。 */
    public boolean probe() {
        HttpURLConnection conn = null;
        try {
            conn = (HttpURLConnection) new URL(apiBase() + "/version").openConnection();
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

    private File binaryFile() {
        try {
            return new File(ctx.getApplicationInfo().nativeLibraryDir, BIN_NAME);
        } catch (Throwable t) {
            return null;
        }
    }

    // ---------------- 极简 HTTP（不引入依赖） ----------------

    private static String httpGet(String url, int timeoutMs) {
        HttpURLConnection conn = null;
        try {
            conn = (HttpURLConnection) new URL(url).openConnection();
            conn.setConnectTimeout(timeoutMs);
            conn.setReadTimeout(timeoutMs);
            conn.setRequestProperty("User-Agent", "clash-verge/v1.5.11");
            int code = conn.getResponseCode();
            if (code < 200 || code >= 300) {
                return null;
            }
            InputStream in = conn.getInputStream();
            java.io.ByteArrayOutputStream bos = new java.io.ByteArrayOutputStream();
            byte[] buf = new byte[8192];
            int n;
            while ((n = in.read(buf)) > 0) {
                bos.write(buf, 0, n);
            }
            in.close();
            return new String(bos.toByteArray(), "UTF-8");
        } catch (Throwable t) {
            return null;
        } finally {
            if (conn != null) {
                try {
                    conn.disconnect();
                } catch (Throwable ignored) {
                }
            }
        }
    }

    /**
     * httpSend 发一个带 body 的请求，返回状态码（异常返回 -1）。
     *
     * ★ 只发调用方指定的那一个方法，不做“换方法重试”：
     *   mihomo 的 /proxies/{name} **只接受 PUT**（PATCH/POST-override 都是
     *   405），换方法重试只会把一个明确的方法错误变成两个。
     *   返回 -1 表示连不上或抛异常，具体原因由调用方写进 lastSelectError。
     */
    private static int httpSend(String url, String method, String body, int timeoutMs) {
        return httpSendOnce(url, method, body, timeoutMs);
    }

    private static int httpSendOnce(String url, String method, String body,
                                    int timeoutMs) {
        HttpURLConnection conn = null;
        try {
            conn = (HttpURLConnection) new URL(url).openConnection();
            conn.setConnectTimeout(timeoutMs);
            conn.setReadTimeout(timeoutMs);
            conn.setRequestMethod(method);
            conn.setDoOutput(true);
            conn.setRequestProperty("Content-Type", "application/json");
            OutputStream os = conn.getOutputStream();
            os.write(body.getBytes("UTF-8"));
            os.flush();
            os.close();
            return conn.getResponseCode();
        } catch (Throwable t) {
            return -1;
        } finally {
            if (conn != null) {
                try {
                    conn.disconnect();
                } catch (Throwable ignored) {
                }
            }
        }
    }
}
