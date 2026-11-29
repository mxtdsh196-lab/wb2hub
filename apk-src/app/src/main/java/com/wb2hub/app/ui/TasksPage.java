// TasksPage.java — 任务中心（一键运维 + 任务历史）。
//
// 运维动作的共同特征是**耗时长**（签到要遍历全部账号，可能几分钟）。因此：
//
//   1. 触发即返回 job_id（服务端异步），页面立刻显示"运行中"卡片，不阻塞 UI；
//   2. 页面按 1.5s 轮询 /admin/jobs/{id} 直到终态；
//   3. job_id 持久化到 SharedPreferences —— 这点是移动端特殊需求：
//      用户点了签到后切到别的 App（甚至系统回收了 Activity），回来时必须还能
//      看到那次任务的结果，而不是一片"未知"。重启 App 后依然能接上。
//
// 结果按账号逐行展示（成功/失败分开归类），失败行给出上游文案，
// 这是运维最需要的信息（"哪个号为什么没签上"）。
package com.wb2hub.app.ui;

import android.content.Context;
import android.content.SharedPreferences;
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

import java.util.List;
import java.util.Map;

public class TasksPage extends Page {

    private static final long POLL_MS = 1500;
    private static final String PREFS = "wb2hub";
    private static final String PK_JOB = "active_job";
    private static final String PK_JOB_KIND = "active_job_kind";

    /** 页面固定展示的任务（对齐服务端 jobKinds）。 */
    private static final String[][] JOBS = {
        {"checkin",   "签到 + 余额刷新", "对全部账号执行每日签到并刷新积分，含冷却解冻", "ACCENT"},
        {"balance",   "批量刷新余额",   "只读取积分，不触发上游签到动作", "INFO"},
        {"keepalive", "Token 保活",     "刷新全部账号的 access token，防止掉线", "OK"},
        {"travel",    "猫猫旅行",       "领养 / 派出 / 领奖三段流程", "WARN"},
        {"activity",  "活跃地图上报",   "点亮连登，维持活跃度", "ACCENT"},
        {"school",    "开学季任务",     "按脚本执行开学季活动", "INFO"},
        {"cat",       "夜猫子任务",     "夜间时段的额外任务", "WARN"},
        // ★ 不再有独立的「Trae 签到」卡（2.38 用户要求）。
        // trae 账号的签到已由上面的「签到 + 余额刷新」内联覆盖（服务端 CheckinAll
        // 按 realm 分派）；单账号手动签到仍可在「账号」页的 trae 卡上点。
        // 保留独立卡会让面板出现两个都会签 trae 的按钮，重复且误导。
    };

    /**
     * ONECLICK 一键完成的服务端执行顺序（须与 server/admin_ops.go 的 oneClickChain 一致）。
     *
     * 顺序不是随便排的，面板的说明文案要如实反映它：keepalive 补票 → checkin 最重的一步
     * → activity 刷够对话量 → travel 才能领养成功 → balance 读最终余额 → school/cat 脚本类垫底。
     * （Trae 账号已被 checkin 内联覆盖，不单列一步 —— 见 server oneClickChain 注释。）
     */
    private static final String ONECLICK = "runall";

    /** oneClickChain 文案（与服务端 oneClickChain 逐项对应）。 */
    private static final String[] CHAIN_STEPS = {
        "Token 保活", "签到 + 余额刷新", "活跃地图上报", "猫猫旅行",
        "批量刷新余额", "开学季任务", "夜猫子任务",
    };

    /** 服务端链长度（面板多处文案引用；改链时同步 server 的 oneClickChain）。 */
    private static final int CHAIN_LEN = 7;

    /** 服务端每步之间的间隔（oneClickGap=3s）：进度条据此估算总时长。 */
    private static final int CHAIN_GAP_SEC = 3;

    private final GatewayApi api;
    private final MainActivity main;
    private final SharedPreferences prefs;

    private LinearLayout jobListBox;
    private TextView oneClickRun;
    private LinearLayout oneClickCard;
    private LinearLayout progressCard;
    private TextView progressTitle;
    private TextView progressMeta;
    private TextView progressBarText;
    private View progressBarFill;
    private LinearLayout resultsBox;
    private TextView historyView;

    private String activeJobId;
    private String activeKind;
    private Runnable jobLoop;

    public TasksPage(MainActivity host, GatewayApi api) {
        super(host);
        this.main = host;
        this.api = api;
        this.prefs = host.getSharedPreferences(PREFS, Context.MODE_PRIVATE);
    }

    @Override
    public String title() { return "任务"; }

    @Override
    protected View build(Context c) {
        LinearLayout col = Ui.column(c);
        int p = Ui.dp(c, Design.PAD_PAGE);
        col.setPadding(p, p, p, Ui.dp(c, 26f));

        progressCard = progressPanel(c);
        progressCard.setVisibility(View.GONE);
        col.addView(progressCard);
        col.addView(Ui.gap(c, Design.GAP));

        col.addView(Ui.section(c, "一键完成"));
        oneClickCard = oneClickRow(c);
        col.addView(oneClickCard);
        col.addView(Ui.gap(c, Design.GAP_LG));

        col.addView(Ui.section(c, "单项任务"));
        col.addView(Ui.micro(c, "单个动作，适合只补某一项时用。全部一起做请用上面的「一键完成」。"));
        col.addView(Ui.gap(c, Design.GAP));

        jobListBox = Ui.column(c);
        for (String[] job : JOBS) {
            jobListBox.addView(jobRow(c, job[0], job[1], job[2], colorOf(job[3])));
            jobListBox.addView(Ui.gap(c, Design.GAP_SM));
        }
        col.addView(jobListBox);

        col.addView(Ui.section(c, "任务历史"));
        historyView = Ui.label(c, "加载中…");
        col.addView(historyView);

        ScrollView sv = new ScrollView(c);
        sv.setClipToPadding(false);
        sv.addView(col);
        return sv;
    }

    private static int colorOf(String name) {
        switch (name) {
            case "OK": return Design.OK();
            case "WARN": return Design.WARN();
            case "INFO": return Design.INFO();
            default: return Design.ACCENT();
        }
    }

    /**
     * oneClickRow 一键完成入口（卡片 + 顺序说明 + 主按钮）。
     *
     * 单独做成大卡片而不是塞进 jobListBox 的一行，是因为它是**跨步骤的组合动作**，
     * 风险与耗时都高于单项任务，视觉上必须与单项拉开层级，否则用户会当成第 8 个
     * 普通任务随手点。
     */
    private LinearLayout oneClickRow(Context c) {
        LinearLayout card = Ui.card(c);

        LinearLayout head = Ui.row(c);
        head.addView(Ui.text(c, "一键完成全部", Design.FS_BODY, Design.TEXT_PRIMARY()));
        head.addView(Ui.spacer(c));
        head.addView(Ui.badge(c, CHAIN_LEN + " 步串行", Design.WARN()));
        card.addView(head);
        TextView desc = Ui.micro(c,
            "按依赖顺序依次执行 " + CHAIN_LEN + " 项运维任务，一次点完。"
                + "顺序是有讲究的：先保活补票 → 再签到 → 刷活跃量 → 才能领养成功 → "
                + "最后统一读余额，脚本类任务垫后。");
        desc.setPadding(0, Ui.dp(c, 6f), 0, Ui.dp(c, 8f));
        card.addView(desc);

        // 顺序可视化：把服务端的执行链原样铺给用户看。用户有权知道点下去会发生什么、
        // 按什么顺序发生——尤其是这 7 步都会打上游。
        LinearLayout chain = Ui.column(c);
        chain.setPadding(Ui.dp(c, 10f), Ui.dp(c, 8f), Ui.dp(c, 10f), Ui.dp(c, 8f));
        chain.setBackground(Ui.glass(c, 12f, false));
        for (int i = 0; i < CHAIN_STEPS.length; i++) {
            LinearLayout line = Ui.row(c);
            line.setPadding(0, Ui.dp(c, 2f), 0, Ui.dp(c, 2f));
            TextView idx = Ui.text(c, (i + 1) + "", Design.FS_MICRO, Design.ACCENT());
            idx.setGravity(Gravity.CENTER);
            idx.setBackground(Ui.solid(Design.GLASS_FILL(), Design.RADIUS_PILL,
                Design.GLASS_STROKE(), Design.STROKE_HAIR, c));
            line.addView(idx, Ui.lp(Ui.dp(c, 17f), Ui.dp(c, 17f)));
            line.addView(Ui.gap(c, Design.GAP_SM));
            line.addView(Ui.micro(c, CHAIN_STEPS[i]), Ui.lpw(1f));
            chain.addView(line);
        }
        card.addView(chain);

        TextView warn = Ui.micro(c,
            "注意：" + CHAIN_LEN + " 步都会访问上游，同一批账号会被连续多轮请求。"
                + "服务端在步骤间留了 " + CHAIN_GAP_SEC + "s 间隔降低风控概率，"
                + "预计数分钟，期间可以切到别的页面，任务在后台继续。");
        warn.setPadding(0, Ui.dp(c, 8f), 0, Ui.dp(c, 10f));
        warn.setTextColor(Design.WARN());
        card.addView(warn);

        oneClickRun = Ui.text(c, "一键完成", Design.FS_SMALL, Design.TEXT_ON_ACCENT());
        Ui.asPrimaryButton(c, oneClickRun);
        oneClickRun.setGravity(Gravity.CENTER);
        oneClickRun.setOnClickListener(v -> confirmOneClick());
        card.addView(oneClickRun);
        return card;
    }

    /** confirmOneClick 一键完成的二次确认（危险级：7 步全打上游，误触代价明显）。 */
    private void confirmOneClick() {
        if (activeJobId != null) {
            Dialog.info(ctx, "已有任务在运行",
                "当前有任务正在执行（" + labelOf(activeKind) + "）。"
                    + "一键完成会串行跑 " + CHAIN_LEN + " 个任务，请等它结束再触发。");
            return;
        }
        StringBuilder b = new StringBuilder();
        b.append("将按以下顺序执行 " + CHAIN_LEN + " 个任务：\n");
        for (int i = 0; i < CHAIN_STEPS.length; i++) {
            b.append(i + 1).append(". ").append(CHAIN_STEPS[i]).append('\n');
        }
        b.append("\n每个任务都会访问上游、遍历全部账号，步骤间隔 ")
            .append(CHAIN_GAP_SEC).append("s，预计需要数分钟。\n\n")
            .append("完成前请勿重复触发，也不建议同时用其他方式操作同一批账号。");
        Dialog.confirm(ctx, "一键完成全部", b.toString(), "开始执行", true, yes -> {
            if (yes) start(ONECLICK);
        });
    }

    /** setRunButtonsEnabled 任务运行中禁用全部触发入口（含一键完成），避免并发打上游。 */
    private void setRunButtonsEnabled(boolean enabled) {
        if (oneClickRun != null) {
            oneClickRun.setEnabled(enabled);
            oneClickRun.setAlpha(enabled ? 1f : 0.5f);
            oneClickRun.setText(enabled ? "一键完成" : "任务运行中…");
        }
    }

    /** jobRow 一个任务入口（左侧色条 + 名称/说明 + 执行按钮）。 */
    private View jobRow(Context c, final String kind, String name, String desc, int accent) {
        LinearLayout card = Ui.row(c);
        card.setBackground(Ui.glass(c, 18f, false));
        card.setPadding(Ui.dp(c, 14f), Ui.dp(c, 13f), Ui.dp(c, 14f), Ui.dp(c, 13f));
        card.setElevation(0f);   // 2.69：取消系统阴影（角部会糊灰，见 Ui.card 注释）
        View bar = new View(c);
        bar.setBackground(Ui.solid(accent, Design.RADIUS_PILL, c));
        card.addView(bar, Ui.lp(Ui.dp(c, 3f), Ui.dp(c, 34f)));
        card.addView(Ui.gap(c, Design.GAP));

        LinearLayout texts = Ui.column(c);
        // 标题加粗（2.67）：任务名是这行的主信息，字重须压过描述。
        texts.addView(Ui.strong(Ui.text(c, name, Design.FS_BODY, Design.TEXT_PRIMARY())));
        TextView d = Ui.micro(c, desc);
        d.setPadding(0, Ui.dp(c, 2f), 0, 0);
        texts.addView(d);
        card.addView(texts, Ui.lpw(1f));
        final TextView run = Ui.text(c, "执行", Design.FS_MICRO, Design.TEXT_ON_ACCENT());
        Ui.asPrimaryButton(c, run);
        // 整卡可点 = 等价于点「执行」（2.67）：手机上按钮小、卡片大，点哪儿都能触发
        // 更符合直觉。按钮自己的监听会消费点击，不会重复触发。
        Ui.tappable(card);
        final Runnable trigger = () -> {
            if (activeJobId != null) {
                Dialog.info(ctx, "已有任务在运行",
                    "当前有任务正在执行（" + labelOf(activeKind) + "）。"
                        + "任务会访问上游，请等它结束再触发下一个。");
                return;
            }
            if ("checkin".equals(kind) || "keepalive".equals(kind) || "balance".equals(kind)) {
                // 批量操作前确认：一次会打全部账号的上游，误触代价不小。
                Dialog.confirm(ctx, "执行「" + name + "」",
                    desc + "\n\n将对池中全部账号执行，可能需要几分钟。",
                    "执行", false, yes -> {
                        if (yes) start(kind);
                    });
            } else {
                start(kind);
            }
        };
        run.setOnClickListener(v -> trigger.run());
        card.setOnClickListener(v -> trigger.run());
        card.addView(run);
        return card;
    }

    /** progressPanel 进度卡（当前任务的状态 + 结果列表）。 */
    private LinearLayout progressPanel(Context c) {
        LinearLayout card = Ui.card(c);

        LinearLayout head = Ui.row(c);
        progressTitle = Ui.text(c, "任务运行中", Design.FS_BODY, Design.TEXT_PRIMARY());
        head.addView(progressTitle);
        head.addView(Ui.spacer(c));
        TextView hide = Ui.micro(c, "收起");
        hide.setPadding(Ui.dp(c, 8f), Ui.dp(c, 4f), Ui.dp(c, 8f), Ui.dp(c, 4f));
        hide.setOnClickListener(v -> {
            boolean vis = resultsBox.getVisibility() == View.VISIBLE;
            resultsBox.setVisibility(vis ? View.GONE : View.VISIBLE);
            hide.setText(vis ? "展开" : "收起");
        });
        head.addView(hide);
        card.addView(head);

        progressMeta = Ui.micro(c, "");
        progressMeta.setPadding(0, Ui.dp(c, 4f), 0, Ui.dp(c, 10f));
        card.addView(progressMeta);

        // 进度条：任务总时长不可预知，用"不确定进度"式条纹填充（按已用时长增长到 95% 封顶），
        // 比转圈更能传达"已经跑了多久"。
        android.widget.FrameLayout track = new android.widget.FrameLayout(c);
        track.setBackground(Ui.solid(Design.TRACK(), Design.RADIUS_PILL, c));
        progressBarFill = new View(c);
        progressBarFill.setBackground(Ui.solid(Design.ACCENT(), Design.RADIUS_PILL, c));
        track.addView(progressBarFill, new android.widget.FrameLayout.LayoutParams(0,
            Ui.dp(c, 6f)));
        card.addView(track, Ui.lp(ViewGroup.LayoutParams.MATCH_PARENT, Ui.dp(c, 6f)));
        progressBarText = Ui.micro(c, "");
        progressBarText.setPadding(0, Ui.dp(c, 6f), 0, 0);
        card.addView(progressBarText);

        resultsBox = Ui.column(c);
        card.addView(resultsBox);
        return card;
    }

    // ── 生命周期 ────────────────────────────────────────────────────────────

    @Override
    public void onEnter() {
        // 恢复上次未结束的任务（App 被杀/切后台后回来仍能接上）。
        String saved = prefs.getString(PK_JOB, "");
        if (saved != null && !saved.isEmpty()) {
            activeJobId = saved;
            activeKind = prefs.getString(PK_JOB_KIND, "");
            showProgress(labelOf(activeKind), "正在获取任务状态…", 0);
            setRunButtonsEnabled(false);
            startJobLoop();
        }
        loadHistory();
        loadJobKinds();
    }

    @Override
    public void onLeave() {
        stopAll();
        jobLoop = null;
    }

    /** 注意：不清理 prefs 里的 job_id —— 页面离开不代表任务结束。 */

    // ── 触发与轮询 ──────────────────────────────────────────────────────────

    private void start(final String kind) {
        showProgress(labelOf(kind), "正在提交…", 0);
        activeKind = kind;
        // 提交成功前先锁住按钮，避免用户在请求往返期间连点触发第二个任务。
        setRunButtonsEnabled(false);
        Bg.run(host, "jobstart:" + kind, () -> api.jobStart(kind), (d, err) -> {
            if (err != null) {
                progressCard.setVisibility(View.GONE);
                setRunButtonsEnabled(true);
                Dialog.info(ctx, "无法启动任务", DashboardPage.messageOf(err));
                return;
            }
            activeJobId = Json.str(d, "job_id", "");
            boolean running = Json.bool(d, "already_running", false);
            if (activeJobId.isEmpty()) {
                progressCard.setVisibility(View.GONE);
                setRunButtonsEnabled(true);
                Dialog.info(ctx, "启动失败", "服务端未返回 job_id。");
                return;
            }
            prefs.edit().putString(PK_JOB, activeJobId)
                .putString(PK_JOB_KIND, kind).apply();
            toast(running ? "该任务已在运行，已接管其进度" : "已开始执行");
            startJobLoop();
        });
    }

    private void startJobLoop() {
        if (jobLoop != null) return;
        jobLoop = new Runnable() {
            @Override
            public void run() {
                pollJob();
                tick(this, POLL_MS);
            }
        };
        tick(jobLoop, 300);
    }

    private void pollJob() {
        final String id = activeJobId;
        if (id == null || id.isEmpty()) return;
        Bg.run(host, "jobpoll", () -> api.jobGet(id), (d, err) -> {
            if (err != null) {
                if (err instanceof GatewayApi.ApiException
                    && ((GatewayApi.ApiException) err).code == 404) {
                    // 任务被挤出注册表（通常已结束很久）→ 收尾，不留悬挂状态。
                    finishJob("任务记录已过期（可能服务端重启过）", true);
                    return;
                }
                progressMeta.setText("读取进度失败：" + DashboardPage.messageOf(err));
                return;
            }
            renderJob(d);
        });
    }

    private void renderJob(Map<String, Object> d) {
        String state = Json.str(d, "state", "");
        long elapsed = Json.num(d, "elapsed_sec", 0);
        int count = (int) Json.num(d, "result_count", 0);
        String err = Json.str(d, "error", "");
        String kind = Json.str(d, "kind", activeKind);
        activeKind = kind;
        boolean chain = ONECLICK.equals(kind);

        progressCard.setVisibility(View.VISIBLE);
        progressTitle.setText(labelOf(kind) + " · " + stateLabel(state));

        List<Map<String, Object>> rows = Json.arrOfMaps(d, "results");
        if (chain) {
            // 链式任务用「第 N/7 步」比「已处理 N 个账号」有用得多：用户关心的
            // 是跑到哪一步了，而不是累计产生了多少条结果行。
            int step = chainStepOf(rows);
            progressMeta.setText("已运行 " + DashboardPage.humanDuration(elapsed)
                + " · 第 " + Math.max(1, step) + "/" + CHAIN_STEPS.length + " 步"
                + " · 已产生 " + count + " 条结果");
        } else {
            // ★ 2.85 修正文案：result_count 是**结果行数**，不是账号数。
            //
            // 一个账号可能产出多行（checkin 有逐号行 + 可能的状态行），
            // 而 keepalive/activity 这类 fire-and-forget 任务只有 1 行汇总。
            // 原来写「已处理 N 个账号」是错的：N 为行数，且服务端此前根本没
            // 产出任何行（见 admin_ops.go 的 2.85 修复），于是永远显示 0。
            progressMeta.setText("已运行 " + DashboardPage.humanDuration(elapsed)
                + " · 已产生 " + count + " 条结果");
        }

        // 进度条：运行中按时间推进到 95% 封顶（不假装知道总时长），
        // 结束时直接 100%，让"完成"有明确视觉终点。
        // 链式任务改用「已完成步数 / 总步数」——这个比例是真实已知的，
        // 按时间估算反而不如按步数准（脚本步骤耗时方差极大）。
        int pct;
        if (chain) {
            pct = "running".equals(state)
                ? Math.max(5, Math.min(95, chainStepOf(rows) * 100 / CHAIN_STEPS.length))
                : 100;
        } else {
            pct = "running".equals(state) ? (int) Math.min(95, elapsed * 4) : 100;
        }
        setBar(pct);
        progressBarText.setText(stateLabel(state) + pct + "%");

        resultsBox.removeAllViews();
        if (rows.isEmpty()) {
            if ("running".equals(state)) {
                resultsBox.addView(Ui.micro(ctx,
                    "任务正在执行，结果会随进度陆续出现。可以切到其他页面，"
                        + "任务在后台继续，回来即可看到结果。"));
            } else if (!err.isEmpty()) {
                TextView t = Ui.text(ctx, err, Design.FS_SMALL, Design.DANGER());
                t.setTextIsSelectable(true);
                resultsBox.addView(t);
            }
        } else {
            resultsBox.addView(Ui.gap(ctx, Design.GAP));
            if (chain) {
                addChainSummary(rows);
            } else {
                addResultSummary(rows);
            }
            for (Map<String, Object> r : rows) {
                resultsBox.addView(resultRow(r));
            }
        }

        if (!"running".equals(state)) {
            finishJob(summaryLine(state, rows, err), false);
        } else {
            setRunButtonsEnabled(false);
        }
    }

    /**
     * chainStepOf 从结果流里推算当前跑到第几步。
     *
     * 服务端每步开始/结束都追加一条 kind="step" 的行，因此「已完成步数」= 结果流里
     * kind=step 的行数（每步恰好一条收尾行）。正在跑的那一步记为 +1。
     */
    private int chainStepOf(List<Map<String, Object>> rows) {
        int done = 0;
        boolean running = false;
        for (Map<String, Object> r : rows) {
            if ("step".equals(Json.str(r, "kind", ""))) {
                String msg = Json.str(r, "message", "");
                if (msg.contains("开始")) running = true;
                else { done++; running = false; }
            }
        }
        return running ? done + 1 : done;
    }

    /** addChainSummary 链式任务的步骤概览（已完成几步 + 各步成败）。 */
    private void addChainSummary(List<Map<String, Object>> rows) {
        int done = 0, bad = 0;
        for (Map<String, Object> r : rows) {
            if (!"step".equals(Json.str(r, "kind", ""))) continue;
            String msg = Json.str(r, "message", "");
            if (msg.contains("开始")) continue;
            done++;
            // 步骤收尾行本身不带失败语义，真正的失败在它上面的账号结果行里，
            // 这里只统计"步骤级"异常（如 checkin 撞车返回的 skipped）。
            if (msg.contains("跳过")) bad++;
        }
        LinearLayout row = Ui.row(ctx);
        row.setPadding(0, 0, 0, Ui.dp(ctx, 6f));
        row.addView(Ui.badge(ctx, "已完成 " + done + "/" + CHAIN_STEPS.length + " 步", Design.OK()));
        row.addView(Ui.gap(ctx, 6f));
        int accBad = 0;
        for (Map<String, Object> r : rows) {
            if ("step".equals(Json.str(r, "kind", ""))) continue;
            if (isFailure(Json.str(r, "kind", ""), Json.str(r, "message", ""))) accBad++;
        }
        if (accBad > 0) row.addView(Ui.badge(ctx, "账号异常 " + accBad, Design.DANGER()));
        if (bad > 0) row.addView(Ui.badge(ctx, "跳过 " + bad, Design.WARN()));
        resultsBox.addView(row);
    }

    /** addResultSummary 成功/失败计数条（运维先看总量再看明细）。 */
    private void addResultSummary(List<Map<String, Object>> rows) {
        int ok = 0, bad = 0;
        for (Map<String, Object> r : rows) {
            String msg = Json.str(r, "message", "");
            String kind = Json.str(r, "kind", "");
            if (isFailure(kind, msg)) bad++; else ok++;
        }
        LinearLayout row = Ui.row(ctx);
        row.setPadding(0, 0, 0, Ui.dp(ctx, 6f));
        row.addView(Ui.badge(ctx, "成功 " + ok, Design.OK()));
        row.addView(Ui.gap(ctx, 6f));
        if (bad > 0) row.addView(Ui.badge(ctx, "失败 " + bad, Design.DANGER()));
        resultsBox.addView(row);
    }

    private View resultRow(Map<String, Object> r) {
        String uid = Json.str(r, "uid", "");
        String label = Json.str(r, "label", "");
        String msg = Json.str(r, "message", "");
        String kind = Json.str(r, "kind", "");
        long credits = Json.num(r, "credits", -1);
        boolean bad = isFailure(kind, msg);

        LinearLayout row = Ui.column(ctx);
        row.setPadding(0, Ui.dp(ctx, 5f), 0, Ui.dp(ctx, 5f));

        LinearLayout head = Ui.row(ctx);
        View dot = new View(ctx);
        dot.setBackground(Ui.solid(bad ? Design.DANGER() : Design.OK(), Design.RADIUS_PILL, ctx));
        head.addView(dot, Ui.lp(Ui.dp(ctx, 7f), Ui.dp(ctx, 7f)));
        head.addView(Ui.gap(ctx, Design.GAP_SM));
        // label 优先（服务端已格式化为 "昵称 (uid)"），没有就用 uid。
        TextView name = Ui.text(ctx, label.isEmpty() ? AccountsPage.shortUid(uid) : label,
            Design.FS_SMALL, Design.TEXT_PRIMARY());
        head.addView(name, Ui.lpw(1f));
        if (credits >= 0) {
            head.addView(Ui.text(ctx, AccountsPage.formatCredits(credits),
                Design.FS_SMALL, Design.ACCENT()));
        }
        row.addView(head);

        if (!msg.isEmpty()) {
            TextView m = Ui.micro(ctx, msg);
            m.setPadding(Ui.dp(ctx, 15f), Ui.dp(ctx, 2f), 0, 0);
            if (bad) m.setTextColor(Design.DANGER());
            row.addView(m);
        }
        return row;
    }

    /**
     * isFailure 判定一行结果是否失败。
     *
     * 服务端 kind 取值（CheckinStatus）：ok / already / inactive / failed 等。
     * 只有明确异常的才标红——"already（今天已签）"是正常结果，
     * 把它标红会让运维误以为有问题（经验上这是最容易做错的一点）。
     */
    private boolean isFailure(String kind, String msg) {
        String k = kind == null ? "" : kind.toLowerCase();
        if (k.contains("fail") || k.contains("error") || k.contains("dead")) return true;
        if (k.contains("inactive")) return true;
        if (k.isEmpty() && msg != null) {
            String m = msg.toLowerCase();
            return m.contains("failed") || m.contains("error") || m.contains("失败");
        }
        return false;
    }

    private String summaryLine(String state, List<Map<String, Object>> rows, String err) {
        if (!err.isEmpty()) return err;
        if ("busy".equals(state)) return "已有同类任务在运行，本次未启动。";
        if ("failed".equals(state)) return "任务执行失败。";

        if (ONECLICK.equals(activeKind)) {
            // 链式任务：先说"跑完了几步"，再说账号级异常。对用户来说 7 步跑完
            // 但其中 3 个账号失败，和"只跑完 4 步就中断"是完全不同的两件事。
            int done = chainStepOf(rows);
            int skipped = 0, accBad = 0;
            for (Map<String, Object> r : rows) {
                String k = Json.str(r, "kind", "");
                String m = Json.str(r, "message", "");
                if ("step".equals(k)) {
                    if (m.contains("跳过")) skipped++;
                    continue;
                }
                if (isFailure(k, m)) accBad++;
            }
            StringBuilder b = new StringBuilder();
            b.append("一键完成结束：已执行 ").append(done).append('/')
                .append(CHAIN_STEPS.length).append(" 步");
            if (skipped > 0) b.append("，").append(skipped).append(" 步被跳过");
            if (accBad > 0) b.append("，").append(accBad).append(" 个账号异常");
            else b.append("，账号全部正常");
            b.append("。");
            return b.toString();
        }

        int bad = 0;
        for (Map<String, Object> r : rows) {
            if (isFailure(Json.str(r, "kind", ""), Json.str(r, "message", ""))) bad++;
        }
        return "任务完成，共 " + rows.size() + " 个账号" + (bad > 0 ? "，" + bad + " 个异常" : "，全部正常") + "。";
    }

    private void finishJob(String message, boolean stale) {
        if (jobLoop != null) {
            handler.removeCallbacks(jobLoop);
            jobLoop = null;
        }
        activeJobId = null;
        prefs.edit().remove(PK_JOB).remove(PK_JOB_KIND).apply();
        progressTitle.setText(labelOf(activeKind) + " · 已结束");
        progressMeta.setText(message + (stale ? "" : "  点「收起」可保留本次结果"));
        setBar(100);
        progressBarText.setText("已完成 100%");
        setRunButtonsEnabled(true);   // 任务结束，重新放开触发入口
        loadHistory();
    }

    private void setBar(int pct) {
        ViewGroup.LayoutParams lp = progressBarFill.getLayoutParams();
        // 用固定宽度基准：进度条轨道宽度在布局完成后才知道，这里按父容器宽度比例设置。
        android.widget.FrameLayout track = (android.widget.FrameLayout) progressBarFill.getParent();
        int full = track.getWidth() > 0 ? track.getWidth()
            : ctx.getResources().getDisplayMetrics().widthPixels - Ui.dp(ctx, 80f);
        lp.width = (int) (full * Math.max(0, Math.min(100, pct)) / 100f);
        progressBarFill.setLayoutParams(lp);
    }

    private void showProgress(String label, String meta, int pct) {
        progressCard.setVisibility(View.VISIBLE);
        progressTitle.setText(label + " · 运行中");
        progressMeta.setText(meta);
        resultsBox.removeAllViews();
        setBar(pct);
        progressBarText.setText("运行中 " + pct + "%");
    }

    // ── 任务历史 ────────────────────────────────────────────────────────────

    private void loadHistory() {
        Bg.run(host, "joblist", () -> api.jobList(), (d, err) -> {
            if (err != null) {
                historyView.setTextColor(Design.DANGER());
                historyView.setText("读取失败：" + DashboardPage.messageOf(err));
                return;
            }
            historyView.setTextColor(Design.TEXT_SECONDARY());
            List<Map<String, Object>> jobs = Json.arrOfMaps(d, "jobs");
            if (jobs.isEmpty()) {
                historyView.setText("暂无任务记录。");
                return;
            }
            StringBuilder b = new StringBuilder();
            int n = 0;
            // 倒序展示（服务端按时间正序返回，运维关心最近的那几次）。
            for (int i = jobs.size() - 1; i >= 0 && n < 8; i--, n++) {
                Map<String, Object> j = jobs.get(i);
                String kind = Json.str(j, "kind", "?");
                String state = Json.str(j, "state", "");
                long elapsed = Json.num(j, "elapsed_sec", 0);
                int count = (int) Json.num(j, "result_count", 0);
                b.append("• ").append(labelOf(kind)).append("  ")
                    .append(stateLabel(state)).append("  ")
                    .append(DashboardPage.humanDuration(elapsed));
                if (count > 0) b.append("  ").append(count).append(" 个账号");
                b.append('\n');
            }
            historyView.setText(b.toString().trim());
        });
    }

    /** loadJobKinds 拉一次服务端任务种类说明（用于校验本地文案是否过期）。 */
    private void loadJobKinds() {
        Bg.run(host, "jobkinds", () -> api.jobList(), (d, err) -> {
            if (err != null) return;
            Map<String, Object> kinds = Json.map(d, "kinds");
            if (kinds == null || kinds.isEmpty()) return;
            // 只做一致性校验：本地文案更详尽，服务端新增种类时日志提示，
            // 不在 UI 上临时生成入口（未验证的任务文案不该让用户点到）。
            for (String k : kinds.keySet()) {
                if (!hasJob(k)) {
                    android.util.Log.i("WB2Hub",
                        "服务端存在本地未登记的 job kind: " + k);
                }
            }
        });
    }

    private static boolean hasJob(String kind) {
        if (ONECLICK.equals(kind)) return true;   // runall 不在 JOBS 表里（它是组合动作）
        for (String[] j : JOBS) {
            if (j[0].equals(kind)) return true;
        }
        return false;
    }

    private static String labelOf(String kind) {
        if (kind == null) return "任务";
        if (ONECLICK.equals(kind)) return "一键完成全部";
        for (String[] j : JOBS) {
            if (j[0].equals(kind)) return j[1];
        }
        return kind;
    }

    /** stateLabel 服务端任务状态 → 中文（值来自 server/jobs.go 常量）。 */
    private static String stateLabel(String state) {
        if (state == null) return "";
        switch (state) {
            case "running": return "运行中";
            case "done":    return "已完成";
            case "busy":    return "已被占用";
            case "failed":  return "失败";
            default:        return state;
        }
    }

    @Override
    public boolean onBack() {
        // 任务运行中按返回：留在页面上更有用（后台继续跑，不打断轮询）。
        return false;
    }
}
