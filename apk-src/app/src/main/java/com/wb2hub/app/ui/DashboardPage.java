// DashboardPage.java — 总览页（面板首页）。
//
// 一屏回答四个问题：
//   1. 网关活着吗、能服务哪些域？      → 顶部状态条 + 三个域状态灯
//   2. 账号池整体健康度如何？          → 健康环 + 四联指标
//   3. 现在有多少人在用、用得顺不顺？  → 在途请求 / 粘性会话 / 成功率趋势
//   4. 别人怎么接进来？                → 接入地址卡片（复制即用）
//
// 刷新策略：3s 轮询 /admin/overview（一次请求拿全所有字段）。
// 之所以不用多个端点分页面轮询：移动网络下每次请求都有固定开销（建连 + 鉴权），
// 一次拿全比拿四次省电得多，且各字段天然同时刻一致，不会出现"账号数已更新、
// 健康度还是旧的"这种自相矛盾的画面。
package com.wb2hub.app.ui;

import android.content.Context;
import android.view.Gravity;
import android.view.View;
import android.widget.FrameLayout;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;

import com.wb2hub.app.Bg;
import com.wb2hub.app.MainActivity;
import com.wb2hub.app.net.GatewayApi;
import com.wb2hub.app.net.Json;

import java.util.ArrayDeque;
import java.util.Deque;
import java.util.List;
import java.util.Map;

public class DashboardPage extends Page {

    /** 首页四联指标 + 健康环的刷新周期。 */
    private static final long POLL_MS = 3000;
    /** 成功率趋势窗口（按轮次计，3s 一次 ≈ 60s 窗口）。 */
    private static final int TREND_WINDOW = 20;

    private final GatewayApi api;
    private final MainActivity main;

    private TextView gatewayState;
    private View gatewayDot;
    private TextView gatewaySub;

    private HealthRingView ring;
    private StatChipView chipTotal, chipHealthy, chipCooling, chipDisabled;
    private StatChipView chipSticky, chipInflight;
    private StatChipView cnLight, globalLight, codeartsLight, traeLight, qoderLight, minimaxLight, mcLight, mcIntlLight;

	// 3.77 新增两个内置域的灯。
	//
	// 为什么单独两行而不是塞进上面那行：那一行已经 8 个字段，再加会让
	// 「域 → 灯」的对应关系更难读；分开声明也更清楚它们是后加的。
	private StatChipView xhxLight, lobLight;

 /**
 * dynRow上游域卡片里的**动态行**（3.76）。
 *
 * openai-compat的实例名来自服务端配置，编译期不可能枚举，所以这一行
 *由 update()按 realm_totals里出现的未知域填充；没有未知域时整行 GONE。
 */
 private LinearLayout dynRow;

 /**
 * dynSig上一次动态行的内容签名（逗号拼接的 realm名）。
 *
 *为什么要它：update()约1.5秒跑一次，每次都 removeAllViews +重建
 *会让灯不停闪。只在「域集合变化」时重建。
 */
 private String dynSig = "";

    private TrendSparkView trend;
    private TextView trendHint;

    private EnvCardView envCard;
    private TextView poolHeadline;

    private final Deque<Float> inflightHistory = new ArrayDeque<>();
    private Runnable loop;
    private boolean firstFillDone;
    private boolean envLoaded;

    public DashboardPage(MainActivity host, GatewayApi api) {
        super(host);
        this.main = host;
        this.api = api;
    }

    @Override
    public String title() { return "总览"; }

    @Override
    protected View build(Context c) {
        LinearLayout col = Ui.column(c);
        col.setPadding(Ui.dp(c, Design.PAD_PAGE), Ui.dp(c, Design.PAD_PAGE),
            Ui.dp(c, Design.PAD_PAGE), Ui.dp(c, 28f));

        col.addView(gatewayCard(c));
        col.addView(Ui.gap(c, Design.GAP));

        // 健康环 + 四联指标并排：环给"整体印象"，指标给"具体数字"，
        // 两者视线高度接近，横向并置比上下堆叠省一半纵向空间。
        LinearLayout mid = Ui.row(c);
        mid.setGravity(Gravity.CENTER_VERTICAL);

        ring = new HealthRingView(c);
        ring.setThicknessDp(12f);
        mid.addView(ring, Ui.lp(Ui.dp(c, 128f), Ui.dp(c, 128f)));

        LinearLayout grid = Ui.column(c);
        grid.setLayoutParams(new LinearLayout.LayoutParams(0,
            LinearLayout.LayoutParams.WRAP_CONTENT, 1f));

        LinearLayout r1 = Ui.row(c);
        chipTotal = new StatChipView(c);
        chipTotal.set("0", "账号总数", Design.ACCENT());
        chipHealthy = new StatChipView(c);
        chipHealthy.set("0", "健康可用", Design.OK());
        r1.addView(chipTotal, Ui.lpw(1f));
        r1.addView(Ui.gap(c, Design.GAP_SM));
        r1.addView(chipHealthy, Ui.lpw(1f));
        grid.addView(r1, Ui.lp(LinearLayout.LayoutParams.MATCH_PARENT,
            LinearLayout.LayoutParams.WRAP_CONTENT));

        grid.addView(Ui.gap(c, Design.GAP_SM));

        LinearLayout r2 = Ui.row(c);
        chipCooling = new StatChipView(c);
        chipCooling.set("0", "冷却中", Design.WARN());
        chipDisabled = new StatChipView(c);
        chipDisabled.set("0", "已停用", Design.DANGER());
        r2.addView(chipCooling, Ui.lpw(1f));
        r2.addView(Ui.gap(c, Design.GAP_SM));
        r2.addView(chipDisabled, Ui.lpw(1f));
        grid.addView(r2, Ui.lp(LinearLayout.LayoutParams.MATCH_PARENT,
            LinearLayout.LayoutParams.WRAP_CONTENT));

        mid.addView(Ui.gap(c, Design.GAP));
        mid.addView(grid);
        col.addView(mid);
        col.addView(Ui.gap(c, Design.GAP));

        col.addView(realmCard(c));
        col.addView(Ui.gap(c, Design.GAP));

        col.addView(trafficCard(c));
        col.addView(Ui.gap(c, Design.GAP));

        // ★ 快捷运维（2.66 新功能）：总览页此前只有"看"没有"做"，常用动作要翻到
        // 「任务」页。这里把最高频的四件事提到首屏：一键签到 / 保活 / 活跃 / 清冷却。
        // 用横向可滚动行，窄屏也不会挤。
        col.addView(quickOpsCard(c));
        col.addView(Ui.gap(c, Design.GAP));

        envCard = new EnvCardView(c);
        col.addView(envCard);

        ScrollView sv = new ScrollView(c);
        sv.setClipToPadding(false);
        sv.addView(col, new FrameLayout.LayoutParams(
            FrameLayout.LayoutParams.MATCH_PARENT, FrameLayout.LayoutParams.WRAP_CONTENT));
        return sv;
    }

    /** gatewayCard 顶部状态条：色点 + 一句话状态 + 副标题（版本/运行时长）。 */
    private View gatewayCard(Context c) {
        // ★ 主卡用更高高度层级（2.66）：首屏焦点，阴影比普通卡重一档，拉开层次。
        LinearLayout card = Ui.card(c, Design.ELEV_CARD_MAIN);
        LinearLayout row = Ui.row(c);
        FrameLayout dotWrap = new FrameLayout(c);
        gatewayDot = new View(c);
        gatewayDot.setBackground(Ui.solid(Design.MUTED(), Design.RADIUS_PILL, c));
        FrameLayout.LayoutParams dlp = new FrameLayout.LayoutParams(
            Ui.dp(c, 11f), Ui.dp(c, 11f));
        dotWrap.addView(gatewayDot, dlp);
        row.addView(dotWrap);
        row.addView(Ui.gap(c, Design.GAP_SM + 2f));

        LinearLayout texts = Ui.column(c);
        // 状态文字加粗（2.66）：主卡的一句话状态是首屏最重要的信息，字重要压过副标题。
        gatewayState = Ui.strong(Ui.text(c, "正在连接网关…", Design.FS_TITLE, Design.TEXT_PRIMARY()));
        gatewaySub = Ui.micro(c, "127.0.0.1:" + api.port());
        texts.addView(gatewayState);
        texts.addView(gatewaySub);
        row.addView(texts);
        row.addView(Ui.spacer(c));
        TextView refresh = Ui.text(c, "刷新", Design.FS_MICRO, Design.ACCENT());
        Ui.asGhostButton(c, refresh);
        Ui.tappable(refresh); // 触摸反馈
        refresh.setOnClickListener(v -> refreshNow());
        row.addView(refresh);
        card.addView(row);
        return card;
    }

    /**
     * realmCard 上游域状态灯：每个域一个格子（数字 = 该域可服务账号数 + 域标签）。
     *
     * 布局规格（3.45 定稿）：**2 列 × N 行，不滑动、不分组**。
     *
     * 为什么是 2 列：格子里带域标签（最长 "MonkeyCode INTL"），挤在一行 ~320dp 的
     * 窄屏上会被压到读不出字；2 列是「标签能完整显示」的上限。
     * 为什么不改成分组折叠：折叠省的是行数，却把「当前有没有号可服务」这个最该一眼看到的
     * 信息藏进一层。保持每个域一格。
     *
     * 压高度只从两处不动结构的地方下手：
     *   ① 格子自身 compact（72dp → 54dp，数值 FS_HUGE → FS_TITLE，见 StatChipView）；
     *   ② 行距 GAP_SM(8) → GAP_XS(4)。
     * 8 个域总占高因此从 ~312dp 降到 ~228dp。
     */
    private View realmCard(Context c) {
        LinearLayout card = Ui.card(c);
        LinearLayout head = Ui.row(c);
        head.addView(Ui.heading(c, "上游域"));
        head.addView(Ui.spacer(c));
        TextView hint = Ui.micro(c, "色点 = 该域当前可服务");
        head.addView(hint);
        card.addView(head);
        card.addView(Ui.gap(c, Design.GAP));

        LinearLayout row = Ui.row(c);
        cnLight = realmChip(c, "CodeBuddy", Design.REALM_CN());
        globalLight = realmChip(c, "WorkBuddy", Design.REALM_GLOBAL());
        row.addView(cnLight, Ui.lpw(1f));
        row.addView(Ui.gap(c, Design.GAP_SM));
        row.addView(globalLight, Ui.lpw(1f));
        card.addView(row);

        LinearLayout row2 = realmRow(c);
        codeartsLight = realmChip(c, "CodeArts", Design.REALM_CODEARTS());
        traeLight = realmChip(c, "Trae", Design.REALM_TRAE());
        row2.addView(codeartsLight, Ui.lpw(1f));
        row2.addView(Ui.gap(c, Design.GAP_SM));
        row2.addView(traeLight, Ui.lpw(1f));
        card.addView(row2);

        LinearLayout row3 = realmRow(c);
        qoderLight = realmChip(c, "Qoder", Design.REALM_QODER());
        minimaxLight = realmChip(c, "MiniMax", Design.REALM_MINIMAX());
        row3.addView(qoderLight, Ui.lpw(1f));
        row3.addView(Ui.gap(c, Design.GAP_SM));
        row3.addView(minimaxLight, Ui.lpw(1f));
        card.addView(row3);

        LinearLayout row4 = realmRow(c);
 mcLight = realmChip(c, "MonkeyCode", Design.REALM_MONKEYCODE());
 mcIntlLight = realmChip(c, "MonkeyCode INTL", Design.REALM_MONKEYCODE_INTL());
 row4.addView(mcLight, Ui.lpw(1f));
 row4.addView(Ui.gap(c, Design.GAP_SM));
row4.addView(mcIntlLight, Ui.lpw(1f));
	card.addView(row4);

	// 3.77：小浣熊 + LobsterAI 一行两格。
	LinearLayout row5 = realmRow(c);
	xhxLight = realmChip(c, "小浣熊", Design.REALM_XIAOHUANXIONG());
	lobLight = realmChip(c, "LobsterAI", Design.REALM_LOBSTERAI());
	row5.addView(xhxLight, Ui.lpw(1f));
	row5.addView(Ui.gap(c, Design.GAP_SM));
	row5.addView(lobLight, Ui.lpw(1f));
	card.addView(row5);

	// ★3.76：openai-compat实例是**配置里动态的**，这里预留一行，
 //由 update()按 realm_totals里出现的未知域填充；没有就整行 GONE。
 //
 //为什么预留而不是每次重建整张卡：realmCard只在 build时执行一次，
 //重建会让所有灯闪一下；而动态行是独立的，清空重填代价为零。
 dynRow = realmRow(c);
 dynRow.setVisibility(View.GONE);
 card.addView(dynRow);
 return card;
 }

    /** realmRow上游域网格的一行：行距取 GAP_XS（比默认小一档，压总高度）。 */
 private LinearLayout realmRow(Context c) {
 LinearLayout r = Ui.row(c);
 r.setPadding(0, Ui.dp(c, Design.GAP_XS),0,0);
 return r;
 }

 /**
 * updateDynRealms按 realm_totals里的**未知域**填动态行（3.76）。
 *
 * ──什么是「未知域」 ────────────────────────────────────────
 *
 *不在内置9个 realm里的键 ——实际上只可能是 openai-compat的实例名
 *（cn/global/codearts/trae/qoder/qoder-intl/minimax/monkeycode/
 * monkeycode-intl之外）。实例名来自配置，编译期不可知，所以只能这样补。
 *
 * ──为什么不重建整张卡 ────────────────────────────────────────
 *
 * realmCard只在 build时执行一次。若每次 update都重建整卡，所有灯会闪，
 *而且会丢掉 chip的引用（flagRealm依赖那些字段）。动态行是独立容器，
 *清空重填不影响其它灯。
 *
 * ──为什么用签名去抖 ─────────────────────────────────────────
 *
 * update约1.5秒一次。每次都 removeAllViews + addView会让行内的数字
 *不停闪。签名（域集合的逗号拼接）没变就完全不动。
 */
 private void updateDynRealms(Map<String, Object> realmTotals, Map<String, Object> servable) {
 if (dynRow == null) return;
 // 内置域：已有固定卡片，不再重复。
		//
		// ★3.79：这里必须与 allRealmNames() 保持同步（后端那份）。漏一个就会
		// **重复显示两张卡** —— 该域既有固定卡片、又被当作"未知域"补进动态行。
		// 3.77 加 xiaohuanxiong/lobsterai 时就是漏了这一处，面板出现
		// 「小浣熊 / LobsterAI」与「xiaohuanxiong / lobsterai」各一份。
		java.util.Set<String> known = new java.util.HashSet<>(java.util.Arrays.asList(
			"cn", "global", "codearts", "trae", "qoder", "qoder-intl",
			"minimax", "monkeycode", "monkeycode-intl",
			"xiaohuanxiong", "lobsterai"));
 java.util.List<String> extra = new java.util.ArrayList<>();
 for (String k : realmTotals.keySet()) {
 if (!known.contains(k)) extra.add(k);
 }
 java.util.Collections.sort(extra);
 String sig = String.join(",", extra);
 if (sig.equals(dynSig)) return; //域集合没变：不动
 dynSig = sig;

 dynRow.removeAllViews();
 if (extra.isEmpty()) {
 dynRow.setVisibility(View.GONE);
 return;
 }
 dynRow.setVisibility(View.VISIBLE);
 Context c = dynRow.getContext();
 for (int i =0; i < extra.size(); i++) {
 String realm = extra.get(i);
 if (i >0) dynRow.addView(Ui.gap(c, Design.GAP_SM));
 //标签用 realm原文：实例名是用户起的标识，再编中文名要靠映射表维护，
 //而配置里新增实例时那个表必然漏。
 StatChipView chip = realmChip(c, realm, Design.REALM_OPENAI_COMPAT());
 dynRow.addView(chip, Ui.lpw(1f));
 flagRealm(chip, realm, Design.REALM_OPENAI_COMPAT(), realmTotals, servable, realm);
 }
 }

    /**
     * realmChip 建一个上游域小格。
     *
     * 统一在这里开 compact：8 个格子若每个都手写 setCompact(true)，以后新增域漏一行
     * 就会冒出一个 72dp 高的大格子把整行顶歪，所以入口只留一个。
     */
    private StatChipView realmChip(Context c, String label, int accent) {
        StatChipView v = new StatChipView(c);
        v.setCompact(true);
        v.set("0", label, accent);
        return v;
    }

    /** trafficCard 流量卡：在途请求/粘性会话 + 在途趋势 + 一句话诊断。 */
    private View trafficCard(Context c) {
        LinearLayout card = Ui.card(c);
        LinearLayout head = Ui.row(c);
        head.addView(Ui.heading(c, "实时流量"));
        head.addView(Ui.spacer(c));
        trend = new TrendSparkView(c);
        trend.setData(new float[0], Design.INFO());
        head.addView(trend, Ui.lp(Ui.dp(c, 84f), Ui.dp(c, 30f)));
        card.addView(head);
        card.addView(Ui.gap(c, Design.GAP));

        LinearLayout row = Ui.row(c);
        chipInflight = new StatChipView(c);
        chipInflight.set("0", "在途请求", Design.INFO());
        chipSticky = new StatChipView(c);
        chipSticky.set("0", "粘性会话", Design.ACCENT());
        row.addView(chipInflight, Ui.lpw(1f));
        row.addView(Ui.gap(c, Design.GAP_SM));
        row.addView(chipSticky, Ui.lpw(1f));
        card.addView(row);

        poolHeadline = Ui.micro(c, "");
        poolHeadline.setPadding(0, Ui.dp(c, Design.GAP), 0, 0);
        card.addView(poolHeadline);

        trendHint = Ui.micro(c, "");
        trendHint.setPadding(0, Ui.dp(c, 4f), 0, 0);
        card.addView(trendHint);
        return card;
    }

    /**
     * quickOpsCard 快捷运维卡（2.66 新功能）。
     *
     * 动机：总览页此前**只有展示没有操作** —— 用户想签到/保活要切到「任务」页。
     * 把最高频的四件事提到首屏，减少"看数据 → 换页 → 操作 → 换回来"的往返。
     *
     * 每颗按钮走既有 POST /admin/jobs/{kind}（checkin/keepalive/activity）与
     * POST /admin/accounts/clear-cooling；结果用 toast 回执（不在此页展开逐账号
     * 明细 —— 那是「任务」页的职责，此处只求"点一下就发出去了"）。
     */
    private View quickOpsCard(Context c) {
        LinearLayout card = Ui.card(c);
        LinearLayout head = Ui.row(c);
        head.addView(Ui.heading(c, "快捷运维"));
        head.addView(Ui.spacer(c));
        head.addView(Ui.micro(c, "点一下即触发，结果见「任务」页"));
        card.addView(head);
        card.addView(Ui.gap(c, Design.GAP_SM));

        LinearLayout row = Ui.row(c);
        row.addView(quickOp(c, "签到", Design.OK(), () -> runJob("checkin", "签到")));
        row.addView(Ui.gap(c, Design.GAP_SM));
        row.addView(quickOp(c, "保活", Design.ACCENT(), () -> runJob("keepalive", "保活")));
        row.addView(Ui.gap(c, Design.GAP_SM));
        row.addView(quickOp(c, "活跃", Design.INFO(), () -> runJob("activity", "活跃")));
        row.addView(Ui.gap(c, Design.GAP_SM));
        row.addView(quickOp(c, "清冷却", Design.WARN(), this::clearAllCooling));
        row.addView(Ui.gap(c, Design.GAP_SM));
        // C5（2.86）：一键体检。放在最后，因为它不改变状态、只读。
        row.addView(quickOp(c, "体检", Design.MUTED(), this::runHealthCheck));
        // 窄屏四颗药丸可能放不下 → 横向滚动（不换行更整齐，与筛选行同手法）。
        android.widget.HorizontalScrollView hs = new android.widget.HorizontalScrollView(c);
        hs.setHorizontalScrollBarEnabled(false);
        hs.addView(row);
        card.addView(hs);
        return card;
    }

    /** quickOp 造一颗快捷操作药丸（语义色 + 触摸反馈）。 */
    private TextView quickOp(Context c, String label, int color, Runnable action) {
        TextView t = Ui.text(c, label, Design.FS_SMALL, color);
        t.setGravity(Gravity.CENTER);
        t.setPadding(Ui.dp(c, 18f), Ui.dp(c, 10f), Ui.dp(c, 18f), Ui.dp(c, 10f));
        t.setBackground(Ui.solid(Design.alpha(color, 0.14f), Design.RADIUS_INPUT,
            Design.alpha(color, 0.34f), Design.STROKE_HAIR, c));
        Ui.tappable(t, color);
        t.setOnClickListener(v -> action.run());
        return t;
    }

    /** runJob 触发后台任务（复用「任务」页同一端点），回执只给"已发出/失败原因"。 */
    private void runJob(String kind, String label) {
        toast("已触发" + label + "…");
        Bg.run(host, "quickjob", () -> api.jobStart(kind), (d, err) -> {
            if (err != null) {
                toast(label + "触发失败：" + messageOf(err));
                return;
            }
            boolean running = Json.bool(d, "already_running", false);
            toast(running ? (label + "已在运行中") : (label + "已开始，可在「任务」页看结果"));
        });
    }

    /**
     * runHealthCheck 一键体检（C5，2.86）。
     *
     * 为什么做成弹层而不是新页面：体检结果是一次性的快照，
     * 用户看完就关，不值得占一个导航位。弹层里逐项列出 + 给下一步。
     */
    private void runHealthCheck() {
        toast("正在体检…");
        Bg.run(host, "healthcheck", () -> api.healthcheck(), (d, err) -> {
            if (err != null) {
                toast("体检失败：" + messageOf(err));
                return;
            }
            showHealthReport(d);
        });
    }

    /** showHealthReport 把体检结果渲染成弹层。 */
    private void showHealthReport(Map<String, Object> d) {
        String overall = Json.str(d, "overall", "ok");
        StringBuilder b = new StringBuilder();
        b.append("总体：").append(healthLabel(overall)).append("　")
         .append("通过 ").append(Json.num(d, "passed", 0))
         .append(" · 警告 ").append(Json.num(d, "warned", 0))
         .append(" · 失败 ").append(Json.num(d, "failed", 0))
         .append("\n\n");

        for (Map<String, Object> it : Json.arrOfMaps(d, "items")) {
            String st = Json.str(it, "status", "ok");
            b.append(st.equals("ok") ? "✓ " : (st.equals("warn") ? "⚠ " : "✗ "))
             .append(Json.str(it, "title", "")).append("：")
             .append(Json.str(it, "detail", "")).append('\n');
            String act = Json.str(it, "action", "");
            if (!act.isEmpty()) {
                b.append("    → ").append(act).append('\n');
            }
        }
        Dialog.info(ctx, "一键体检", b.toString().trim());
    }

    /** healthLabel 总体状态 → 人话。 */
    private static String healthLabel(String s) {
        if ("fail".equals(s)) return "有故障 ✗";
        if ("warn".equals(s)) return "有警告 ⚠";
        return "全部正常 ✓";
    }

    /** clearAllCooling 一键清除全部账号冷却（与后台保活故障后的自愈动作一致）。 */
    private void clearAllCooling() {
        Bg.run(host, "quickclear", () -> api.accountsClearCooling(), (d, err) -> {
            if (err != null) {
                toast("清冷却失败：" + messageOf(err));
                return;
            }
            long n = Json.num(d, "cleared", 0);
            toast(n > 0 ? ("已清除 " + n + " 个账号的冷却") : "没有需要清除的冷却");
            loadOverview(true); // 状态可能已变，立即刷新一次
        });
    }

    // ── 生命周期 ────────────────────────────────────────────────────────────

    @Override
    public void onEnter() {
        startLoop();
        loadEnvCard();
    }

    @Override
    public void onLeave() {
        stopAll();
        loop = null;
    }

    /** refreshNow 用户点"刷新"：立即重拉（不打断现有轮询节奏）。 */
    private void refreshNow() {
        loadOverview(true);
        loadEnvCard();
    }

    private void startLoop() {
        if (loop != null) return;
        loop = new Runnable() {
            @Override
            public void run() {
                loadOverview(false);
                tick(this, POLL_MS);
            }
        };
        tick(loop, 0);
    }

    private void loadOverview(final boolean manual) {
        Bg.run(host, "overview", () -> api.overview(), (data, err) -> {
            if (err != null) {
                renderOffline(err);
                return;
            }
            render(data);
            if (manual) toast("已刷新");
        });
    }

    private void renderOffline(Exception err) {
        gatewayDot.setBackground(Ui.solid(Design.DANGER(), Design.RADIUS_PILL, ctx));
        gatewayState.setText("网关未响应");
        gatewaySub.setText(messageOf(err));
        // 离线时指标置零而不是保留旧值：旧值会让人误以为"网关只是变慢了"。
        ring.setData(0f, "离线", "—");
        chipHealthy.setValue("0");
        poolHeadline.setText("等待网关恢复…");
    }

    private void render(Map<String, Object> d) {
        int total = (int) Json.num(d, "total", 0);
        int healthy = (int) Json.num(d, "healthy", 0);
        int cooling = (int) Json.num(d, "cooling", 0);
        int disabled = (int) Json.num(d, "disabled", 0);
        int inFlightFull = (int) Json.num(d, "in_flight_full", 0);
        int sticky = (int) Json.num(d, "sticky_sessions", 0);
        long uptime = Json.num(d, "uptime_sec", 0);
        String version = Json.str(d, "version", "?");

        gatewayDot.setBackground(Ui.solid(Design.OK(), Design.RADIUS_PILL, ctx));
        gatewayState.setText("网关运行中");
        gatewaySub.setText("v" + version + " · 已运行 " + humanDuration(uptime)
            + " · 127.0.0.1:" + api.port());

        chipTotal.setValue(Integer.toString(total));
        chipHealthy.setValue(Integer.toString(healthy));
        chipCooling.setValue(Integer.toString(cooling));
        chipDisabled.setValue(Integer.toString(disabled));
        chipInflight.setValue(Integer.toString(inFlightFull));
        chipSticky.setValue(Integer.toString(sticky));

        float ratio = total > 0 ? (float) healthy / total : 1f;
        if (total == 0) {
            // 空池不是"0% 健康"而是"还没配账号"：给"—"和行动指引，避免红圈吓人。
            ring.setData(0f, "尚无账号", "—");
        } else {
            ring.setData(ratio, healthy + "/" + total + " 可用", null);
        }

        // ★ realm_totals 的结构是**每域一个对象**，不是数字：
        //
        //   "realm_totals": {"cn":{"total":7,"healthy":5,"cooling":0,...}, "global":{...}}
        //
        // 旧实现写成 Json.num(realmTotals, "cn", 0) —— 拿对象当数字读，
        // Json.num 永远取不到值、恒定回落默认 0。症状就是三个域常驻显示 0，
        // 而 /status 里同一份数据其实是对的（面板「上游域」卡片全 0 的根因）。
        //
        // 语义选择：显示 **healthy**（可服务账号数）而不是 total —— 卡片副标题是
        // 「色点 = 该域当前可服务」，配 healthy 才自洽；total 会把冷却/停用的号
        // 也算进去，与色点（servable）互相矛盾。
        Map<String, Object> realmTotals = Json.map(d, "realm_totals");
        Map<String, Object> servable = Json.map(d, "realm_servable");
        // 每个域一格。flagRealm 自己读 realm_totals 取 healthy/total，
        // 空域显示「未配置」而不是「无可用」（语义不同，见方法注释）。
        flagRealm(cnLight, "CodeBuddy", Design.REALM_CN(), realmTotals, servable, "cn");
        flagRealm(globalLight, "WorkBuddy", Design.REALM_GLOBAL(), realmTotals, servable, "global");
        flagRealm(codeartsLight, "CodeArts", Design.REALM_CODEARTS(), realmTotals, servable, "codearts");
        flagRealm(traeLight, "Trae", Design.REALM_TRAE(), realmTotals, servable, "trae");
        // ★3.79：Qoder 有**两个区域**（qoder / qoder-intl），卡片必须合并统计。
        //
        // 此前只读 realm="qoder"，于是用户只有国际版账号时卡片显示「无可用」——
        // 与 MonkeyCode（同样双区域）的处理不一致，明显是个缺陷。
        // 合并口径与账号页的 platformRealms("qoder") 保持一致。
		int qTotal = realmCount(realmTotals, "qoder", "total") + realmCount(realmTotals, "qoder-intl", "total");
		int qHealthy = realmCount(realmTotals, "qoder", "healthy") + realmCount(realmTotals, "qoder-intl", "healthy");
		boolean qServable = Json.bool(servable, "qoder", false) || Json.bool(servable, "qoder-intl", false);
		flagRealmMerged(qoderLight, "Qoder", Design.REALM_QODER(), qTotal, qHealthy, qServable);
        flagRealm(minimaxLight, "MiniMax", Design.REALM_MINIMAX(), realmTotals, servable, "minimax");
        flagRealm(mcLight, "MonkeyCode", Design.REALM_MONKEYCODE(), realmTotals, servable, "monkeycode");
flagRealm(mcIntlLight, "MonkeyCode INTL", Design.REALM_MONKEYCODE_INTL(),
			realmTotals, servable, "monkeycode-intl");
		// 3.77 新增两个内置域。它们与 minimax 同属「凭据段」域，
		// 面板灯的口径一致（色点 = 该域当前可服务）。
		flagRealm(xhxLight, "小浣熊", Design.REALM_XIAOHUANXIONG(), realmTotals, servable, "xiaohuanxiong");
		flagRealm(lobLight, "LobsterAI", Design.REALM_LOBSTERAI(), realmTotals, servable, "lobsterai");
		// ★3.76：填动态域行（openai-compat实例）。
		updateDynRealms(realmTotals, servable);

        List<Map<String, Object>> accounts = Json.arrOfMaps(d, "accounts");
        if (total == 0) {
            poolHeadline.setText("账号池为空。到「账号」页登录 CodeBuddy / WorkBuddy / Trae / Qoder"
                + " / MiniMax / MonkeyCode，或凭 AK/SK 添加 CodeArts 账号。");
            poolHeadline.setTextColor(Design.WARN());
        } else {
            poolHeadline.setText(diagnose(total, healthy, cooling, disabled, accounts));
            poolHeadline.setTextColor(Design.TEXT_TERTIARY());
        }

        pushTrend(inFlightFull);
        firstFillDone = true;
    }

    /**
     * diagnose 生成一句话运维结论。
     *
     * 面板最容易被忽略的失败模式是"账号数没变但实际已经不能服务"（全部冷却/停用）。
     * 因此这里优先看可用率，再看冷却原因，最后才是"一切正常"。
     */
    private String diagnose(int total, int healthy, int cooling, int disabled,
                            List<Map<String, Object>> accounts) {
        if (healthy == 0) {
            String reason = "";
            for (Map<String, Object> a : accounts) {
                if (Json.bool(a, "cooling", false)) {
                    reason = Json.str(a, "reason", "");
                    if (!reason.isEmpty()) break;
                }
            }
            return "全部账号不可用"
                + (cooling > 0 ? "（" + cooling + " 个冷却中" + (reason.isEmpty() ? "" : "：" + reason) + "）" : "")
                + (disabled > 0 ? "，" + disabled + " 个已停用" : "")
                + "。到「账号」页处理。";
        }
        double r = (double) healthy / total;
        if (r < 0.6) {
            return "可用率偏低（" + healthy + "/" + total + "）。有冷却账号时建议先看原因，"
                + "必要时在「任务」页跑一次保活。";
        }
        if (cooling > 0 || disabled > 0) {
            return "池子健康（" + healthy + "/" + total + "），"
                + cooling + " 个冷却中、" + disabled + " 个已停用，属正常波动。";
        }
        return "全部 " + total + " 个账号可用。";
    }

    /**
     * flagRealm 按域计数值与可服务性重绘一个域格子。
     *
     * 三种状态必须区分开（之前只有两态，「还没配号」和「有号但全挂了」长得一样）：
     *
     *   total == 0        → 「未配置」：这个域压根没账号。用中性灰，不出感叹。
     *   servable == true  → 正常：显示该域可服务账号数（healthy）。
     *   有号但 !servable  → 「无可用」：账号在、但全冷却/停用 → 这才是需要处理的告警。
     *
     * 为什么值得单独分：8 个域里常年有两三个是空的（CodeArts / MonkeyCode INTL 等），
     * 若都给「无可用」，总览看起来随时一片告警，真出故障时反而看不出来。
     */
    /**
     * realmCount 从 realm_totals 里安全读一个计数字段（缺键/类型异常一律返 0）。
     *
     * 为什么不用 Json.num(realmTotals, realm, 0)：那会把 realm 当键去取**数字**，
     * 而 realm_totals 的结构是「每域一个对象」——这条坑 2.x 踩过（三盏灯恒 0）。
     */
    private static int realmCount(Map<String, Object> realmTotals, String realm, String field) {
        if (realmTotals == null) return 0;
        Object one = realmTotals.get(realm);
        if (!(one instanceof Map)) return 0;
        @SuppressWarnings("unchecked")
        Map<String, Object> m = (Map<String, Object>) one;
        return (int) Json.num(m, field, 0);
    }

    /**
     * flagRealmMerged 填一个**多区域合并**的域灯（3.79）。
     *
     * 与 flagRealm 的唯一差别是：总数/可用数/可服务性由调用方先合并好再传进来。
     * 用于 Qoder（qoder + qoder-intl），否则只有国际版账号时卡片会显示「无可用」。
     */
    private void flagRealmMerged(StatChipView chip, String label, int accent,
                                 int total, int healthy, boolean servable) {
        if (total == 0) {
            chip.set("0", label + " · 未配置", Design.MUTED());
            return;
        }
        String value = Integer.toString(healthy);
        if (servable) {
            chip.set(value, label, accent);
        } else {
            chip.set(value, label + " · 无可用", Design.MUTED());
        }
    }

    private void flagRealm(StatChipView chip, String label, int accent,
                           Map<String, Object> realmTotals, Map<String, Object> servable,
                           String realm) {
        Map<String, Object> one = Json.map(realmTotals, realm);
        int total = (int) Json.num(one, "total", 0);
        int healthy = (int) Json.num(one, "healthy", 0);
        String value = Integer.toString(healthy);
        if (total == 0) {
            chip.set("0", label + " · 未配置", Design.MUTED());
            return;
        }
        if (Json.bool(servable, realm, false)) {
            chip.set(value, label, accent);
        } else {
            chip.set(value, label + " · 无可用", Design.MUTED());
        }
    }


    private void pushTrend(int inFlight) {
        if (inflightHistory.size() >= TREND_WINDOW) inflightHistory.pollFirst();
        inflightHistory.addLast((float) inFlight);
        float[] arr = new float[inflightHistory.size()];
        int i = 0;
        for (Float f : inflightHistory) arr[i++] = f;
        trend.setData(arr, Design.INFO());
        if (firstFillDone) {
            int max = 0;
            for (float f : arr) max = Math.max(max, (int) f);
            trendHint.setText("近 " + arr.length + " 次采样 · 峰值 " + max);
        }
    }

    // ── 接入地址卡 ──────────────────────────────────────────────────────────

    private void loadEnvCard() {
        if (envLoaded) return;
        Bg.run(host, "shareStatus", () -> api.shareStatus(), (d, err) -> {
            if (err != null) {
                // 拿不到不弹错：首页的接入卡是锦上添花，失败时留占位即可。
                envCard.set(api.baseUrl(), "—", java.util.Collections.emptyList(), false);
                return;
            }
            envLoaded = true;
            String base = Json.str(d, "base_url", "");
            String masked = Json.str(d, "api_key_masked", "");
            boolean listening = !Json.bool(d, "auth_required", true)
                || Json.bool(d, "has_api_key", false);
            List<Object> ipRaw = Json.arr(d, "lan_ips");
            java.util.ArrayList<String> ips = new java.util.ArrayList<>();
            if (ipRaw != null) {
                for (Object o : ipRaw) {
                    if (o instanceof String) ips.add((String) o + ":" + Json.num(d, "port", api.port()));
                }
            }
            // listening 的真实语义是"网关是否监听非回环地址"：监听 127.0.0.1 时
            // lan_ips 仍会返回网卡地址，但外部连不上——这点必须显式提示，否则用户会白试。
            envCard.set(base.isEmpty() ? api.baseUrl() : base, masked, ips, isRoutable());
        });
    }

    /** isRoutable 网关是否监听非回环地址（本机配置里 listen 是否含 0.0.0.0）。 */
    private boolean isRoutable() {
        return main.isListeningOnAllInterfaces();
    }

    // ── 工具 ────────────────────────────────────────────────────────────────

    /** humanDuration 秒 → "3 分 12 秒" / "2 小时 5 分" / "4 天 3 小时"。 */
    public static String humanDuration(long sec) {
        if (sec < 60) return sec + " 秒";
        long m = sec / 60;
        if (m < 60) {
            long s = sec % 60;
            return s == 0 ? m + " 分" : m + " 分 " + s + " 秒";
        }
        long h = m / 60;
        m = m % 60;
        if (h < 24) {
            return m == 0 ? h + " 小时" : h + " 小时 " + m + " 分";
        }
        long d = h / 24;
        h = h % 24;
        return h == 0 ? d + " 天" : d + " 天 " + h + " 小时";
    }

    /** messageOf 把异常转成一句话（网络错误优先给出可操作提示）。 */
    public static String messageOf(Exception e) {
        if (e instanceof GatewayApi.ApiException) {
            GatewayApi.ApiException a = (GatewayApi.ApiException) e;
            if (a.isNetwork()) {
                return "连不上本地网关，正在等待其启动…";
            }
            return a.getMessage();
        }
        return e == null ? "未知错误" : e.getMessage();
    }
}
