// UsagePage.java — Token 用量统计页（2.55/2.56，参照 Operit「Token 使用统计」）。
//
// ── 参考来源 ────────────────────────────────────────────────────────────
//
// 用户给了 Operit 用量页截图，要求同款。解包 Operit APK 得其数据模型
// （TokenUsageModelCard）：modelName / inputTokens / cachedInputTokens /
// outputTokens / requestCount / cost ... 按模型一张卡。
// 本项目对应字段：
//   inputTokens        → prompt_tokens（含缓存未命中）
//   cachedInputTokens  → cache_hit_tokens
//   outputTokens       → completion_tokens
//   requestCount       → requests
//   cost               → credit（上游直接给积分，无需 Operit 的单价×汇率换算）
//
// ── 页面结构（对齐截图）─────────────────────────────────────────────────
//
//   ① 周期切换：每日 / 每周 / 累计
//   ② 周期总览大卡：大字总 Token + 总积分 + 面积折线图（AreaChartView）
//   ③ 四宫格：峰值 / 请求数 / 缓存率 / 输出
//   ④ Token 构成：缓存读取 / 未缓存输入 / 输出 + 百分比 + 比例条
//   ⑤ 模型累计：排名 + 域徽章 + 名称 + token + 占比 + 进度条
//
// 数据来自 GET /v1/stats：daily[]（持久化账本，跨重启） + models[]（本进程聚合）。
package com.wb2hub.app.ui;

import android.content.Context;
import android.graphics.Typeface;
import android.view.Gravity;
import android.view.View;
import android.view.ViewGroup;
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

public class UsagePage extends Page {

    private final GatewayApi api;

    private LinearLayout body;
    private LinearLayout periodRow;
    private TextView summaryLine;

    /** period 周期模式：0=每日 1=每周 2=累计。 */
    private int period = 1;

    /** 缓存最近一次 stats（切周期不重拉，本地重算）。 */
    private Map<String, Object> lastData;

    /** hourDayIndex 已废弃（2.70）——活跃时段改为跟随日历的日期段，不再单独选天。
     * 字段保留仅为不改动构造/生命周期；新代码不要再读它。 */
    @Deprecated
    private int hourDayIndex = -1;

    /**
     * 日期段筛选（2.70）。空串 = 未筛选（看全部）。
     *
     * 为什么用字符串而不是下标：网关 /v1/stats 的 daily[].date 就是 "yyyy-MM-dd"，
     * 直接字符串比较即可判定"在某段内"，且日历控件与热力图都用同一套日期串，
     * 不需要三处各维护一份"日期↔下标"的换算（那种换算是 bug 温床）。
     */
    private String rangeStart = "";
    private String rangeEnd = "";

    // ★ 2.73：原来这里的 calendarView 字段随「日期」月历卡一起删除（月历现在
    //   只活在 showDateRangeDialog 的弹层里），调用方不再需要同步它的选中态。

    /** rangeLabel 时间控制行右侧的"当前区间"紧凑标签（照 Operit 的 formatCompactDateRangeLabel）。 */
    private TextView rangeLabel;

    /**
     * MAX_RANGE_DAYS 自定义区间上限（2.72）。
     *
     * Operit 取 3*366（TokenUsageStatisticsViewModel.MAX_CUSTOM_RANGE_DAYS）；这里同样
     * 给一个"够宽但能拦住误选"的上限 —— 数据里本来也没有那么久的历史。
     */
    private static final long MAX_RANGE_DAYS = 3 * 366L;

    public UsagePage(MainActivity host, GatewayApi api) {
        super(host);
        this.api = api;
    }

    @Override
    public String title() { return "用量"; }

    @Override
    protected View build(Context c) {
        LinearLayout col = Ui.column(c);
        int p = Ui.dp(c, Design.PAD_PAGE);
        col.setPadding(p, p, p, Ui.dp(c, 24f));

        LinearLayout head = Ui.row(c);
        head.addView(Ui.heading(c, "Token 使用统计"));
        head.addView(Ui.spacer(c));
        TextView refresh = Ui.text(c, "刷新", Design.FS_MICRO, Design.ACCENT());
        Ui.asGhostButton(c, refresh);
        refresh.setOnClickListener(v -> load());
        head.addView(refresh);
        col.addView(head);

        // ★ 时间控制行（2.72，照 Operit 的 TokenStatsTimeControlRow 结构）：
        //     [ 每日 | 每周 | 累计 ]            10/15-10/16   [📅]
        //   左边是**聚合粒度**分段控件，右边是**当前日期区间**的紧凑标签，
        //   末端的日历按钮点开日期范围选择器。区间与粒度分离，用户既能"换粒度"
        //   也能"换区间"，而两者都不必互毁 —— 这是 Operit 2.x 重构后的信息架构
        //   （见其 TokenStatsTimeControlRow / TokenStatsDateRangeDialog）。
        LinearLayout timeRow = Ui.row(c);
        LinearLayout.LayoutParams trp = Ui.lp(ViewGroup.LayoutParams.MATCH_PARENT,
            ViewGroup.LayoutParams.WRAP_CONTENT);
        trp.topMargin = Ui.dp(c, Design.GAP_SM);
        timeRow.setLayoutParams(trp);

        periodRow = Ui.row(c);
        timeRow.addView(periodRow);
        timeRow.addView(Ui.spacer(c));
        // ★★ 2.73（用户指出"这俩重复了"）：原来这一行右侧还有「日期区间标签 + 📅 按钮」，
        //   与下方「日期」卡在表达同一件事 —— 同一屏出现两套日期入口。
        //   现在这一行**只留聚合粒度**（每日/每周/累计），日期归「周期总览」卡右上角管
        //   （见 render() 里 overview 的头部）。
        col.addView(timeRow);

        summaryLine = Ui.micro(c, "载入中…");
        summaryLine.setPadding(0, Ui.dp(c, 6f), 0, Ui.dp(c, Design.GAP_SM));
        col.addView(summaryLine);

        body = Ui.column(c);
        col.addView(body);

        ScrollView sv = new ScrollView(c);
        sv.addView(col);
        return sv;
    }

    @Override
    public void onEnter() { load(); }

    @Override
    public void onLeave() { stopAll(); }

    private void load() {
        if (summaryLine != null) summaryLine.setText("载入中…");
        Bg.run(host, "usage", () -> api.stats(), (d, err) -> {
            if (err != null) {
                if (summaryLine != null) summaryLine.setText("加载失败：" + DashboardPage.messageOf(err));
                return;
            }
            lastData = d;
            render();
        });
    }

    /** render 按 lastData + 当前 period 重画（切周期只重画，不重拉）。 */
    private void render() {
        if (lastData == null || body == null) return;
        Context c = ctx;
        renderPeriodTabs();
        body.removeAllViews();
        // 注：updateRangeLabel() 不在这里调 —— rangeLabel 每轮 render 随总览卡重建，
        // 此处调只会刷到上一轮已脱离视图树的旧实例；新实例建好后就地刷新（见总览卡）。

        List<Map<String, Object>> daily = Json.arrOfMaps(lastData, "daily");
        List<Map<String, Object>> models = Json.arrOfMaps(lastData, "models");
        Map<String, Object> total = Json.map(lastData, "total");

        // ★ 2.70：用量统计按日历选中的日期段过滤（未筛选时 = 全部）。
        //   注意 activityCard / calendarCard 仍用**全量** daily —— 它们是"时间轴"
        //   视图，本身就该展示完整历史（否则选了一天，热力图就只剩一格，没法再选别处）。
        List<Map<String, Object>> ranged = filteredDaily(daily);

        // 周期内的桶（累计=全部；每周=每周聚合；每日=每日）
        List<Bucket> series = buildSeries(ranged);

        long sumPrompt = 0, sumCache = 0, sumComp = 0, sumReq = 0;
double sumCredit =0;
 // ★3.18：等价积分合计（跨域同量纲）。这是"总花费"应该用的口径：
 // credit只覆盖 cn/global，qoder/trae的消耗在 credit里永远是0。
 double sumEquiv =0;
 float peak =0;
 for (Bucket b : series) {
 long tt = b.prompt + b.completion;
 sumPrompt += b.prompt;
 sumCache += b.cacheHit;
 sumComp += b.completion;
 sumReq += b.req;
 sumCredit += b.credit;
 sumEquiv += b.equiv;
 if (tt > peak) peak = tt;
 }
        long totalTokens = sumPrompt + sumComp;
        // ★ 2.73：日期入口只剩「周期总览」卡右上角一处（原内嵌的「日期」月历卡已删，
        //   用户指出两者重复）。日历仍可从该图标点开的弹层里选区间，功能不减。
        boolean filtered = !(rangeStart.isEmpty() && rangeEnd.isEmpty());

        if (series.isEmpty()) {
            summaryLine.setText(filtered ? "所选日期段没有用量记录" : "尚无用量记录（发几次请求后再看）");
            LinearLayout emptyCard = Ui.card(c);
            if (filtered) {
                emptyCard.addView(Ui.text(c, "这段日期没有用量记录：", Design.FS_SMALL,
                    Design.TEXT_SECONDARY()));
                emptyCard.addView(Ui.text(c, rangeStart.equals(rangeEnd)
                        ? rangeStart : rangeStart + " ~ " + rangeEnd,
                    Design.FS_BODY, Design.TEXT_PRIMARY()));
                emptyCard.addView(Ui.gap(c, Design.GAP_SM));
                TextView clear = Ui.text(c, "清除筛选（看全部）", Design.FS_MICRO, Design.ACCENT());
                Ui.asGhostButton(c, clear);
                clear.setOnClickListener(v -> clearFilter());
                LinearLayout cr = Ui.row(c);
                cr.addView(clear);
                emptyCard.addView(cr);
            } else {
                emptyCard.addView(Ui.text(c, "还没有用量数据（发几次请求后再看）。",
                    Design.FS_SMALL, Design.TEXT_SECONDARY()));
            }
            emptyCard.addView(Ui.micro(c, "本进程已 " + fmt(Json.num(total, "requests", 0)) + " 次请求。"));
            body.addView(emptyCard);
            // 活跃热力图用**全量**数据，即便当前筛选段为空也照样能给用户"哪里有用量"
            // 的线索（点日历上其他天即可跳过去），故一并保留。
            if (!daily.isEmpty()) {
                body.addView(Ui.gap(c, Design.GAP));
                body.addView(activityCard(c, daily));
            }
            return;
        }
        // ★ 2.88 修「共 3 个天」：中文里"天"不做可数名词加"个"，
        //   「3 天」对、「3 个天」不对；「3 周」对、"3 个周"也不对。
        //   所以量词直接由 periodWord 给出，前面不再拼"个"。
        summaryLine.setText("共 " + series.size() + " " + periodWord()
            + " · 本进程 " + fmt(Json.num(total, "requests", 0)) + " 次请求"
            + rangeSuffix());

        // ② 周期总览大卡
        // ★ 2.73：日期区间的唯一入口收到这张卡的右上角（用户要求："加到周期预览右上角"）。
        //   左边仍是"周期总览"标签，右边 = 紧凑区间文本 + 自绘日历图标。
        //   这样全页只有**一处**能改日期，且紧贴它影响的数据（总览数字就在下面一行）。
        LinearLayout overview = Ui.card(c);
        LinearLayout oh = Ui.row(c);
        oh.addView(Ui.micro(c, "周期总览"));
        oh.addView(Ui.spacer(c));

        rangeLabel = Ui.text(c, "", Design.FS_MICRO, Design.TEXT_SECONDARY());
        rangeLabel.setPadding(0, 0, Ui.dp(c, 4f), 0);
        oh.addView(rangeLabel);

        IconButton calBtn = new IconButton(c, IconButton.ICON_CALENDAR, Design.ACCENT(), 20f);
        calBtn.setContentDescription("选择日期范围");
        calBtn.setOnClickListener(v -> showDateRangeDialog());
        oh.addView(calBtn);
        overview.addView(oh);
        updateRangeLabel();
        TextView big = Ui.tnum(Ui.text(c, AreaChartView.fmtCompact(totalTokens), Design.FS_DISPLAY,
            Design.TEXT_PRIMARY()));
        big.setTypeface(Typeface.create(Typeface.DEFAULT, Typeface.BOLD));
        LinearLayout bigRow = Ui.row(c);
        bigRow.setGravity(Gravity.BOTTOM);
        bigRow.addView(big);
        bigRow.addView(Ui.gap(c, 6f));
        TextView unit = Ui.text(c, "Token", Design.FS_BODY, Design.TEXT_TERTIARY());
        LinearLayout.LayoutParams ulp = Ui.lp(ViewGroup.LayoutParams.WRAP_CONTENT,
            ViewGroup.LayoutParams.WRAP_CONTENT);
        ulp.bottomMargin = Ui.dp(c, 6f);
        unit.setLayoutParams(ulp);
        bigRow.addView(unit);
        overview.addView(bigRow);
if (sumCredit >0) {
 overview.addView(Ui.micro(c, "总积分 " + trim(sumCredit)));
 }
 // ★3.18：等价积分（跨域同量纲）。
 //
 //为什么单独一行而不是替换上面那行：两个数语义不同，
 // "总积分"是上游原文（只含 cn/global），"等价"是按 token折算的四域合计。
 //混成一行会让用户以为上游真扣了这么多。
 if (sumEquiv >0 && Math.abs(sumEquiv - sumCredit) >1e-9) {
 overview.addView(Ui.micro(c, "等价 " + trim(sumEquiv)
 + "（含 qoder/trae等无积分域，按 token折算）"));
 }
        // ★ 2.62：柱状（Token）+ 折线（积分）组合图 —— 单桶不再退化成一条横线。
        ComboChartView chart = new ComboChartView(c);
        float[] barsArr = new float[series.size()];
        float[] creditArr = new float[series.size()];
        boolean anyCredit = false;
        String[] labs = new String[series.size()];
for (int i =0; i < series.size(); i++) {
 Bucket b = series.get(i);
 barsArr[i] = b.prompt + b.completion;
 // ★3.18：折线用等价积分而不是 credit ——credit在 qoder/trae上永远是0，
 //用它画出来的线会漏掉这两个域的消耗（图上看着"没花钱"）。
 creditArr[i] = (float) b.equiv;
 if (b.equiv >0) anyCredit = true;
 labs[i] = b.label;
 }
 chart.setData(barsArr, anyCredit ? creditArr : null, labs,
 Design.ACCENT(), Design.WARN(), "Token", "等价积分");
        LinearLayout.LayoutParams clp = Ui.lp(ViewGroup.LayoutParams.MATCH_PARENT,
            ViewGroup.LayoutParams.WRAP_CONTENT);
        clp.topMargin = Ui.dp(c, 6f);
        chart.setLayoutParams(clp);
        overview.addView(chart);
        body.addView(overview);
        body.addView(Ui.gap(c, Design.GAP));

        // ③ 四宫格
        body.addView(quadGrid(c, AreaChartView.fmtCompact(peak), fmt(sumReq),
            sumPrompt > 0 ? pct(sumCache, sumPrompt) : "—", AreaChartView.fmtCompact(sumComp)));
        body.addView(Ui.gap(c, Design.GAP));

        // ③.6 活跃热力图（2.57，仿 Operit 的"活跃"卡）—— 用全量 daily（时间轴视图）
        body.addView(activityCard(c, daily));
        body.addView(Ui.gap(c, Design.GAP));

        // ③.7 活跃时段（2.62）：24 小时单行热力图，看"我一般几点用"。
        body.addView(hourCard(c));
        body.addView(Ui.gap(c, Design.GAP));

        // ④ Token 构成
        body.addView(compositionCard(c, sumCache, sumPrompt - sumCache, sumComp));
        body.addView(Ui.gap(c, Design.GAP));

        // ⑤ 模型累计
        if (!models.isEmpty()) {
            // ★ 2.88（B1）：优先用"本区间的模型拆解"（daily[].by_model），
            //   没有就回落到全程累计（旧后端不返回 by_model 时的兼容路径）。
            List<Map<String, Object>> scopedModels = aggregateByModel(ranged);
            if (!scopedModels.isEmpty()) {
                body.addView(modelRankCard(c, scopedModels, true));
            } else {
                body.addView(modelRankCard(c, models, false));
            }
        }
        body.addView(Ui.gap(c, Design.GAP));

        // ⑥ 按域汇总（3.21）：钱花在哪个域 —— 决策视角。
        // 传 ranged（跟随日期筛选），因为它就是「这段时间各域花了多少」。
        View realmCard = realmSummaryCard(c, ranged);
        if (realmCard != null) {
            body.addView(realmCard);
            body.addView(Ui.gap(c, Design.GAP));
        }

        // ⑦ 今日用量 + 预算（3.21）：传 **全量** daily，不跟筛选器走 ——
        // 「今天花了多少」是绝对问题，选了个上周的日期段不该改变它。
        body.addView(budgetCard(c, daily));
        body.addView(Ui.gap(c, Design.GAP));

        // ⑧ 换算说明（3.21）：把「等价积分」的口径讲清楚。
        //
        // 为什么必须有一份说明而不是只显示数字：等价积分是**派生量**，
        // 不是上游真实扣费。用户看到「等价 0.02」第一反应是「我到底花了多少」，
        // 如果界面不解释，这个数字就是误导。默认折叠——需要时才看。
        body.addView(equivExplainCard(c));
    }

    // ══ 按域汇总 + 每日预算（3.21）════════════════════════════════════
    //
    // 为什么需要「域」这个维度：面板原来只有「按模型」一列，20 多个模型混在
    // 一起，看不出钱花在哪个域。而四个域的成本结构完全不同 ——
    //   cn      便宜量大（主力）
    //   global  同价但账号少
    //   qoder   无积分量纲，有额度上限
    //   trae    无积分量纲，基本免费
    // 没有域维度就没法做「该把任务派给谁」的决策。

    /** BUDGET_PREF 每日预算（等价积分）的存储键。0 = 未设置。 */
    private static final String BUDGET_PREF = "wb2hub_daily_budget";

    /** budgetOf 读当日预算（等价积分）；未设置为 0。 */
    private double budgetOf() {
        return host.getSharedPreferences("wb2hub", Context.MODE_PRIVATE)
            .getFloat(BUDGET_PREF, 0f);
    }

    /** setBudget 写当日预算（0 = 取消）。 */
    private void setBudget(double v) {
        host.getSharedPreferences("wb2hub", Context.MODE_PRIVATE)
            .edit().putFloat(BUDGET_PREF, (float) Math.max(v, 0)).apply();
    }

    /**
     * realmSummaryCard 按域汇总（3.21）。
     *
     * 数据来源 daily[].by_model —— 从模型 id 的前缀切出域，再按域累加。
     * 为什么不在后端加一个 by_realm：by_model 已经够用，前缀切分是纯函数、
     * 无歧义（模型 id 形如 "cn:xxx"），后端加字段要动账本结构、还要迁移旧数据。
     *
     * @param daily 已按日期段过滤的日桶
     */
    private View realmSummaryCard(Context c, List<Map<String, Object>> daily) {
        // 域 → [token, equiv, requests]；用 LinkedHashMap 保证域顺序稳定
        java.util.Map<String, double[]> acc = new java.util.LinkedHashMap<>();
        for (Map<String, Object> d : daily) {
            Object bmObj = d.get("by_model");
            if (!(bmObj instanceof Map)) continue;
            for (Map.Entry<?, ?> e : ((Map<?, ?>) bmObj).entrySet()) {
                String id = String.valueOf(e.getKey());
                Object v = e.getValue();
                if (!(v instanceof Map)) continue;
                @SuppressWarnings("unchecked")
                Map<String, Object> u = (Map<String, Object>) v;
                String realm = id.contains(":") ? id.substring(0, id.indexOf(':')) : "cn";
                double[] slot = acc.get(realm);
                if (slot == null) {
                    slot = new double[3];
                    acc.put(realm, slot);
                }
                long tot = Json.num(u, "total_tokens", 0);
                if (tot <= 0) {
                    tot = Json.num(u, "prompt_tokens", 0) + Json.num(u, "completion_tokens", 0);
                }
                slot[0] += tot;
                slot[1] += Json.dbl(u, "equiv_credit", 0);
                slot[2] += Json.num(u, "requests", 0);
            }
        }
        if (acc.isEmpty()) return null;

        LinearLayout card = Ui.card(c);
        LinearLayout head = Ui.row(c);
        head.addView(Ui.heading(c, "按域汇总"));
        head.addView(Ui.spacer(c));
        head.addView(Ui.micro(c, acc.size() + " 个域"));
        card.addView(head);

        // 按等价积分降序（同分则按 token）——「花钱多的」排前面才是决策视角。
        List<Map.Entry<String, double[]>> rows = new ArrayList<>(acc.entrySet());
        rows.sort((a, b) -> {
            int cmp = Double.compare(b.getValue()[1], a.getValue()[1]);
            return cmp != 0 ? cmp : Double.compare(b.getValue()[0], a.getValue()[0]);
        });

        double totalEquiv = 0, totalTok = 0;
        for (Map.Entry<String, double[]> e : rows) {
            totalEquiv += e.getValue()[1];
            totalTok += e.getValue()[0];
        }
        double denom = totalEquiv > 0 ? totalEquiv : 1;

        for (Map.Entry<String, double[]> e : rows) {
            String realm = e.getKey();
            double tok = e.getValue()[0], eq = e.getValue()[1], req = e.getValue()[2];
            LinearLayout row = Ui.column(c);
            row.setPadding(0, Ui.dp(c, 6f), 0, Ui.dp(c, 6f));

            LinearLayout top = Ui.row(c);
            top.addView(Ui.badge(c, Design.realmLabel(realm), Design.realmColor(realm)));
            top.addView(Ui.gap(c, Design.GAP_SM));
            TextView tokView = Ui.tnum(Ui.text(c, AreaChartView.fmtCompact((long) tok) + " token",
                Design.FS_MICRO, Design.TEXT_TERTIARY()));
            top.addView(tokView, Ui.lpw(1f));
            // 等价积分 + 占比（qoder/trae 没有真实 credit，这里只有等价口径）
            String eqTxt = eq > 0 ? (trim(eq) + " · " + Math.round(eq / denom * 100) + "%") : "—";
            top.addView(Ui.tnum(Ui.text(c, eqTxt, Design.FS_MICRO, Design.ACCENT())));
            row.addView(top);

            // 进度条（按等价积分占比；全为 0 时按 token 占比，避免整条空着）
            double ratio = totalEquiv > 0
                ? eq / denom
                : (totalTok > 0 ? tok / totalTok : 0);
            LinearLayout track = Ui.row(c);
            track.setBackground(Ui.solid(Design.TRACK(), Design.RADIUS_PILL, c));
            View fill = new View(c);
            fill.setBackground(Ui.solid(Design.realmColor(realm), Design.RADIUS_PILL, c));
            fill.setLayoutParams(new LinearLayout.LayoutParams(0, Ui.dp(c, 4f),
                Math.max((float) ratio, 0.001f)));
            View rest = new View(c);
            rest.setLayoutParams(new LinearLayout.LayoutParams(0, Ui.dp(c, 4f),
                Math.max(1 - (float) ratio, 0.001f)));
            track.addView(fill);
            track.addView(rest);
            LinearLayout.LayoutParams tlp = Ui.lp(
                ViewGroup.LayoutParams.MATCH_PARENT, Ui.dp(c, 4f));
            tlp.topMargin = Ui.dp(c, 4f);
            track.setLayoutParams(tlp);
            row.addView(track);

            card.addView(row);
        }
        return card;
    }

    /**
     * budgetCard 今日预算卡（3.21）。
     *
     * 只统计**今天**的等价积分（不管页面选的是哪个日期段）——预算的语义是
     * 「今天的开销」，跟着筛选器变就没有意义了。
     *
     * 预算存本地 SharedPreferences：它是个人偏好，不属于网关配置；
     * 存后端还要走 /admin/config 读写、多一层失败可能。
     */
    private View budgetCard(Context c, List<Map<String, Object>> allDaily) {
        // 找今天的桶（UTC+8 日期，与后端分桶同口径）
        String today = todayCST();
        double todayEquiv = 0;
        long todayTok = 0;
        long todayReq = 0;
        for (Map<String, Object> d : allDaily) {
            if (!today.equals(Json.str(d, "date", ""))) continue;
            todayEquiv += Json.dbl(d, "equiv_credit", 0);
            todayTok += Json.num(d, "total_tokens", 0);
            todayReq += Json.num(d, "requests", 0);
        }

        double budget = budgetOf();
        boolean hasBudget = budget > 0;
        double used = hasBudget ? Math.min(todayEquiv / budget, 1.0) : 0;
        boolean over = hasBudget && todayEquiv > budget;

        LinearLayout card = Ui.card(c);
        LinearLayout head = Ui.row(c);
        head.addView(Ui.heading(c, "今日用量"));
        head.addView(Ui.spacer(c));
        TextView setBtn = Ui.text(c, hasBudget ? "改" : "设预算",
            Design.FS_MICRO, Design.ACCENT());
        setBtn.setPadding(Ui.dp(c, 8f), Ui.dp(c, 4f), Ui.dp(c, 8f), Ui.dp(c, 4f));
        Ui.tappable(setBtn);
        setBtn.setOnClickListener(v -> showBudgetDialog());
        head.addView(setBtn);
        card.addView(head);

        LinearLayout bigRow = Ui.row(c);
        bigRow.setPadding(0, Ui.dp(c, 4f), 0, 0);
        TextView big = Ui.tnum(Ui.text(c, trim(todayEquiv),
            Design.FS_TITLE, over ? Design.DANGER() : Design.TEXT_PRIMARY()));
        big.setTypeface(Typeface.create(Typeface.DEFAULT, Typeface.BOLD));
        bigRow.addView(big);
        bigRow.addView(Ui.gap(c, 6f));
        TextView unit = Ui.text(c, "等价积分", Design.FS_BODY, Design.TEXT_TERTIARY());
        LinearLayout.LayoutParams ulp = Ui.lp(
            ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT);
        ulp.bottomMargin = Ui.dp(c, 6f);
        unit.setLayoutParams(ulp);
        bigRow.addView(unit);
        card.addView(bigRow);

        card.addView(Ui.micro(c,
            AreaChartView.fmtCompact(todayTok) + " token · " + todayReq + " 次请求"));

        if (hasBudget) {
            // 预算进度条：超了变红
            LinearLayout track = Ui.row(c);
            track.setBackground(Ui.solid(Design.TRACK(), Design.RADIUS_PILL, c));
            View fill = new View(c);
            fill.setBackground(Ui.solid(over ? Design.DANGER() : Design.OK(),
                Design.RADIUS_PILL, c));
            fill.setLayoutParams(new LinearLayout.LayoutParams(0, Ui.dp(c, 6f),
                Math.max((float) used, 0.001f)));
            View rest = new View(c);
            rest.setLayoutParams(new LinearLayout.LayoutParams(0, Ui.dp(c, 6f),
                Math.max(1 - (float) used, 0.001f)));
            track.addView(fill);
            track.addView(rest);
            LinearLayout.LayoutParams tlp = Ui.lp(
                ViewGroup.LayoutParams.MATCH_PARENT, Ui.dp(c, 6f));
            tlp.topMargin = Ui.dp(c, 6f);
            track.setLayoutParams(tlp);
            card.addView(track);

            String budgetLine = "预算 " + trim(budget) + " · "
                + Math.round(used * 100) + "%";
            if (over) {
                budgetLine = "已超预算 " + trim(todayEquiv - budget) + "（预算 "
                    + trim(budget) + "）";
            }
            TextView bv = Ui.micro(c, budgetLine);
            bv.setPadding(0, Ui.dp(c, 4f), 0, 0);
            if (over) bv.setTextColor(Design.DANGER());
            card.addView(bv);
        } else {
            card.addView(Ui.micro(c, "设一个日预算，超了这里会变红"));
        }
        return card;
    }

    /** todayCST 今天的日期（UTC+8），与后端 noteDailyLocked 的分桶口径一致。 */
    private static String todayCST() {
        java.text.SimpleDateFormat f = new java.text.SimpleDateFormat("yyyy-MM-dd");
        f.setTimeZone(java.util.TimeZone.getTimeZone("GMT+8"));
        return f.format(new java.util.Date());
    }

    /** showBudgetDialog 设置日预算（输入等价积分；0 或空 = 取消预算）。 */
    private void showBudgetDialog() {
        android.widget.EditText input = new android.widget.EditText(ctx);
        input.setInputType(android.text.InputType.TYPE_CLASS_NUMBER
            | android.text.InputType.TYPE_NUMBER_FLAG_DECIMAL);
        double cur = budgetOf();
        if (cur > 0) input.setText(trim(cur));
        input.setHint("例如 5000（留空或 0 = 取消）");
        input.setPadding(Ui.dp(ctx, 16f), Ui.dp(ctx, 12f), Ui.dp(ctx, 16f), Ui.dp(ctx, 12f));

        new android.app.AlertDialog.Builder(ctx)
            .setTitle("每日预算（等价积分）")
            .setMessage("超过这个数时「今日用量」会变红。只做提示，不会拦请求。")
            .setView(input)
            .setPositiveButton("保存", (d, w) -> {
                String s = input.getText().toString().trim();
                double v = 0;
                try {
                    if (!s.isEmpty()) v = Double.parseDouble(s);
                } catch (NumberFormatException ignored) {
                }
                setBudget(v);
                rerender();
                toast(v > 0 ? "预算已设为 " + trim(v) : "已取消预算");
            })
            .setNegativeButton("取消", null)
            .show();
    }

    /**
     * equivExplainCard 等价积分换算说明（3.21）。
     *
     * 默认折叠，标题行常显一句结论（"按 cn 单价折算"），展开后给完整口径。
     * 单价从 /v1/stats 的 equiv_price 实时取，所以说明里写的数字永远和
     * 图表上用的是同一个 —— 硬编码一份文案会和后端漂移。
     */
    private View equivExplainCard(Context c) {
        LinearLayout card = Ui.card(c);

        // ── 标题行（可点折叠）──────────────────────────────────────
        LinearLayout head = Ui.row(c);
        head.addView(Ui.heading(c, "换算说明"));
        head.addView(Ui.spacer(c));

        Map<String, Object> ep = Json.map(lastData, "equiv_price");
        double rate = Json.dbl(ep, "credit_per_ktok", 0);
        String src = Json.str(ep, "source", "");
        int samples = (int) Json.num(ep, "samples", 0);
        int minSamples = (int) Json.num(ep, "min_samples", 20);
        boolean observed = "observed".equals(src);

        // 标题右侧一句结论，折叠时也能看到最关键的那句。
        String badge = rate > 0
            ? (observed ? "实测单价 " + fmtRate(rate) : "缺省单价 " + fmtRate(rate))
            : "单价未知";
        head.addView(Ui.micro(c, badge));
        TextView arrow = Ui.text(c, "▸", Design.FS_MICRO, Design.TEXT_TERTIARY());
        LinearLayout.LayoutParams alp = Ui.lp(
            ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT);
        alp.leftMargin = Ui.dp(c, Design.GAP_SM);
        head.addView(arrow, alp);
        card.addView(head);

        // ── 展开区 ──────────────────────────────────────────────────
        LinearLayout bodyBox = Ui.column(c);
        bodyBox.setVisibility(View.GONE);
        bodyBox.setPadding(0, Ui.dp(c, Design.GAP_SM), 0, 0);

        // ① 一句话定义
        bodyBox.addView(Ui.text(c,
            "等价积分 = token 用量 × 参考单价。它把四个域拉到同一把尺子上，" +
            "方便横向比较；它不是上游真实扣费。",
            Design.FS_SMALL, Design.TEXT_SECONDARY()));
        bodyBox.addView(Ui.gap(c, Design.GAP_SM));

        // ② 当前单价（实时）
        if (rate > 0) {
            bodyBox.addView(kvLine(c, "参考单价", fmtRate(rate) + " 积分 / 千 token"));
            if (observed) {
                bodyBox.addView(kvLine(c, "单价来源",
                    "实测累计（已采样 " + samples + " 次）"));
            } else {
                int need = Math.max(minSamples - samples, 0);
                bodyBox.addView(kvLine(c, "单价来源",
                    "缺省常数（还差 " + need + " 次 cn/global 观测才转实测）"));
            }
        } else {
            bodyBox.addView(kvLine(c, "参考单价", "尚未取到（网关未返回 equiv_price）"));
        }
        bodyBox.addView(Ui.gap(c, Design.GAP_SM));

        // ③ 四个域各自的口径 —— 这是最容易被误解的部分
        bodyBox.addView(Ui.text(c, "各域口径", Design.FS_SMALL, Design.TEXT_PRIMARY()));
        bodyBox.addView(domainRow(c, "cn", "有积分",
            "上游直接给 credit，等价积分 = credit 本身（真实扣费）"));
        bodyBox.addView(domainRow(c, "global", "有积分",
            "同 cn：上游给 credit，等价积分 = credit（真实扣费）"));
        bodyBox.addView(domainRow(c, "qoder", "无积分",
            "上游只给 token，等价积分 = token × 参考单价（估算）"));
        bodyBox.addView(domainRow(c, "trae", "无积分",
            "同 qoder：只有 token，等价积分是估算"));
        bodyBox.addView(domainRow(c, "codearts", "无积分",
            "同 qoder；3.18 起才解析到 usage"));
        bodyBox.addView(domainRow(c, "minimax", "签到积分",
            "积分是上游自己的量纲（每天签到 400），与 credit 不同源，不折等价积分"));
        bodyBox.addView(Ui.gap(c, Design.GAP_SM));

        // ④ 三条读法（避免误读）
        bodyBox.addView(Ui.text(c, "怎么读这两个数", Design.FS_SMALL, Design.TEXT_PRIMARY()));
        bodyBox.addView(Ui.micro(c,
            "「总积分」= 上游真实扣费，只有 cn/global 有值。"));
        bodyBox.addView(Ui.micro(c,
            "「等价」= 四域按同一单价折算，用于横向比较；带「估」字说明含估算。"));
        bodyBox.addView(Ui.micro(c,
            "两者不相等是正常的 —— 差出来的部分就是没有积分量纲的那些域。"));

        card.addView(bodyBox);

        Ui.tappable(head);
        final boolean[] open = {false};
        head.setOnClickListener(v -> {
            open[0] = !open[0];
            bodyBox.setVisibility(open[0] ? View.VISIBLE : View.GONE);
            arrow.setText(open[0] ? "▾" : "▸");
        });
        return card;
    }

    /** kvLine 一行「标签 —— 值」。 */
    private View kvLine(Context c, String k, String v) {
        LinearLayout row = Ui.row(c);
        row.setPadding(0, Ui.dp(c, 2f), 0, Ui.dp(c, 2f));
        TextView kt = Ui.text(c, k, Design.FS_MICRO, Design.TEXT_TERTIARY());
        row.addView(kt, Ui.lp(Ui.dp(c, 66f), ViewGroup.LayoutParams.WRAP_CONTENT));
        row.addView(Ui.text(c, v, Design.FS_MICRO, Design.TEXT_SECONDARY()), Ui.lpw(1f));
        return row;
    }

    /** domainRow 单个域的口径说明（域徽章 + 有/无积分 + 一句解释）。 */
    private View domainRow(Context c, String realm, String hasCredit, String note) {
        LinearLayout row = Ui.column(c);
        row.setPadding(0, Ui.dp(c, 3f), 0, Ui.dp(c, 3f));
        LinearLayout top = Ui.row(c);
        top.addView(Ui.badge(c, Design.realmLabel(realm), Design.realmColor(realm)));
        top.addView(Ui.gap(c, Design.GAP_SM));
        boolean has = "有积分".equals(hasCredit);
        top.addView(Ui.text(c, hasCredit, Design.FS_MICRO,
            has ? Design.OK() : Design.WARN()));
        row.addView(top);
        TextView nv = Ui.micro(c, note);
        nv.setPadding(Ui.dp(c, 2f), Ui.dp(c, 1f), 0, 0);
        row.addView(nv);
        return row;
    }

    /** fmtRate 单价格式化：小数位随量级变，避免 0.0210000001 这种噪声。 */
    private static String fmtRate(double v) {
        if (v >= 1) return String.format(java.util.Locale.US, "%.2f", v);
        if (v >= 0.1) return String.format(java.util.Locale.US, "%.3f", v);
        return String.format(java.util.Locale.US, "%.4f", v);
    }

    /**
     * filteredDaily 按当前日历日期段过滤 daily（未筛选时原样返回）。
     *
     * 只做过滤不做聚合 —— 聚合交给 buildSeries（它本来就按 period 聚合）。
     */
    private List<Map<String, Object>> filteredDaily(List<Map<String, Object>> daily) {
        if (rangeStart.isEmpty() && rangeEnd.isEmpty()) return daily;
        List<Map<String, Object>> out = new ArrayList<>();
        for (Map<String, Object> d : daily) {
            if (inRange(Json.str(d, "date", ""))) out.add(d);
        }
        return out;
    }

    /**
     * aggregateByModel 从 daily[].by_model 聚合出本区间的模型用量（B1，2.88）。
     *
     * 为什么从 daily 聚合而不是用 /v1/stats 的 models[]：
     *   models[] 是**进程启动至今**的累计，与用户当前选的日期段口径不一致。
     *   daily[].by_model 是后端 B1 新增的天×模型拆解，能精确按区间求和。
     *
     * 返回结构对齐 models[]：每项有 model / total_tokens / prompt_tokens /
     * completion_tokens / credit，直接喂给 modelRankCard 即可。
     *
     * @param daily 已按日期段过滤过的日桶列表
     */
    private List<Map<String, Object>> aggregateByModel(List<Map<String, Object>> daily) {
        // 用 LinkedHashMap 保持稳定顺序，最后仍会按 total_tokens 排序
        java.util.Map<String, long[]> acc = new java.util.LinkedHashMap<>();
 java.util.Map<String, Double> credit = new java.util.HashMap<>();
 // ★3.18：等价积分（跨域同量纲）。qoder/trae没有 credit字段，
 //它们的"花费"只能靠这一列 ——单靠 credit的话这些模型永远显示0。
 java.util.Map<String, Double> equiv = new java.util.HashMap<>();

        for (Map<String, Object> d : daily) {
            Object bmObj = d.get("by_model");
            if (!(bmObj instanceof Map)) continue;
            for (Map.Entry<?, ?> e : ((Map<?, ?>) bmObj).entrySet()) {
                String id = String.valueOf(e.getKey());
                Object v = e.getValue();
                if (!(v instanceof Map)) continue;
                @SuppressWarnings("unchecked")
                Map<String, Object> u = (Map<String, Object>) v;

                long[] slot = acc.get(id);
                if (slot == null) {
                    slot = new long[4];   // [0]=total [1]=prompt [2]=completion [3]=requests
                    acc.put(id, slot);
                }
                long tot = Json.num(u, "total_tokens", 0);
                if (tot <= 0) {
                    tot = Json.num(u, "prompt_tokens", 0) + Json.num(u, "completion_tokens", 0);
                }
                slot[0] += tot;
                slot[1] += Json.num(u, "prompt_tokens", 0);
                slot[2] += Json.num(u, "completion_tokens", 0);
                slot[3] += Json.num(u, "requests", 0);

Double ccur = credit.get(id);
credit.put(id, (ccur == null ?0 : ccur) + Json.dbl(u, "credit",0));
// ★3.18：等价积分同步汇总（qoder/trae只有这一列有值）。
Double ecur = equiv.get(id);
equiv.put(id, (ecur == null ?0 : ecur) + Json.dbl(u, "equiv_credit",0));
            }
        }

        List<Map<String, Object>> out = new ArrayList<>();
        for (java.util.Map.Entry<String, long[]> e : acc.entrySet()) {
            java.util.Map<String, Object> m = new java.util.HashMap<>();
            m.put("model", e.getKey());
            m.put("total_tokens", e.getValue()[0]);
            m.put("prompt_tokens", e.getValue()[1]);
            m.put("completion_tokens", e.getValue()[2]);
            m.put("requests", e.getValue()[3]);
            m.put("credit", credit.get(e.getKey()));
// ★3.18：等价积分（跨域同量纲，见 equiv_credit.go）。
m.put("equiv_credit", equiv.get(e.getKey()));
out.add(m);
        }
        return out;
    }

    /** rangeSuffix 汇总行尾部的日期段标注（未筛选时为空）。 */
    private String rangeSuffix() {
        if (rangeStart.isEmpty() && rangeEnd.isEmpty()) return "";
        if (rangeStart.equals(rangeEnd)) return " · " + rangeStart;
        return " · " + rangeStart + " ~ " + rangeEnd;
    }

    /** Bucket 一个图上的数据点。 */
    private static final class Bucket {
 String label;
 long prompt, cacheHit, completion, req;
 double credit;
 // ★3.18：等价积分（跨域同量纲）。credit只覆盖 cn/global，
 //qoder/trae只能靠这一列 ——否则它们在图上永远是0花费。
 double equiv;
 }

    /**
     * buildSeries 按 period 把 daily 聚合成图上的点。
     *   每日：一天一点；每周：每 7 条合并（从最早日期起）；累计：每天一点（总量在卡上）。
     */
    private List<Bucket> buildSeries(List<Map<String, Object>> daily) {
        List<Bucket> out = new ArrayList<>();
        if (period == 0 || period == 2) {
            for (Map<String, Object> d : daily) {
                out.add(bucketOf(d));
            }
            return out;
        }
        for (int i = 0; i < daily.size(); i += 7) {
            Bucket b = new Bucket();
            b.label = Json.str(daily.get(i), "date", "");
            int end = Math.min(i + 7, daily.size());
            for (int j = i; j < end; j++) {
                Map<String, Object> d = daily.get(j);
                b.prompt += Json.num(d, "prompt_tokens", 0);
                b.cacheHit += Json.num(d, "cache_hit_tokens", 0);
                b.completion += Json.num(d, "completion_tokens", 0);
                b.req += Json.num(d, "requests", 0);
b.credit += Json.dbl(d, "credit",0);
 // ★3.18：等价积分同步累加（跨域同量纲）。
 b.equiv += Json.dbl(d, "equiv_credit",0);
            }
            out.add(b);
        }
        return out;
    }

    private Bucket bucketOf(Map<String, Object> d) {
        Bucket b = new Bucket();
        b.label = Json.str(d, "date", "");
        b.prompt = Json.num(d, "prompt_tokens", 0);
        b.cacheHit = Json.num(d, "cache_hit_tokens", 0);
        b.completion = Json.num(d, "completion_tokens", 0);
        b.req = Json.num(d, "requests", 0);
b.credit = Json.dbl(d, "credit",0);
 // ★3.18：单日桶也要带上等价积分（buildSeries的另一条分支）。
 b.equiv = Json.dbl(d, "equiv_credit",0);
        return b;
    }

    private String periodWord() {
        switch (period) {
            case 0: return "天";
            case 2: return "天（累计）";
            default: return "周";
        }
    }

    /** renderPeriodTabs 重建周期切换药丸。 */
    // ★ 2.72：分段控件重建（照 Operit 的 TokenStatsSegmentedControl 结构）——
    //   · 容器 = 一圈**内凹**的浅底（"槽"），不是一排各自独立的药丸；
    //   · 选中段 = 槽里浮起的一枚**近白圆角块**，文字加粗、用主文字色；
    //   · 未选中段 = 无底、次要色。
    //   这与原来"选中填强调色实底"的写法不同：后者三个并列实心块会把 accent
    //   用在三个地方（accent 的语义是"当前动作"，不该同时出现三次），
    //   而且"每日/每周/累计"是**粒度切换**、不是动作按钮 —— 分段控件的槽+浮块
    //   正好表达"同一组里选一个"，不抢 accent。
    private void renderPeriodTabs() {
        if (periodRow == null) return;
        Context c = ctx;
        periodRow.removeAllViews();
        // 槽：内凹浅底（6% 墨色叠在白卡上），圆角 10dp、内边距 3dp（照 Operit）。
        periodRow.setBackground(Ui.solid(Design.alpha(Design.TEXT_PRIMARY(), 0.07f), 10f, c));
        int pad = Ui.dp(c, 3f);
        periodRow.setPadding(pad, pad, pad, pad);

        String[] names = {"每日", "每周", "累计"};
        for (int i = 0; i < names.length; i++) {
            final int idx = i;
            boolean on = idx == period;
            TextView t = Ui.text(c, names[i], Design.FS_TINY,
                on ? Design.TEXT_PRIMARY() : Design.TEXT_SECONDARY());
            if (on) {
                // 浮块：近白 + 微描边（在浅槽上"浮起"），文字加粗。
                t.setBackground(Ui.solid(Design.GLASS_FILL_STRONG(), 7f,
                    Design.GLASS_STROKE_SOFT(), Design.STROKE_HAIR, c));
                t.setTypeface(android.graphics.Typeface.create(
                    android.graphics.Typeface.DEFAULT, android.graphics.Typeface.BOLD));
            }
            t.setPadding(Ui.dp(c, 14f), Ui.dp(c, 6f), Ui.dp(c, 14f), Ui.dp(c, 6f));
            t.setMinHeight(Ui.dp(c, 30f));
            t.setGravity(Gravity.CENTER);
            t.setOnClickListener(v -> { period = idx; render(); });
            periodRow.addView(t);
        }
    }

    /** activityCard 活跃热力图卡（2.57）：连续天数 + 日历格 + 翻页（2.65）。 */
    private View activityCard(Context c, List<Map<String, Object>> daily) {
        LinearLayout card = Ui.card(c);
        LinearLayout head = Ui.row(c);
        head.addView(Ui.heading(c, "活跃"));
        head.addView(Ui.spacer(c));
        // 连续天数：当前（末尾连续有数据的段）/ 最长
        int cur = 0, longest = 0, run = 0;
        for (Map<String, Object> d : daily) {
            long v = Json.num(d, "prompt_tokens", 0) + Json.num(d, "completion_tokens", 0);
            if (v > 0) { run++; if (run > longest) longest = run; } else { run = 0; }
        }
        cur = run;
        head.addView(Ui.badge(c, "当前连续 " + cur + " 天", Design.OK()));
        head.addView(Ui.gap(c, 6f));
        head.addView(Ui.badge(c, "最长连续 " + longest + " 天", Design.INFO()));
        card.addView(head);

        final HeatmapView hm = new HeatmapView(c);
        int n = daily.size();
        float[] vals = new float[n];
        String[] ds = new String[n];
        for (int i = 0; i < n; i++) {
            Map<String, Object> d = daily.get(i);
            vals[i] = Json.num(d, "prompt_tokens", 0) + Json.num(d, "completion_tokens", 0);
            ds[i] = Json.str(d, "date", "");
        }
        hm.setData(vals, ds, Design.OK());
        LinearLayout.LayoutParams lp = Ui.lp(ViewGroup.LayoutParams.MATCH_PARENT,
            ViewGroup.LayoutParams.WRAP_CONTENT);
        lp.topMargin = Ui.dp(c, 8f);
        hm.setLayoutParams(lp);
        card.addView(hm);

        // 翻页（2.65）：数据够多时才有意义（不足一屏则隐藏整行，不占位）。
        LinearLayout pageRow = Ui.row(c);
        pageRow.setPadding(0, Ui.dp(c, 6f), 0, 0);
        final TextView older = Ui.text(c, "更早", Design.FS_MICRO, Design.ACCENT());
        final TextView newer = Ui.text(c, "更新", Design.FS_MICRO, Design.ACCENT());
        Ui.asGhostButton(c, older);
        Ui.asGhostButton(c, newer);
        final TextView pageLabel = Ui.text(c, "", Design.FS_MICRO, Design.TEXT_TERTIARY());
        final Runnable paint = () -> {
            boolean multi = hm.pageCount() > 1;
            pageRow.setVisibility(multi ? View.VISIBLE : View.GONE);
            if (!multi) return;
            pageLabel.setText("第 " + (hm.getPage() + 1) + " / " + hm.pageCount() + " 页");
            older.setVisibility(hm.getPage() < hm.maxPage() ? View.VISIBLE : View.INVISIBLE);
            newer.setVisibility(hm.getPage() > 0 ? View.VISIBLE : View.INVISIBLE);
        };
        older.setOnClickListener(v -> { hm.setPage(hm.getPage() + 1); paint.run(); }); // 往过去
        newer.setOnClickListener(v -> { hm.setPage(hm.getPage() - 1); paint.run(); }); // 回最新
        pageRow.addView(older);
        pageRow.addView(Ui.gap(c, Design.GAP_SM));
        pageRow.addView(pageLabel);
        pageRow.addView(Ui.spacer(c));
        pageRow.addView(newer);
        card.addView(pageRow);
        // 首次布局后才能算出 availCols（决定页数），故 post 一次刷新按钮态。
        hm.post(paint);

        card.addView(Ui.micro(c, "格越深 = 当天用得越多 · 格内数字为日（少 → 多）"));
        return card;
    }

    /**
     * calendarCard 已删除（2.73）。
     *
     * ★ 为什么删：用户指出"日期和右上角日历重复了" —— 页面上有两套日期入口：
     *   （a）「周期总览」卡右上角的区间文本 + 日历图标（点开弹层选区间）；
     *   （b）下面这张内嵌月历卡。
     *   用户明确要求日期归右上角，故删掉整张卡，**只保留 (a)**。
     *
     * 功能没有丢：月历仍是同一个 DateRangeCalendarView，只是从"常驻卡内"改为
     * "弹层内"（showDateRangeDialog）。此前的"日历不能消失"修复（2.70）也随之
     * 自然成立 —— 日历不再常驻页面，就不会被清空。
     */
    // calendarCard 见上方说明，已移除。

    /** inRange 日期是否落在当前筛选段内（未筛选时恒真）。 */
    private boolean inRange(String date) {
        if (date == null || date.isEmpty()) return false;
        if (rangeStart.isEmpty() && rangeEnd.isEmpty()) return true;
        String s = rangeStart.isEmpty() ? rangeEnd : rangeStart;
        String e = rangeEnd.isEmpty() ? rangeStart : rangeEnd;
        if (e.compareTo(s) < 0) { String t = s; s = e; e = t; }
        return date.compareTo(s) >= 0 && date.compareTo(e) <= 0;
    }

    /** hourCard 活跃时段卡（2.62）：24 小时单行热力图 + 峰值时段。
     *
     * ★ 2.70 口径统一：取数改由**日历的日期段**决定（用户要求"活跃时段和用量用
     *   同一个天数计算"）。
     *   · 选中某一天   → 用该天的 daily[].hours；
     *   · 选中一段/未选 → 把段内各天的 hours 逐时累加（与上方用量同源）。
     *   原先那条"选天药丸"已移除 —— 它会与日历形成两套口径。
     */
    private View hourCard(Context c) {
        LinearLayout card = Ui.card(c);
        LinearLayout head = Ui.row(c);
        head.addView(Ui.heading(c, "活跃时段"));
        head.addView(Ui.spacer(c));

        List<Map<String, Object>> hourly = Json.arrOfMaps(lastData, "hourly");
        List<Map<String, Object>> daily = Json.arrOfMaps(lastData, "daily");
        float[] vals = new float[24];
        int dayCount = 0;
        String scope;

        boolean single = !rangeStart.isEmpty() && rangeStart.equals(rangeEnd);
        if (single) {
            // 单天：优先用该天的 hours（精确到小时）。
            Map<String, Object> pick = null;
            for (Map<String, Object> d : daily) {
                if (rangeStart.equals(Json.str(d, "date", ""))) { pick = d; break; }
            }
            if (pick != null) {
                List<Object> hs = Json.arr(pick, "hours");
                for (int i = 0; i < 24 && hs != null && i < hs.size(); i++) {
                    Object o = hs.get(i);
                    vals[i] = (o instanceof Number) ? ((Number) o).floatValue() : 0;
                }
            }
            dayCount = 1;
            scope = rangeStart;
        } else {
            // 区间 / 未筛选：段内各天逐时累加。
            for (Map<String, Object> d : daily) {
                String dt = Json.str(d, "date", "");
                if (!inRange(dt)) continue;
                dayCount++;
                List<Object> hs = Json.arr(d, "hours");
                boolean any = false;
                for (int i = 0; i < 24 && hs != null && i < hs.size(); i++) {
                    Object o = hs.get(i);
                    if (o instanceof Number) {
                        float f = ((Number) o).floatValue();
                        if (f > 0) any = true;
                        vals[i] += f;
                    }
                }
                // 某些天的 daily 没有 hours（旧数据）：退回用顶层 hourly 的占比估算
                // 会让口径不一致，宁可记为 0 —— 但如果有任何一天缺 hours，用顶层
                // hourly 兜底会在"区间"下重复计数，故此处只在**完全没有 hours**时兜底。
                if (!any && hs == null) {
                    // 无 hours 字段：忽略该日（宁缺勿错）。
                }
            }
            if (dayCount == 0) {
                for (int i = 0; i < 24 && i < hourly.size(); i++) {
                    vals[i] = Json.num(hourly.get(i), "total_tokens", 0);
                }
                scope = "跨所有天";
            } else {
                scope = (rangeStart.isEmpty() && rangeEnd.isEmpty())
                    ? ("全部 " + dayCount + " 天") : (rangeStart + " ~ " + rangeEnd + " 共 " + dayCount + " 天");
            }
        }

        int peakHour = 0;
        float peakVal = 0;
        for (int i = 0; i < 24; i++) {
            if (vals[i] > peakVal) { peakVal = vals[i]; peakHour = i; }
        }
        if (peakVal > 0) {
            head.addView(Ui.badge(c, "最活跃 " + peakHour + "–" + ((peakHour + 1) % 24) + " 时",
                Design.INFO()));
        }
        card.addView(head);

        HourHeatmapView hv = new HourHeatmapView(c);
        hv.setData(vals, Design.INFO());
        LinearLayout.LayoutParams lp = Ui.lp(ViewGroup.LayoutParams.MATCH_PARENT,
            ViewGroup.LayoutParams.WRAP_CONTENT);
        lp.topMargin = Ui.dp(c, 8f);
        hv.setLayoutParams(lp);
        card.addView(hv);
        card.addView(Ui.micro(c, "按小时累计（" + scope + "）（少 → 多）"));
        return card;
    }

    // paintChoice 已随"选天药丸"一起移除（2.70）—— 活跃时段不再有独立的选择控件，
    // 统一由日历驱动。若日后又要加选择药丸，从 SettingsPage.paintChoice 拷一份即可。

    /** clearFilter 清除日期段筛选（空数据卡 / 日历卡上的"清除"都走这里）。 */
    private void clearFilter() {
        rangeStart = "";
        rangeEnd = "";
        rerender();
    }

    // ── 日期范围选择器（2.72，照 Operit 的 TokenStatsDateRangeDialog）──────────

    /**
     * showDateRangeDialog 弹出日期范围选择器。
     *
     * ★ 与内嵌日历的分工（都照 Operit）：
     *   · 时间控制行的 📅 按钮 → **弹层**选择区间（先选起点、再选终点），带校验，
     *     适合"跨月挑一段"；Operit 用的是 M3 DateRangePicker，这里用自绘月历控件
     *     放进 Dialog.custom，交互等价（点两次定两端）。
     *   · 下方「日期」卡的内嵌日历 → **常驻**显示，适合"快速点一天/点邻近日"。
     *   两者读写同一组 rangeStart/rangeEnd，交替使用不会不一致。
     *
     * 校验照 Operit 的 validateCustomRange：
     *   · 端点顺序（起 > 止 → 报错）；
     *   · 区间过长（> MAX_RANGE_DAYS → 报错）。
     *   Dialog.custom 的 onOk 返回 false 即**不关层**，用户改正后再确认 ——
     *   这是 Operit 用 inlineError 达到的同一效果。
     */
    private void showDateRangeDialog() {
        Context c = ctx;
        // 弹层里的临时选择（未确认前不影响页面）。
        final String[] sel = {rangeStart, rangeEnd};

        LinearLayout content = Ui.column(c);
        content.addView(Ui.micro(c, "先点起点，再点终点。（起点=终点即只看当天）"));

        DateRangeCalendarView picker = new DateRangeCalendarView(c);
        java.util.Map<String, Float> vals = new java.util.HashMap<>();
        List<Map<String, Object>> daily = Json.arrOfMaps(lastData, "daily");
        String anchor = "";
        for (Map<String, Object> d : daily) {
            String dt = Json.str(d, "date", "");
            if (dt.isEmpty()) continue;
            vals.put(dt, (float) (Json.num(d, "prompt_tokens", 0) + Json.num(d, "completion_tokens", 0)));
            anchor = dt;
        }
        picker.setData(vals, anchor);
        picker.setRange(sel[0], sel[1]);
        LinearLayout.LayoutParams plp = Ui.lp(ViewGroup.LayoutParams.MATCH_PARENT,
            ViewGroup.LayoutParams.WRAP_CONTENT);
        plp.topMargin = Ui.dp(c, Design.GAP_SM);
        picker.setLayoutParams(plp);
        content.addView(picker);

        final TextView err = Ui.text(c, "", Design.FS_MICRO, Design.DANGER());
        err.setPadding(0, Ui.dp(c, Design.GAP_XS), 0, 0);
        content.addView(err);

        picker.setOnRange((s, e) -> {
            sel[0] = s == null ? "" : s;
            sel[1] = e == null ? "" : e;
            // 选择过程中不报错（Operit 也在选中变化时清空 inlineError），
            // 只在点"确定"时校验 —— 否则刚点第一下就弹错误，很烦。
            err.setText("");
        });

        Dialog.custom(c, "选择日期范围", content, "确定", () -> {
            if (sel[0].isEmpty() || sel[1].isEmpty()) {
                err.setText("请选择日期（点一天即单日，点两天即区间）。");
                return false;   // 不关层
            }
            String s = sel[0], e = sel[1];
            if (e.compareTo(s) < 0) {
                err.setText("结束日期不能早于开始日期。");
                return false;
            }
            long days = daysBetween(s, e) + 1;
            if (days > MAX_RANGE_DAYS) {
                err.setText("区间过长（" + days + " 天），最多 " + MAX_RANGE_DAYS + " 天。");
                return false;
            }
            rangeStart = s;
            rangeEnd = e;
            rerender();
            return true;
        });
    }

    /** daysBetween 两个 yyyy-MM-dd 相差的天数（b >= a）。 */
    private static long daysBetween(String a, String b) {
        try {
            java.util.Calendar ca = java.util.Calendar.getInstance();
            ca.set(Integer.parseInt(a.substring(0, 4)), Integer.parseInt(a.substring(5, 7)) - 1,
                Integer.parseInt(a.substring(8, 10)), 0, 0, 0);
            ca.set(java.util.Calendar.MILLISECOND, 0);
            java.util.Calendar cb = java.util.Calendar.getInstance();
            cb.set(Integer.parseInt(b.substring(0, 4)), Integer.parseInt(b.substring(5, 7)) - 1,
                Integer.parseInt(b.substring(8, 10)), 0, 0, 0);
            cb.set(java.util.Calendar.MILLISECOND, 0);
            long diff = cb.getTimeInMillis() - ca.getTimeInMillis();
            return Math.max(0, Math.round(diff / 86400000.0));
        } catch (Throwable t) {
            return 0;
        }
    }

    /**
     * updateRangeLabel 刷新时间控制行右侧的紧凑区间标签。
     *
     * 格式照 Operit 的 formatCompactDateRangeLabel："M/d"（单日）或 "M/d-M/d"（区间）；
     * 未筛选时显示数据的完整跨度，让用户一眼知道"能选的范围到哪"。
     */
    private void updateRangeLabel() {
        if (rangeLabel == null) return;
        if (!rangeStart.isEmpty() || !rangeEnd.isEmpty()) {
            String s = rangeStart.isEmpty() ? rangeEnd : rangeStart;
            String e = rangeEnd.isEmpty() ? rangeStart : rangeEnd;
            if (e.compareTo(s) < 0) { String t = s; s = e; e = t; }
            rangeLabel.setText(s.equals(e) ? compact(s) : compact(s) + " ~ " + compact(e));
            return;
        }
        List<Map<String, Object>> daily = Json.arrOfMaps(lastData, "daily");
        if (daily.isEmpty()) { rangeLabel.setText(""); return; }
        String first = Json.str(daily.get(0), "date", "");
        String last = Json.str(daily.get(daily.size() - 1), "date", "");
        rangeLabel.setText(first.isEmpty() || last.isEmpty() ? "" : compact(first) + " ~ " + compact(last));
    }

    /** compact 2026-10-15 → 10/15。 */
    private static String compact(String date) {
        if (date == null || date.length() < 10) return date == null ? "" : date;
        try {
            return Integer.parseInt(date.substring(5, 7)) + "/" + Integer.parseInt(date.substring(8, 10));
        } catch (Throwable t) {
            return date;
        }
    }

    /** rerender 切"选天"后重画面（不重拉数据）。 */
    private void rerender() {
        render();
    }

    /** quadGrid 四宫格（峰值 / 请求 / 缓存率 / 输出）。 */
    private View quadGrid(Context c, String peak, String req, String cacheRate, String out) {
        LinearLayout wrap = Ui.column(c);
        String[][] items = {
            {"峰值 Token", peak}, {"请求次数", req},
            {"缓存率", cacheRate}, {"输出", out},
        };
        for (int r = 0; r < 2; r++) {
            LinearLayout row = Ui.row(c);
            for (int col = 0; col < 2; col++) {
                String[] it = items[r * 2 + col];
                LinearLayout cell = Ui.card(c);
                cell.setPadding(Ui.dp(c, 12f), Ui.dp(c, 10f), Ui.dp(c, 12f), Ui.dp(c, 10f));
                cell.addView(Ui.micro(c, it[0]));
                TextView v = Ui.text(c, it[1], Design.FS_TITLE, Design.TEXT_PRIMARY());
                v.setTypeface(Typeface.create(Typeface.DEFAULT, Typeface.BOLD));
                cell.addView(v);
                LinearLayout.LayoutParams clp = new LinearLayout.LayoutParams(
                    0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f);
                if (col == 0) clp.rightMargin = Ui.dp(c, Design.GAP_SM);
                cell.setLayoutParams(clp);
                row.addView(cell);
            }
            wrap.addView(row);
            if (r == 0) wrap.addView(Ui.gap(c, Design.GAP_SM));
        }
        return wrap;
    }

    /** compositionCard Token 构成（缓存读取 / 未缓存输入 / 输出 + 比例条）。 */
    private View compositionCard(Context c, long cache, long uncached, long out) {
        LinearLayout card = Ui.card(c);
        card.addView(Ui.heading(c, "Token 构成"));
        long total = cache + uncached + out;
        if (total <= 0) total = 1;
        card.addView(composeRow(c, "缓存读取", cache, total, Design.OK()));
        card.addView(composeRow(c, "未缓存输入", uncached, total, Design.ACCENT()));
        card.addView(composeRow(c, "输出", out, total, Design.REALM_QODER()));
        return card;
    }

    /** composeRow 一行：标签 + 比例条 + 数值 + 百分比。 */
    private View composeRow(Context c, String label, long val, long total, int color) {
        LinearLayout row = Ui.row(c);
        row.setPadding(0, Ui.dp(c, 4f), 0, Ui.dp(c, 4f));
        TextView l = Ui.text(c, label, Design.FS_SMALL, Design.TEXT_SECONDARY());
        l.setMinWidth(Ui.dp(c, 76f));
        row.addView(l);

        float ratio = total > 0 ? (float) val / total : 0;
        LinearLayout track = Ui.row(c);
        track.setBackground(Ui.solid(Design.TRACK(), Design.RADIUS_PILL, c));
        View fill = new View(c);
        fill.setBackground(Ui.solid(color, Design.RADIUS_PILL, c));
        fill.setLayoutParams(new LinearLayout.LayoutParams(0, Ui.dp(c, 6f), Math.max(ratio, 0.001f)));
        View rest = new View(c);
        rest.setLayoutParams(new LinearLayout.LayoutParams(0, Ui.dp(c, 6f), Math.max(1 - ratio, 0.001f)));
        track.addView(fill);
        track.addView(rest);
        LinearLayout.LayoutParams tlp = new LinearLayout.LayoutParams(0, Ui.dp(c, 6f), 1f);
        tlp.rightMargin = Ui.dp(c, Design.GAP_SM);
        track.setLayoutParams(tlp);
        row.addView(track);

        // ★ 2.75：这一列数字右对齐且共用 minWidth，必须等宽数字 —— 否则
//       "1.2M  87%" 与 "988K  9%" 的右边缘会随数值变化错位跳动。
        TextView v = Ui.tnum(Ui.text(c, AreaChartView.fmtCompact(val) + "  " + Math.round(ratio * 100) + "%",
            Design.FS_MICRO, Design.TEXT_TERTIARY()));
        v.setMinWidth(Ui.dp(c, 84f));
        v.setGravity(Gravity.END);
        row.addView(v);
        return row;
    }

    /**
     * modelRankCard 模型排名（序号 + 域 + 名 + token + 占% + 进度条）。
     *
     * ★ 2.88（B1）：从"只显示全程累计"改为**可按当前日期段聚合**。
     *
     * 为什么要改：原来的「模型累计」是 /v1/stats 的 models[]，那是**进程启动至今**
     * 的累计 —— 用户选了 10/16~10/18 时，下面这张卡仍然是全部历史，口径不一致。
     * 现在用 daily[].by_model（B1 后端新增）按时段聚合，标题随之标明口径。
     *
     * @param models  要展示的模型行（已含 total_tokens）
     * @param scoped  true = 本区间口径，false = 全程累计
     */
    private View modelRankCard(Context c, List<Map<String, Object>> models, boolean scoped) {
        LinearLayout card = Ui.card(c);
        LinearLayout head = Ui.row(c);
        head.addView(Ui.heading(c, scoped ? "模型用量" : "模型累计"));
        head.addView(Ui.spacer(c));
        String scopeTxt = models.size() + " 个模型";
        if (scoped && !(rangeStart.isEmpty() && rangeEnd.isEmpty())) {
            String s0 = compact(rangeStart), e0 = compact(rangeEnd);
            scopeTxt = s0.isEmpty() ? scopeTxt : (s0.equals(e0) ? s0 : s0 + " ~ " + e0);
        } else if (scoped) {
            scopeTxt = "全部日期 · " + scopeTxt;
        }
        head.addView(Ui.micro(c, scopeTxt));
        card.addView(head);

        List<Map<String, Object>> sorted = new ArrayList<>(models);
        sorted.sort((x, y) -> Long.compare(
            Json.num(y, "total_tokens", 0), Json.num(x, "total_tokens", 0)));
        long sum = 0;
        for (Map<String, Object> m : sorted) sum += Json.num(m, "total_tokens", 0);
        if (sum <= 0) sum = 1;

        int rank = 0;
        for (Map<String, Object> m : sorted) {
            rank++;
            long tok = Json.num(m, "total_tokens", 0);
            float ratio = (float) tok / sum;
            String id = Json.str(m, "model", "?");
            String realm = id.contains(":") ? id.substring(0, id.indexOf(':')) : "";

            LinearLayout row = Ui.column(c);
            row.setPadding(0, Ui.dp(c, 7f), 0, Ui.dp(c, 7f));
            LinearLayout head2 = Ui.row(c);
            TextView idx = Ui.text(c, String.valueOf(rank), Design.FS_MICRO, Design.TEXT_ON_ACCENT());
            idx.setGravity(Gravity.CENTER);
            idx.setBackground(Ui.solid(rankedColor(rank), Design.RADIUS_PILL, c));
            head2.addView(idx, Ui.lp(Ui.dp(c, 18f), Ui.dp(c, 18f)));
            head2.addView(Ui.gap(c, Design.GAP_SM));
            if (!realm.isEmpty()) {
                head2.addView(Ui.badge(c, Design.realmLabel(realm), Design.realmColor(realm)));
                head2.addView(Ui.gap(c, 6f));
            }
            TextView nm = Ui.text(c, stripRealm(id), Design.FS_SMALL, Design.TEXT_PRIMARY());
            nm.setTypeface(Typeface.create(Typeface.DEFAULT, Typeface.BOLD));
            head2.addView(nm, Ui.lpw(1f));
            // ★ 2.75：模型累计是"逐行对齐的一列 token + 百分比"，最需要等宽数字
            //   （否则每行右边缘参差不齐）。
            head2.addView(Ui.tnum(Ui.text(c, AreaChartView.fmtCompact(tok) + " · " + Math.round(ratio * 100) + "%",
                Design.FS_MICRO, Design.TEXT_TERTIARY())));
            row.addView(head2);
 // ★3.18：无积分域（qoder/trae/codearts）单独标等价积分。
 //
 //为什么只对无 credit域显示：cn/global的等价积分就是 credit本身，
 //再显示一遍是冗余。而 qoder/trae的"花费"在 credit列永远是0，
 //不标出来用户会以为这些模型不花钱。
 double eq = Json.dbl(m, "equiv_credit",0);
 double cr = Json.dbl(m, "credit",0);
 if (eq >0 && cr <=0) {
 LinearLayout eqRow = Ui.row(c);
 eqRow.setPadding(Ui.dp(c,24f), Ui.dp(c,2f),0,0);
 eqRow.addView(Ui.micro(c, "等价积分 " + trim(eq) + "（该域不返 credit，按 token折算）"));
 row.addView(eqRow);
 }
 LinearLayout track = Ui.row(c);
            track.setBackground(Ui.solid(Design.TRACK(), Design.RADIUS_PILL, c));
            View fill = new View(c);
            fill.setBackground(Ui.solid(Design.realmColor(realm.isEmpty() ? "cn" : realm),
                Design.RADIUS_PILL, c));
            fill.setLayoutParams(new LinearLayout.LayoutParams(0, Ui.dp(c, 4f), Math.max(ratio, 0.001f)));
            View rest = new View(c);
            rest.setLayoutParams(new LinearLayout.LayoutParams(0, Ui.dp(c, 4f), Math.max(1 - ratio, 0.001f)));
            track.addView(fill);
            track.addView(rest);
            LinearLayout.LayoutParams tlp = Ui.lp(ViewGroup.LayoutParams.MATCH_PARENT, Ui.dp(c, 4f));
            tlp.topMargin = Ui.dp(c, 4f);
            track.setLayoutParams(tlp);
            row.addView(track);
            card.addView(row);
        }
        return card;
    }

    /** rankedColor 前三名用强调色系，其余中性。 */
    private static int rankedColor(int rank) {
        switch (rank) {
            case 1: return Design.ACCENT();
            case 2: return Design.INFO();
            case 3: return Design.REALM_QODER();
            default: return Design.MUTED();
        }
    }

    // ── 工具 ────────────────────────────────────────────────────────────────

    private static String stripRealm(String id) {
        int i = id.indexOf(':');
        return i > 0 ? id.substring(i + 1) : id;
    }

    private static String fmt(long v) { return String.format(java.util.Locale.US, "%,d", v); }

    private static String pct(long part, long whole) {
        if (whole <= 0) return "—";
        return String.format(java.util.Locale.US, "%.1f%%", part * 100.0 / whole);
    }

    private static String trim(double v) {
        if (v == Math.floor(v) && !Double.isInfinite(v)) return Long.toString((long) v);
        String s = String.format(java.util.Locale.US, "%.2f", v);
        while (s.contains(".") && s.endsWith("0")) s = s.substring(0, s.length() - 1);
        if (s.endsWith(".")) s = s.substring(0, s.length() - 1);
        return s;
    }
}