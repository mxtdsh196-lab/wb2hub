// ModelsPage.java — 模型广场（第 6 页，2.52 新增）。
//
// ── 为什么单独一页 ──────────────────────────────────────────────────────
//
// 之前「列出可用模型」只在调试页给一段纯文本，用户没法检索、也看不出能力差异。
// 参照 build.nvidia.com/explore 的形态：**搜索框 + 标签筛选 + 模型卡片**，
// 让"我要一个支持图片、上下文 >=200K 的便宜模型"这类问题能被直接回答。
//
// ── 数据来源 ────────────────────────────────────────────────────────────
//
// 网关 GET /v1/models 已下发全套字段（context_length / max_output_tokens /
// credit_rate|credits / supports_images|reasoning|tool_call / vendor / description /
// name），本页只做展示与过滤，不额外请求上游。
//
// ── 交互 ────────────────────────────────────────────────────────────────
//
//   · 顶部搜索框：按可读名 / id / 厂商 / 描述模糊匹配，输入即过滤（本地过滤，无网络）；
//   · 域筛选：全部 / CodeBuddy / WorkBuddy / CodeArts / Trae / Qoder；
//   · 能力筛选：全部 / 图片 / 推理 / 工具；
//   · 排序：上下文降序（大的在前）；
//   · 每张卡片：可读名 + 完整 id（点击复制）+ 上下文/输出/倍率/能力标签 + 描述。
package com.wb2hub.app.ui;

import android.content.ClipData;
import android.content.ClipboardManager;
import android.content.Context;
import android.graphics.Typeface;
import android.text.Editable;
import android.text.TextWatcher;
import android.view.Gravity;
import android.view.View;
import android.view.ViewGroup;
import android.widget.EditText;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;

import com.wb2hub.app.Bg;
import com.wb2hub.app.MainActivity;
import com.wb2hub.app.net.GatewayApi;
import com.wb2hub.app.net.Json;

import java.util.ArrayList;
import java.util.List;
import java.util.Map;

public class ModelsPage extends Page {

    private final MainActivity main;
    private final GatewayApi api;

    /** 全量模型（拉一次缓存，过滤在本地做）。 */
    private List<Map<String, Object>> all = new ArrayList<>();
    /** statsByModel 模型 id → /v1/stats 里该模型的统计（成功率 + 心跳，2.54）。 */
    private final java.util.Map<String, Map<String, Object>> statsByModel = new java.util.HashMap<>();
    /** 过滤后的结果容器（每次过滤重建）。 */
    private LinearLayout listBox;
    /** kindRow 顶层分支（文本/图片）的药丸行。 */
    private LinearLayout kindRow;
    /**
     * 分批渲染：一次只挂 PAGE_SIZE 张卡，剩下的点「显示更多」再挂。
     *
     * 为什么不再一次挂完：/v1/models 现在有 120+ 条（8 个域），每张卡是
     * 六七层 View 的组合。LinearLayout 不像 RecyclerView 会复用，一次 addView
     * 全部就等于在主线程里量测 120 张卡 —— 打开本页会明显发顿。
     * 分批后首屏只量 30 张，剩下的按需。
     */
    private static final int PAGE_SIZE = 30;
    /** renderLimit 当前允许渲染的卡片数上限（点「显示更多」时 +PAGE_SIZE）。 */
    private int renderLimit = PAGE_SIZE;
    private TextView summary;
    private EditText searchBox;
    /** 当前选中的域 / 能力过滤（空串 = 全部）。 */
    /**
     * fKind 顶层分支："text"（默认）/ "image"。
     *
     * 为什么用顶层分支而不是混在一个列表里：图片模型只有 1~2 个，但它和文本模型
     * **能力、计费、调用方式完全不同**（图片走 /v1/images/*，不是 chat）。混排会让
     * “上下文长度/工具/推理”这些筛选与字段对图片模型全部无意义。
     * 默认文本：日常用途九成是文本。
     */
    private String fKind = "text";
    private String fRealm = "";
    private String fCap = "";
    /** 筛选标签行容器（横向滚动行内的 LinearLayout；重建以刷新选中态）。 */
    private LinearLayout realmRow, capRow;
    private boolean loaded = false;
    private String loadErr = "";

    /**
     * ★ 2.85 缓存与增量更新（解决"每次进模型广场都要等一会"）。
     *
     * 问题实测定位（不是猜的）：
     *   · 网关本身极快 —— /v1/stats 无鉴权时 3ms 返回，网络不是瓶颈
     *   · 慢在 UI：onEnter 每次都调 loadStats()，回来后整页 applyFilter()，
     *     而 applyFilter 会 removeAllViews() + 为**每个模型重建完整卡片**
     *     （含 HeartbeatView 的自绘路径），模型一多主线程就卡住
     *   · 更糟的是：即使 stats 与上次完全一样，也照样全量重建
     *
     * 三层修正：
     *   ① 进入时**先用缓存立即渲染**，再去后台拉新数据（用户不再看空屏/加载中）
     *   ② stats 结果与上次**逐字段比对**，没变就完全跳过重绘
     *   ③ 重绘时保留滚动位置（否则刷完会跳回顶部）
     *
     * 注意：心跳（HeartbeatView 的最后一次成败）**必须保留实时性**，
     * 所以缓存策略是"立即显示旧的 + 后台刷新覆盖"，而不是"不刷新"。
     */
    private long statsFetchedAt = 0;          // 上次成功拉 stats 的时刻
    private String lastStatsSig = "";          // 上次 stats 的内容指纹（判重）
    /** STATS_TTL_MS stats 在此时长内视为新鲜：进入页面不重复拉。 */
    private static final long STATS_TTL_MS = 15_000L;
    /** QUOTA_TTL_MS 额度数据的新鲜期（3.22）。比 stats 长：一次请求才动一次。 */
    private static final long QUOTA_TTL_MS = 60_000L;
    /** quotaFetchedAt 上次成功拉额度的时刻。 */
    private long quotaFetchedAt = 0;
    /** listScroll 结果列表的滚动容器（用于刷新后恢复位置）。 */
    private ScrollView listScroll;

    // ══ 额度聚合（3.22）════════════════════════════════════════════
    //
    // 用户要的是「模型卡片下方一条总量进度条，点击展开看各账号」。
    // 数据来自 /admin/accounts 的 accounts[].quota_usage[]（3.21 建的按账号账本）。
    //
    // 为什么在模型页做而不是账号页：账号页是「管理单个号」的视角，
    // 而「这个模型整体还能用多少」是**选模型**时要回答的问题 ——
    // 它天然属于模型页。两边都保留：账号页看单号，模型页看聚合。
    /** quotaByModel 模型名 → 该模型所有账号的额度行（已跨账号聚合）。 */
    private final java.util.Map<String, QuotaAgg> quotaByModel = new java.util.HashMap<>();

/** QuotaAgg单模型跨账号聚合后的额度视图。 */
 static final class QuotaAgg {
 /** accounts该 (域,模型)下**全部**账号各一行（无用量也建行，用量0）。 */
 final List<Map<String, Object>> accounts = new ArrayList<>();
 /** realm该模型所属域（cn/global/...）。 */
 String realm = "";
 /** realmTotal该域**可用**账号数（分母用：总上限 =单号额度 ×本值）。 */
 int realmTotal;
 /** realmAll该域全部账号数（含停用；列表要列全，所以单独留一份）。 */
 int realmAll;
 /** totalCount该 (域,模型)下有记录的账号数（accounts.size()，含补的0行）。 */
 int totalCount;
 /** perLimit单号额度上限（后端按 fixed/dynamic/manual策略给出，始终 >0）。 */
 long perLimit;
 /** used全账号合计已用 token。 */
 long used;
 /** requests全账号合计请求数。 */
 long requests;
 /** limitedCount当前限流中的账号数。 */
 int limitedCount;
 /** nearestResetSec最近的一个重置时刻（秒），0=无。 */
 long nearestResetSec;
 /** nearestFromUpstream最近那个重置是否来自上游权威时刻。 */
 boolean nearestFromUpstream;
 /** nearestResetAt最近重置的 RFC3339原文（画时钟用）。 */
 String nearestResetAt = "";
 /** burnPerHour全账号合计速率。 */
 long burnPerHour;
 /** etaSec按合计速率推的剩余时间。 */
 long etaSec;
 /** creditLimitTotal该域可用账号的积分总额之和（credit 单位域的分母）。
 *
 *0 = 上游没给任何 credits_limit（全是免费号）→不画百分比。
 *优先级高于 perLimit，见 totalLimit() 注释。
 */
 long creditLimitTotal;
 /** totalLimit含全部账号的总上限（= perLimit × realmTotal）。
 *
 *★3.34：credit 单位的域（trae）走 creditLimitTotal，**不用 perLimit**。
 *因为积分额度是每账号各自不同的（付费号3300、免费号0），不存在统一的
 *单号额度常量；后端 DefaultLimitForRealm 对 trae 本来就返回 0。
 */
 long totalLimit() {
 if (creditLimitTotal > 0) return creditLimitTotal;
 return perLimit >0 && realmTotal >0 ? perLimit * realmTotal :0;
 }
 /** percent全账号口径的已用百分比（0~100+）。 */
 int percent() {
 long tl = totalLimit();
 return tl >0 ? (int) Math.round(used *100.0 / tl) :0;
 }
 }

    public ModelsPage(MainActivity host, GatewayApi api) {
        super(host);
        this.main = host;
        this.api = api;
    }

    @Override
    public String title() { return "模型"; }

    @Override
    protected View build(Context c) {
        LinearLayout col = Ui.column(c);
        int p = Ui.dp(c, Design.PAD_PAGE);
        col.setPadding(p, p, p, Ui.dp(c, 24f));

        // ── 搜索框 ──────────────────────────────────────────────────────
        searchBox = new EditText(c);
        searchBox.setHint("搜索模型名 / id / 厂商 / 描述");
        searchBox.setTextSize(Design.FS_SMALL);
        searchBox.setSingleLine(true);
        searchBox.setTextColor(Design.TEXT_PRIMARY());
        searchBox.setHintTextColor(Design.TEXT_TERTIARY());
        searchBox.setBackground(Ui.solid(Design.GLASS_FILL(), Design.RADIUS_INPUT,
            Design.GLASS_STROKE(), Design.STROKE_HAIR, c));
        searchBox.setPadding(Ui.dp(c, 12f), Ui.dp(c, 10f), Ui.dp(c, 12f), Ui.dp(c, 10f));
        searchBox.addTextChangedListener(new TextWatcher() {
            public void beforeTextChanged(CharSequence s, int a, int b, int d) {}
            public void onTextChanged(CharSequence s, int a, int b, int d) { applyFilter(); }
            public void afterTextChanged(Editable s) {}
        });
        col.addView(searchBox, Ui.lp(ViewGroup.LayoutParams.MATCH_PARENT, Ui.dp(c, 46f)));
        col.addView(Ui.gap(c, Design.GAP_SM));

        // ── 筛选标签行（域 / 能力）：横向可滑动 ───────────────────────────
        // ★ 2.53 改为 HorizontalScrollView（用户要求"像账号页那样可滑"）：
        //   原先用 FlowLayout + Ui.gap 子项，但 gap 是 LinearLayout.LayoutParams，
        //   FlowLayout 的 onMeasure 不认它 → 测出巨大高度，把整页撑空（截图可见）。
        //   改用横向滚动行 + 子项 margin 间距：标签多时可左右滑，不换行、不撑高。
    // 顶层分支：文本 / 图片（默认文本）
    kindRow = Ui.row(c);
    col.addView(kindRow);
    renderKindRow();
    col.addView(Ui.gap(c, 6f));
        col.addView(hscrollRow(c, true));
        col.addView(Ui.gap(c, 6f));
        col.addView(hscrollRow(c, false));
        col.addView(Ui.gap(c, Design.GAP_SM));

        summary = Ui.micro(c, "载入中…");
        // ★ 2.85：手动刷新入口。缓存 TTL 是为了省电/防抖，但用户有时就是
        //   想立刻看到最新心跳（比如刚调完某个号的限流）。
        //   点一下 summary 就强制清 TTL 并重拉，不用等 15s。
        summary.setOnClickListener(v -> {
            statsFetchedAt = 0;
            lastStatsSig = "";      // 清指纹：强制重绘一次
            loadStats();
            loadQuota();            // ★3.22：额度与健康度一起刷
            toast("正在刷新…");
        });
        col.addView(summary);
        col.addView(Ui.gap(c, Design.GAP_SM));

        // ── 结果列表 ────────────────────────────────────────────────────
        listBox = Ui.column(c);
        col.addView(listBox);

        ScrollView sv = new ScrollView(c);
        sv.addView(col);
        // ★ 2.85：记住结果滚动容器，供 stats 刷新后恢复位置。
        listScroll = sv;
        return sv;
    }

    @Override
    public void onEnter() {
        renderFilters();

        // ★ 2.85 关键改动：进入页面时**先用缓存立即出图**。
        //
        // 旧行为：if (!loaded) load(); else applyFilter(); loadStats();
        //   → 首次进入：空屏 + "载入中…"，等 models 回来
        //   → 之后每次进入：先渲染旧数据（这个没问题），但立刻又 loadStats()，
        //     回来后 applyFilter() 全量重建 → 卡顿且滚动位置丢失
        //
        // 新行为：
        //   · 有缓存 → 立刻渲染（用户零等待）
        //   · 缓存新鲜（15s 内）→ 连 stats 都不拉，直接返回
        //   · 缓存过期 → 后台静默刷新，回来后只有在**内容真的变了**时才重绘
        if (!all.isEmpty()) {
            applyFilter();
        } else if (loaded) {
            // loaded 但 all 为空：说明确实没有模型，渲染空态即可
            applyFilter();
        } else {
            load();          // 首次进入才显示"载入中…"
        }

        // stats：TTL 内不重复拉（15s 足够覆盖"切出去又切回来"的场景）
        long age = System.currentTimeMillis() - statsFetchedAt;
        if (statsFetchedAt == 0 || age > STATS_TTL_MS) {
            loadStats();
        }
        // ★3.22：额度用独立的 TTL（与 stats 分开计时）。
        //
        // 为什么分开：stats 15s 刷新是为了心跳实时性；而额度一次请求才动一次，
        // 15s 拉一遍 /admin/accounts（会遍历 18 个账号 + 各自的 quota_usage）
        // 纯属浪费。60s 足够 —— 用户看额度不是看秒级变化。
        long qAge = System.currentTimeMillis() - quotaFetchedAt;
        if (quotaFetchedAt == 0 || qAge > QUOTA_TTL_MS) {
            loadQuota();
        }
    }

    /**
     * loadStats 拉 /v1/stats 并把「每模型成功率 + 心跳」交叉引用到卡片（2.59）。
     *
     * ★ 2.85：加了两道防抖，避免"数据没变也全量重绘"。
     *
     * 为什么单拉：模型列表来自 /v1/models（上游探测），健康度来自 /v1/stats
     * （本网关统计），两个端点独立、互不阻塞。
     */
 /**
        String label = nick.isEmpty() ? "（无昵称）" : nick;
        top.addView(Ui.text(c, label, Design.FS_MICRO, Design.TEXT_SECONDARY()), Ui.lpw(1f));
        if (limited) {
            top.addView(Ui.text(c, "限流中", Design.FS_MICRO, Design.DANGER()));
        } else if (sampled) {
            top.addView(Ui.tnum(Ui.text(c, Math.round(pct) + "%", Design.FS_MICRO,
                pct >= 90 ? Design.DANGER() : (pct >= 70 ? Design.WARN() : Design.OK()))));
        } else {
            top.addView(Ui.text(c, "未采样", Design.FS_MICRO, Design.TEXT_TERTIARY()));
        }
        row.addView(top);

        StringBuilder d = new StringBuilder();
        d.append(AreaChartView.fmtCompact(used));
        if (sampled && limit > 0) d.append(" / ").append(AreaChartView.fmtCompact(limit));
        d.append(" token");
        if (remainSec > 0) {
            d.append(" · ");
            if (limited) {
                d.append("倒计时 ").append(fmtSec(remainSec));
            } else if (fromUp) {
                String hhmm = shortClock(Json.str(r, "reset_at", ""));
                d.append(hhmm.isEmpty() ? fmtSec(remainSec) + "后恢复" : hhmm + " 恢复");
            } else {
                d.append("约 ").append(fmtSec(remainSec)).append("后重置");
            }
        }
        TextView dv = Ui.micro(c, d.toString());
        dv.setPadding(Ui.dp(c, 2f), Ui.dp(c, 1f), 0, 0);
        if (limited) dv.setTextColor(Design.DANGER());
        row.addView(dv);
        return row;
    }

    /** fmtSec 秒 → 人读（2h13m / 45m / 12s）。 */
    private static String fmtSec(long sec) {
        if (sec <= 0) return "即将";
        long h = sec / 3600, m = (sec % 3600) / 60;
        if (h > 0) return h + "h" + (m > 0 ? m + "m" : "");
        if (m > 0) return m + "m";
        return sec + "s";
    }

    /** secondsUntil RFC3339时间串 →距现在的秒数（解析失败返回0）。 */
 private static long secondsUntil(String rfc) {
 if (rfc == null || rfc.isEmpty()) return 0;
 try {
 //用 SimpleDateFormat而不是 Instant：Android minSdk28都能跑，
 //不需要 desugaring。ISO8601的时区部分（+08:00 / Z）它都能解。
 String s = rfc;
 if (s.endsWith("Z")) s = s.substring(0, s.length() -1) + "+0000";
 else if (s.length() >= 6 && s.charAt(s.length() - 3) == ':') {
 //+08:00 -> +0800
 s = s.substring(0, s.length() - 3) + s.substring(s.length() -2);
 }
 java.text.SimpleDateFormat f = new java.text.SimpleDateFormat(
 "yyyy-MM-dd'T'HH:mm:ssZ", java.util.Locale.US);
 java.util.Date d = f.parse(s);
 if (d == null) return 0;
 long sec = (d.getTime() - System.currentTimeMillis()) / 1000;
 return sec > 0 ? sec :0;
 } catch (Exception e) {
 return 0;
 }
 }

 /** shortClock RFC3339 → "19:57"。 */
 /** acctUsable账号是否算「可用」——只有可用账号才可能消耗额度。
 *
 *为什么不能把停用号计入分母：停用号（disabled永久判死 / manualDisabled运维摘除）
 *永远不参与选号，它们的额度**永远不会被消耗**。算进「合计上限」会让百分比虚假
 *偏小（cn域6个号2个停用 →显示1.2B上限、57%，实际只有800M能用、真实占用85%），
 *用户会误以为还有很大余量。
 *
 *★故意**不排除**的三类，因为它们是临时态、会恢复，排掉会让百分比虚高：
 * -限流中（cooling / rate_limited）：到点就恢复
 * -熔断中（breaker）：指数退避后自动回池
 * -连败降权（degrade）：到期自动回池
 *排除它们等于假设「永远不会好」，比不算还糟。
 *
 *报错频发但未判死的账号同样保留——它还在池里轮换，可能只是偶发失败。
 */
 private static boolean acctUsable(Map<String, Object> a) {
 return !Boolean.TRUE.equals(a.get("disabled"))
 && !Boolean.TRUE.equals(a.get("manual_disabled"));
 }

 /**
 * loadQuota拉 /admin/accounts聚合成「每模型的总额度」（3.22/3.25）。
 *
 *与 loadStats分开拉、分开判重：stats是"本进程成功率"，高频变化；
 * quota是"本窗口用量"，一次请求才动一次。混在一个指纹里会让任何
 *一边变化都触发全量重绘。
 *
 * ★3.25三处修正：
 *①聚合键必须带域前缀（`realm:裸名`）——后端给的是裸名，模型页 id
 *是带前缀的，直接查永远查不到（表现为"额度入口一个都不显示"）。
 *② `rate_limited_models`里的账号要补进来——它撞过6004但可能
 *没有 quota_usage（限流发生在账本上线之前）。
 *③记录"该域一共有几个号"（realmTotal），这样弹窗里能显示
 * "3个号 ·1个有记录"，而不是让用户以为只有1个号。
 */
 private void loadQuota() {
 Bg.run(host, "models-quota", () -> api.accounts(null, null), (d, err) -> {
 if (err != null) return;
 List<Map<String, Object>> accs = Json.arrOfMaps(d, "accounts");
 if (accs.isEmpty()) accs = Json.arrOfMaps(d, "items");

 //域 →该域账号数（画「1/3号」用）。
 //分两个计数：realmCount是全部账号（列表要列全，停用的也显示），
 // realmUsable是**可用**账号（只有它们才可能消耗额度，做分母用）。
 java.util.Map<String, Integer> realmCount = new java.util.HashMap<>();
 java.util.Map<String, Integer> realmUsable = new java.util.HashMap<>();
 // ★3.34：域 →该域可用账号的**积分总额之和**（credit 单位域的分母）。
 //
 // 为什么需要它：trae 的额度单位是"积分"，分母来自每个账号自己的
 // credits_limit（上游 EntUsage 的权益包总额），**不存在一个统一的
 // 单号额度常量**——付费号和免费号额度天差地别。所以 credit 域不能走
 // perLimit（后端那里对 trae 返回 0），只能在这里按账号累加。
 java.util.Map<String, Long> realmCreditLimit = new java.util.HashMap<>();
 for (Map<String, Object> a : accs) {
 String r = Json.str(a, "realm", "");
 if (r.isEmpty()) continue;
 Integer c = realmCount.get(r);
 realmCount.put(r, c == null ?1 : c +1);
 if (acctUsable(a)) {
 Integer u = realmUsable.get(r);
 realmUsable.put(r, u == null ?1 : u +1);
 // 只累加可用账号：停用号的额度永远不会被消耗（同分母口径）。
 long cl = Json.num(a, "credits_limit", 0);
 if (cl > 0) {
 Long prev = realmCreditLimit.get(r);
 realmCreditLimit.put(r, (prev == null ? 0L : prev) + cl);
 }
 }
 }
 final java.util.Map<String, Integer> realmUsableF = realmUsable;
 final java.util.Map<String, Long> realmCreditLimitF = realmCreditLimit;

 java.util.Map<String, QuotaAgg> next = new java.util.HashMap<>();
 for (Map<String, Object> a : accs) {
 String nick = Json.str(a, "nickname", "");
 String realm = Json.str(a, "realm", "");
 List<Map<String, Object>> qs = Json.arrOfMaps(a, "quota_usage");
 for (Map<String, Object> q : qs) {
 String bare = Json.str(q, "model", "");
 if (bare.isEmpty()) continue;
 String key = realm.isEmpty() ? bare : realm + ":" + bare;
 QuotaAgg agg = next.get(key);
 if (agg == null) {
 agg = new QuotaAgg();
 agg.realm = realm;
 //分母用**可用账号数**：停用号永远不会产生用量，算进「合计上限」
 //会让百分比虚假偏小（6个号2个停用 →1.2B的上限实际只有800M能用）。
 Integer rcU = realmUsableF.get(realm);
 agg.realmTotal = rcU == null ?0 : rcU;
 Integer rcA = realmCount.get(realm);
 agg.realmAll = rcA == null ?0 : rcA;
 Long cl = realmCreditLimitF.get(realm);
 agg.creditLimitTotal = cl == null ?0L : cl;
 next.put(key, agg);
 }
 Map<String, Object> row = new java.util.HashMap<>(q);
 row.put("_nick", nick);
 row.put("_realm", realm);
 agg.accounts.add(row);
 agg.totalCount++;
 long u = Json.num(q, "used",0);
 agg.used += u;
 agg.requests += Json.num(q, "requests",0);
 // ★3.27：分母改成「单号额度 ×该域账号数」，不再只累加已采样的号。
 //
 //旧口径（只算 sampled的号）导致「已用量 /上限 /100%」三个
 //数字互相矛盾。现在后端每行都给出 perLimit（fixed/dynamic/manual），
 //所以这里直接取它，账号之间共用同一个单号额度。
 long lim = Json.num(q, "limit",0);
 if (lim >0 && agg.perLimit <=0) agg.perLimit = lim;
 if (Boolean.TRUE.equals(q.get("rate_limited"))) agg.limitedCount++;
 agg.burnPerHour += Json.num(q, "burn_per_hour",0);
 long rs = Json.num(q, "remaining_sec",0);
 if (rs >0 && (agg.nearestResetSec ==0 || rs < agg.nearestResetSec)) {
 agg.nearestResetSec = rs;
 agg.nearestFromUpstream = Boolean.TRUE.equals(q.get("reset_from_upstream"));
 agg.nearestResetAt = Json.str(q, "reset_at", "");
 }
 }
 }

 //②把只在 rate_limited_models里出现的账号补进来
 for (Map<String, Object> a : accs) {
 String realm = Json.str(a, "realm", "");
 String nick = Json.str(a, "nickname", "");
 List<Map<String, Object>> rls = Json.arrOfMaps(a, "rate_limited_models");
 for (Map<String, Object> rl : rls) {
 String bare = Json.str(rl, "model", "");
 if (bare.isEmpty()) continue;
 //11102「该后端无此模型」不是额度问题
 if (Json.str(rl, "reason", "").startsWith("11102")) continue;
 String key = realm.isEmpty() ? bare : realm + ":" + bare;
 QuotaAgg agg = next.get(key);
 if (agg == null) {
 agg = new QuotaAgg();
 agg.realm = realm;
 //分母用**可用账号数**：停用号永远不会产生用量，算进「合计上限」
 //会让百分比虚假偏小（6个号2个停用 →1.2B的上限实际只有800M能用）。
 Integer rcU = realmUsableF.get(realm);
 agg.realmTotal = rcU == null ?0 : rcU;
 Integer rcA = realmCount.get(realm);
 agg.realmAll = rcA == null ?0 : rcA;
 Long cl = realmCreditLimitF.get(realm);
 agg.creditLimitTotal = cl == null ?0L : cl;
 next.put(key, agg);
 }
 boolean seen = false;
 for (Map<String, Object> row : agg.accounts) {
 if (nick.equals(Json.str(row, "_nick", ""))) { seen = true; break; }
 }
 if (seen) continue;
 Map<String, Object> row = new java.util.HashMap<>();
 row.put("model", bare);
 row.put("_nick", nick);
 row.put("_realm", realm);
 row.put("rate_limited", Boolean.TRUE);
 String ra = Json.str(rl, "reset_at", "");
 if (!ra.isEmpty()) {
 row.put("reset_at", ra);
 row.put("reset_from_upstream", Boolean.TRUE);
 }
 long untilSec = secondsUntil(Json.str(rl, "until", ""));
 if (untilSec >0) row.put("remaining_sec", untilSec);
 agg.accounts.add(row);
 agg.totalCount++;
 agg.limitedCount++;
 if (untilSec >0 && (agg.nearestResetSec ==0 || untilSec < agg.nearestResetSec)) {
 agg.nearestResetSec = untilSec;
 agg.nearestFromUpstream = true;
 agg.nearestResetAt = ra;
 }
 }
 }

 //ETA用合计口径重算（账号并行消耗，不能把各自的 ETA相加）。
 //
 //★必须过两道闸，否则会给假结论：
 //①没有可用账号（全停用）→不推算。此时根本没有东西能消耗额度，
 //按历史速率算出来的「还能用 Xh」是纯虚构。
 //②当前可用账号**全部**在限流中→不推算。速率是窗口历史平均（含刚
 //被限流前的高并发期），而现在没有任何号能跑，拿它推未来同样虚构。
 //这种情况改由文案层显示「当前无可调度账号」。
 for (QuotaAgg agg : next.values()) {
 if (agg.realmTotal <=0) { agg.etaSec =0; continue; }
 long limited = agg.limitedCount;
 if (limited >0 && limited >= agg.realmTotal) { agg.etaSec =0; continue; }
 long tl = agg.totalLimit();
 if (tl >0 && agg.burnPerHour >0) {
 long left = tl - agg.used;
 if (left >0) {
 agg.etaSec = (long) (left / (double) agg.burnPerHour *3600);
 }
 }
 }
 // ★3.27：给该域**每个账号**都建一行（没请求过的也显示，用量0）。
 //
 //用户要求：「这个模型用量在没有使用也加到列表里…没用的时候用量就显示为0」。
 //不加这段的话，只有请求过该模型的号才出现在弹层里，账号数看起来永远偏少
 //（3.26就因为这个漏掉了一个账号，用户直接指出「账号数不对」）。
 for (QuotaAgg agg : next.values()) {
 java.util.Set<String> have = new java.util.HashSet<>();
 for (Map<String, Object> r : agg.accounts) have.add(Json.str(r, "_nick", ""));
 for (Map<String, Object> a : accs) {
 String realm = Json.str(a, "realm", "");
 if (!realm.equals(agg.realm)) continue;
 String nick = Json.str(a, "nickname", "");
 if (nick.isEmpty() || have.contains(nick)) continue;
 Map<String, Object> row = new java.util.HashMap<>();
 row.put("model", "");
 row.put("_nick", nick);
 row.put("_realm", realm);
 row.put("used",0L);
 row.put("requests",0L);
 row.put("percent",0.0);
 //★把停用状态带进补出来的行：不搬这两个字段的话，停用号会落到
 //「used<=0 →未使用」分支，看起来像"只是还没轮到"，实际永远轮不到。
 if (Boolean.TRUE.equals(a.get("disabled"))) row.put("disabled", Boolean.TRUE);
 if (Boolean.TRUE.equals(a.get("manual_disabled"))) row.put("manual_disabled", Boolean.TRUE);
 agg.accounts.add(row);
 }
 }

 quotaByModel.clear();
 quotaByModel.putAll(next);
 quotaFetchedAt = System.currentTimeMillis();
 if (listScroll != null) {
 final int keepY = listScroll.getScrollY();
 applyFilter();
 if (keepY >0) listScroll.post(() -> listScroll.scrollTo(0, keepY));
 } else {
 applyFilter();
 }
 });
 }

 /**
 * quotaEntryText额度入口的一行文案（3.27口径）。
 *
 *分母 =单号额度 ×该域账号数，分子 =全账号合计已用 ——两个数口径一致，
 *百分比才敢给。旧版用「只算已采样号」的子集做分子分母，和显示的
 *「已用量 /上限」对不上，用户一眼就看出矛盾。
 *
 *卡片上只给一个数（百分比 +限流数），详细口径都在弹层里 ——
 *99个模型的列表经不起三四行。
 */
 private String quotaEntryText(Context c, QuotaAgg agg) {
 StringBuilder b = new StringBuilder("额度 ");
 long tl = agg.totalLimit();
 if (tl >0) {
 b.append(agg.percent()).append("%");
 } else {
 b.append("已用 ").append(AreaChartView.fmtCompact(agg.used));
 }
 if (agg.limitedCount >0) b.append(" · ").append(agg.limitedCount).append("号限流");
 b.append(" ›");
 return b.toString();
 }

 /**
 * showQuotaDialog额度详情弹层（3.25重做版）。
 *
 *为什么用弹层而不是卡片内展开：卡片内展开会把列表撑高，
 *展开一个就得滚动才能看别的模型；弹层看完即走。
 *
 *★★界面按 Material Design3重排（之前那版被吐槽"有点丑"）：
 *
 *1. **标题与内容分离**：AlertDialog自带的 setTitle字号偏小，
 *改为自绘标题行（17sp + bold），下面跟一行副标题（型号 +域名），
 *形成 M3的 headline-small / body-small两级。
 *2. **数字优先**：把「已用 xx%」做成大号数字（28sp + bold），
 *其余口径降为 caption。上一版所有信息都是同一字号，
 *眼睛不知道该看哪。
 *3. **分组用 surface-container而不是纯空白**：总览一块、
 *各账号一块，各有自己的底色 —— M3用色调分层而非纯间距分层。
 *4. **进度条用 M3的圆角全宽条**（height6dp, radius full），
 *颜色跟状态走（OK/WARN/DANGER），与卡片里的入口颜色一致。
 *5. **账号行左对齐成两列**：左列名字/用量，右列状态，
 *而不是把「未采样」「限流中」零散地跟在不同位置。
 *6. **触摸目标≥48dp**：账号行加垂直 padding，避免挤在一起。
 */
 private void showQuotaDialog(Context c, String model, QuotaAgg agg) {
 LinearLayout box = Ui.column(c);
 int pad = Ui.dp(c,20f);
 box.setPadding(pad, Ui.dp(c,8f), pad, Ui.dp(c,8f));

 // ──标题区：型号（大）+域名（小）──────────────────────────
 TextView title = Ui.text(c, model, Design.FS_TITLE, Design.TEXT_PRIMARY());
 title.setTypeface(Typeface.create(Typeface.DEFAULT, Typeface.BOLD));
 box.addView(title);
 StringBuilder sub = new StringBuilder();
 sub.append(Design.realmLabel(agg.realm));
 sub.append(" ·该域共 ").append(agg.realmTotal).append("个可用号");
 if (agg.realmAll > agg.realmTotal) {
 //停用号不参与分母，但要在文案里交代清楚，否则"6个号只算4个"会让人以为是 bug
 sub.append("（另有 ").append(agg.realmAll - agg.realmTotal).append("个已停用）");
 }
 if (agg.totalCount < agg.realmTotal) {
 //关键：说明"为什么只列了这么几个"
 sub.append("，其中 ").append(agg.totalCount).append("个有记录");
 }
 TextView subv = Ui.micro(c, sub.toString());
 subv.setPadding(0, Ui.dp(c,2f),0, Ui.dp(c, Design.GAP));
 box.addView(subv);

 // ──总览块（surface-container）───────────────────────────
 LinearLayout hero = Ui.column(c);
 hero.setBackground(Ui.solid(Design.GLASS_FILL(), Design.RADIUS_CARD, c));
 int hp = Ui.dp(c,14f);
 hero.setPadding(hp, hp, hp, hp);

 //大号百分比（3.27：全账号口径，不再有「未采样」状态）
 LinearLayout pctRow = Ui.row(c);
 long heroTotal = agg.totalLimit();
 int heroPct = agg.percent();
 if (heroTotal >0) {
 TextView big = Ui.tnum(Ui.text(c, String.valueOf(heroPct),
 Design.FS_HUGE,
 heroPct >=90 ? Design.DANGER() : (heroPct >=70 ? Design.WARN() : Design.OK())));
 big.setTypeface(Typeface.create(Typeface.DEFAULT, Typeface.BOLD));
 pctRow.addView(big);
 TextView sign = Ui.text(c, "%", Design.FS_BODY,
 heroPct >=90 ? Design.DANGER() : (heroPct >=70 ? Design.WARN() : Design.OK()));
 LinearLayout.LayoutParams slp = Ui.lp(
 ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT);
 slp.bottomMargin = Ui.dp(c,6f);
 slp.leftMargin = Ui.dp(c,2f);
 pctRow.addView(sign, slp);
 } else {
 TextView big = Ui.text(c, "—", Design.FS_TITLE, Design.TEXT_TERTIARY());
 big.setTypeface(Typeface.create(Typeface.DEFAULT, Typeface.BOLD));
 pctRow.addView(big);
 }
 hero.addView(pctRow);
 //进度条（3.27：分子分母都是全账号口径）
 if (heroTotal >0) {
 float ratio = (float) Math.min(agg.used / (double) heroTotal,1.0);
 LinearLayout track = Ui.row(c);
 track.setBackground(Ui.solid(Design.TRACK(), Design.RADIUS_PILL, c));
 View fill = new View(c);
 int fc = agg.limitedCount >0 ? Design.DANGER()
 : (ratio >=0.9f ? Design.DANGER() : (ratio >=0.7f ? Design.WARN() : Design.OK()));
 fill.setBackground(Ui.solid(fc, Design.RADIUS_PILL, c));
 fill.setLayoutParams(new LinearLayout.LayoutParams(0, Ui.dp(c,6f),
 Math.max(ratio,0.001f)));
 View rest = new View(c);
 rest.setLayoutParams(new LinearLayout.LayoutParams(0, Ui.dp(c,6f),
 Math.max(1 - ratio,0.001f)));
 track.addView(fill);
 track.addView(rest);
 LinearLayout.LayoutParams tlp = Ui.lp(
 ViewGroup.LayoutParams.MATCH_PARENT, Ui.dp(c,6f));
 tlp.topMargin = Ui.dp(c,8f);
 track.setLayoutParams(tlp);
 hero.addView(track);
 }

 //口径明细（3.27：分子分母都是全账号口径）
 addMetricRow(c, hero, "已用", AreaChartView.fmtCompact(agg.used) + " token");
 if (heroTotal >0) {
 addMetricRow(c, hero, "合计上限", AreaChartView.fmtCompact(heroTotal) + " token");
 // ★3.34：credit 单位的域（trae）没有"单号额度"这个概念——
 // 每个账号的 credits_limit 各自不同（付费3300 /免费0），
 // 上一行「合计上限」已经是可用账号的积分总额之和，这里就不再
 // 编一个"单号额度 × N号"的说法，改为交代账号构成。
 if (agg.creditLimitTotal > 0) {
 addMetricRow(c, hero, "积分口径", agg.realmTotal + "个可用号"
 + (agg.realmAll > agg.realmTotal ? "（" + (agg.realmAll - agg.realmTotal) + "个停用不计）" : "")
 + " ·额度按账号累加", Design.TEXT_SECONDARY());
 } else {
 addMetricRow(c, hero, "单号额度", AreaChartView.fmtCompact(agg.perLimit)
 + " × " + agg.realmTotal + "个可用号"
 + (agg.realmAll > agg.realmTotal ? "（" + (agg.realmAll - agg.realmTotal) + "个停用不计）" : ""));
 }
        // ★3.28：限流维度。qoder是**账号级**限流 ——换模型没用，得换账号。
        //不标的话用户会照着 global的经验去换模型，白试一轮。
        String dim = agg.accounts.isEmpty() ? "" : Json.str(agg.accounts.get(0), "dimension", "");
        if ("account".equals(dim)) {
         addMetricRow(c, hero, "限流维度", "账号级 ·换模型无效", Design.WARN());
        } else if ("model".equals(dim)) {
         addMetricRow(c, hero, "限流维度", "模型级 ·可换模型", Design.TEXT_SECONDARY());
        }
 }
 if (agg.nearestResetSec >0) {
 String when;
 if (agg.nearestFromUpstream) {
 String hhmm = shortClock(agg.nearestResetAt);
 when = hhmm.isEmpty() ? fmtSec(agg.nearestResetSec) + "后" : hhmm;
 } else {
 when = "约 " + fmtSec(agg.nearestResetSec) + "后";
 }
 addMetricRow(c, hero, "最近恢复", when,
 agg.limitedCount >0 ? Design.DANGER() : Design.TEXT_SECONDARY());
 }
 if (agg.burnPerHour >0) {
 String rate = AreaChartView.fmtCompact(agg.burnPerHour) + " /h";
 if (agg.etaSec >0) {
 rate += " ·预计还能用 " + fmtSec(agg.etaSec);
 } else if (agg.realmTotal <=0) {
 //没有可用账号时，历史速率推出来的 ETA是虚构的，宁可不说
 rate += " ·无可用账号，不估算";
 } else if (agg.limitedCount >0 && agg.limitedCount >= agg.realmTotal) {
 //速率是窗口历史平均（含限流前的高并发期），现在没号能跑
 rate += " ·可用号均在限流，不估算";
 }
 addMetricRow(c, hero, "消耗速率", rate,
 agg.etaSec >0 && agg.etaSec <3600 ? Design.WARN() : Design.TEXT_SECONDARY());
}
 box.addView(hero);

 // ──各账号 ───────────────────────────────────────────────
 TextView sh = Ui.text(c, "各账号", Design.FS_SMALL, Design.TEXT_PRIMARY());
 sh.setTypeface(Typeface.create(Typeface.DEFAULT, Typeface.BOLD));
 sh.setPadding(0, Ui.dp(c, Design.GAP),0, Ui.dp(c,6f));
 box.addView(sh);

List<Map<String, Object>> rows = new ArrayList<>(agg.accounts);
 //排序：限流中的最前 →用量百分比高的 →没用的沉底
 rows.sort((a, b) -> {
 boolean la = Boolean.TRUE.equals(a.get("rate_limited"));
 boolean lb = Boolean.TRUE.equals(b.get("rate_limited"));
 if (la != lb) return la ? -1 :1;
 return Double.compare(Json.dbl(b, "percent",0), Json.dbl(a, "percent",0));
 });
 // ★3.27：账号列表单独套一层限高 ScrollView。
 //
 //用户要求「这个列表要能滑动，避免账号过多」。不套的话，账号一多
 //整个弹层就超过屏幕，外层 ScrollView里再滚动会让「关闭」按钮
 //被顶走，而且总览块也会跟着滚出视野。
 LinearLayout accBox = Ui.column(c);
 for (Map<String, Object> r : rows) {
 accBox.addView(quotaAccountRow(c, r));
 }
 ScrollView accScroll = new ScrollView(c);
 accScroll.addView(accBox);
 LinearLayout.LayoutParams alp = new LinearLayout.LayoutParams(
 ViewGroup.LayoutParams.MATCH_PARENT, Ui.dp(c,240f));
 alp.topMargin = Ui.dp(c,2f);
 box.addView(accScroll, alp);

 ScrollView sc = new ScrollView(c);
 sc.addView(box);
 new android.app.AlertDialog.Builder(c)
 .setView(sc)
 .setPositiveButton("关闭", null)
 .show();
 }

 /**
 * addMetricRow总览块里的一行「标签 ——值」。
 *
 *为什么单独抽方法：之前用一个 StringBuilder拼六行，
 *换行靠 `\n`，结果行距不可控、长值换行后缩进也乱。
 *现在每行一个 LinearLayout，标签固定宽度 →右边缘对齐。
 */
 private void addMetricRow(Context c, LinearLayout parent, String label, String value) {
 addMetricRow(c, parent, label, value, Design.TEXT_SECONDARY());
 }

 private void addMetricRow(Context c, LinearLayout parent, String label, String value, int color) {
 LinearLayout row = Ui.row(c);
 row.setPadding(0, Ui.dp(c,5f),0,0);
 TextView k = Ui.micro(c, label);
 row.addView(k, Ui.lp(Ui.dp(c,78f), ViewGroup.LayoutParams.WRAP_CONTENT));
 TextView v = Ui.tnum(Ui.text(c, value, Design.FS_MICRO, color));
 row.addView(v, Ui.lpw(1f));
 parent.addView(row);
 }

    /** quotaAccountRow 展开区里单个账号的额度行。 */
    private View quotaAccountRow(Context c, Map<String, Object> r) {
        LinearLayout row = Ui.column(c);
        row.setPadding(0, Ui.dp(c, 3f), 0, Ui.dp(c, 3f));

        String nick = Json.str(r, "_nick", "");
        String realm = Json.str(r, "_realm", "");
        long used = Json.num(r, "used", 0);
        long limit = Json.num(r, "limit", 0);
        boolean sampled = Boolean.TRUE.equals(r.get("sampled"));
        boolean limited = Boolean.TRUE.equals(r.get("rate_limited"));
        long remainSec = Json.num(r, "remaining_sec", 0);
        boolean fromUp = Boolean.TRUE.equals(r.get("reset_from_upstream"));
        double pct = Json.dbl(r, "percent", 0);

        LinearLayout top = Ui.row(c);
 if (!realm.isEmpty()) {
 top.addView(Ui.badge(c, Design.realmLabel(realm), Design.realmColor(realm)));
 top.addView(Ui.gap(c,4f));
 }
 //账号名占前半，状态/用量占后半（两列，右列固定宽度 →右边缘对齐）。
 TextView name = Ui.text(c, nick.isEmpty() ? "(未知)" : nick, Design.FS_MICRO,
 Design.TEXT_PRIMARY());
 top.addView(name, Ui.lpw(1f));
 String state;
 int stateColor;
 //停用要优先于「未使用」判定：停用号不会产生用量，显示「未使用」会让人
 //以为它只是还没轮到，实际是永远轮不到。
 boolean stopped = Boolean.TRUE.equals(r.get("disabled"))
 || Boolean.TRUE.equals(r.get("manual_disabled"));
 if (stopped) {
 state = Boolean.TRUE.equals(r.get("manual_disabled")) ? "已停用·手动" : "已停用";
 stateColor = Design.DANGER();
 } else if (limited) {
 state = remainSec >0 ? "限流 · " + fmtSec(remainSec) : "限流中";
 stateColor = Design.DANGER();
 } else if (used <=0) {
 state = "未使用";
 stateColor = Design.TEXT_TERTIARY();
 } else if (limit >0) {
 state = (int) Math.round(pct) + "%";
 stateColor = pct >=90 ? Design.DANGER() : (pct >=70 ? Design.WARN() : Design.OK());
 } else {
 state = AreaChartView.fmtCompact(used);
 stateColor = Design.TEXT_SECONDARY();
 }
 TextView sv = Ui.tnum(Ui.text(c, state, Design.FS_MICRO, stateColor));
 top.addView(sv);
 row.addView(top);

 //用量细行：有分母时给「已用 /上限」，否则只给已用量。
 if (used >0 && limit >0) {
 TextView det = Ui.micro(c, "已用 " + AreaChartView.fmtCompact(used)
 + " / " + AreaChartView.fmtCompact(limit));
 det.setPadding(Ui.dp(c,0f), Ui.dp(c,1f),0,0);
 row.addView(det);
 } else if (used >0) {
 TextView det = Ui.micro(c, "已用 " + AreaChartView.fmtCompact(used) + " token");
 det.setPadding(Ui.dp(c,0f), Ui.dp(c,1f),0,0);
 row.addView(det);
 }
 return row;
 }

 /** shortClock RFC3339 → "19:57"。 */
 private static String shortClock(String rfc) {
        if (rfc == null) return "";
        int t = rfc.indexOf('T');
        if (t >= 0 && t + 6 <= rfc.length()) return rfc.substring(t + 1, t + 6);
        return "";
    }

    private void loadStats() {
        Bg.run(host, "models-stats", () -> api.stats(), (d, err) -> {
            if (err != null) return;   // 健康度是增强，失败就静默（不打断模型列表）

            // ── ① 计算内容指纹：只取"会显示出来"的字段 ────────────────────
            //
            // 不比对整个 JSON（里面有时间戳、内部计数器等高频变化字段，
            // 比了也永远"不同"，等于没做去重）。只取卡片真正渲染的部分：
            //   model 名 + requests + success + 心跳序列
            StringBuilder sig = new StringBuilder();
            List<Map<String, Object>> models = Json.arrOfMaps(d, "models");
            for (Map<String, Object> m : models) {
                sig.append(Json.str(m, "model", "")).append('|')
                   .append(Json.num(m, "requests", 0)).append('|')
                   .append(Json.num(m, "success", 0)).append('|');
                List<Integer> hb = intList(m, "heartbeat");
                for (Integer v : hb) sig.append(v).append(',');
                sig.append(';');
            }
            String newSig = sig.toString();

            statsFetchedAt = System.currentTimeMillis();

            // ── ② 内容未变 → 只更新缓存时刻，完全不动 UI ──────────────────
            if (newSig.equals(lastStatsSig)) {
                return;
            }
            lastStatsSig = newSig;

            // ── ③ 内容变了 → 重建，但**保留滚动位置** ────────────────────
            statsByModel.clear();
            for (Map<String, Object> m : models) {
                statsByModel.put(Json.str(m, "model", ""), m);
            }

            final int keepY = listScroll != null ? listScroll.getScrollY() : 0;
            applyFilter();
            if (listScroll != null && keepY > 0) {
                // post：等布局完成后再恢复，否则钳位会被新内容高度覆盖
                listScroll.post(() -> listScroll.scrollTo(0, keepY));
            }
        });
    }

    @Override
    public void onLeave() {
        stopAll();
    }

    /** load 拉一次模型列表（缓存到 all，之后过滤全在本地）。 */
    private void load() {
        summary.setText("载入中…");
        Bg.run(host, "models-page", () -> api.models(), (d, err) -> {
            if (err != null) {
                loadErr = DashboardPage.messageOf(err);
                summary.setText("加载失败：" + loadErr + "（下拉或重进本页重试）");
                return;
            }
            loadErr = "";
            all = Json.arrOfMaps(d, "data");
            loaded = true;
            applyFilter();
        });
    }

    /** hscrollRow 创建横向可滑动标签行（isRealm=true 为域行，否则能力行）；返回滚动容器。 */
    private android.widget.HorizontalScrollView hscrollRow(Context c, boolean isRealm) {
        android.widget.HorizontalScrollView hs = new android.widget.HorizontalScrollView(c);
        hs.setHorizontalScrollBarEnabled(false);   // 标签行不需要滚动条（滑动即可）
        LinearLayout row = Ui.row(c);
        row.setPadding(Ui.dp(c, 2f), 0, Ui.dp(c, 2f), 0);
        hs.addView(row, new ViewGroup.LayoutParams(
            ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT));
        if (isRealm) realmRow = row; else capRow = row;
        hs.setLayoutParams(new LinearLayout.LayoutParams(
            ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT));
        return hs;
    }

    /**
     * renderKindRow 重建顶层分支药丸（文本 / 图片）。
     *
     * 切分支时把域与能力筛选一并清空：图片模型没有「域」也没有「工具/推理」这些
     * 文本侧能力，留着旧筛选会让图片分支直接空列表（看起来像坏了）。
     */
    private void renderKindRow() {
        if (kindRow == null) return;
        kindRow.removeAllViews();
        String[][] kinds = {{"text", "文本模型"}, {"image", "图片模型"}};
        for (String[] kd : kinds) {
            final String key = kd[0];
            kindRow.addView(chipMargin(kd[1], kd[0].equals(fKind), () -> {
                if (key.equals(fKind)) return;
                fKind = key;
                fRealm = "";
                fCap = "";
                renderKindRow();
                renderFilters();
                applyFilter();
            }));
        }
    }


    /** renderFilters 重建两行筛选标签（刷新选中态）。 */
    private void renderFilters() {
        if (realmRow == null || capRow == null) return;
        realmRow.removeAllViews();
        capRow.removeAllViews();
        // 域筛选
        // ★3.83：这张表是第 9 处硬编码域清单 —— 加 xiaohuanxiong/lobsterai
        // 时又漏了它，导致模型广场**筛不出小浣熊的模型**（卡片在、点不开筛）。
        //
        // 与后端 internal/realm 是同一份事实的两份副本。彻底做法是把
        // 域清单改成从 /v1/models 返回的条目里推导（去重 + realmLabel），
        // 但那样"没有模型的域"就不显示筛选了。折中：这里补全，
        // 并在 RealmGuard 的单测里用同一份清单做交叉断言。
        String[][] realms = {
            {"", "全部"}, {"cn", "CodeBuddy"}, {"global", "WorkBuddy"},
            {"codearts", "CodeArts"}, {"trae", "Trae"}, {"qoder", "Qoder"},
            {"minimax", "MiniMax"},
            {"qoder-intl", "Qoder国际"},
            {"monkeycode", "Monkey国内"}, {"monkeycode-intl", "Monkey国际"},
            {"xiaohuanxiong", "小浣熊"}, {"lobsterai", "LobsterAI"},
        };
        for (String[] r : realms) {
            realmRow.addView(chipMargin(r[1], r[0].equals(fRealm), () -> { fRealm = r[0]; renderFilters(); applyFilter(); }));
        }
        // 能力筛选
        String[][] caps = {
            {"", "全部能力"}, {"images", "图"}, {"reasoning", "推"}, {"tools", "工"},
        };
        for (String[] cp : caps) {
            capRow.addView(chipMargin(cp[1], cp[0].equals(fCap), () -> { fCap = cp[0]; renderFilters(); applyFilter(); }));
        }
    }

    /** chipMargin 带右边距的筛选药丸（横向滚动行里用 margin 代替 gap）。 */
    private TextView chipMargin(String label, boolean on, Runnable onClick) {
        TextView t = chip(label, on, onClick);
        LinearLayout.LayoutParams lp = new LinearLayout.LayoutParams(
            ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT);
        lp.rightMargin = Ui.dp(ctx, 6f);
        t.setLayoutParams(lp);
        return t;
    }

    /** chip 一个可点的筛选药丸（on=选中态用强调色实底）。 */
    private TextView chip(String label, boolean on, Runnable onClick) {
        TextView t = Ui.text(ctx, label, Design.FS_MICRO,
            on ? Design.TEXT_ON_ACCENT() : Design.TEXT_SECONDARY());
        t.setPadding(Ui.dp(ctx, 11f), Ui.dp(ctx, 6f), Ui.dp(ctx, 11f), Ui.dp(ctx, 6f));
        if (on) {
            t.setBackground(Ui.solid(Design.ACCENT(), Design.RADIUS_PILL, ctx));
        } else {
            t.setBackground(Ui.solid(Design.GLASS_FILL(), Design.RADIUS_PILL,
                Design.GLASS_STROKE(), Design.STROKE_HAIR, ctx));
        }
        t.setOnClickListener(v -> onClick.run());
        return t;
    }

    /** applyFilter 按当前搜索词 + 域 + 能力过滤并渲染卡片（上下文降序）。 */
 /** applyFilter 按当前条件重渲染（切换筛选/搜索时调用，会把分批上限重置为首页）。 */
 private void applyFilter() { applyFilter(false); }

 /**
  * applyFilter 按当前搜索词 + 域 + 能力过滤并渲染卡片（上下文降序）。
  *
  * keepLimit=true 供「显示更多」用：保留已累加的 renderLimit，不要回退到 PAGE_SIZE。
  */
 private void applyFilter(boolean keepLimit) {
   if (!keepLimit) renderLimit = PAGE_SIZE;
        if (listBox == null) return;
        listBox.removeAllViews();
        String q = searchBox == null ? "" : searchBox.getText().toString().trim().toLowerCase();

        List<Map<String, Object>> hits = new ArrayList<>();
        for (Map<String, Object> m : all) {
            String id = Json.str(m, "id", "");
        // 顶层分支过滤：图片模型看 owned_by=images（或显式能力位），其余算文本。
        boolean isImageModel = "images".equals(Json.str(m, "owned_by", ""))
            || Json.bool(m, "supports_image_generation", false);
        if ("image".equals(fKind) != isImageModel) continue;
            if (!fRealm.isEmpty() && !id.startsWith(fRealm + ":")) continue;
            if (!fCap.isEmpty() && !capMatch(m, fCap)) continue;
            if (!q.isEmpty() && !textMatch(m, id, q)) continue;
            hits.add(m);
        }
        // 上下文降序：选型最先关心"能装多少"。
        hits.sort((x, y) -> Long.compare(Json.num(y, "context_length", 0), Json.num(x, "context_length", 0)));

        summary.setText("共 " + all.size() + " 个模型，匹配 " + hits.size() + " 个"
            + (fRealm.isEmpty() ? "" : " · 域:" + Design.realmLabel(fRealm))
            + (fCap.isEmpty() ? "" : " · 能力:" + capLabel(fCap))
            + (q.isEmpty() ? "" : " · 搜索「" + q + "」"));
        if (hits.isEmpty()) {
            TextView empty = Ui.text(ctx, all.isEmpty() ? "（暂无模型，请确认已添加账号）" : "没有匹配的模型，换个关键词或筛选试试。",
                Design.FS_SMALL, Design.TEXT_TERTIARY());
            empty.setPadding(0, Ui.dp(ctx, Design.GAP), 0, 0);
            listBox.addView(empty);
            return;
        }
     // 分批：先挂 renderLimit 张，剩下的给一个「显示更多」。
     int rendered = 0;
     for (Map<String, Object> m : hits) {
         if (rendered >= renderLimit) break;
         listBox.addView(modelCard(m));
         listBox.addView(Ui.gap(ctx, Design.GAP_SM));
         rendered++;
     }
     final int remain = hits.size() - rendered;
     if (remain > 0) {
         android.widget.TextView more = Ui.text(ctx,
             "显示更多（还有 " + remain + " 个）", Design.FS_MICRO, Design.ACCENT());
         Ui.asGhostButton(ctx, more);
         more.setGravity(android.view.Gravity.CENTER);
         more.setPadding(0, Ui.dp(ctx, 10f), 0, Ui.dp(ctx, 10f));
         more.setOnClickListener(v -> {
             renderLimit += PAGE_SIZE;
             applyFilter(true);   // keepLimit：不要退回第一页
         });
         listBox.addView(more);
     }
    }

    /** modelCard 单模型卡片：名 + id + 规格行 + 能力标签 + 描述。 */
    private View modelCard(Map<String, Object> m) {
        Context c = ctx;
        LinearLayout card = Ui.card(c);
        String id = Json.str(m, "id", "?");
        String label = modelChipLabel(m, id);
        String realm = id.contains(":") ? id.substring(0, id.indexOf(':')) : "";

        LinearLayout head = Ui.row(c);
        String ownedBy = Json.str(m, "owned_by", "");
        if ("rotate".equals(ownedBy)) {
            // 虚拟路由模型（2.31 轮转 / 2.63 聚合合并后统称）：徽章显示「路由」，
            // 让人一眼看出"这是一条多模型路由的虚拟名"，而不是某个真实上游模型。
            head.addView(Ui.badge(c, "路由", Design.ACCENT_DEEP()));
            head.addView(Ui.gap(c, Design.GAP_SM));
        } else {
            head.addView(Ui.badge(c, Design.realmLabel(realm), Design.realmColor(realm)));
            head.addView(Ui.gap(c, Design.GAP_SM));
        }
        TextView name = Ui.text(c, label, Design.FS_BODY, Design.TEXT_PRIMARY());
 name.setTypeface(Typeface.create(Typeface.DEFAULT, Typeface.BOLD));
 head.addView(name, Ui.lpw(1f));
 card.addView(head);

        // 路由模型：展示候选（"底下有哪几个模型"）+ 策略，便于核对路由。
        if ("rotate".equals(ownedBy)) {
            Object v = m.get("rotate_models");
            if (v instanceof List) {
                List<?> cands = (List<?>) v;
                if (!cands.isEmpty()) {
                    StringBuilder b = new StringBuilder("候选：");
                    for (int i = 0; i < cands.size() && i < 6; i++) {
                        if (i > 0) b.append("、");
                        b.append(String.valueOf(cands.get(i)));
                    }
                    if (cands.size() > 6) b.append("…");
                    String strat = Json.str(m, "rotate_strategy", "");
                    if (!strat.isEmpty()) {
                        b.append("　·　策略 ").append(ModelFmt.strategy(strat));
                    }
                    TextView cv = Ui.text(c, b.toString(), Design.FS_SMALL, Design.TEXT_SECONDARY());
                    cv.setPadding(0, Ui.dp(c, 4f), 0, 0);
                    card.addView(cv);
                }
            }
        }

//规格行：上下文 /输出 /倍率。
 StringBuilder spec = new StringBuilder();
 long ctxLen = Json.num(m, "context_length",0);
 if (ctxLen >0) spec.append("上下文 ").append(ModelFmt.tokens(ctxLen));
 long out = Json.num(m, "max_output_tokens",0);
 if (out >0) {
 if (spec.length() >0) spec.append(" · ");
 spec.append("输出 ").append(ModelFmt.tokens(out));
 }
 String rate = ModelFmt.rate(m);
 if (!rate.isEmpty()) {
 if (spec.length() >0) spec.append(" · ");
 spec.append(rate);
 }
 if (spec.length() >0) {
 TextView sv = Ui.text(c, spec.toString(), Design.FS_SMALL, Design.ACCENT_DEEP());
 sv.setPadding(0, Ui.dp(c,4f),0,0);
 card.addView(sv);
 }

        // 能力标签。★ 不再显示 vendor 药丸（2.58）：上游 vendor 是 "f"/"e" 这类
        // 内部单字母代号，对用户毫无意义（截图反馈"这个字符还是没去掉"）。
        // 有意义的厂商名（>=2 字符且非纯 ASCII 单字母）才显示。
        LinearLayout tags = Ui.row(c);
        tags.setPadding(0, Ui.dp(c, 6f), 0, 0);
        if (Json.bool(m, "supports_images", false)) tags.addView(tag("图片", Design.INFO()));
        if (Json.bool(m, "supports_reasoning", false)) tags.addView(tag("推理", Design.REALM_TRAE()));
        // ★3.83：字段名是 supports_tools（后端发的就是它）。
        // 这里和 capMatch 是同一个坑的两处副本 —— 都读错了字段，
        // 于是「工具」标签从不显示、筛选也筛不出来。
        if (Json.bool(m, "supports_tools", false) || Json.bool(m, "supports_tool_call", false)) {
            tags.addView(tag("工具", Design.OK()));
        }
        String vendor = Json.str(m, "vendor", "").trim();
        if (isMeaningfulVendor(vendor)) tags.addView(tag(vendor, Design.MUTED()));
        if (tags.getChildCount() > 0) card.addView(tags);

        // 健康度（2.59）：本进程该模型的成功率 + 心跳条（最近 50 次成败）。
        // 数据来自 /v1/stats 的 models[]（按模型 id 交叉引用）。
        Map<String, Object> st = statsByModel.get(id);
        if (st != null && Json.num(st, "requests", 0) > 0) {
            long req = Json.num(st, "requests", 0);
            long succ = Json.num(st, "success", 0);
            int okRate = (int) Math.round(succ * 100.0 / req);
            LinearLayout hb = Ui.row(c);
            hb.setPadding(0, Ui.dp(c, 6f), 0, 0);
            int rc = okRate >= 95 ? Design.OK() : (okRate >= 80 ? Design.WARN() : Design.DANGER());
            hb.addView(tag("成功率 " + okRate + "%", rc));
            // ★ 2.75：请求次数是随轮询变化的数值，等宽数字避免宽度跳动。
            TextView cnt = Ui.tnum(Ui.micro(c, req + " 次"));
            hb.addView(cnt);
            card.addView(hb);

            // ★3.21：延迟 / 吞吐（性能视角，选型时比成功率更常用）。
            //
            // 为什么要单列而不是塞进上面那行：成功率只回答"能不能用"，
            // 而"快不快"是另一个维度 —— 两个模型都 99% 成功，一个 TTFB 300ms
            // 一个 3000ms，选谁完全取决于这个数。数据 stats[] 里本来就有，
            // 之前只是没显示。
            double ttfb = Json.dbl(st, "avg_ttfb_ms", 0);
            double tps = Json.dbl(st, "tokens_per_sec", 0);
            if (ttfb > 0 || tps > 0) {
                LinearLayout perf = Ui.row(c);
                perf.setPadding(0, Ui.dp(c, 3f), 0, 0);
                if (ttfb > 0) {
                    // TTFB 越低越好：<1s 绿、<3s 黄、更高红
                    int tc = ttfb < 1000 ? Design.OK() : (ttfb < 3000 ? Design.WARN() : Design.DANGER());
                    perf.addView(Ui.tnum(Ui.text(c, "首字 " + Math.round(ttfb) + "ms",
                        Design.FS_MICRO, tc)));
                }
                if (tps > 0) {
                    if (perf.getChildCount() > 0) perf.addView(Ui.gap(c, Design.GAP_SM));
                    perf.addView(Ui.tnum(Ui.text(c,
                        String.format(java.util.Locale.US, "%.0f tok/s", tps),
                        Design.FS_MICRO, Design.TEXT_TERTIARY())));
                }
                card.addView(perf);
            }

            HeartbeatView hv = new HeartbeatView(c);
            hv.setData(intList(st, "heartbeat"), intList(st, "heartbeat_miss"));
            LinearLayout.LayoutParams hlp = Ui.lp(ViewGroup.LayoutParams.MATCH_PARENT,
                ViewGroup.LayoutParams.WRAP_CONTENT);
            hlp.topMargin = Ui.dp(c, 4f);
            hv.setLayoutParams(hlp);
            card.addView(hv);
        }

// ★3.23：额度入口做成**和「查看完整参数」一样的蓝字链接**，并排放在卡片底部。
 //
 //为什么不再是「卡片中间一块带进度条的区块」：
 //上一版把额度做成了独立区块（标题+摘要+进度条+展开），占掉三四行，
 //而99个模型里绝大多数是**没采样**的（只有发过请求的号才有数据）。
 //结果是：大部分卡片的额度区块是空的，少数有数据的卡片又特别高，
 //整个列表节奏乱掉。
 //
 //改成蓝字入口后：
 // ·有数据 →显示「额度68%」这样的摘要，点进去看详情
 // ·没数据 →不显示这个入口（不占位）
 //视觉和「查看完整参数」一致，用户不用学两套交互。
 QuotaAgg agg = quotaByModel.get(id);
 if (agg != null && agg.realmTotal >0) {
 TextView entry = Ui.text(c, quotaEntryText(c, agg), Design.FS_MICRO, Design.ACCENT());
 entry.setPadding(0, Ui.dp(c,6f),0,0);
 entry.setOnClickListener(v -> showQuotaDialog(c, id, agg));
 card.addView(entry);
 }

 //描述（上游下发才显示）。★去掉开头的 "[x0.00 credit]"前缀（2.58）：
 //规格行已单独显示倍率，描述里再带一遍是重复噪音。
        String desc = Json.str(m, "description", "");
        desc = desc.replaceFirst("^\\[x[0-9.]+\\s*credits?\\]\\s*", "").trim();
        if (!desc.isEmpty()) {
            TextView dv = Ui.text(c, desc, Design.FS_MICRO, Design.TEXT_TERTIARY());
            dv.setPadding(0, Ui.dp(c, 6f), 0, 0);
            card.addView(dv);
        }

        // 完整 id（点击复制，方便粘到客户端）。
        TextView idv = Ui.text(c, id, Design.FS_MICRO, Design.TEXT_TERTIARY());
        idv.setPadding(0, Ui.dp(c, 6f), 0, 0);
        idv.setOnClickListener(v -> {
            ClipboardManager cm = (ClipboardManager) c.getSystemService(Context.CLIPBOARD_SERVICE);
            if (cm != null) {
                cm.setPrimaryClip(ClipData.newPlainText("wb2hub-model-id", id));
                toast("已复制模型 id：" + id);
            }
        });
        card.addView(idv);

        // ★ 2.80：进入**独立详情页**（用户要求"点进进入新页面看具体参数"，不是弹层）。
        //   卡片只展示"选型要看的几项"，完整参数在 ModelDetailPage 里。
        //   数据通过 prepareModelDetail 暂存传过去（免二次请求，也避免把 Map 复制一份）。
        TextView detail = Ui.text(c, "查看完整参数 ›", Design.FS_MICRO, Design.ACCENT());
        detail.setPadding(0, Ui.dp(c, 8f), 0, 0);
        detail.setOnClickListener(v -> {
            main.prepareModelDetail(m, st);
            main.openModelDetail();
        });
        card.addView(detail);
        return card;
    }

    /** tag 一个能力/厂商小标签。 */
    private TextView tag(String s, int color) {
        TextView t = Ui.text(ctx, s, Design.FS_MICRO, color);
        t.setPadding(Ui.dp(ctx, 8f), Ui.dp(ctx, 3f), Ui.dp(ctx, 8f), Ui.dp(ctx, 3f));
        t.setBackground(Ui.solid(Design.alpha(color, 0.14f), Design.RADIUS_PILL,
            Design.alpha(color, 0.30f), Design.STROKE_HAIR, ctx));
        LinearLayout.LayoutParams lp = new LinearLayout.LayoutParams(
            ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT);
        lp.rightMargin = Ui.dp(ctx, 6f);
        t.setLayoutParams(lp);
        return t;
    }

    // ── 纯函数辅助 ──────────────────────────────────────────────────────────

    /**
     * isMeaningfulVendor 判断 vendor 是否值得显示为标签。
     *
     * ★ 上游的 vendor 是内部代号（"f"/"e" 等单字母），显示出来只会让用户困惑
     * （截图反馈"这个字符还是没去掉"）。判据：长度 >= 2 且不是纯 ASCII 单字母。
     * 真正有意义的厂商名（如 "Anthropic"）才显示。
     */
    private static boolean isMeaningfulVendor(String v) {
        if (v == null) return false;
        v = v.trim();
        if (v.length() < 2) return false;
        // 纯 ASCII 且只有 1-2 个字符的，一律视为内部代号
        if (v.length() <= 2 && v.matches("^[A-Za-z0-9]+$")) return false;
        return true;
    }

    /** intList 把 JSON 数字数组取为 List&lt;Integer&gt;（元素非数记 0）。 */
    private static List<Integer> intList(Map<String, Object> m, String key) {
        List<Integer> out = new ArrayList<>();
        if (m == null) return out;
        Object v = m.get(key);
        if (!(v instanceof List)) return out;
        for (Object o : (List<?>) v) {
            if (o instanceof Number) out.add(((Number) o).intValue());
            else out.add(0);
        }
        return out;
    }

    /** textMatch 搜索匹配：可读名 / id / 厂商 / 描述 任一含关键词即命中。 */
    private boolean textMatch(Map<String, Object> m, String id, String q) {
        return modelChipLabel(m, id).toLowerCase().contains(q)
            || id.toLowerCase().contains(q)
            || Json.str(m, "vendor", "").toLowerCase().contains(q)
            || Json.str(m, "description", "").toLowerCase().contains(q)
            || Json.str(m, "name", "").toLowerCase().contains(q);
    }

    private boolean capMatch(Map<String, Object> m, String cap) {
        switch (cap) {
            case "images":    return Json.bool(m, "supports_images", false);
            case "reasoning": return Json.bool(m, "supports_reasoning", false);
            // ★3.83：字段名是 supports_tools（后端 xhxModelEntries 发的就是这个）。
            // 之前这里读的是 supports_tool_call —— 一个**不存在的字段**，
            // 于是「工具」筛选永远筛出 0 条，看起来像"这个域没有支持工具的模型"。
            // 两个名字都认，兼容未来任一写法。
            case "tools":
                return Json.bool(m, "supports_tools", false)
                    || Json.bool(m, "supports_tool_call", false);
            default:          return true;
        }
    }

    private String capLabel(String cap) {
        switch (cap) {
            case "images":    return "图片";
            case "reasoning": return "推理";
            case "tools":     return "工具";
            default:          return "全部";
        }
    }

    /** modelChipLabel 可读名优先，缺失回落剥前缀 id（与调试页同口径）。 */
    private static String modelChipLabel(Map<String, Object> m, String id) {
        String name = Json.str(m, "name", "");
        name = name == null ? "" : name.trim();
        if (!name.isEmpty()) return name;
        int i = id.indexOf(':');
        return i > 0 ? id.substring(i + 1) : id;
    }

    // ★ 2.80：本页的 modelRate / fmtTokens / trimNum / strategyLabel 已抽到
    //   ModelFmt（模型参数详情页要用同一套口径 —— 两处各写一份必然漂移，
    //   用户会看到"卡片 128K、详情 131072"）。调用点已改为 ModelFmt.xxx。
}