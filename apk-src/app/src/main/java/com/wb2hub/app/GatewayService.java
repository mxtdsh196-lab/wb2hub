// GatewayService.java — 前台服务，托管 Go 网关进程。
//
// 这个类是「手机就是反代服务器」的实现基石，有三件事必须做对：
//
// 1) **可执行文件的落点**（本类最易踩坑处，改之前务必读完）。
//
//    Go 二进制的分发路径是固定的：命名为 libwb2hub.so 放进 APK 的 lib/arm64-v8a/，
//    安装时 PackageManager 解包到 nativeLibraryDir。**但 nativeLibraryDir 只能
//    用来"取到字节"，不能直接拿来 exec。**
//
//    nativeLibraryDir 指向 /data/app/~~<随机>/<pkg>-<随机>/lib/arm64/。这个目录
//    在相当多的设备上不可执行，两个独立成因：
//      · 挂载为 noexec —— /data/app 下的应用安装目录并不保证带 exec 位，
//        国产 ROM（HarmonyOS / HyperOS / ColorOS）上尤其常见；
//      · SELinux —— app 域 exec apk_data_file 类型可能被策略拒绝。
//    两者都会让 ProcessBuilder.start() 抛 IOException。而这个异常若被 catch
//    吞掉，症状是"Service 活着、卡片显示运行中，但网关其实从没起来"，极难排查。
//
//    **可靠解**：把 .so 复制到 app 私有目录（getFilesDir()），再 chmod 755 执行。
//    /data/data/<pkg>/files/ 属于 app_data_file，app 域对其有完整的读写执行权，
//    且不受上面的 noexec 挂载影响 —— 这是 APK 内置原生可执行文件的标准落点。
//    （注意方向别搞反：私有目录是可执行的，nativeLibraryDir 才是不可靠的那个。）
//
// 2) **进程守护**：网关可能因为配置错误、OOM、admin/gateway/restart 而退出。
//    服务用指数退避自动重启，让"重启网关"这个面板功能对用户表现为"短暂中断后恢复"
//    而不是"永久挂了需要重装 App"。
//
// 3) **配置自举**：首次启动生成 config.json。之后**绝不覆盖**用户改过的配置
//    （面板的监听地址修改、密钥轮换都写在这个文件里），只做缺失字段的补齐。
package com.wb2hub.app;

import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.Service;
import android.content.Context;
import android.content.Intent;
import android.net.Uri;
import android.os.Binder;
import android.os.Build;
import android.os.Handler;
import android.os.HandlerThread;
import android.os.IBinder;
import android.os.Looper;
import android.os.PowerManager;
import android.provider.Settings;
import com.wb2hub.app.net.GatewayApi;

import java.io.BufferedReader;
import java.io.File;
import java.io.FileOutputStream;
import java.io.InputStreamReader;
import java.net.HttpURLConnection;
import java.net.URL;

public class GatewayService extends Service {

    /** 与 GatewayApi.DEFAULT_PORT 保持一致（面板与网关的唯一约定）。 */
    public static final int PORT = GatewayApi.DEFAULT_PORT;
    public static final String CHANNEL_ID = "wb2hub_gateway";
    public static final int NOTIFY_ID = 1;

    /**
     * 网关身份标识，须与服务端 server.ServiceName 一致。
     *
     * 用途：探活时校验 127.0.0.1:7863 上答话的确实是我们的网关，而不是碰巧
     * 占了同一端口的别的进程。不一致会导致误判「网关健康」而实际连的是别人。
     */
    private static final String SERVICE_NAME = "workbuddy2api";

    /**
     * 健康探活间隔（2.29 省电改动：从固定 5s 改为**自适应**）。
     *
     * 原实现是恒定 5s 一次：一天 17280 次唤醒，每次都要开 TCP、读响应体、
     * 还可能重建一次跨进程通知。手机端这是 App 侧最大的固定耗电源。
     *
     * 现在分两档：
     *   PROBE_ACTIVE_MS —— 有在途请求 / 上轮失败 / 网关未就绪时用，保持原 5s，
     *                      故障恢复的灵敏度不变（这是探针最该快的时刻）。
     *   PROBE_IDLE_MS   —— 一切正常且没有请求在跑时用，15s。
     *                      空闲时网关状态本来就不会变，5s 和 15s 的观测效果等价。
     *
     * 判据来自 /healthz 的 in_flight 字段（2.29 新增，免鉴权）。
     */
    private static final long PROBE_ACTIVE_MS = 5000;
    private static final long PROBE_IDLE_MS = 15000;
    /**
     * probeIntervalMs 当前探活间隔（探针自续时读它决定下一轮等多久）。
     *
     * 用字段而非常量：探针每轮按 /healthz 的 in_flight + 自身健康状态重新定档。
     * volatile 是因为它由 probeHandler（后台线程）读写，且诊断页可能读它展示。
     */
    private volatile long probeIntervalMs = PROBE_ACTIVE_MS;
    /**
     * lastNotifyText 上一轮已发出的通知文案（2.29）。
     *
     * 用途只有一个：文案没变就不重复 notify。null 表示尚未发过任何通知。
     * 只在 probeHandler（后台线程）读写，volatile 是防御性写法。
     */
    private volatile String lastNotifyText = null;
    /** 进程退出后的重启退避上限（避免配置错误时疯狂重启耗电）。 */
    private static final long RESTART_MAX_DELAY_MS = 30000;
    /** PARTIAL_WAKE_LOCK 标签（dumpsys power 里可辨认）。 */
    private static final String WAKE_TAG = "wb2hub:inflight";

    /** 动态链接器：候选落点时用它直载 ELF，绕过执行位/目录 noexec 限制。 */
    private static final java.io.File LINKER64 = new java.io.File("/system/bin/linker64");
    /**
     * 二进制落点候选数：0=nativeLibraryDir 直接 exec，1=files/bin 直接 exec，
     * 2=linker64 直载 files/bin，3=linker64 直载 nativeLibraryDir。
     */
    private static final int BINARY_CANDIDATES = 4;

    private Process process;
    /** handler 绑主线程，仅用于进程守护调度（纯内存操作）。 */
    private Handler handler;
    /** probeHandler 绑独立后台线程 —— 探针有网络 I/O，不能跑主线程。 */
    private HandlerThread probeThread;
    private Handler probeHandler;
    private Runnable healthPoll;
    /** 启动互斥：并发调用 startGateway 会起出两个进程抢端口，导致双双重启。 */
    private final Object startLock = new Object();
    /** restartSeq 重启调度序号：只认最后一次，防止重复调度拉起多个进程。 */
    private int restartSeq = 0;
    private int restartDelayMs = 1000;
    /**
     * restartConfirmAtMs 退避重置的"存活确认"时刻。
     *
     * 进程活过这个时刻才算真的启动成功，届时才能把退避压回 1 秒。
     * 若只凭 pb.start() 成功就重置，启动即崩（配置错/端口被占）会变成
     * 每秒一次的重启动风暴 —— 30 秒封顶永远达不到，日志与电量一起被刷。
     */
    private long restartConfirmAtMs = 0;
    private boolean stopping = false;

    public volatile boolean gatewayHealthy = false;
    public volatile int gatewayAccounts = 0;
    /**
     * gatewayServable 网关**能否真的受理请求**。
     *
     * 与 gatewayHealthy 的区别是本 bug 的核心，务必分清：
     *
     *   gatewayHealthy  —— 网关进程活着且身份正确（/healthz 的 service 字段对得上）。
     *                      空账号池时为 **true**：进程确实在跑，只是没号可用。
     *   gatewayServable —— 网关不仅能活，而且**池里有可服务的账号**。
     *                      对应 HTTP 200；空池/全冷却时服务端返 503，此处为 false。
     *
     * /healthz 是存活探针（给容器编排/负载均衡看），空池时**刻意返回 503**，
     * 这样 LB 会把流量摘走。但手机面板拿它当"网关是否运行"来展示就错了 ——
     * 空池会让顶部状态栏显示"网关未就绪"，而下面总览卡片明明写着"网关运行中"，
     * 自相矛盾。两个字段分开后，各处按自己的语义取值：
     *   状态栏/启动判断 用 healthy（进程在不在）
     *   服务可用性提示 用 servable（有没有号能接活）
     */
    public volatile boolean gatewayServable = false;
    public volatile String lastHealthBody = "";
    /**
     * lastProbeError 最近一次探针失败的原因（调试页可见：区分"没起"与"线程用错"）。
     *
     * ★ 成功时必须清空它，否则会变成**永久残留**：probe() 成功路径原先只更新
     * lastHealthBody、不碰这个字段，于是三秒前刚恢复健康的网关，诊断页上仍显示
     * 一条历史 ConnectException —— 与「③ 进程活着: 是」「⑪ /healthz 响应: {...}」
     * 拼在一起看像是自相矛盾，实际只是三个读数取自不同时刻。
     * 现在配 lastProbeErrorAt 一起用：有错误串且时间新鲜，才是真的还没连上。
     */
    public volatile String lastProbeError = "";
    /** lastProbeErrorAt 上面那条错误的发生时刻（epoch ms；0 = 无错误）。 */
    public volatile long lastProbeErrorAt = 0;
    /** lastProbeOkAt 最近一次探针成功的时刻（epoch ms；0 = 从未成功）。 */
    public volatile long lastProbeOkAt = 0;
    /** foregroundOk 是否成功进入前台态。false 时服务可能被系统较早回收。 */
    public volatile boolean foregroundOk = false;
    /** instance 的注册早于一切可能失败的操作，保证 UI 侧能取到实例做诊断。 */
    public volatile boolean created = false;
    /**
     * startAttempts startGateway 进入次数。
     *
     * 诊断用关键指标，配合 restartCount 可以精确定位故障阶段：
     *   attempts=0            → startGateway 压根没被调用（Service 生命周期问题）
     *   attempts>0, 无进程     → 走到了 pb.start() 但进程立刻消失
     *   attempts 持续增长      → 在反复重启（说明 onProcessExit 有触发）
     */
    public volatile int startAttempts = 0;
    /** lastStartStage 最后一次启动走到了哪一步（诊断用，见 startGateway 里的赋值）。 */
    public volatile String lastStartStage = "未开始";
    /** lastStartError startGateway 抛出的异常（空 = 未抛异常）。 */
    public volatile String lastStartError = "";
    /** lastExitCode 网关进程的退出码（-999 表示尚未取到 / 仍在运行）。 */
    public volatile int lastExitCode = -999;
    /** lastExitTail 进程退出前最后的输出（启动即崩时唯一的死因线索）。 */
    public volatile String lastExitTail = "";
    /**
     * binaryPath 当前实际使用的二进制落点。
     *
     * 为什么需要多个落点：Android 10（API 29）起 **app 私有目录里的文件禁止 exec**
     * （SELinux，官方行为变更 /about/versions/10/behavior-changes-10#execute-permission）；
     * 唯一仍可执行的落点是 nativeLibraryDir（extractNativeLibs=true 时系统解压的
     * libXXX.so）。但个别 ROM 又会给该目录单独加限制，因此**两个落点都保留**，
     * 运行时哪个 exec 通就用哪个 —— 不要用"我认为哪个对"来赌，让设备自己说话。
     */
    public volatile String binaryPath = "";
    /** binaryIndex 当前候选下标（0=nativeLibraryDir 原文件，1=files/bin 复制件）。 */
    private volatile int binaryIndex = 0;
    /** triedCandidates 本轮已试过的候选位掩码，避免在同一个落点上原地打转。 */
    private int triedCandidates = 0;
    /** lastExecError 最近一次 exec 被拒的原文（诊断卡可见，不用再猜）。 */
    public volatile String lastExecError = "";
    /** lastExecArgv 最近一次实际执行的命令行（直载 linker 时首项是 linker64）。 */
    public volatile String lastExecArgv = "";
    /** 进程退出次数（面板排障时可见：反复 >0 说明网关起不来）。 */
    public volatile int restartCount = 0;

    private static volatile GatewayService instance;

    /**
     * wakeLock 在途请求期间持有的 PARTIAL_WAKE_LOCK（2.29）。
     *
     * ★ 为什么要它：熄屏后 CPU 进入 suspend，**前台服务救不了正在跑的请求** ——
     * 前台服务只保证进程不被回收，不保证 CPU 在跑。正在向 App 回 SSE 的那条连接
     * 会因为 CPU 停摆而卡住/超时，用户侧观感是"锁屏一会儿回来就断了"。
     *
     * ★ 为什么**不是常驻**：常驻 WAKE_LOCK 会整夜阻止 CPU 休眠，是后台耗电大户。
     * 这里只在「/healthz 报 in_flight > 0」时持锁，空闲立即释放 —— 拿"有没有活干"
     * 当判据，既覆盖了真正需要跑完的请求，又让空闲期完全回到系统调度。
     *
     * 注：本类 Manifest 早就声明了 WAKE_LOCK 权限（2.29 之前**从未使用过**），
     * 这是把它接上，不是新增权限。
     */
    private PowerManager.WakeLock wakeLock;
    /** wakeHeld 当前是否持锁（诊断页可见，避免"以为持着其实没持"）。 */
    public volatile boolean wakeHeld = false;
    /** wakeAcquireCount / wakeReleaseCount 持放次数（诊断用：长期 0 说明判据没生效）。 */
    public volatile int wakeAcquireCount = 0;
    public volatile int wakeReleaseCount = 0;
    /** gatewayInFlight 最近一轮探针读到的全池在途请求数（诊断页可见）。 */
    public volatile int gatewayInFlight = 0;

    /**
     * trae Trae 侧网关的进程管理器（2.30，进程级聚合）。
     *
     * 为什么由本 Service 托管而不是各跑各的：TraeWeb 那个独立 App **完全没有
     * 保活机制**（无前台服务 / 无唤醒锁），熄屏必死。挂到我们的前台服务下，
     * 它就能共用 2.29 做好的按需 WakeLock —— 这是本方案最大的收益。
     */
    private TraeGateway trae;
    /**
     * image 图片上游（chatgpt2api）进程管理器。
     *
     * ★ 必须是**同 UID 的子进程**：Android 上不同 UID 互相访问不了 127.0.0.1
     * 的端口（实测 proot 里的进程访问不到 App 的 7863，反向同理）。所以它不能
     * 跑在 proot 里，必须由本服务 exec起来，主网关才能反代到 8080。
     */
    private ImageUpstream image;
    /**
     * kernel 内置代理内核（mihomo 裁剪版）的进程管理器。
     *
     * ★ 与 image 的关系：image 的出站代理 HTTP_PROXY 指向它的混合端口。
     *   所以启动顺序必须是「内核先起 → 图片上游再起」，否则上游第一波
     *   请求会打在一个还没监听的端口上（表现为连接被拒）。
     */
    private ProxyKernel kernel;
    /** kernelRunning 最近一次内核探活结论（设置页展示用）。 */
    public volatile boolean kernelRunning = false;
    /** imageRunning 最近一次图片上游探活结论（设置页展示用）。 */
    public volatile boolean imageRunning = false;
    /** traeRunning 最近一次 Trae 探活结论（通知栏与面板展示用）。 */
    public volatile boolean traeRunning = false;

    /**
     * imageUpstream 暴露图片上游管理器，供设置页切网络出口时重启它。
     *
     * 为什么需要重启：上游进程的出站代理靠 **环境变量** HTTP_PROXY 注入，
     * 环境变量只在进程启动时读一次 —— 所以切换出口必须重启进程（1~2 秒）。
     */
    public ImageUpstream imageUpstream() { return image; }
    /**
     * proxyKernel 暴露内置内核管理器，供设置页填订阅、测速、切节点。
     */
    public ProxyKernel proxyKernel() { return kernel; }
    /**
     * restartProxyKernel 重启内核并把图片上游的出口重新指向它（切订阅后调用）。
     *
     * 顺序要紧：先停上游（它握着到内核的旧连接）→ 停内核 → 起内核 → 起上游。
     */
    public void restartProxyKernel() {
        ImageUpstream u = image;
        if (u != null) u.stop();
        ProxyKernel k = kernel;
        if (k != null) { k.stop(); k.start(); }
        if (u != null) {
            if (k != null && k.isEnabled() && !k.subscribeUrl().isEmpty()) {
                u.setProxyUrl(k.proxyUrl());
            }
            u.start();
        }
    }

    /**
     * restartImageUpstream 重启图片上游（切网络出口后调用）。
     *
     * 失败不影响主网关：上游是可失败的可选组件。
     */
    public void restartImageUpstream() {
        ImageUpstream u = image;
        if (u == null) return;
        u.stop();
        u.start();
    }

    public static GatewayService getInstance() { return instance; }

    public static boolean isRunning() {
        GatewayService s = instance;
        return s != null && s.gatewayHealthy;
    }

    @Override
    public void onCreate() {
        super.onCreate();
        // instance 必须在**任何可能抛异常的操作之前**注册。
        //
        // 反例：若先 startForegroundNotify() 再注册，一旦它抛异常，Service 崩溃、
        // instance 永远为 null，UI 侧只能看到"网关未就绪"，无从判断是服务没起
        // 还是网关没起。先注册则至少能在诊断页看到实例存在。
        instance = this;
        created = true;
        // Trae 网关管理器：构造只做轻量初始化（不启动进程），实际拉起由探针轮驱动。
        trae = new TraeGateway(this);
    // 图片上游管理器：同样只做轻量初始化，实际上拉由探针线程 tick 驱动。
    // 内置代理内核管理器：同样只做轻量初始化。
    kernel = new ProxyKernel(this);
    // 把图片上游的真实出站结果接到内核的自动重载上：
    //   · 失败 → egressFails++（达到阈值后 tick 会热重载配置）
    //   · 成功 → 清零（避免历史失败累积到下一次偶发失败就误触发）
    if (image != null && kernel != null) {
        image.onEgressFail = () -> { kernel.egressFails++; };
        image.onEgressOk = () -> { kernel.egressFails = 0; };
    }
    image = new ImageUpstream(this);
        // handler 绑主线程：只用于进程守护的调度（scheduleRestart/onProcessExit），
        // 都是纯内存操作，不涉及 I/O。
        handler = new Handler(Looper.getMainLooper());
        // 探针必须跑在**独立后台线程**。
        //
        // 这是本类最致命的一个坑（真机上表现为顶栏永远红点、而网关其实活得好好的）：
        // probe() 里有同步的 conn.getResponseCode()，属于网络 I/O。Android 从
        // targetSdk 11 起用 NetworkOnMainThreadException 硬性禁止主线程做网络，
        // 一旦跑在主线程就必然抛异常。而这个异常若被 catch 吞掉，gatewayHealthy
        // 会恒为 false —— 顶栏永远「网关未就绪」，每 5 秒重试、永不自愈。
        //
        // 更迷惑的是：总览卡片走 Bg 工作线程读 /admin/overview，所以它会正常显示
        // 「网关运行中」，与顶栏的红点自相矛盾。看着像网关有问题，实际是探针线程
        // 用错了。
        //
        // 因此单独起一个 HandlerThread：它的 Looper 在子线程，
        // postDelayed/removeCallbacks 语义与主线程一致，但网络 I/O 合法。
        probeThread = new HandlerThread("wb2hub-gateway");
        probeThread.start();
        probeHandler = new Handler(probeThread.getLooper());
        startForegroundNotify();
        // startGateway 也投到后台线程：它内部可能在首次安装时复制 12MB 二进制
        // （含 fsync），跑在主线程有 ANR 风险。探针线程本来就是后台线程，复用它
        // 即可 —— 而且二者天然串行（同一个 Looper），不会出现"探针打到还没起的
        // 进程"这种时序问题。
        probeHandler.post(this::startGateway);
        startHealthPoll();
    }

    @Override
    public void onDestroy() {
        stopping = true;
        // ★ 先放锁再拆线程：WakeLock 是系统资源，Service 死了必须归还，
        // 否则（若系统没走到超时）会留一张悬空锁。
        setWakeActive(false);
        // Trae 子进程必须显式停：Service 被杀时 Android **不会**自动带走由
        // ProcessBuilder 起的子进程，留着就是孤儿进程占着 7874 端口 ——
        // 下次启动会 bind 失败，表现为"Trae 永远起不来"。
        if (trae != null) {
            trae.stop();
            if (image != null) {
                image.stop();
                if (kernel != null) kernel.stop();
            }
        }
        if (healthPoll != null) probeHandler.removeCallbacks(healthPoll);
        probeHandler.removeCallbacksAndMessages(null);
        handler.removeCallbacksAndMessages(null);
        if (probeThread != null) probeThread.quitSafely();
        killProcess();
        instance = null;
        super.onDestroy();
    }

    @Override
    public int onStartCommand(Intent intent, int flags, int startId) {
        // START_STICKY：服务被系统杀掉后自动重建，网关随之恢复（长时间后台可用性关键）。
        // 投到后台线程：startGateway 可能涉及文件复制（首次安装 12MB），别占主线程。
        // startGateway 内部有 startLock + 进程存活检查，重复调用是安全的。
        probeHandler.post(this::startGateway);
        return START_STICKY;
    }

    /**
     * Binder 供 Activity 绑定用（2.92）。
     *
     * ★ 为什么必须真正支持绑定（而不是像以前那样 onBind 返回 null）：
     *
     * 实测证据（dumpsys activity exit-info com.wb2hub.app）：
     *
     *   reason=10 (USER REQUESTED) subreason=21 (FORCE STOP)
     *   description=stop ... due to from pid 2611 (system) iAwareF[SystemManager]
     *   importance=125 state=empty
     *
     * 杀它的是**荣耀 iAware**（不是 Android 原生 lmkd），判定依据是进程
     * 处于 state=empty（curProcState=19 PROCESS_STATE_CACHED_EMPTY）。
     *
     * 而 dumpsys activity services 显示本服务当时只有：
     *   startRequested=true  callStart=true  bindings=（空）
     *
     * 即：**没有任何客户端绑定**。startService 起的服务在系统眼里"没人要"，
     * 一旦内存紧张就会被判 empty 清掉；而 bindService 建立的连接会让系统
     * 认为进程有活跃客户端（BIND_AUTO_CREATE 语义），进程状态不会跌到 empty。
     *
     * 所以：保留 START_STICKY + startForegroundService 的原有保活手段，
     * 额外提供一条绑定通道，让面板在前台时进程有真实客户端引用。
     *
     * ★ 注意返回的是**最小 Binder**（只为持有连接，不暴露服务内部 API）：
     * 暴露内部方法等于给绑定方随意调用服务的能力，会让生命周期更难推理。
     * 面板目前通过 GatewayService.getInstance() 直接拿实例（同进程），
     * 不需要 AIDL 接口，所以这里只提供一个不透明 token。
     */
    private final IBinder binder = new Binder();

    @Override
    public IBinder onBind(Intent intent) { return binder; }

    /**
     * onTaskRemoved 用户从「最近任务」列表划掉本应用卡片时的保活（2.50 新增）。
     *
     * ★ 为什么必须重写它：国产 ROM（实测荣耀 MagicOS）在用户划掉任务卡片时，
     * 会**连带杀掉进程**。虽然本 Service 是 START_STICKY，但被
     * `stopWithTask`-式的连带清理仍会让网关一起消失 —— 用户看到的正是
     * 「网关好好地在跑，划一下卡片就断了」。默认 onTaskRemoved 是空实现，
     * 什么都不做（等于接受被杀）。
     *
     * 对策：划卡时**显式重新拉起服务**（startForegroundService），让系统立刻
     * 重建前台服务与网关进程，而不是等系统"心情好了"再 sticky 重建（可能不重建）。
     * 重新拉起的 Service 会走 onStartCommand → startGateway，若进程还活着则
     * startGateway 内部的存活检查会跳过多余动作，幂等安全。
     */
    @Override
    public void onTaskRemoved(Intent rootIntent) {
        try {
            Intent restart = new Intent(getApplicationContext(), GatewayService.class);
            restart.setAction("wb2hub.task_removed_restart");
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
                startForegroundService(restart);
            } else {
                startService(restart);
            }
            android.util.Log.i("WB2Hub", "task removed → re-launching gateway service");
        } catch (Throwable t) {
            // 少数 ROM 禁止后台拉前台服务（会抛 IllegalStateException）：
            // 只记日志，不能让这里把 Service 搞崩。
            android.util.Log.w("WB2Hub", "task-removed restart failed: " + t);
        }
        super.onTaskRemoved(rootIntent);
    }

    // ── 保活：WakeLock（2.29） ───────────────────────────────────────────────

    /**
     * setWakeActive 按「有没有在途请求」持/放 PARTIAL_WAKE_LOCK。
     *
     * 判据由探针每轮喂进来（/healthz 的 in_flight）。这里只做幂等切换：
     * 已是目标态就什么都不做，避免每 5s 重复 acquire/release（那本身也是开销）。
     *
     * 为什么用 PARTIAL 而不是 FULL：只需要"CPU 别睡"，不需要亮屏。
     * 为什么必须 try-catch：少数 ROM 在电量极低/策略限制下会拒绝持锁，
     * 拒了也只是回到"熄屏可能断"的旧行为，不该让服务崩。
     */
    private void setWakeActive(boolean active) {
        try {
            if (active) {
                if (wakeHeld) return;
                if (wakeLock == null) {
                    PowerManager pm = (PowerManager) getSystemService(Context.POWER_SERVICE);
                    if (pm == null) return;
                    wakeLock = pm.newWakeLock(PowerManager.PARTIAL_WAKE_LOCK, WAKE_TAG);
                    // 引用计数关掉：本类自己保证幂等，不需要系统再叠一层计数。
                    // 开着的话一次异常路径漏 release 就会永久留锁。
                    wakeLock.setReferenceCounted(false);
                }
                // 超时兜底 30 分钟：万一 release 路径没走到（异常/被强杀），
                // 锁也会自己过期，不会变成"永久耗电"。
                wakeLock.acquire(30 * 60 * 1000L);
                wakeHeld = true;
                wakeAcquireCount++;
            } else {
                if (!wakeHeld || wakeLock == null) return;
                if (wakeLock.isHeld()) wakeLock.release();
                wakeHeld = false;
                wakeReleaseCount++;
            }
        } catch (Throwable t) {
            android.util.Log.w("WB2Hub", "wake lock toggle failed (active=" + active + "): " + t);
            wakeHeld = false;
        }
    }

    /**
     * isIgnoringBatteryOptimizations 是否已获得电池优化豁免。
     *
     * 国产 ROM 上前台服务 + START_STICKY 仍可能被"省电策略"在熄屏后掐掉：
     * 系统进入 Doze 后会暂停网络与唤醒。申请豁免是唯一通用的解法。
     */
    public boolean isIgnoringBatteryOptimizations() {
        try {
            if (Build.VERSION.SDK_INT < 23) return true; // 无此机制，视为已豁免
            PowerManager pm = (PowerManager) getSystemService(Context.POWER_SERVICE);
            if (pm == null) return false;
            return pm.isIgnoringBatteryOptimizations(getPackageName());
        } catch (Throwable t) {
            return false;
        }
    }

    /**
     * requestIgnoreBatteryOptimizations 跳系统弹窗申请豁免。
     *
     * 走 ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS 而不是让用户自己去设置里翻：
     * 后者在国产 ROM 上路径各不相同（有的在"应用管理-省电策略"、有的在"电池-后台
     * 管理"），用户找不到就等于没做。这个 Action 会直接弹本应用的授权框。
     *
     * 失败（无对应 Activity）时回落 ACTION_IGNORE_BATTERY_OPTIMIZATION_SETTINGS
     * 打开设置列表页，至少把用户送到正确的位置。
     *
     * @return true 表示成功拉起了某个系统界面
     */
    public boolean requestIgnoreBatteryOptimizations() {
        try {
            if (Build.VERSION.SDK_INT < 23) return false;
            Intent it = new Intent(Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS);
            it.setData(Uri.parse("package:" + getPackageName()));
            it.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK);
            startActivity(it);
            return true;
        } catch (Throwable t) {
            android.util.Log.w("WB2Hub", "request ignore battery failed: " + t);
            try {
                Intent it = new Intent(Settings.ACTION_IGNORE_BATTERY_OPTIMIZATION_SETTINGS);
                it.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK);
                startActivity(it);
                return true;
            } catch (Throwable t2) {
                android.util.Log.w("WB2Hub", "open battery settings failed: " + t2);
                return false;
            }
        }
    }


    // ── 通知 ────────────────────────────────────────────────────────────────

    /**
     * startForegroundNotify 进入前台态。
     *
     * **整体必须 try-catch，且失败不能中断流程。**
     *
     * 两个理由：
     *
     *   1) Android 14（targetSdk 34）对 `specialUse` 类型的前台服务校验更严，
     *      `startForeground` 可能抛 `RemoteServiceException` / `SecurityException`。
     *      若这个异常从 onCreate 冒出去，**整个 Service 会崩溃** ——
     *      `instance` 保持 null，于是面板所有请求都连不上、顶栏永久红点，
     *      表现与"网关没起来"完全一样，但实际是通知环节挂了。
     *
     *   2) 通知只是"让用户知道网关在跑"的副产品，不该成为核心功能的前置条件。
     *      即便某些 ROM 完全拒绝前台通知，网关子进程也应当继续工作。
     *
     * 注意：不进入前台态时，Android 8+ 的后台服务会被系统在数分钟内回收 ——
     * 这时网关会随 Service 一起停。所以失败要**记日志**（便于排查），
     * 但不要抛出去。
     */
    private void startForegroundNotify() {
        try {
            NotificationManager nm =
                (NotificationManager) getSystemService(NOTIFICATION_SERVICE);
            Notification n;
            if (Build.VERSION.SDK_INT >= 26) {
                if (nm != null) {
                    NotificationChannel ch = new NotificationChannel(
                        CHANNEL_ID, "WB2Hub 网关", NotificationManager.IMPORTANCE_DEFAULT);
                    ch.setDescription("本地反代网关的运行状态");
                    ch.setShowBadge(false);
                    ch.setSound(null, null);
                    ch.enableVibration(false);
                    nm.createNotificationChannel(ch);
                }
                Notification.Builder nb = new Notification.Builder(this, CHANNEL_ID)
                    .setContentTitle("WB2Hub 网关运行中")
                    .setContentText("监听 127.0.0.1:" + PORT
                        + " · CodeBuddy / WorkBuddy / CodeArts / Trae / Qoder")
                    .setSmallIcon(android.R.drawable.stat_notify_sync)
                    .setOngoing(true)
                    .setCategory(Notification.CATEGORY_SERVICE)
                    .setPriority(Notification.PRIORITY_DEFAULT);
                // FOREGROUND_SERVICE_IMMEDIATE（Android 12+）：默认会延迟最多 10s
                // 才显示前台服务通知，延迟期间进程尚未进入 fg 态，容易被当后台服务处理。
                if (Build.VERSION.SDK_INT >= 31) {
                    nb.setForegroundServiceBehavior(Notification.FOREGROUND_SERVICE_IMMEDIATE);
                }
                n = nb.build();
            } else {
                n = new Notification.Builder(this)
                    .setContentTitle("WB2Hub 网关运行中")
                    .setSmallIcon(android.R.drawable.stat_notify_sync)
                    .setOngoing(true)
                    .build();
            }
            startForeground(NOTIFY_ID, n);
            foregroundOk = true;
        } catch (Throwable t) {
            // 用 Throwable 而非 Exception：某些 ROM 抛的是 Error 子类。
            // 这里吞掉是为了"网关优先"—— 通知失败不该让整个服务陪葬。
            foregroundOk = false;
            android.util.Log.e("WB2Hub",
                "startForeground failed (service may be reclaimed sooner): " + t, t);
        }
    }

    private void updateNotification(String text) {
        NotificationManager nm = (NotificationManager) getSystemService(NOTIFICATION_SERVICE);
        if (nm == null) return;
        // ★ 文本未变则**完全不发通知**（2.29 省电改动）。
        //
        // 原先每轮探针（5s）都无条件 notify()：即使文案一字未改，也会跨进程把
        // NotificationManagerService 唤醒一次、重建通知对象、刷新通知栏。
        // 实测这是 App 侧第二大的固定唤醒源（仅次于探针本身）。
        // 探针现在改为 5s/15s 自适应，这条再把"重复内容"也砍掉 —— 稳态下
        // 通知栏几乎不再被触碰。
        if (text != null && text.equals(lastNotifyText)) return;
        lastNotifyText = text;
        Notification n;
        if (Build.VERSION.SDK_INT >= 26) {
            n = new Notification.Builder(this, CHANNEL_ID)
                .setContentTitle("WB2Hub 网关运行中")
                .setContentText(text)
                .setSmallIcon(android.R.drawable.stat_notify_sync)
                .setOngoing(true)
                .build();
        } else {
            n = new Notification.Builder(this)
                .setContentTitle("WB2Hub 网关运行中")
                .setContentText(text)
                .setSmallIcon(android.R.drawable.stat_notify_sync)
                .setOngoing(true)
                .build();
        }
        nm.notify(NOTIFY_ID, n);
    }

    // ── 进程管理 ────────────────────────────────────────────────────────────

    /** ensureConfig 首次生成配置；已存在则只补齐缺失的目录，绝不覆盖用户配置。 */
    private File ensureConfig() {
        File authDir = new File(getFilesDir(), "auths");
        if (!authDir.exists() && !authDir.mkdirs()) {
            android.util.Log.w("WB2Hub", "cannot create auth dir: " + authDir);
        }
        File dataDir = new File(getFilesDir(), "data");
        if (!dataDir.exists() && !dataDir.mkdirs()) {
            android.util.Log.w("WB2Hub", "cannot create data dir: " + dataDir);
        }
        File cfg = new File(getFilesDir(), "config.json");
        if (!cfg.exists()) {
            writeDefaultConfig(cfg, authDir, dataDir);
        } else if (!configLooksSane(cfg)) {
            // ★ 半损坏的 config 必须自愈，否则是永久死路。
            //
            // 「已存在就绝不覆盖」这条原则在这里有个反例：经 /admin/config 写一半被杀、
            // 或磁盘写满，会留下截断的 JSON。Go 侧 json.Unmarshal 失败 → log.Fatalf
            // 退出，而 Java 侧因为"文件存在"永远不会重写它 —— 网关从此再也起不来，
            // 且死因只写在子进程 stdout 里。加一道"看起来像不像 JSON"的预检，
            // 坏了就备份后重建（不静默删用户配置，留 .bad 副本便于排查）。
            android.util.Log.e("WB2Hub", "config.json is corrupt, rebuilding");
            File bad = new File(getFilesDir(), "config.json.bad");
            bad.delete();
            cfg.renameTo(bad);
            writeDefaultConfig(cfg, authDir, dataDir);
        }
        return cfg;
    }

    /** writeDefaultConfig 写入默认配置（原子：先 tmp 再 rename）。 */
    private void writeDefaultConfig(File cfg, File authDir, File dataDir) {
        // ★ 2.30 起这里新增三项，都是"错过就废"或"用户已明确要求"的：
        //
        //   schedule.ledger_file  —— 任务台账落盘。**补跑的前提**：台账原本只在
        //       内存（默认空路径），重启即失，"今天跑没跑过"无从判断，补跑会
        //       要么不触发、要么重复触发。顺带修好 2.28 移植进来的当日失败重试
        //       （它同样依赖台账跨重启存活）。
        //   schedule.checkin_hours [0] —— 签到改到 0 点（用户指定）。
        //   prompt.mode = custom —— 用网关自有系统提示词替换客户端 system
        //       （用户指定）。注意这会**覆盖掉 Operit 的角色卡设定**，是显式选择。
        String json = "{\"listen\":\"127.0.0.1:" + PORT + "\""
            + ",\"api_key\":\"" + GatewayApi.DEFAULT_KEY + "\""
            + ",\"auth_dir\":\"" + authDir.getAbsolutePath() + "\""
            + ",\"state_file\":\"" + new File(dataDir, "state.json").getAbsolutePath() + "\""
            + ",\"admin\":{\"enabled\":true}"
            + ",\"features\":{\"global\":true}"
            + ",\"prompt\":{\"mode\":\"custom\"}"
            + ",\"schedule\":{"
            + "\"ledger_file\":\"" + new File(dataDir, "task_ledger.json").getAbsolutePath() + "\""
            + ",\"checkin_hours\":[0]"
            + "}"
            + "}";
        File tmp = new File(getFilesDir(), "config.json.tmp");
        try {
            FileOutputStream fos = new FileOutputStream(tmp);
            try {
                fos.write(json.getBytes("UTF-8"));
                fos.flush();
                fos.getFD().sync();
            } finally {
                fos.close();
            }
            if (!tmp.renameTo(cfg) && !(cfg.delete() && tmp.renameTo(cfg))) {
                android.util.Log.e("WB2Hub", "cannot install config to " + cfg);
            }
        } catch (Exception e) {
            android.util.Log.e("WB2Hub", "write config failed", e);
        }
    }

    /**
     * configLooksSane 粗检 config.json 是否可解析。
     *
     * 不引入 JSON 解析器（只为启动路径省一个类）：判首尾花括号 + 能取到 listen 键即可。
     * 目的不是严格校验，而是把"截断/空文件"这种会让 Go 侧直接 Fatalf 的情况挡在
     * 启动之前。api_key 为空同样致命（Go 侧 admin.enabled=true + 空 key 是 fail-fast），
     * 因此一并检查。
     */
    private boolean configLooksSane(File cfg) {
        try {
            byte[] buf = new byte[(int) Math.min(cfg.length(), 4096)];
            java.io.FileInputStream in = new java.io.FileInputStream(cfg);
            int off = 0, r;
            try {
                while (off < buf.length && (r = in.read(buf, off, buf.length - off)) > 0) off += r;
            } finally { in.close(); }
            String s = new String(buf, 0, off, "UTF-8").trim();
            if (!s.startsWith("{") || !s.endsWith("}")) return false;
            if (!s.contains("\"listen\"")) return false;
            // api_key 为空串会让 Go 侧 fail-fast 退出（admin 开启要求非空密钥）
            int k = s.indexOf("\"api_key\"");
            if (k >= 0) {
                int c = s.indexOf(':', k);
                int q1 = s.indexOf('"', c + 1);
                int q2 = q1 >= 0 ? s.indexOf('"', q1 + 1) : -1;
                if (q1 >= 0 && q2 == q1 + 1) return false; // "" 空串
            }
            return true;
        } catch (Exception e) {
            return false;
        }
    }

    /**
     * resolveBinary 取得**可执行**的网关二进制路径。
     *
     * ★ 落点真相（这一节的结论曾被我搞反过一次，代价是整整一轮排查，务必按官方文档来）：
     *
     *   - **Android 10（API 29）起，app 私有目录里的文件禁止 exec**。这是官方行为变更
     *     （/about/versions/10/behavior-changes-10#execute-permission，源自 sepolicy
     *     提交 804149）。也就是说 **getFilesDir()（/data/data/<pkg>/files）下的文件
     *     即使 chmod 755、canExecute() 返回 true，execve 依然会被 SELinux 拒绝**。
     *     本 app targetSdk=34，必然受此限制。
     *
     *   - **唯一仍可执行的落点是 nativeLibraryDir**：即 /data/app/~~<随机>/<pkg>/lib/arm64/
     *     ，由系统在安装时从 APK 解压（需 android:extractNativeLibs="true"），文件保持
     *     libXXX.so 命名，只读但带 execute 权限。Termux、Erlang launcher 等项目的
     *     Android 10 适配最终都走的这条路。
     *
     * 因此**首选落点是 nativeLibraryDir 里的 .so 原文件，直接 exec，不复制**。
     * files/bin 复制件降为兜底：只有当首选 exec 被拒时才切换过去（少数 ROM 对
     * /data/app 另有策略，此时私有目录反而可能放行）。
     *
     * 由谁决定用哪个？不是"我认为哪个对"，而是**运行时实测**：startGateway 里
     * pb.start() 抛异常就切换落点并立即重试（见 switchBinaryAndRetry）。
     * 每次踩坑都源于拿推理代替实测。
     *
     * 复制策略（仅兜底路径用到，两点都必需）：
     *
     *   1) **临时文件 + 原子 rename**。直接写目标文件有致命隐患：复制 12MB 期间
     *      若进程被杀（用户强退、系统回收），会留下半截文件；下次启动虽能用
     *      「长度不等」判出来重拷，但长度凑巧相等时就会执行一个损坏的二进制。
     *      rename 在同一文件系统内是原子的，读到的永远是完整内容。
     *
     *   2) **判等用长度 + mtime**。APK 升级后 .so 变大/变新会自动重拷；稳态下
     *      跳过，避免每次启动都拷 12MB。
     */
    private File resolveBinary() throws Exception {
        File src = new File(getApplicationInfo().nativeLibraryDir, "libwb2hub.so");
        boolean wantCopy = binaryIndex == 1 || binaryIndex == 2;
        File bin = null;
        if (wantCopy) {
            bin = copiedBinary(true);
        }
        if (bin == null) {
            if (!src.exists()) {
                // 源不在、兜底件也没有：真的没东西可跑（系统尚未解压 / ABI 不匹配）
                android.util.Log.e("WB2Hub", "native lib missing: " + src.getAbsolutePath());
                File legacy = copiedBinary(false);
                if (legacy != null) { binaryPath = legacy.getAbsolutePath(); return legacy; }
                return null;
            }
            bin = src;
        }
        binaryPath = bin.getAbsolutePath();
        return bin;
    }

    /**
     * execArgv 构造子进程命令行。
     *
     * 候选 2/3 走 **linker 直载**：`/system/bin/linker64 <elf> <args...>`。
     * 这是绕过"文件无执行位 / 所在目录 noexec"的经典手段 —— execve 的对象变成了
     * /system 下本来就可执行的 linker64，ELF 由它 mmap 加载。放在候选末尾：
     * 它能否绕过 SELinux 因 ROM 而异，但成本为零，值得一试。
     */
    private java.util.List<String> execArgv(File bin, File cfg) {
        java.util.List<String> argv = new java.util.ArrayList<>();
        if (binaryIndex >= 2 && LINKER64.exists()) {
            argv.add(LINKER64.getAbsolutePath());
        }
        argv.add(bin.getAbsolutePath());
        argv.add("-config");
        argv.add(cfg.getAbsolutePath());
        return argv;
    }

    /**
     * copiedBinary 准备 files/bin/wb2hub 兜底件（按需复制）。
     *
     * @param doCopy false 时只检查已存在的文件，不做复制（用于"源丢失"的降级检查）
     * @return 可用则返回文件，否则 null
     */
    private File copiedBinary(boolean doCopy) throws Exception {
        File src = new File(getApplicationInfo().nativeLibraryDir, "libwb2hub.so");
        File binDir = new File(getFilesDir(), "bin");
        if (!binDir.exists() && !binDir.mkdirs()) {
            android.util.Log.e("WB2Hub", "cannot create bin dir: " + binDir);
            return null;
        }
        File dst = new File(binDir, "wb2hub");
        if (!dst.exists() && !doCopy) return null;

        boolean needCopy = !dst.exists()
            || (src.exists() && (dst.length() != src.length()
                                 || dst.lastModified() < src.lastModified()));
        if (needCopy && src.exists()) {
            // 先写临时文件，再原子改名。任何中途失败都只污染 tmp，不动旧的可执行文件。
            File tmp = new File(binDir, "wb2hub.tmp");
            java.io.FileInputStream in = new java.io.FileInputStream(src);
            try {
                FileOutputStream out = new FileOutputStream(tmp);
                try {
                    byte[] buf = new byte[64 * 1024];
                    int n;
                    while ((n = in.read(buf)) > 0) out.write(buf, 0, n);
                    out.flush();
                    out.getFD().sync();   // 落盘后再 rename，避免断电后拿到空文件
                } finally {
                    out.close();
                }
            } finally {
                in.close();
            }
            if (!tmp.renameTo(dst)) {
                // rename 失败（极罕见）：退回「删旧 + 改名」，至少不留半截文件。
                if (!dst.delete() || !tmp.renameTo(dst)) {
                    android.util.Log.e("WB2Hub", "cannot install binary to " + dst);
                    tmp.delete();
                    return null;
                }
            }
            android.util.Log.i("WB2Hub", "gateway binary synced -> " + dst.getAbsolutePath()
                + " (" + dst.length() + " bytes)");
        }
        // 可执行位**每次都要确保**，不能只在 needCopy 分支里设：
        // 上次复制成功但 chmod 因故没生效时，「长度 + mtime」判等会走稳态分支跳过复制，
        // 若 chmod 也一起跳过就会永久 EACCES。setExecutable 幂等且开销可忽略。
        if (!dst.canExecute()) {
            dst.setExecutable(true, false);
        }
        return dst;
    }

    /**
     * systemCaFile 探测一个**网关能直接读**的系统 CA 文件路径。
     *
     * 为什么需要：网关是 CGO_ENABLED=0 静态编译的 Go 程序，**没有内置任何 CA**，
     * 靠 crypto/x509 在运行期读系统证书。而 Go 只认 /etc/ssl/certs 这类 Linux
     * 传统路径 —— Android 一个都没有，CA 在 /system/etc/security/cacerts/
     * （每个文件一张 DER 证书，按 subject hash 命名）。
     *
     * 不注入的话，真机上所有 HTTPS 报：
     *   tls: failed to verify certificate: x509: certificate signed by unknown authority
     * 而且这条错误**只在 DNS 修好之后才暴露**（解析不了域名时根本走不到 TLS），
     * 所以它看起来像"修好一个又坏一个"，实际是同一层问题的先后暴露。
     *
     * 返回的路径必须能被网关侧 androidtls 包当作 CA 文件读取（DER 或 PEM 均可）。
     * 探测不到就返回空串，让网关自己扫默认目录 —— 不臆造路径。
     */
    private String systemCaFile() {
        // ① /apex 是 Android 10+ 的系统分区挂载点，conscrypt 模块里的 CA 打包
        //    成一个 PEM bundle，最适合直接读。
        String[] apex = {
            "/apex/com.android.conscrypt/cacerts/cacerts.pem",
        };
        for (String p : apex) {
            if (new java.io.File(p).canRead()) return p;
        }
        // ② 部分 ROM 把这套文件放在传统位置（LineageOS / 某些国产 ROM）。
        String[] classic = {
            "/system/etc/security/cacerts/cacerts.pem",
            "/system/etc/security/ca-certificates.crt",
            "/etc/security/cacerts/cacerts.pem",
        };
        for (String p : classic) {
            if (new java.io.File(p).canRead()) return p;
        }
        // ③ 都不在：返回空串。网关的 androidtls 会去逐个扫
        //    /system/etc/security/cacerts/ 下的散文件（它自己能读目录）。
        //
        //    注意**不要**在这里拼接散文件：Java 侧拼一个 140 张证书的大文件
        //    既慢又要处理 SELinux 写入权限，而网关侧扫目录是同一条路径上的
        //    原生能力（androidtls.loadDir），没必要绕。
        return "";
    }

    /**
     * systemDnsServers 取当前网络实际使用的 DNS 服务器（逗号分隔，形如 "192.168.1.1:53"）。
     *
     * 取不到就返回空串，由网关侧自行回落（getprop net.dns1 → 公共 DNS），
     * 这里不臆造值 —— 填错 DNS 比不填更糟（会把所有查询引向不可达地址）。
     */
    private String systemDnsServers() {
        try {
            android.net.ConnectivityManager cm =
                (android.net.ConnectivityManager) getSystemService(CONNECTIVITY_SERVICE);
            if (cm == null) return "";
            if (Build.VERSION.SDK_INT < 23) return "";
            android.net.Network n = cm.getActiveNetwork();
            if (n == null) return "";
            android.net.LinkProperties lp = cm.getLinkProperties(n);
            if (lp == null) return "";
            StringBuilder sb = new StringBuilder();
            for (java.net.InetAddress a : lp.getDnsServers()) {
                String host = a.getHostAddress();
                if (host == null || host.isEmpty()) continue;
                // 回环地址不能要：Android 上没有进程在回环 53 端口提供 DNS，
                // 把它交给网关等于没修（正是要规避的那个默认值）。
                if (host.startsWith("127.") || host.equals("::1")) continue;
                if (host.indexOf(':') >= 0 && !host.startsWith("[")) host = "[" + host + "]";
                if (sb.length() > 0) sb.append(',');
                sb.append(host).append(":53");
            }
            return sb.toString();
        } catch (Throwable t) {
            android.util.Log.w("WB2Hub", "resolve system DNS failed: " + t);
            return "";
        }
    }

    /**
     * lanIPv4 取本机局域网 IPv4（2.90）。
     *
     * ★ 为什么必须由 Java 侧提供，不能让网关自己枚举：
     *
     * Go 网关在 app 进程里调 net.Interfaces() 拿不到网卡列表（实测：
     * 独立的 Go 程序在 proot 里能正常枚举 6 个网卡、含 wlan0=192.168.1.50，
     * 但同一个二进制在 app 进程里跑，/admin/share/status 返回 lan_ips=null）。
     * 根因是 Android 对非系统应用屏蔽了 SIOCGIFCONF 等底层网卡枚举，
     * 而 Go 的 net 包不走 ConnectivityManager。
     *
     * 后果很具体：面板「接入地址」卡永远是空的，用户没法把网关地址
     * 告诉同局域网的其他设备（"让朋友连我"这个功能实际不可用）。
     *
     * 修法沿用本项目已两次验证过的模式 —— 与 systemDnsServers / systemCaFile
     * 完全同构：宿主用 Android API 取到值，经环境变量交给子进程，Go 侧优先读它。
     *
     * 取值优先级：wlan0（Wi-Fi）> 其他非回环私有 IPv4。
     * 不用 ConnectivityManager 的 LinkAddress：它给的是"当前活动网络"，而
     * 手机可能同时在 Wi-Fi 与蜂窝上，我们要的是**同局域网可达**的那个。
     *
     * @return 形如 "192.168.1.50"；取不到返回 ""
     */
    private String lanIPv4() {
        try {
            java.util.List<java.net.NetworkInterface> ifs =
                java.util.Collections.list(java.net.NetworkInterface.getNetworkInterfaces());
            String fallback = "";
            for (java.net.NetworkInterface ni : ifs) {
                if (ni == null || !ni.isUp() || ni.isLoopback()) continue;
                for (java.net.InterfaceAddress ia : ni.getInterfaceAddresses()) {
                    java.net.InetAddress a = ia == null ? null : ia.getAddress();
                    if (a == null || !(a instanceof java.net.Inet4Address)) continue;
                    if (a.isLoopbackAddress() || a.isLinkLocalAddress()) continue;
                    String ip = a.getHostAddress();
                    if (ip == null || ip.isEmpty()) continue;
                    // 只要私有网段（10/8、172.16/12、192.168/16）：
                    // 蜂窝网的 10.x 也是私有段，但 wlan0 优先会把它压下去。
                    if (!ip.startsWith("10.")
                        && !ip.startsWith("192.168.")
                        && !isPrivate172(ip)) {
                        continue;
                    }
                    // Wi-Fi 是最可能"同局域网可达"的，直接返回。
                    String name = ni.getName();
                    if (name != null && name.startsWith("wlan")) return ip;
                    if (fallback.isEmpty()) fallback = ip;
                }
            }
            return fallback;
        } catch (Throwable t) {
            // 与 systemDnsServers 同策略：失败不抛，打日志后返回空，
            // 网关侧会回落到自己枚举（虽然通常也是空，但不能更差）。
            android.util.Log.w("WB2Hub", "resolve LAN IPv4 failed: " + t);
            return "";
        }
    }

    /** isPrivate172 判断 172.16.0.0/12（172.16 ~ 172.31）。 */
    private boolean isPrivate172(String ip) {
        if (!ip.startsWith("172.")) return false;
        int p = ip.indexOf('.', 4);
        if (p < 0) return false;
        try {
            int second = Integer.parseInt(ip.substring(4, p));
            return second >= 16 && second <= 31;
        } catch (NumberFormatException e) {
            return false;
        }
    }

    /**
     * switchBinaryAndRetry 当前落点 exec 被拒时切换到另一个落点。
     *
     * @return true 表示已切换，调用方应立即重试一次
     */
    private boolean switchBinaryAndRetry(String why) {
        lastExecError = why;
        android.util.Log.w("WB2Hub", "exec on candidate " + binaryIndex
            + " (" + binaryPath + ") failed: " + why);
        // 依次试遍所有还没试过的候选；全试过一轮后清空记录，
        // 交给正常退避重试（设备策略可能在运行中变化，下一轮值得再试一遍）。
        triedCandidates |= (1 << binaryIndex);
        for (int i = 1; i <= BINARY_CANDIDATES; i++) {
            int n = (binaryIndex + i) % BINARY_CANDIDATES;
            if ((triedCandidates & (1 << n)) == 0) {
                binaryIndex = n;
                return true;   // 还有没试过的落点 —— 立即重试，不等退避
            }
        }
        triedCandidates = 0;
        binaryIndex = 0;
        return false;
    }

    /**
     * startGateway 启动网关进程；失败按退避重试。
     *
     * 三处并发/生命周期上的讲究，都是踩过的坑：
     *
     *   1) **用 startLock 串行化**。startGateway 会被多处调用：onCreate、
     *      onStartCommand（每次 startService 都进）、scheduleRestart 的延时回调。
     *      不加锁时两个调用可以同时走到 pb.start()，起出两个进程抢同一个端口 ——
     *      Go 侧 bind 失败会 log.Fatalf 退出，于是两个都没了，Service 退避后重试、
     *      再次并发……表现为"网关一直在重启、从来连不上"。
     *
     *   2) **logDrain 只认自己那次启动的进程**。进程被 kill 后，旧 drain 线程的流
     *      会结束并 post 一次 onProcessExit。若不校验身份，这个"迟到的死亡通知"
     *      会把刚启动成功的新进程也当成已退出，触发多余的调度。
     *
     *   3) **不再注入 WB2A_ADMIN_ENABLED**。它会覆盖 config.json 里的
     *      admin.enabled，而网关在 `admin.enabled=true 且 api_key 为空` 时是
     *      **fail-fast 直接 exit(1)** 的。密钥轮换写回失败时就会踩中，表现为
     *      网关起不来。管理端点开关让用户通过 config.json 显式控制，不要越权改写。
     */
    private void startGateway() {
        startAttempts++;
        lastStartStage = "进入 startGateway";
        if (stopping) { lastStartStage = "跳过：stopping=true"; return; }
        synchronized (startLock) {
            if (stopping) { lastStartStage = "跳过：stopping=true(锁内)"; return; }
            try {
                // 已经有活着的进程就不重复起 —— 这是防"双击/重复 startService"的第一道闸。
                if (process != null && process.isAlive()) {
                    lastStartStage = "跳过：已有存活进程";
                    android.util.Log.i("WB2Hub", "gateway already alive, skip start");
                    return;
                }
                lastStartStage = "解析二进制";
                File bin = resolveBinary();
                if (bin == null) {
                    // ★ 这里必须重试，不能 return。
                    //
                    // 「二进制不可用」常被当成"这台设备就是不支持"而彻底放弃 —— 那就成了
                    // **永久静默死路**：Service 活着、restartCount 永远是 0、用户只看到红点，
                    // 与本次故障的表象完全一致。但真实原因往往是**暂时性**的：系统还没把
                    // .so 解压完（安装后首次启动）、APK 正被替换、或 getApplicationInfo()
                    // 在升级瞬间拿到旧值。退避重试几轮就自己好了。
                    lastStartStage = "失败：二进制不可用（将重试）";
                    android.util.Log.e("WB2Hub", "binary unavailable, will retry: "
                        + "nativeLibraryDir=" + getApplicationInfo().nativeLibraryDir
                        + " abis=" + java.util.Arrays.toString(Build.SUPPORTED_ABIS));
                    updateNotification("网关二进制暂不可用，正在重试");
                    scheduleRestart();
                    return;
                }
                // canExecute() 只看 DAC 权限位，**不作为放弃的依据**：
                // 一是它不代表 SELinux 放行（真实判据只有 execve 的结果），
                // 二是某些 ROM 对 native lib 目录的 getfacl 结果并不如实反映可执行性。
                // 之前在这里直接 return，等于把「位没设上」当成「设备不支持」放弃治疗，
                // 反而掩盖了真正的问题。现在只记录，照常尝试 exec，让结果说话。
                if (!bin.canExecute()) {
                    lastStartStage = "警告：canExecute()=false，仍尝试 exec";
                    android.util.Log.w("WB2Hub", "binary canExecute()=false: "
                        + bin.getAbsolutePath() + " —— 仍然尝试，以 exec 结果为准");
                }
                lastStartStage = "写配置";
                File cfg = ensureConfig();

                lastStartStage = "启动进程";
                java.util.List<String> argv = execArgv(bin, cfg);
                lastExecArgv = android.text.TextUtils.join(" ", argv);
                ProcessBuilder pb = new ProcessBuilder(argv);
                // 工作目录设到 files/：网关写相对路径产物时落在这里，而不是 /（不可写）。
                pb.directory(getFilesDir());
                pb.redirectErrorStream(true);
                // ★ 补齐子进程环境变量。Android 的 app 进程环境是"残缺"的：
                //   - TMPDIR 通常不存在 → Go 的 os.TempDir() 回落 /tmp，而 Android 上没有
                //     /tmp（或有但不可写），任何 CreateTemp/MkdirTemp 直接 ENOENT。
                //   - HOME 缺失同理，部分库初始化会因此失败。
                //   - PATH 缺失会让子进程起的任何外部命令找不到。
                // 不补的话进程可能在启动期就崩，且死因不会写在 stdout 上。
                {
                    java.util.Map<String, String> env = pb.environment();
                    env.put("TMPDIR", getCacheDir().getAbsolutePath());
                    env.put("HOME", getFilesDir().getAbsolutePath());
                    if (env.get("PATH") == null || env.get("PATH").isEmpty()) {
                        env.put("PATH", "/system/bin:/vendor/bin:/system/xbin");
                    }
                    // ★ 把当前网络的真实 DNS 交给子进程。
                    //
                    // 这是「能连上网关但登不了账号」的真因：网关是 CGO_ENABLED=0 静态编译的，
                    // 只能用纯 Go DNS 解析器，而它只认 /etc/resolv.conf —— Android 由 netd
                    // 经 netlink 下发 DNS，根本不维护这个文件。解析不到就回落默认值，
                    // 真机上表现为往 [::1]:53 发查询被拒：
                    //   lookup www.workbuddy.ai on [::1]:53: connection refused
                    // 于是登录拿不到 device code、账号刷新失败、任务全废，
                    // 而面板上只剩一句看不懂的 connection refused。
                    env.put("GODEBUG", "netdns=go");
                    String dns = systemDnsServers();
                    if (!dns.isEmpty()) {
                        env.put("WB2A_DNS_SERVERS", dns);
                        android.util.Log.i("WB2Hub", "inject DNS servers: " + dns);
                    } else {
                        android.util.Log.w("WB2Hub",
                            "no system DNS resolved, gateway falls back to public DNS");
                    }
                    // ★ 局域网 IPv4（2.90）。
                    //
                    // 与上面 DNS / CA 是**同一类问题的第三半**：网关静态编译、
                    // 假设了标准 Linux 用户态，而 Android 对非系统应用屏蔽了
                    // 底层网卡枚举。Go 的 net.Interfaces() 在 app 进程里返回空，
                    // 导致 /admin/share/status 的 lan_ips 恒为 null，
                    // 面板「接入地址」卡永远空白 —— 用户无法把网关地址
                    // 告诉同局域网的其他设备。
                    //
                    // 实测依据：同一个 Go 程序在 proot 里能枚举到 wlan0=192.168.1.50，
                    // 在 app 进程里却拿不到；所以只能由宿主代为取值。
                    String lanIp = lanIPv4();
                    if (!lanIp.isEmpty()) {
                        env.put("WB2A_LAN_IP", lanIp);
                        android.util.Log.i("WB2Hub", "inject LAN IPv4: " + lanIp);
                    } else {
                        // 非致命：网关会回落到自己枚举（通常也是空）。
                        // 打 info 而非 warn —— 断网/无 Wi-Fi 时取不到是正常的。
                        android.util.Log.i("WB2Hub",
                            "no LAN IPv4 resolved, gateway falls back to self-enumeration");
                    }
                    // ★ TLS 根证书（2.21）。
                    //
                    // 与上面 DNS 是**同类问题的两半**：网关静态编译、假设了标准
                    // Linux 用户态，而 Android 的对应设施布局不同。DNS 是它找不到
                    // resolv.conf，TLS 是它找不到 CA 目录。
                    //
                    // 不注入的表现：DNS 修好后立刻报
                    //   x509: certificate signed by unknown authority
                    // ——所有 HTTPS 全挂，余额/登录/聊天都用不了。
                    String ca = systemCaFile();
                    if (!ca.isEmpty()) {
                        env.put("WB2A_CA_FILE", ca);
                        android.util.Log.i("WB2Hub", "inject CA file: " + ca);
                    } else {
                        // 非致命：网关的 androidtls 会自己扫 /system/etc/security/cacerts。
                        // 打 info 而非 warn —— 这是正常的回落路径，不是异常。
                        android.util.Log.i("WB2Hub",
                            "no bundled CA file found, gateway will scan cacerts dir");
                    }
                }
                final Process proc = pb.start();
                process = proc;
                lastStartStage = "进程已启动，等待就绪";
                // 刚启动时未知退出码；进程退出后由 logDrain 填入真实值。
                lastExitCode = -999;
                // ★ 退避**不能**在 pb.start() 一成功就重置。
                //
                // fork 成功只说明"进程创建出来了"，不代表它活得下去。配置错误/端口被占
                // 时进程会在 200ms 内 fail-fast 退出，若每次都把退避压回 1 秒，就变成
                // 1 秒一次的重启风暴（30 秒封顶永远达不到），既打上游又耗电，
                // 面板上还看不出异常。改为**延迟确认**：进程活过 30 秒才算真的成功，
                // 届时再重置（见 logDrain 里的存活计时）。
                restartConfirmAtMs = System.currentTimeMillis() + 30_000;

                Thread logDrain = new Thread(() -> {
                    StringBuilder tail = new StringBuilder();
                    try {
                        BufferedReader r = new BufferedReader(new InputStreamReader(
                            proc.getInputStream(), "UTF-8"));
                        String line;
                        while ((line = r.readLine()) != null) {
                            // 日志同时进 logcat 与网关自己的环形缓冲（面板经 /admin/logs 取）。
                            android.util.Log.i("WB2Hub", line);
                            // 保留最后几行：进程若立即退出，这些就是唯一的死因线索。
                            if (tail.length() < 2000) {
                                tail.append(line).append('\n');
                            }
                        }
                    } catch (Exception ignored) {
                        // 进程退出时流关闭：正常情况
                    }
                    // ★ 取退出码。这是判断"进程为什么消失"的最直接证据：
                    //   0    = 正常退出（例如用户点了面板的重启，网关 os.Exit(0)）
                    //   1/2  = 启动期错误（配置校验失败、端口被占等，Go 侧 log.Fatalf）
                    //   负数 = 被信号杀死（SIGKILL=-9 常见于 OOM 或系统清理）
                    int code = -998;
                    try {
                        code = proc.waitFor();
                    } catch (Exception ignored) {}
                    final int exitCode = code;
                    final String tailText = tail.toString();
                    lastExitCode = exitCode;
                    lastExitTail = tailText.isEmpty() ? "（进程无任何输出）" : tailText;
                    android.util.Log.w("WB2Hub", "gateway exited, code=" + exitCode
                        + ", output tail:\n" + tailText);
                    // 流结束 = 该进程已退出。但要先确认「退出的确实是当前这个进程」，
                    // 否则旧进程迟到的死亡通知会误伤新进程（见方法注释第 2 点）。
                    // 用 probeHandler（后台线程）而不是 handler（主线程）：
                    // startGateway 里可能要复制 12MB 二进制，在主线程做会 ANR。
                    probeHandler.post(() -> {
                        if (process != proc) return;
                        // 126/127 = execve 被拒（权限不足 / 找不到解释器）。少数 ROM 上
                        // SELinux 拦 exec 时 fork 会成功、由子进程带这个码退出，Java 侧
                        // 不抛异常 —— 只靠 catch 抓不到，必须在这里也判一次。
                        if (exitCode == 126 || exitCode == 127) {
                            if (switchBinaryAndRetry("exit=" + exitCode + "（exec 被拒）")) {
                                android.util.Log.w("WB2Hub",
                                    "switching binary location and retrying immediately");
                                startGateway();   // startLock 可重入，这里是同一线程
                                return;
                            }
                        }
                        onProcessExit();
                    });
                });
                logDrain.setDaemon(true);
                logDrain.start();
                android.util.Log.i("WB2Hub", "gateway started: " + bin.getAbsolutePath());
            } catch (Throwable e) {
                // 用 Throwable 而非 Exception：某些 ROM 的 exec 失败会抛 Error 子类
                // （如 UnsatisfiedLinkError / InternalError），用 Exception 接不住会让
                // 整个线程静默死亡，且 restartCount 永远是 0 —— 正是本次故障的表象。
                lastStartError = e.getClass().getSimpleName() + ": " + e.getMessage();
                lastStartStage = "异常：" + lastStartError;
                android.util.Log.e("WB2Hub", "gateway start failed", e);

                // ★ 换了落点就立刻重试，不要等退避。
                //
                // 这是本次故障的核心改法：首选落点 exec 被拒时，若只是退避重试，
                // 就会在**同一个错误落点**上无限重试 —— 面板表现是「重启次数 0、
                // 二进制可执行、连不上」，三个读数互相矛盾，因为失败根本没走到
                // onProcessExit（restartCount 只在那里 ++），异常全被吞在 catch 里。
                if (switchBinaryAndRetry(lastStartError)) {
                    lastStartStage = "切换落点后重试";
                    startGateway();   // startLock 可重入；另一个落点还没试过
                    return;
                }
                scheduleRestart();
            }
        }
    }

    /**
     * probePort 探针要打的端口。
     *
     * **不能直接用常量 PORT。** 用户可以在「设置」页改监听地址（走 /admin/config
     * 写进 config.json），网关会真的改在新端口上监听。如果探针死守 7863，就会
     * 永远 ConnectException → 永远红点 —— 而网关其实活得好好的。
     *
     * 单一真相来源是 config.json 的 listen 字段（网关自己读它决定绑哪），
     * 因此探针从同一处取值，保证「探什么」与「听什么」一致。
     * 读不到时回落常量 PORT（首次安装、文件损坏等）。
     */
    private int probePort() {
        try {
            File cfg = new File(getFilesDir(), "config.json");
            if (!cfg.isFile()) return PORT;
            byte[] buf = new byte[(int) Math.min(cfg.length(), 8192)];
            int off = 0;
            java.io.FileInputStream in = new java.io.FileInputStream(cfg);
            try {
                int n;
                while (off < buf.length && (n = in.read(buf, off, buf.length - off)) > 0) off += n;
            } finally {
                in.close();
            }
            // 不引 JSON 解析器：listen 形如 "127.0.0.1:7863" 或 "0.0.0.0:9000"。
            String text = new String(buf, 0, off, "UTF-8");
            int i = text.indexOf("\"listen\"");
            if (i < 0) return PORT;
            int q1 = text.indexOf('"', i + 8);          // 跳过 "listen" 这 8 个字符
            if (q1 < 0) return PORT;
            int q2 = text.indexOf('"', q1 + 1);
            if (q2 < 0) return PORT;
            String listen = text.substring(q1 + 1, q2);
            int colon = listen.lastIndexOf(':');
            if (colon < 0) return PORT;
            int p = Integer.parseInt(listen.substring(colon + 1).trim());
            return (p > 0 && p < 65536) ? p : PORT;
        } catch (Exception e) {
            return PORT;
        }
    }

    /**
     * onProcessExit 进程退出处理。
     *
     * 不区分"正常重启"与"崩溃"：面板的重启端点也是 os.Exit(0)，
     * 行为一致（退避后重启），因此用户点重启看到的只是几秒中断。
     */
    private void onProcessExit() {
        if (stopping) return;
        restartCount++;
        gatewayHealthy = false;
        // 只有活过确认窗口的进程才算"真的启动成功"，此时才重置退避。
        // 启动即崩不重置 —— 否则退避永远停在 1 秒，30 秒封顶形同虚设。
        if (System.currentTimeMillis() >= restartConfirmAtMs) {
            restartDelayMs = 1000;
        } else {
            android.util.Log.w("WB2Hub",
                "gateway died within confirm window, keeping backoff at " + restartDelayMs + "ms");
        }
        scheduleRestart();
    }

    private void scheduleRestart() {
        if (stopping) return;
        // 重启调度可能被多处触发（进程退出、启动失败、多个旧 drain 线程的迟到通知）。
        // 用自增序号只认最后一次：旧回调醒来时发现序号已变就放弃，避免并发拉起多个进程。
        final int mySeq = ++restartSeq;
        long delay = restartDelayMs;
        // 指数退避封顶 30s：配置错误时避免每秒重启一次刷爆日志与电量。
        restartDelayMs = (int) Math.min(RESTART_MAX_DELAY_MS, restartDelayMs * 2);
        android.util.Log.w("WB2Hub", "gateway restart in " + delay + "ms");
        updateNotification("网关重启中…");
        probeHandler.postDelayed(() -> {
            if (stopping || mySeq != restartSeq) return;
            killProcess();
            startGateway();
        }, delay);
    }

    private void killProcess() {
        if (process != null) {
            try {
                process.destroy();
                // 给 500ms 优雅退出，之后强杀（Go 进程不会忽略 SIGTERM，但保险起见）。
                final Process p = process;
                handler.postDelayed(() -> {
                    try {
                        p.destroyForcibly();
                    } catch (Exception ignored) {}
                }, 500);
            } catch (Exception ignored) {}
            process = null;
        }
    }

    // ── 健康探活 ────────────────────────────────────────────────────────────

    /**
     * startHealthPoll 轮询 /healthz（间隔自适应，2.29 省电改动）。
     *
     * 只探活不重启：进程管理由 logDrain 的流结束事件驱动，探活失败有多种原因
     * （进程刚起、端口被占、配置错），在这里重启会与进程守护打架。
     * 轮询的职责只是把状态透出给 UI。
     *
     * **必须投到 probeHandler（后台线程）**，不能用主线程 handler —— probe() 内部
     * 有同步网络 I/O，跑主线程会抛 NetworkOnMainThreadException。
     *
     * 间隔不再是常量：probe() 每轮结束时按「有活干 / 出过问题」重新定档，
     * 写进 probeIntervalMs，这里自续时读它。
     */
    private void startHealthPoll() {
        healthPoll = new Runnable() {
            @Override
            public void run() {
                probe();
                probeHandler.postDelayed(this, probeIntervalMs);
            }
        };
        probeHandler.post(healthPoll);
    }

    /**
     * probe 打 /healthz 拿网关状态。
     *
     * 关键：**不能把非 200 一律当作"网关没起"**。/healthz 是存活探针，空账号池
     * （或全部账号失效）时刻意返回 503（Pool.ServableNow()==false），目的是让
     * 负载均衡把流量摘走 —— 但那不代表网关进程有问题。手机面板若按"非 200 即
     * 不健康"处理，就会出现"下面卡片说运行中、上面状态栏说未就绪"的矛盾。
     *
     * 因此这里把两件事拆开判：
     *   进程活着(healthy)   = 响应体里的 service 字段等于约定值（HTTP 503 也算活）
     *   能受理请求(servable) = HTTP 200
     *
     * 端口走 probePort()（读 config.json 的 listen）而非常量 PORT —— 用户改过
     * 监听地址后，探针必须跟着改，否则会永远连不上、永远红点。
     */
    private void probe() {
        HttpURLConnection conn = null;
        try {
            int port = probePort();
            conn = (HttpURLConnection) new URL("http://127.0.0.1:" + port + "/healthz")
                .openConnection();
            conn.setConnectTimeout(2000);
            conn.setReadTimeout(2000);
            int code = conn.getResponseCode();
            // getErrorStream() 在「无响应体」时返回 null，直接包 BufferedReader 会 NPE，
            // 而 NPE 会被下面的 catch 吞成"网关没起" —— 假阴性，务必判空。
            java.io.InputStream stream = code < 400 ? conn.getInputStream() : conn.getErrorStream();
            String body = "";
            if (stream != null) {
                BufferedReader r = new BufferedReader(new InputStreamReader(stream, "UTF-8"));
                StringBuilder sb = new StringBuilder();
                String line;
                while ((line = r.readLine()) != null) sb.append(line);
                body = sb.toString();
            }
            lastHealthBody = body;
            // 身份校验：优先读 X-Service 响应头（Go 侧恒定输出，不受 JSON 编码方式影响），
            // 回落响应体。不能只看状态码 —— 端口可能被别的本地进程占着，那时 200 也不能认。
            //
            // 之所以不以响应体为唯一判据：它依赖服务端用无缩进 map 编码出
            // `"service":"workbuddy2api"` 这种紧凑字面量。一旦服务端改成 struct 或
            // MarshalIndent，字符串匹配会静默失效、把健康网关判成未就绪。
            String hdr = conn.getHeaderField("X-Service");
            boolean identified = SERVICE_NAME.equals(hdr)
                || body.contains("\"service\":\"" + SERVICE_NAME + "\"");
            gatewayHealthy = identified;
            gatewayServable = gatewayHealthy && code == 200;
            gatewayAccounts = extractInt(body, "total", 0);
            // ★ 成功即清错误：不清的话历史失败会永远挂在诊断页上（见字段注释）。
            // 注意只在**身份校验通过**时清 —— 端口被别的进程占着也会返回 200，
            // 那种情况不该算"探针成功"。
            if (identified) {
                lastProbeError = "";
                lastProbeErrorAt = 0;
                lastProbeOkAt = System.currentTimeMillis();
            }
            if (gatewayHealthy) {
                int healthy = extractInt(body, "healthy", 0);
                // in_flight（2.29）：全池在途请求数，决定两件事 ——
                //   ① 是否持 PARTIAL_WAKE_LOCK（>0 才持，空闲即放）
                //   ② 探针下一轮的间隔档位（有活在跑就快问，空转就慢问）
                int inFlight = extractInt(body, "in_flight", 0);
                gatewayInFlight = inFlight;
                setWakeActive(inFlight > 0);
                probeIntervalMs = inFlight > 0 ? PROBE_ACTIVE_MS : PROBE_IDLE_MS;

                // ★ Trae 侧网关托管（2.30）。放在主网关**确认健康之后**驱动：
                //   ① 主网关没起来时不抢资源（R17 只有 3.8G 可用，两个进程同时
                //      冷启动会把老机器压出 swap 抖动）；
                //   ② Trae 是可失败的可选组件 —— 它挂了不该影响这里的判定。
                // 唤醒锁已由上面 setWakeActive 统一管理：主网关有在途时持锁，
                // Trae 的请求同样受保护（两者都由本 Service 托管）。
                if (trae != null) {
                    traeRunning = trae.tick(true);
                    // 图片上游：同一套探针驱动（主网关就绪后才起，避免冷启动抢内存）。
                    // 内核必须先 tick：image 的 HTTP_PROXY 指向它。
                    kernelRunning = kernel != null && kernel.tick(true);
                    // 内核起来后如果还没选节点，才考虑自动测速。
                    // ★ 只在「用户没手动指定」时才自动选：手动指定代表用户已经
                    //   知道哪个节点能用（免费节点质量差异大，快的不一定能出图），
                    //   每次启动都改成“最快那个”反而会把它换掉。
                    //
                    // ★★ 绝不能在探针线程里同步测速：pickFastest() 要逐个节点
                    //   发 5 秒超时的探测，7 个节点最坏 35 秒 —— 探针线程被卡住
                    //   35 秒，期间网关健康状态、图片上游、通知栏全部停摆，
                    //   界面上看就是「开了但什么都没就绪」。所以丢到独立线程，
                    //   并用 speedTesting 带去重（否则每轮探针都开一个新线程）。
                    // ★ 还要看总开关：autoPickEnabled() 关掉后**绝不**自动换节点，
                    //   只在用户手动点选时才切。
                    if (kernelRunning && kernel.autoPickEnabled()
                        && (kernel.activeNode == null || kernel.activeNode.isEmpty())
                        && (kernel.manualNode() == null || kernel.manualNode().isEmpty())
                        && !kernel.speedTesting) {
                        kernel.speedTesting = true;
                        new Thread(() -> {
                            try {
                                String fastest = kernel.pickFastest();
                                android.util.Log.i("WB2Hub", "kernel auto-pick node: " + fastest);
                            } finally {
                                kernel.speedTesting = false;
                            }
                        }, "kernel-autopick").start();
                    }
                    imageRunning = image != null && image.tick(true);
                }

                updateNotification("监听 127.0.0.1:" + port
                    + (gatewayServable
                        ? " · 账号 " + healthy + "/" + gatewayAccounts + " 可用"
                          + (inFlight > 0 ? " · 在途 " + inFlight : "")
                        : " · 账号池为空，等待登录")
                    + (traeRunning ? " · Trae 就绪" : ""));
            } else {
                // 身份没认出来 = 网关没起或端口被占：这是要尽快恢复的时刻，保持快问。
                gatewayInFlight = 0;
                setWakeActive(false);
                probeIntervalMs = PROBE_ACTIVE_MS;
            }
        } catch (Exception e) {
            // 连不上才算真不健康（网关进程没起 / 端口被占）。
            //
            // **必须记日志**：探针失败的原因不止"网关没起"一种 —— 线程用错
            // （NetworkOnMainThreadException）、端口配错、权限被拦都会走这里。
            // 早期版本这里什么都不记，导致同一个"顶栏红点"背后可能是完全不同的
            // 成因，排查时只能靠猜。
            lastProbeError = e.getClass().getSimpleName() + ": " + e.getMessage();
            lastProbeErrorAt = System.currentTimeMillis();
            android.util.Log.w("WB2Hub", "health probe failed: " + lastProbeError);
            gatewayHealthy = false;
            gatewayServable = false;
            // 网关都不在了，必然没有在途请求可保 —— 必须放锁，否则会一直白持到超时。
            gatewayInFlight = 0;
            setWakeActive(false);
            probeIntervalMs = PROBE_ACTIVE_MS; // 故障期保持快问，尽快发现恢复
        } finally {
            if (conn != null) conn.disconnect();
        }
    }

    /** extractInt 从 JSON 体里取一个整数字段（健康探针不引 JSON 解析器）。 */
    private static int extractInt(String json, String key, int def) {
        if (json == null) return def;
        int i = json.indexOf("\"" + key + "\":");
        if (i < 0) return def;
        int j = i + key.length() + 3;
        while (j < json.length() && (json.charAt(j) == ' ' || json.charAt(j) == ':')) j++;
        int start = j;
        while (j < json.length() && (Character.isDigit(json.charAt(j)) || json.charAt(j) == '-')) j++;
        if (j == start) return def;
        try {
            return Integer.parseInt(json.substring(start, j));
        } catch (NumberFormatException e) {
            return def;
        }
    }
}
