// SettingsPage.java — 设置（网关控制 + 配置展示 + 密钥管理）。
//
// ★ 2.69 拆分：本页只保留**日常要动**的三张卡（网关 / 后台保活 / 密钥），
//其余低频或影响面大的项（登录浏览器 /模型轮转 /外观背景）
//   搬进抽屉的「高级设置」页 —— 由本类用 buildAdvanced/attachAdvancedTo 构建，
//   宿主是 AdvancedSettingsPage（见该类注释：为什么不重写一份）。
//
// 这一页承载三类东西：
//
//   1. **网关生命周期**：重启进程（改了配置后必须重启才生效）、查看运行信息。
//      重启是"自毁式"操作（网关 os.Exit(0)），必须二次确认并说明会短暂中断服务。
//
//   2. **配置只读展示**：/admin/config 走白名单，密钥是掩码的。面板**故意**不提供
//      整份配置的编辑——手机上编辑 JSON 极易改坏（少个引号网关就起不来），
//      只有确定安全的少数项（监听地址、密钥）用专门的表单改。
//
//   3. **密钥管理**：轮换 + 显示。轮换后必须同时更新本地客户端持有的密钥，
//      否则面板自己立刻 401（GatewayApi 内部已处理这一步）。
package com.wb2hub.app.ui;

import android.content.Context;
import android.graphics.Typeface;
import android.view.Gravity;
import android.view.View;
import android.view.ViewGroup;
import android.widget.EditText;
import android.widget.LinearLayout;
import android.widget.FrameLayout;
import android.widget.ScrollView;
import android.widget.TextView;

import com.wb2hub.app.Bg;
import com.wb2hub.app.Browser;
import com.wb2hub.app.GatewayService;
import com.wb2hub.app.MainActivity;
import com.wb2hub.app.net.GatewayApi;
import com.wb2hub.app.net.Json;

import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;

public class SettingsPage extends Page {

    private final GatewayApi api;
    private final MainActivity main;

    private TextView gatewayInfo;
    private TextView keyView;
    private LinearLayout configBox;
    private EditText listenBox;
    /** rotateSummary 模型轮转卡的状态文本（2.31）。 */
    private TextView rotateSummary;
    /** lastConfig 最近一次 GET /admin/config 的结果（供 rotate 编辑弹层回填）。 */
    private Map<String, Object> lastConfig;
    /** keepAliveState 后台保活状态文本（2.29，见 keepAliveCard）。 */
    private TextView keepAliveState;
 /** a11yState无障碍保活状态行（3.43）。 */
 private TextView a11yState;
 /** pageCtx保活卡片构建时的 Context（供刷新时读系统设置）。 */
 private Context pageCtx;
    /** imageState 图片上游（ChatGPT 网页版）的状态行（3.47）。 */
    private TextView imageState;

    public SettingsPage(MainActivity host, GatewayApi api) {
        super(host);
        this.main = host;
        this.api = api;
    }

    @Override
    public String title() { return "设置"; }

    @Override
    protected View build(Context c) {
        LinearLayout col = Ui.column(c);
        int p = Ui.dp(c, Design.PAD_PAGE);
        col.setPadding(p, p, p, Ui.dp(c, 26f));

        // ★ 2.72 去掉「眉毛标签」（design-taste: taste/tells §2：「Eyebrow / kicker: tiny
        //   tracked uppercase label above every heading = banned … Fold it into the
        //   heading, or delete」）。此前每个分区上面都有一行灰色小字，而下方的卡片
        //   标题几乎和它重复（安全→API 密钥 / 更多→高级设置 / 关于→WB2Hub …）——
        //   等于把标题说两遍。卡片标题本身就是分区标题，删掉这层即可。
        //   分隔只留间距：section 的 GAP_LG 上留白改由卡片间距承担（Ui.gap）。
        col.addView(gatewayCard(c));
        col.addView(Ui.gap(c, Design.GAP));

    col.addView(imageCard(c));
    col.addView(Ui.gap(c, Design.GAP));
        col.addView(keepAliveCard(c));
        col.addView(Ui.gap(c, Design.GAP));

        col.addView(securityCard(c));
        col.addView(Ui.gap(c, Design.GAP));
        col.addView(moreCard(c));
        // ★ 2.77：介绍已提到「介绍」页（底栏第 5 项，见 AboutPage）——内容仍由
        //   本类构建（attachAboutTo 移交），不再挂在设置页里。
        ScrollView sv = new ScrollView(c);
        sv.setClipToPadding(false);
        sv.addView(col);
        return sv;
    }

    /**
 * aboutContent构建「介绍」页的内容（2.77）。
 *
 *只构建、不挂树：由 AboutPage.attachAboutTo(box)接管 ——与「高级设置」同一套
 *做法（内容留在本类，避免文案/FAQ复制一份日后改一处漏一处）。
 */
 private View aboutContent(Context c) {
 LinearLayout col = Ui.column(c);
 col.setPadding(0,0,0,0);
 col.addView(aboutCard(c));
 // ★3.13：更新日志放介绍页**底部**，只展示最近5版 +完整历史入口。
 //
 //为什么放这里而不是单开一页：介绍页是「第一次用的人看的东西」，
 //更新日志是「想知道这版改了什么的人看的东西」——受众重叠但不完全一致。
 //单开一页会让底栏变成6项（已经挤），放设置页又跑错受众。
 //
 //为什么只放5版：版本已经几十个，全摊开会把介绍页撑得极长；
 //真正翻历史的场合少，给他一个入口就够。
 col.addView(Ui.gap(c, Design.GAP));
 col.addView(ChangelogCard.buildRecent(c, v -> main.openChangelog()));
 return col;
 }

    /** aboutRef 构建好的介绍内容（挂在 AboutPage 下）。 */
    private View aboutRef;

    /** attachAboutTo 由 AboutPage 调用：把介绍内容挂到它的容器上。 */
    public void attachAboutTo(LinearLayout box) {
        if (aboutRef == null) {
            aboutRef = aboutContent(ctx);
        }
        if (aboutRef.getParent() != null) {
            ((android.view.ViewGroup) aboutRef.getParent()).removeView(aboutRef);
        }
        box.addView(aboutRef);
    }

    /** refreshAbout 介绍页进入时刷新（保活/版本等随网关状态变化的文字）。 */
    public void refreshAbout() {
        refreshKeepAlive();
    }

    /**
     * moreCard 「高级设置」入口卡（2.69 建；2.77 成为设置页里**唯一**的高级入口）。
     *
     * ★ 2.77：这个入口此前还在抽屉里有一份（抽屉第 5 项「高级设置」），与设置页
     *   这张卡重复。用户要求"高级设置入口加载设置里"，故抽屉那份已移除，
     *   这里就是唯一入口。
     *
     * 为什么用一张卡承载全部入口而不是留若干摘要行：低频项**不需要在设置页露出
     * 当前值**（要看值就进高级页），这里只解决"用户知道东西在哪"的问题 —— 一行
     * 摘要 + 一个按钮，比把 6 张卡的内容摘要搬过来更省纵向空间。
     */
    private View moreCard(Context c) {
        LinearLayout card = Ui.card(c);
        LinearLayout head = Ui.row(c);
        head.addView(Ui.heading(c, "高级设置"));
        head.addView(Ui.spacer(c));
        head.addView(Ui.badge(c, "低频项", Design.INFO()));
        card.addView(head);

 TextView body = Ui.text(c, "登录浏览器 ·模型轮转 ·外观背景 · "
            + "运行配置（监听地址/密钥）都在这里。", Design.FS_SMALL, Design.TEXT_SECONDARY());
        body.setLineSpacing(Ui.dp(c, 3f), 1f);
        body.setPadding(0, Ui.dp(c, 4f), 0, Ui.dp(c, Design.GAP_SM));
        card.addView(body);

        // ★ 2.89 删掉「当前：自定义图片背景 · 点开可换图或调遮罩」这行摘要：
        //
        // 用户反馈"多了一行遮罩图的字"。原因有两层：
        //   ① 与上面的说明重复 —— body 已列了「外观背景」，再回显一遍是纯噪声；
        //   ② "遮罩"是内部术语。设置页面向普通使用，不该出现实现细节；
        //      真正调遮罩的地方在「高级设置 → 外观」里，那里有可视化预览。
        //
        // 删掉后卡片变成：标题 + 说明 + 按钮，三行，正好是一个入口卡该有的样子。
        card.addView(Ui.gap(c, Design.GAP_SM));

        // 入口按钮：文案写成"打开高级设置"这种**动作句**（craft-floor：控件要说出
        // 自己的动作），而不是「更多」「详情」这类要用户猜的词。
        TextView go = Ui.text(c, "打开高级设置 ›", Design.FS_SMALL, Design.TEXT_ON_ACCENT());
        Ui.asPrimaryButton(c, go);
        go.setOnClickListener(v -> main.openAdvancedSettings());
        LinearLayout row = Ui.row(c);
        row.addView(go);
        row.addView(Ui.spacer(c));
        card.addView(row);
        return card;
    }

    // ── 网关卡 ──────────────────────────────────────────────────────────────

    private View gatewayCard(Context c) {
        LinearLayout card = Ui.card(c);

        gatewayInfo = Ui.text(c, "读取中…", Design.FS_SMALL, Design.TEXT_SECONDARY());
        gatewayInfo.setLineSpacing(Ui.dp(c, 3f), 1f);
        card.addView(gatewayInfo);
        card.addView(Ui.gap(c, Design.GAP));

        LinearLayout row = Ui.row(c);
        TextView restart = Ui.text(c, "重启网关", Design.FS_SMALL, Design.WARN());
        restart.setBackground(Ui.solid(Design.WARN_SOFT(), Design.RADIUS_INPUT,
            Design.alpha(Design.WARN(), 0.35f), Design.STROKE_HAIR, c));
        restart.setPadding(Ui.dp(c, 14f), Ui.dp(c, 11f), Ui.dp(c, 14f), Ui.dp(c, 11f));
        restart.setGravity(Gravity.CENTER);
        restart.setOnClickListener(v -> confirmRestart());
        row.addView(restart);
        row.addView(Ui.gap(c, Design.GAP_SM));

        TextView refresh = Ui.text(c, "刷新状态", Design.FS_SMALL, Design.ACCENT());
        Ui.asGhostButton(c, refresh);
        refresh.setOnClickListener(v -> load(true));
        row.addView(refresh);

        card.addView(row);
        return card;
    }

    private void confirmRestart() {
        Dialog.confirm(ctx, "重启网关",
            "网关进程会退出并由前台服务自动重新拉起，期间约 3 秒无法响应请求。\n\n"
                + "刚修改过的监听地址、密钥等配置在重启后才生效（密钥轮换是即时生效的）。",
            "重启", true, yes -> {
                if (!yes) return;
                Bg.run(host, "restart", () -> api.gatewayRestart(), (d, err) -> {
                    if (err != null) {
                        Dialog.info(ctx, "重启请求失败", DashboardPage.messageOf(err));
                        return;
                    }
                    toast("已发送重启指令，约 3 秒后恢复");
                    // 网关会短暂不可达，稍等再刷新状态，避免立刻显示"未响应"吓人。
                    tick(() -> load(false), 3500);
                });
            });
    }

    // ── 后台保活卡（2.29） ──────────────────────────────────────────────────

    /**
     * keepAliveCard 熄屏保活状态 + 电池优化豁免引导。
     *
     * 为什么单独一张卡：用户报过「熄屏一会儿就断」。根因有两层 ——
     *   ① 前台服务只保证进程不被回收，**不保证 CPU 在跑**：熄屏后 CPU 进 suspend，
     *      正在吐数据的 SSE 会卡住。已由 GatewayService 的按需 PARTIAL_WAKE_LOCK 解决。
     *   ② 系统省电策略（Doze）会掐后台网络。需要用户把应用加进电池优化白名单 ——
     *      这是**系统级授权，代码无法代劳**，只能引导。
     *
     * 所以这张卡做两件事：把①的状态透出来（在途/持锁），把②做成一个按钮。
     */
    /**
     * imageCard 图片生成（ChatGPT 网页版）卡片（3.47）。
     *
     * 只做三件事：显示上游状态、“怎么把端口接进客户端”的契约说明、切换网络出口。
     *
     * 为什么不在说明里点名具体插件：能接它的客户端会变（插件市场、第三方 App、
     * 甚至一个脚本），写死名字两个月后就过期；而**接口形状**（OpenAI 兼容 +
     * 三个字段）是稳定的，所以只讲这个。
     */
    private View imageCard(Context c) {
        LinearLayout card = Ui.card(c);

        LinearLayout head = Ui.row(c);
        head.addView(Ui.heading(c, "图片生成"));
        head.addView(Ui.spacer(c));
        head.addView(Ui.micro(c, "ChatGPT 网页版"));
        card.addView(head);
        card.addView(Ui.gap(c, Design.GAP_SM));

        imageState = Ui.micro(c, "正在检查上游…");
        card.addView(imageState);
        card.addView(Ui.gap(c, Design.GAP_SM));

        card.addView(Ui.micro(c,
            "客户端里填三项——\n"
            + "· 地址  http://127.0.0.1:" + apiPort() + "/v1\n"
            + "· 密钥  上面「接入地址」里的 API Key\n"
            + "· 模型  gpt-image-1\n"
            + "提示词写在客户端，图以 base64 内联返回。"));
        card.addView(Ui.gap(c, Design.GAP));

        // ── 代理内核总开关（3.59）──────────────────────────────────────
        //
        // ★ 为什么必须单独一行：内核是**所有上游共用**的基础设施，而下面那行
        //   「出网方式」只回答「图片走哪条路」。此前内核的生死被绑在出网选择上 ——
        //   为了图片直连点一下，就把整个 mihomo 关掉；用户也找不到一个
        //   「只关心内核」的地方。现在开关独立，持久化在 wb2hub_kernel/enabled。
        card.addView(Ui.micro(c, "代理内核（mihomo）· 关掉即退出进程，订阅与节点保留"));
        card.addView(Ui.gap(c, Design.GAP_SM));
        com.wb2hub.app.GatewayService svcK = com.wb2hub.app.GatewayService.getInstance();
        com.wb2hub.app.ProxyKernel kk = svcK == null ? null : svcK.proxyKernel();
        // ★ 开关的选中态必须直接读**存储**，不能依赖实例（3.64 修）。
        //
        // 原写法 `kk == null || kk.isEnabled()` 有两个问题：
        //   ① `||` 短路：kk 为 null 时根本不调 isEnabled()，于是「服务未就绪」
        //      被当成「启用」显示 —— 而内核其实没跑。用户看到开关在「启用」，
        //      以为自己的关闭没保存，实际是**显示错了**。
        //   ② 依赖实例意味着冷启动/服务未起时必然误报。
        //
        // 开关是持久化状态，与进程无关：存储里是 false 就该显示「关闭」。
        final boolean kOn0 = kk != null ? kk.isEnabled()
            : com.wb2hub.app.ImageUpstream.kernelEnabledStatic(c);
        LinearLayout kseg = Ui.row(c);
        final TextView[] kchips = new TextView[2];
        final String[] klabels = {"启用", "关闭"};
        for (int ki = 0; ki < 2; ki++) {
            final boolean want = ki == 0;
            final TextView kt = Ui.text(c, klabels[ki], Design.FS_MICRO, Design.TEXT_SECONDARY());
            kt.setPadding(Ui.dp(c, 16f), Ui.dp(c, 8f), Ui.dp(c, 16f), Ui.dp(c, 8f));
            kt.setGravity(android.view.Gravity.CENTER);
            paintImageChip(c, kt, kOn0 == want);
            kt.setOnClickListener(v -> {
                com.wb2hub.app.GatewayService s = com.wb2hub.app.GatewayService.getInstance();
                com.wb2hub.app.ProxyKernel k = s == null ? null : s.proxyKernel();
                if (k == null) {
                    toast("网关服务未运行，先启动网关");
                    return;
                }
                k.setEnabled(want);   // 持久化：SharedPreferences 立即落盘，重启后保持
                for (int j = 0; j < 2; j++) paintImageChip(c, kchips[j], (j == 0) == want);
                if (want) {
                    k.start();
                    toast("内核已启用，启动中");
                } else {
                    k.stop();   // 真停进程，不是只置标志
                    // 图片出网还指着内核时降级为直连，否则会留下「出网=内置内核、
                    // 但内核关着」的死状态，用户只会看到连接被拒，查不出是开关关的。
                    android.content.SharedPreferences isp =
                        main.getSharedPreferences("wb2hub_image", Context.MODE_PRIVATE);
                    if ("kernel".equals(isp.getString("egress", ""))) {
                        isp.edit().putString("egress", "").putString("proxy", "").apply();
                        s.restartImageUpstream();
                        toast("内核已关闭，图片出网已降级为直连");
                    } else {
                        toast("内核已关闭，进程已退出");
                    }
                }
                refreshKernelState();
                refreshImageState();
            });
            kchips[ki] = kt;
            kseg.addView(kt);
            if (ki == 0) kseg.addView(Ui.gap(c, Design.GAP_SM));
        }
        card.addView(kseg);
        card.addView(Ui.gap(c, Design.GAP));

        card.addView(Ui.micro(c, "图片出网方式（切换后重启，约 1~3 秒）"));
        card.addView(Ui.gap(c, Design.GAP_SM));

        final android.content.SharedPreferences sp =
            main.getSharedPreferences("wb2hub_image", Context.MODE_PRIVATE);
        // ★ 三个出口：内置内核 / 外部 Clash / 直连。
        //
        // ★★ 选中状态必须用**独立的 key**（wb2hub_image/egress）来记，
        //   不能用 proxy 反推：选「内置内核」时 proxy 被写成内核的混合端口
        //   （http://127.0.0.1:17910），而按钮的值是字面量 "kernel"，两者
        //   永远不相等 —— 结果每次重进设置页三个按钮全都不亮，用户以为
        //   没保存成功。proxy 是「给上游用的地址」，egress 才是「用户选了哪档」。
        final String PK_EGRESS = "egress";
        // ★ 3.63：外部代理端口不再写死 7890。7890 只是 mihomo/Clash 的默认值，
        //   用户的 Clash 可能开在 7891/7897/1080/2080。端口存在 wb2hub_image/clashPort，
        //   这里读它来拼 opts[1]；改端口后要重建这一行，所以下面单独给了输入框。
        final int clashPortNow = com.wb2hub.app.ImageUpstream.clashPortStatic(c);
        final String clashUrlNow = "http://127.0.0.1:" + clashPortNow;
        final String[] opts = {"kernel", clashUrlNow, ""};
        final String[] labels = {"内置内核", "外部 Clash:" + clashPortNow, "直连"};
        String saved = sp.getString(PK_EGRESS, null);
        if (saved == null) {
            // 老版本没有这个 key：按 proxy 的实际值猜一次，之后统一用 key。
            String pv = sp.getString("proxy", "");
            if (pv.isEmpty()) saved = "";
            else if (pv.contains("17910")) saved = "kernel";
            else saved = pv;
            sp.edit().putString(PK_EGRESS, saved).apply();
        }
        final String cur = saved;

        LinearLayout seg = Ui.row(c);
        final TextView[] chips = new TextView[opts.length];
        for (int i = 0; i < opts.length; i++) {
            final int idx = i;
            final TextView t = Ui.text(c, labels[i], Design.FS_MICRO, Design.TEXT_SECONDARY());
            t.setPadding(Ui.dp(c, 14f), Ui.dp(c, 8f), Ui.dp(c, 14f), Ui.dp(c, 8f));
            t.setGravity(android.view.Gravity.CENTER);
            paintImageChip(c, t, cur.equals(opts[i]));
            t.setOnClickListener(v -> {
                // 三件事必须一起落：用户选择(egress)、上游要用的地址(proxy)、内核开关。
                sp.edit().putString(PK_EGRESS, opts[idx]).apply();
                boolean useKernel = "kernel".equals(opts[idx]);
                com.wb2hub.app.GatewayService svc = com.wb2hub.app.GatewayService.getInstance();
                com.wb2hub.app.ProxyKernel k = svc == null ? null : svc.proxyKernel();
                // ★ 不在这里 setEnabled（3.59解耦）：内核生死归上面那行独立开关，
                //   这张卡只回答「图片走哪条路」。否则为了图片直连点一下，
                //   就把整个 mihomo 关掉，别的上游跟着一起哑。
                //   内核没启用时选了这档不会自动把它拉起来，由状态行如实提示。
                // proxy 写「上游真正要连的地址」：内核 → 它的混合端口，其余原样
                sp.edit().putString("proxy", useKernel && k != null ? k.proxyUrl() : opts[idx]).apply();
                for (int j = 0; j < opts.length; j++) paintImageChip(c, chips[j], j == idx);
                if (svc != null) {
                    if (useKernel) svc.restartProxyKernel();
                    else svc.restartImageUpstream();
                }
                refreshImageState();
                toast("已切换为" + labels[idx] + "，重启中");
            });
            chips[i] = t;
            seg.addView(t);
            if (i < opts.length - 1) seg.addView(Ui.gap(c, Design.GAP_SM));
        }
        card.addView(seg);

        // ---- 外部代理端口（3.63）----
        //
        // ★ 为什么给这一行：7890 是 mihomo/Clash 的默认混合端口，不是协议规定。
        //   用户把 Clash 开在 7891/7897/1080/2080 时，App 会一直说「找不到出口」，
        //   而错误信息完全指不到端口这一层 —— 看起来像 Clash 没开。
        card.addView(Ui.gap(c, Design.GAP));
        card.addView(Ui.micro(c, "外部代理端口（Clash 的混合端口，缺省 7890）"));
        card.addView(Ui.gap(c, Design.GAP_SM));
        LinearLayout prow = Ui.row(c);
        TextView portBtn = pillButton(c, "端口 " + clashPortNow);
        portBtn.setOnClickListener(v -> {
            Dialog.promptBig(c, "外部代理端口",
                "填 Clash / mihomo 的混合端口（HTTP 与 SOCKS 合一那个）。常见：7890、7891、7897、1080、2080。",
                String.valueOf(com.wb2hub.app.ImageUpstream.clashPortStatic(c)), txt -> {
                    int p;
                    try {
                        p = Integer.parseInt(txt == null ? "" : txt.trim());
                    } catch (Exception e) {
                        toast("端口必须是数字");
                        return;
                    }
                    if (p < 1 || p > 65535) {
                        toast("端口需在 1~65535");
                        return;
                    }
                    com.wb2hub.app.ImageUpstream.setClashPortStatic(c, p);
                    // 用户当前选的是「外部 Clash」时，proxy 里存的是**旧端口地址**，
                    // 必须同步改掉，否则改完端口上游还在连老地址。
                    String eg = sp.getString(PK_EGRESS, "");
                    if (eg != null && !eg.isEmpty() && !"kernel".equals(eg)) {
                        sp.edit().putString("proxy", "http://127.0.0.1:" + p).apply();
                    }
                    portBtn.setText("端口 " + p);
                    com.wb2hub.app.GatewayService s2 = com.wb2hub.app.GatewayService.getInstance();
                    if (s2 != null) s2.restartImageUpstream();
                    refreshImageState();
                    toast("已改为 " + p + "，图片上游重启中（重进本页可刷新三档标签）");
                });
        });
        prow.addView(portBtn);
        card.addView(prow);

        // ---- 订阅（弹窗选择 / 添加 / 删除）----
        card.addView(Ui.gap(c, Design.GAP));
        card.addView(Ui.micro(c, "订阅"));
        card.addView(Ui.gap(c, Design.GAP_SM));

        LinearLayout srow = Ui.row(c);
        TextView pickSubBtn = pillButton(c, subBtnLabel());
        pickSubBtn.setOnClickListener(v -> showSubPicker(pickSubBtn));
        srow.addView(pickSubBtn);
        card.addView(srow);

        card.addView(Ui.gap(c, Design.GAP_SM));
        kernelState = Ui.micro(c, "内核状态待检查…");
        card.addView(kernelState);

        // 内核日志路径：出问题时可以自己把文件拿出来发给开发者。
        // 放在这里而不是藏在诊断页，是因为“内核没起来”时用户最需要的就是它。
        kernelLogLine = Ui.micro(c, "");
        kernelLogLine.setTextIsSelectable(true);
        card.addView(kernelLogLine);

        // ---- 节点（弹窗选择）----
        card.addView(Ui.gap(c, Design.GAP));
        card.addView(Ui.micro(c, "节点"));
        card.addView(Ui.gap(c, Design.GAP_SM));

        LinearLayout nrow = Ui.row(c);
        TextView pickNodeBtn = pillButton(c, nodeBtnLabel());
        pickNodeBtn.setOnClickListener(v -> showNodePicker(pickNodeBtn));
        nrow.addView(pickNodeBtn);
        nrow.addView(Ui.gap(c, Design.GAP_SM));

        // 「清除固定」与下面的「自动选节点」开关职责分开：
        //   这个只清掉“我固定选了这个节点”，不动自动测速的开关；
        //   那个是“允许不允许自动测速替我换节点”。两件事混在一起时，
        //   用户关掉自动后又点这里会以为“又自动了”。
        TextView autoBtn = pillButton(c, "清除固定节点");
        autoBtn.setOnClickListener(v -> {
            com.wb2hub.app.GatewayService svc = com.wb2hub.app.GatewayService.getInstance();
            com.wb2hub.app.ProxyKernel k = svc == null ? null : svc.proxyKernel();
            if (k == null) return;
            k.setManualNode("");
            // 不清 activeNode：内核此刻确实在用某个节点，界面应如实显示它。
            toast("已清除固定选择");
            refreshKernelState();
            pickNodeBtn.setText(nodeBtnLabel());
        });
        nrow.addView(autoBtn);
        card.addView(nrow);

        // ---- 主动重载（节点轮换后手动触发；平时有自动重载兜底）----
        card.addView(Ui.gap(c, Design.GAP_SM));
        TextView reloadBtn = pillButton(c, "重新拉取节点");
        reloadBtn.setOnClickListener(v -> {
            com.wb2hub.app.GatewayService svc = com.wb2hub.app.GatewayService.getInstance();
            com.wb2hub.app.ProxyKernel k = svc == null ? null : svc.proxyKernel();
            if (k == null || !k.running) { toast("内核未就绪"); return; }
            toast("正在重新拉取订阅…");
            new Thread(() -> {
                final boolean ok = k.reload();
                final String err = k.lastError == null ? "" : k.lastError;
                new android.os.Handler(android.os.Looper.getMainLooper()).post(() -> {
                    if (ok) {
                        // 配置换了 PROXY 组回到第一项，顺手挑一个能用的。
                        new Thread(() -> {
                            final String best = k.pickFastest();
                            new android.os.Handler(android.os.Looper.getMainLooper()).post(() -> {
                                toast(best == null ? "已重载，但全部节点不可用" : ("已重载并选 " + best));
                                refreshKernelState();
                                pickNodeBtn.setText(nodeBtnLabel());
                            });
                        }, "kernel-repick").start();
                    } else {
                        toast("重载失败" + (err.isEmpty() ? "" : "：" + err));
                    }
                });
            }, "kernel-reload").start();
        });
        card.addView(reloadBtn);
        // ---- 自动选节点总开关 ----
        card.addView(Ui.gap(c, Design.GAP));
        TextView autoSw = pillButton(c, "自动选节点：读取中…");
        autoSw.setOnClickListener(v -> {
            com.wb2hub.app.GatewayService svc = com.wb2hub.app.GatewayService.getInstance();
            com.wb2hub.app.ProxyKernel k = svc == null ? null : svc.proxyKernel();
            if (k == null) { toast("网关服务未运行"); return; }
            boolean now = !k.autoPickEnabled();
            k.setAutoPickEnabled(now);
            paintToggle(c, autoSw, now);
            toast(now ? "已开启：内核起来会自动测速选最快" : "已关闭：只在你手动点选时切节点");
        });
        // 初始值必须读真实配置，不能写死 true —— 否则用户关掉后重进又显示“开”。
        {
            com.wb2hub.app.GatewayService s0 = com.wb2hub.app.GatewayService.getInstance();
            com.wb2hub.app.ProxyKernel k0 = s0 == null ? null : s0.proxyKernel();
            paintToggle(c, autoSw, k0 == null || k0.autoPickEnabled());
        }
        card.addView(autoSw);
        card.addView(Ui.gap(c, Design.GAP_SM));
        card.addView(Ui.micro(c, "关掉后不会自动改你选的节点（免费节点“最快”≠能出图）"));


        // 周期刷新：内核起得比页面渲染慢（要现拉订阅），一次性的 800ms 定时
        // 刷不到“起来之后”的状态，界面就会永远停在「未就绪」。
        // 用 View 自身的 attached 状态做生命周期：离开页面即停，不会泄漏。
        final android.os.Handler ui = new android.os.Handler(android.os.Looper.getMainLooper());
        final Runnable[] tick = new Runnable[1];
        tick[0] = () -> {
            if (card.getWindowToken() == null && card.getParent() == null) return;
            refreshKernelState();
            refreshImageState();
            refreshKernelLogLine();
            pickSubBtn.setText(subBtnLabel());
            pickNodeBtn.setText(nodeBtnLabel());
            ui.postDelayed(tick[0], 1500);
        };
        card.addOnAttachStateChangeListener(new View.OnAttachStateChangeListener() {
            @Override public void onViewAttachedToWindow(View v) { ui.post(tick[0]); }
            @Override public void onViewDetachedFromWindow(View v) { ui.removeCallbacks(tick[0]); }
        });
        return card;
    }

    /** subBtnLabel 订阅按钮文案（显示当前选中的订阅名）。 */
    private String subBtnLabel() {
        com.wb2hub.app.GatewayService svc = com.wb2hub.app.GatewayService.getInstance();
        com.wb2hub.app.ProxyKernel k = svc == null ? null : svc.proxyKernel();
        if (k == null) return "订阅（服务未运行）";
        java.util.List<com.wb2hub.app.ProxyKernel.Sub> list = k.subs();
        if (list.isEmpty()) return "选择订阅（未添加）";
        String cur = k.activeSub();
        for (com.wb2hub.app.ProxyKernel.Sub sb : list) {
            if (sb.url.equals(cur)) return "订阅：" + sb.name;
        }
        return "选择订阅（" + list.size() + "）";
    }

    /** nodeBtnLabel 节点按钮文案（如实显示内核当前在用的节点）。 */
    private String nodeBtnLabel() {
        com.wb2hub.app.GatewayService svc = com.wb2hub.app.GatewayService.getInstance();
        com.wb2hub.app.ProxyKernel k = svc == null ? null : svc.proxyKernel();
        if (k == null) return "选择节点";
        String m = k.manualNode();
        String now = k.activeNode;
        boolean hasNow = now != null && !now.isEmpty();
        // 三种情况分别说清楚，避免“未选节点”这种吓人的空白：
        //   ① 固定了某节点       → 节点：X（已固定）
        //   ② 内核在用一个节点   → 节点：X（内核在用）
        //   ③ 内核还没起来/没选  → 选择节点（内核未就绪）
        if (m != null && !m.isEmpty()) {
            return "节点：" + m + (hasNow ? "（已固定）" : "（已固定·等应用）");
        }
        if (hasNow) {
            return "节点：" + now + "（内核在用）";
        }
        return k.running ? "选择节点" : "选择节点（内核未就绪）";
    }

    /**
     * showSubPicker 弹出「订阅列表」弹窗：选一条应用 / 删除 / 新增。
     *
     * ★ 为什么用弹窗而不是直接铺在卡片里：订阅可以加很多条，平铺会把设置页
     *   撑得很长（每条还要带删除按钮），而用户改订阅是低频操作。弹窗只占一屏、
     *   选择目标明确，卡片里只留一个按钮显示当前值。
     */
    private void showSubPicker(TextView btn) {
        com.wb2hub.app.GatewayService svc = com.wb2hub.app.GatewayService.getInstance();
        com.wb2hub.app.ProxyKernel k = svc == null ? null : svc.proxyKernel();
        if (k == null) { toast("网关服务未运行"); return; }

        LinearLayout box = Ui.column(ctx);
        java.util.List<com.wb2hub.app.ProxyKernel.Sub> list = k.subs();
        String cur = k.activeSub();

        final android.app.Dialog[] holder = new android.app.Dialog[1];

        if (list.isEmpty()) {
            box.addView(Ui.micro(ctx, "还没有订阅。添加一条 Clash 订阅链接即可。"));
        }
        for (com.wb2hub.app.ProxyKernel.Sub sb : list) {
            LinearLayout row = Ui.row(ctx);
            boolean on = sb.url.equals(cur);
            TextView name = Ui.text(ctx, (on ? "● " : "○ ") + sb.name,
                Design.FS_BODY, on ? Design.ACCENT() : Design.TEXT_PRIMARY());
            name.setPadding(Ui.dp(ctx, 10f), Ui.dp(ctx, 10f),
                Ui.dp(ctx, 10f), Ui.dp(ctx, 10f));
            name.setBackground(Ui.solid(on ? Design.ACCENT_SOFT() : Design.GLASS_FILL(),
                Design.RADIUS_PILL, ctx));
            name.setOnClickListener(v -> {
                // 应用：切 activeSub → 重启内核（节点清单按订阅分键，天然跟着变）
                k.setActiveSub(sb.url);
                // ★ 不再 setEnabled(true)（3.63）。
                //
                // 原代码在这里无条件把内核打开，于是「用户关了内核 → 点一下订阅
                // （哪怕只是换条线路）→ 内核又被拉起来」。表现就是
                // 「每次打开都要关一次」—— 真正的写 true 的地方是这里，
                // 不是开关本身的持久化。
                //
                // 订阅只回答「用哪条线路」，不回答「内核要不要开」。
                // 内核没启用时仍可切订阅（配置会存下），由状态行如实提示。
                boolean kernelOn = k.isEnabled();
                if (kernelOn) {
                    ctx.getSharedPreferences("wb2hub_image", Context.MODE_PRIVATE)
                        .edit().putString("proxy", k.proxyUrl()).apply();
                    svc.restartProxyKernel();
                } else {
                    // 内核关着：只落订阅，不碰进程。若图片出口正指着内核端口，
                    // 保持原样即可（内核没起时 proxyUrl 会退回外部 Clash）。
                    ctx.getSharedPreferences("wb2hub_image", Context.MODE_PRIVATE)
                        .edit().putString("proxy", k.proxyUrl()).apply();
                }
                if (holder[0] != null) holder[0].dismiss();
                btn.setText(subBtnLabel());
                toast(kernelOn ? ("已切到「" + sb.name + "」，内核重启中")
                               : ("已切到「" + sb.name + "」（内核当前关闭，启用后生效）"));
                new android.os.Handler(android.os.Looper.getMainLooper()).postDelayed(() -> {
                    refreshKernelState();
                    btn.setText(subBtnLabel());
                }, 2500);
            });
            row.addView(name);
            row.addView(Ui.gap(ctx, Design.GAP_SM));
            TextView del = pillButton(ctx, "删除");
            del.setOnClickListener(v -> {
                k.removeSub(sb.url);
                if (sb.url.equals(k.activeSub())) k.setActiveSub("");
                if (holder[0] != null) holder[0].dismiss();
                toast("已删除；如需生效请重新选一条订阅");
                btn.setText(subBtnLabel());
            });
            row.addView(del);
            box.addView(row);
            box.addView(Ui.gap(ctx, Design.GAP_SM));
        }

        box.addView(Ui.divider(ctx));
        box.addView(Ui.gap(ctx, Design.GAP_SM));
        TextView add = pillButton(ctx, "＋ 添加订阅");
        add.setOnClickListener(v -> {
            if (holder[0] != null) holder[0].dismiss();
            Dialog.promptBig(ctx, "添加订阅", "粘贴 Clash 订阅链接", "", url -> {
                if (url == null || url.trim().isEmpty()) return;
                k.addSub(null, url.trim());
                k.setActiveSub(url.trim());
                // ★ 同样不再 setEnabled(true)（3.63，理由见上方订阅选择处）。
                //   加订阅只是加一条线路，不代表用户想把内核打开。
                boolean kernelOn2 = k.isEnabled();
                ctx.getSharedPreferences("wb2hub_image", Context.MODE_PRIVATE)
                    .edit().putString("proxy", k.proxyUrl()).apply();
                if (kernelOn2) {
                    svc.restartProxyKernel();
                }
                btn.setText(subBtnLabel());
                toast(kernelOn2 ? "已添加并应用，内核重启中"
                                : "已添加（内核当前关闭，启用后生效）");
                new android.os.Handler(android.os.Looper.getMainLooper()).postDelayed(() -> {
                    refreshKernelState();
                    btn.setText(subBtnLabel());
                }, 2500);
            });
        });
        box.addView(add);

        holder[0] = Dialog.custom(ctx, "订阅", box, "关闭", null);
    }

    /**
     * showNodePicker 弹出「节点列表」弹窗。
     *
     * ★ 节点必须按**当前选中的订阅**读取：打开弹窗时先 refreshNodesFor() 现拉
     *   这条订阅（约 0.5~2 秒），拿不到再退回该订阅自己的缓存。绝不共用一份
     *   全局节点表 —— 否则切换订阅后弹窗里会出现别的订阅的节点名，选中也切不过去。
     */
    private void showNodePicker(TextView btn) {
        com.wb2hub.app.GatewayService svc = com.wb2hub.app.GatewayService.getInstance();
        com.wb2hub.app.ProxyKernel k = svc == null ? null : svc.proxyKernel();
        if (k == null) { toast("网关服务未运行"); return; }
        final String sub = k.activeSub();
        if (sub == null || sub.isEmpty()) { toast("先选一条订阅"); return; }

        LinearLayout box = Ui.column(ctx);
        box.addView(Ui.micro(ctx, "正在读取该订阅的节点…"));
        final android.app.Dialog[] holder = new android.app.Dialog[1];
        holder[0] = Dialog.custom(ctx, "节点", box, "关闭", null);

        new Thread(() -> {
            // ★ 优先读**内核里真实生效的节点**（这才是能切过去的那批）；
            //   内核没起或读不到，才退回「现拉订阅 + 解析」的结果。
            java.util.List<String> fromKernel = k.nodesFromKernel();
            // lambda 捕获要求 effectively-final，所以这里用一个新变量接。
            final java.util.List<String> ns = fromKernel.isEmpty()
                ? k.refreshNodesFor(sub) : fromKernel;
            new android.os.Handler(android.os.Looper.getMainLooper()).post(() -> {
                box.removeAllViews();
                if (ns.isEmpty()) {
                    box.addView(Ui.micro(ctx, "这条订阅没有解析到节点（链接失效或格式变了）"));
                    return;
                }
                box.addView(Ui.micro(ctx, "共 " + ns.size() + " 个；点一下即切换并记住"));
                box.addView(Ui.gap(ctx, Design.GAP_SM));
                String manual = k.manualNode();
                String now = k.activeNode;
                for (String n : ns) {
                    boolean isManual = n.equals(manual);
                    boolean isNow = n.equals(now);
                    // 三种状态要分开标：手动选中(●)、内核当前在用、两者皆是。
                    // ★ activeNode 是内存态（App 重启会空），manualNode 存盘；
                    //   所以“手动选了但内核还没应用”是正常中间态，要能看出来。
                    String mark;
                    if (isManual && isNow) mark = "  手动·在用";
                    else if (isManual) mark = "  手动（等内核应用）";
                    else if (isNow) mark = "  在用";
                    else mark = "";
                    String label = (isManual ? "● " : "○ ") + n + mark;
                    TextView chip = Ui.text(ctx, label, Design.FS_SMALL,
                        isManual ? Design.ACCENT() : Design.TEXT_PRIMARY());
                    chip.setPadding(Ui.dp(ctx, 10f), Ui.dp(ctx, 10f),
                        Ui.dp(ctx, 10f), Ui.dp(ctx, 10f));
                    chip.setBackground(Ui.solid(isManual ? Design.ACCENT_SOFT() : Design.GLASS_FILL(),
                        Design.RADIUS_PILL, ctx));
                    chip.setOnClickListener(v -> {
                        if (k.selectNode(n)) {
                            k.setManualNode(n);
                            toast("已切到 " + n);
                            refreshKernelState();
                            btn.setText(nodeBtnLabel());
                            if (holder[0] != null) holder[0].dismiss();
                        } else {
                            // 直接展示内核给的真实原因：旧版对所有失败都报
                            // 「该节点不在当前订阅里」，把「内核没起来」也
                            // 说成节点问题，用户换多少节点都没用。
                            String why = k.lastSelectError == null || k.lastSelectError.isEmpty()
                                ? "未知原因" : k.lastSelectError;
                            toast("切换失败：" + why);
                            if (!k.running) {
                                // 内核没起就顺手拉一次，不用户自己再跑一趟
                                com.wb2hub.app.GatewayService svc2 =
                                    com.wb2hub.app.GatewayService.getInstance();
                                if (svc2 != null) svc2.restartProxyKernel();
                                toast("已触发内核启动，稍后重试");
                            }
                        }
                    });
                    box.addView(chip);
                    box.addView(Ui.gap(ctx, Design.GAP_SM));
                }
            });
        }, "kernel-nodes").start();
    }

    /** kernelState 内置内核状态行（字段，refreshKernelState 填它）。 */
    private TextView kernelState;
    /** kernelLogLine 内核日志路径提示行（出问题时便于取证）。 */
    private TextView kernelLogLine;

    /** pillButton 画一个小按钮（描边药丸）。 */
    private TextView pillButton(Context c, String label) {
        TextView t = Ui.text(c, label, Design.FS_MICRO, Design.TEXT_SECONDARY());
        t.setPadding(Ui.dp(c, 14f), Ui.dp(c, 8f), Ui.dp(c, 14f), Ui.dp(c, 8f));
        t.setGravity(android.view.Gravity.CENTER);
        t.setBackground(Ui.solid(Design.GLASS_FILL(), Design.RADIUS_PILL,
            Design.GLASS_STROKE(), Design.STROKE_HAIR, c));
        return t;
    }

    /**
     * refreshKernelState 刷新内置内核状态行。
     *
     * ★ 分四档而不是两档（就绪/未就绪）：从「进程起来」到「端口可监听」
     *   中间有 1~3 秒要现拉订阅 + 写配置 + 解析。旧版只有两档，就在这段
     *   窗口里把界面染成警告色，看着像坏了 —— 但实际上只是还在启动。
     *   四档：未启用 / 启动中 / 就绪 / 失败（失败要能看出是哪一步）。
     */
    private void refreshKernelState() {
        if (kernelState == null) return;
        com.wb2hub.app.GatewayService svc = com.wb2hub.app.GatewayService.getInstance();
        com.wb2hub.app.ProxyKernel k = svc == null ? null : svc.proxyKernel();
        if (k == null) {
            kernelState.setText("● 网关服务未运行");
            kernelState.setTextColor(Design.WARN());
            return;
        }
        if (!k.isEnabled()) {
            kernelState.setText("○ 已关闭（上方「代理内核」开关）");
            kernelState.setTextColor(Design.TEXT_SECONDARY());
            return;
        }
        if (k.activeSub() == null || k.activeSub().isEmpty()) {
            kernelState.setText("○ 未选订阅 — 点上面「选择订阅」添加");
            kernelState.setTextColor(Design.TEXT_SECONDARY());
            return;
        }
        if (k.running) {
            String node = (k.activeNode == null || k.activeNode.isEmpty()) ? "未选节点" : k.activeNode;
            String ms = k.lastDelayMs > 0 ? (" · " + k.lastDelayMs + "ms") : "";
            String extra = k.speedTesting ? " · 测速中" : "";
            kernelState.setText("● 就绪 · " + k.nodeCount + " 个节点 · " + node + ms + extra);
            kernelState.setTextColor(Design.OK());
            return;
        }
        // 进程活着但接口还没应答 = 正在拉订阅 / 解析配置
        if (k.isProcessAlive()) {
            kernelState.setText("△ 启动中 — 正在拉订阅并解析节点（约 1~3 秒）");
            kernelState.setTextColor(Design.TEXT_SECONDARY());
            return;
        }
        String err = k.lastError == null ? "" : k.lastError;
        kernelState.setText("● 启动失败" + (err.isEmpty() ? "（原因未知，可看内核日志）" : "：" + err));
        kernelState.setTextColor(Design.WARN());
    }

    /** refreshKernelLogLine 把内核日志的实际路径显示出来（便于取证）。 */
    private void refreshKernelLogLine() {
        if (kernelLogLine == null) return;
        com.wb2hub.app.GatewayService svc = com.wb2hub.app.GatewayService.getInstance();
        com.wb2hub.app.ProxyKernel k = svc == null ? null : svc.proxyKernel();
        String p = k == null ? null : k.kernelLogPath();
        if (p == null || p.isEmpty()) {
            kernelLogLine.setText("内核日志：还没生成（内核启动后会有）");
        } else {
            kernelLogLine.setText("内核日志：" + p);
        }
        kernelLogLine.setTextColor(Design.TEXT_TERTIARY());
    }

    /**
     * paintToggle 画一个开关样式的药丸（开=强调色实心，关=描边灰）。
     *
     * 与出口选择药丸的区别：那个是「单选一组」，这个是「二态开关」，
     * 所以文案直接带状态（自动选节点：开/关），不靠颜色单独表达 ——
     * 色盲用户也能读出来。
     */
    private void paintToggle(Context c, TextView t, boolean on) {
        String base = t.getText() == null ? "" : t.getText().toString();
        int p = base.indexOf('：');
        String label = p > 0 ? base.substring(0, p) : base;
        if (label.isEmpty()) label = "自动选节点";
        t.setText(label + "：" + (on ? "开" : "关"));
        t.setTextColor(on ? Design.TEXT_ON_ACCENT() : Design.TEXT_SECONDARY());
        t.setBackground(on
            ? Ui.solid(Design.ACCENT(), Design.RADIUS_PILL, c)
            : Ui.solid(Design.GLASS_FILL(), Design.RADIUS_PILL, Design.GLASS_STROKE(),
                Design.STROKE_HAIR, c));
    }

    /** paintImageChip 画一个出口选择药丸（选中=实心强调色）。 */
    private void paintImageChip(Context c, TextView t, boolean on) {
        t.setTextColor(on ? Design.TEXT_ON_ACCENT() : Design.TEXT_SECONDARY());
        t.setBackground(on
            ? Ui.solid(Design.ACCENT(), Design.RADIUS_PILL, c)
            : Ui.solid(Design.GLASS_FILL(), Design.RADIUS_PILL, Design.GLASS_STROKE(),
                Design.STROKE_HAIR, c));
    }

    /**
     * refreshImageState 刷新图片上游状态行。
     *
     * ★ 不再把代理地址原样写在状态里：以前显示「未就绪 · 经 http://127.0.0.1:17910」，
     *   用户看到的是「未就绪」和一个看不懂的端口，反而不知道哪里坏了。
     *   现在按「起作用的那件事」分层描述：上游进程 → 出网通道。
     */
    private void refreshImageState() {
        if (imageState == null) return;
        com.wb2hub.app.GatewayService svc = com.wb2hub.app.GatewayService.getInstance();
        if (svc == null) {
            imageState.setText("● 网关服务未运行");
            imageState.setTextColor(Design.WARN());
            return;
        }
        com.wb2hub.app.ImageUpstream u = svc.imageUpstream();
        if (u == null) {
            imageState.setText("● 图片上游未接线");
            imageState.setTextColor(Design.WARN());
            return;
        }
        // 出网通道：内置内核时看内核是否就绪，外部/直连时看配置的地址
        String proxy = u.proxyUrl();
        com.wb2hub.app.ProxyKernel k = svc.proxyKernel();
        boolean viaKernel = k != null && k.isEnabled()
            && proxy != null && proxy.contains(String.valueOf(com.wb2hub.app.ProxyKernel.MIXED_PORT));
        String chan;
        boolean chanOk;
        if (viaKernel) {
            chanOk = k.running;
            chan = chanOk ? "内置内核" : "内置内核（未就绪）";
        } else if (proxy == null || proxy.isEmpty()) {
            chanOk = true;
            chan = "直连";
        } else {
            chanOk = true;
            chan = "经 " + proxy;
        }

        if (u.running && chanOk) {
            imageState.setText("● 可以生图 · " + chan);
            imageState.setTextColor(Design.OK());
            return;
        }
        if (!u.running) {
            String err = u.lastError == null ? "" : u.lastError;
            imageState.setText(err.isEmpty()
                ? "△ 上游启动中…"
                : "● 上游未启动：" + err);
            imageState.setTextColor(err.isEmpty() ? Design.TEXT_SECONDARY() : Design.WARN());
            return;
        }
        // 上游好了但出网通道没通：这是最容易被误读成“上游坏了”的情况
        imageState.setText("△ 上游就绪，但" + chan + " — 先让内核就绪");
        imageState.setTextColor(Design.TEXT_SECONDARY());
    }

    private View keepAliveCard(Context c) {
        LinearLayout card = Ui.card(c);

        keepAliveState = Ui.text(c, "读取中…", Design.FS_SMALL, Design.TEXT_SECONDARY());
        keepAliveState.setLineSpacing(Ui.dp(c, 3f), 1f);
        card.addView(keepAliveState);
        card.addView(Ui.gap(c, Design.GAP));

        TextView hint = Ui.micro(c, "熄屏后仍要能跑完请求，需要两件事：应用被允许持有唤醒锁（自动），"
            + "以及系统不限制它的后台活动。后者需在系统设置里授权。\n\n"
            + "⚠️ 部分国产 ROM（HarmonyOS / HyperOS / ColorOS 等）即使豁免了电池优化，"
            + "仍需在「自启动管理」或「后台运行」里单独放行本应用，否则熄屏后依然会被冻结。");
        hint.setLineSpacing(Ui.dp(c, 3f), 1f);
        hint.setPadding(0, 0, 0, Ui.dp(c, Design.GAP_SM));
        card.addView(hint);

        LinearLayout row = Ui.row(c);
        TextView btn = Ui.text(c, "申请电池优化豁免", Design.FS_SMALL, Design.TEXT_ON_ACCENT());
        Ui.asPrimaryButton(c, btn);
        btn.setOnClickListener(v -> requestBatteryExemption());
        row.addView(btn);
        row.addView(Ui.gap(c, Design.GAP_SM));

        TextView refresh = Ui.text(c, "刷新", Design.FS_SMALL, Design.ACCENT());
        Ui.asGhostButton(c, refresh);
        refresh.setOnClickListener(v -> refreshKeepAlive());
 row.addView(refresh);
 card.addView(row);

 // ──无障碍保活（3.43）────────────────────────────────────────
 //
 //不是"可调参数"，而是**需要用户去系统里开启**的一次性动作，且随时可能被关掉，
 //所以这里要显示当前状态 +一键跳转 +刷新。
 //
 //原理：无障碍服务由 system_server持有 bind连接 →进程 importance从
 //cached（adj≈200）升到 bound档，并豁免 App Freezer；被杀后系统会自动重绑。
 card.addView(Ui.gap(c, Design.GAP_LG));
 card.addView(Ui.heading(c, "无障碍保活"));
 card.addView(Ui.gap(c, Design.GAP_SM));
 pageCtx = c;
 a11yState = Ui.micro(c, "");
 card.addView(a11yState);
 card.addView(Ui.gap(c, Design.GAP_SM));
 TextView a11yHint = Ui.micro(c, "开启后进程由系统持有绑定：后台优先级提升、不会被冻结，"
 + "被杀后系统会自动重新拉起。\n"
 + "本服务**不读取屏幕内容**（canRetrieveWindowContent=false，事件回调为空实现）。");
 a11yHint.setLineSpacing(Ui.dp(c,3f),1f);
 card.addView(a11yHint);
 card.addView(Ui.gap(c, Design.GAP_SM));
 LinearLayout a11yRow = Ui.row(c);
 TextView a11yBtn = Ui.text(c, "去开启 /管理", Design.FS_SMALL, Design.ACCENT());
 Ui.asGhostButton(c, a11yBtn);
 a11yBtn.setOnClickListener(v -> openAccessibilitySettings(c));
 a11yRow.addView(a11yBtn);
 a11yRow.addView(Ui.gap(c, Design.GAP_SM));
 TextView a11yRefresh = Ui.text(c, "刷新", Design.FS_SMALL, Design.TEXT_SECONDARY());
 Ui.asGhostButton(c, a11yRefresh);
 a11yRefresh.setOnClickListener(v -> refreshA11yState(c));
 a11yRow.addView(a11yRefresh);
 card.addView(a11yRow);
 refreshA11yState(c);

 return card;
 }

 /** refreshA11yState读系统设置里的"已启用无障碍服务"，判断本应用的服务是否在列。 */
 private void refreshA11yState(Context c) {
 if (a11yState == null) return;
 boolean on = isAccessibilityEnabled(c);
 a11yState.setText(on
 ? "状态：已开启 ✅（系统持有绑定）"
 : "状态：未开启 ⚠️（当前为普通后台进程，可能被冻结/清理）");
 a11yState.setTextColor(on ? Design.OK() : Design.WARN());
 }

 /** isAccessibilityEnabled当前是否启用了本应用的保活服务。 */
 private boolean isAccessibilityEnabled(Context c) {
 try {
 String s = android.provider.Settings.Secure.getString(
 c.getContentResolver(),
 android.provider.Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES);
 if (s == null) return false;
 String me = c.getPackageName() + "/" + c.getPackageName() + ".WbAccessibilityService";
 String meShort = c.getPackageName() + "/.WbAccessibilityService";
 return s.contains(me) || s.contains(meShort);
 } catch (Exception e) {
 return false;
 }
 }

 /** openAccessibilitySettings跳到系统无障碍设置页（应用自己无权开关该服务）。 */
 private void openAccessibilitySettings(Context c) {
 try {
 android.content.Intent it = new android.content.Intent(
 android.provider.Settings.ACTION_ACCESSIBILITY_SETTINGS);
 it.addFlags(android.content.Intent.FLAG_ACTIVITY_NEW_TASK);
 c.startActivity(it);
 } catch (Exception e) {
 toast("无法打开无障碍设置：" + e.getMessage());
 }
 }

    /** refreshKeepAlive 刷新保活状态（读 GatewayService 的实时字段，不走网络）。 */
    private void refreshKeepAlive() {
        if (keepAliveState == null) return;
        GatewayService svc = GatewayService.getInstance();
        if (svc == null) {
            keepAliveState.setText("服务未启动 —— 网关当前不在后台运行");
            keepAliveState.setTextColor(Design.WARN());
            return;
        }
        boolean exempt = svc.isIgnoringBatteryOptimizations();
        StringBuilder b = new StringBuilder();
        b.append("前台服务：").append(svc.foregroundOk ? "正常" : "❌ 未进入（会被较早回收）").append('\n');
        b.append("唤醒锁：").append(svc.wakeHeld ? "已持有（有请求在跑）" : "未持有（空闲，省电）")
         .append('\n');
        b.append("在途请求：").append(svc.gatewayInFlight).append('\n');
        b.append("电池优化豁免：").append(exempt ? "已授予 ✅" : "未授予 ⚠️ 熄屏后可能被限制");
        keepAliveState.setText(b.toString());
        keepAliveState.setTextColor(exempt ? Design.TEXT_SECONDARY() : Design.WARN());
    }

    /** requestBatteryExemption 跳系统界面申请豁免；回来后自动刷新状态。 */
    private void requestBatteryExemption() {
        GatewayService svc = GatewayService.getInstance();
        if (svc == null) {
            Dialog.info(ctx, "服务未启动",
                "网关前台服务尚未运行，无法申请豁免。\n\n请先在「设置」页点「重启网关」。");
            return;
        }
        if (svc.isIgnoringBatteryOptimizations()) {
            Dialog.info(ctx, "已豁免",
                "本应用已在电池优化白名单中，无需重复申请。\n\n"
                    + "若熄屏后仍被冻结，请到系统的「自启动管理」/「后台运行」里放行本应用。");
            return;
        }
        boolean ok = svc.requestIgnoreBatteryOptimizations();
        if (!ok) {
            Dialog.info(ctx, "无法自动跳转",
                "这台设备没有响应电池优化设置界面。\n\n"
                    + "请手动到「设置 → 应用 → WB2Hub → 电池」里选择「无限制 / 不优化」。");
            return;
        }
        // 系统弹窗是异步的：立刻读状态还是"未授予"，等一会儿再刷新才准。
        tick(this::refreshKeepAlive, 1500);
    }

    // ── 安全卡 ──────────────────────────────────────────────────────────────

    private View securityCard(Context c) {
        LinearLayout card = Ui.card(c);
        LinearLayout head = Ui.row(c);
        head.addView(Ui.heading(c, "API 密钥"));
        head.addView(Ui.spacer(c));
        head.addView(Ui.badge(c, "Bearer 鉴权", Design.WARN()));
        card.addView(head);

        TextView hint = Ui.micro(c, "调用 /v1/* 与 /admin/* 都需要此密钥。"
            + "轮换后旧密钥立即失效，面板会自动使用新密钥。");
        hint.setPadding(0, Ui.dp(c, 4f), 0, Ui.dp(c, Design.GAP_SM));
        card.addView(hint);

        keyView = Ui.text(c, "—", Design.FS_SMALL, Design.TEXT_PRIMARY());
        keyView.setTypeface(Typeface.MONOSPACE);
        keyView.setTextIsSelectable(true);
        keyView.setBackground(Ui.solid(Design.FIELD_BG(), 12f, c));
        keyView.setPadding(Ui.dp(c, 12f), Ui.dp(c, 11f), Ui.dp(c, 12f), Ui.dp(c, 11f));
        keyView.setOnClickListener(v -> copy(keyView.getText().toString()));
        card.addView(keyView);
        card.addView(Ui.gap(c, Design.GAP));

        LinearLayout row = Ui.row(c);
        TextView rotate = Ui.text(c, "轮换密钥", Design.FS_SMALL, Design.TEXT_ON_ACCENT());
        rotate.setBackground(Ui.solid(Design.DANGER(), Design.RADIUS_INPUT, c));
        rotate.setPadding(Ui.dp(c, 14f), Ui.dp(c, 11f), Ui.dp(c, 14f), Ui.dp(c, 11f));
        rotate.setGravity(Gravity.CENTER);
        rotate.setOnClickListener(v -> confirmRotate());
        row.addView(rotate);
        row.addView(Ui.gap(c, Design.GAP_SM));

        TextView reveal = Ui.text(c, "显示完整密钥", Design.FS_SMALL, Design.ACCENT());
        Ui.asGhostButton(c, reveal);
        reveal.setOnClickListener(v -> revealKey());
        row.addView(reveal);
        card.addView(row);

        return card;
    }

    private void confirmRotate() {
        Dialog.confirm(ctx, "轮换 API 密钥",
            "将立即生成新密钥并写入配置文件，旧密钥失效。\n\n"
                + "已经用旧密钥配置好的客户端（电脑上的 IDE、其他 App）需要同步更新，"
                + "否则会收到 401。",
            "轮换", true, yes -> {
                if (!yes) return;
                Bg.run(host, "rotate", () -> api.shareRotate(), (d, err) -> {
                    if (err != null) {
                        Dialog.info(ctx, "轮换失败", DashboardPage.messageOf(err));
                        return;
                    }
                    String nk = Json.str(d, "api_key", "");
                    boolean persisted = Json.bool(d, "persisted", false);
                    keyView.setText(nk.isEmpty() ? "（服务端未返回新密钥）" : nk);
                    String msg = Json.str(d, "message", "");
                    Dialog.info(ctx, "已轮换",
                        "新密钥：\n" + nk + "\n\n"
                            + (persisted ? "已持久化到配置文件，重启后依然有效。"
                                         : "未持久化：重启网关会回到旧密钥。"
                                             + (msg.isEmpty() ? "" : "\n" + msg)));
                });
            });
    }

    private void revealKey() {
        // 服务端只给掩码，完整值只有本机客户端知道 → 直接从本地存储读，
        // 不新增"取回明文密钥"的服务端端点（那种端点本身就是攻击面）。
        String k = api.apiKey();
        Dialog.info(ctx, "完整密钥", k
            + "\n\n（此值保存在本机应用私有存储中。长时间不用或怀疑泄露时建议轮换。）");
    }

    // ── 配置卡 ──────────────────────────────────────────────────────────────

    private View configCard(Context c) {
        LinearLayout card = Ui.card(c);

        card.addView(Ui.micro(c, "监听地址（改后需重启网关生效）"));
        LinearLayout row = Ui.row(c);
        row.setPadding(0, Ui.dp(c, 6f), 0, Ui.dp(c, Design.GAP));
        listenBox = new EditText(c);
        listenBox.setSingleLine(true);
        listenBox.setTextSize(Design.FS_SMALL);
        listenBox.setTextColor(Design.TEXT_PRIMARY());
        listenBox.setHintTextColor(Design.TEXT_TERTIARY());
        listenBox.setHint("0.0.0.0:" + api.port());
        listenBox.setBackground(Ui.solid(Design.GLASS_FILL(), Design.RADIUS_INPUT,
            Design.GLASS_STROKE(), Design.STROKE_HAIR, c));
        listenBox.setPadding(Ui.dp(c, 13f), Ui.dp(c, 10f), Ui.dp(c, 13f), Ui.dp(c, 10f));
        row.addView(listenBox, Ui.lpw(1f));
        row.addView(Ui.gap(c, Design.GAP_SM));
        TextView save = Ui.text(c, "保存", Design.FS_SMALL, Design.TEXT_ON_ACCENT());
        Ui.asPrimaryButton(c, save);
        save.setOnClickListener(v -> saveListen());
        row.addView(save);
        card.addView(row);

        LinearLayout quick = Ui.row(c);
        quick.setPadding(0, 0, 0, Ui.dp(c, Design.GAP));
        quick.addView(quickListen(c, "仅本机", "127.0.0.1:" + api.port()));
        quick.addView(Ui.gap(c, 6f));
        quick.addView(quickListen(c, "局域网可访问", "0.0.0.0:" + api.port()));
        card.addView(quick);

        configBox = Ui.column(c);
        card.addView(configBox);

        // ★ 2.69：本卡现在建在「高级设置」页，而配置数据是设置页 onEnter 时拉取并
        //   交给 renderConfig 的 —— 若数据先于本卡到达，renderConfig 会因 configBox
        //   还是 null 而只暂存 lastConfig（见其守卫）。这里在构建完成后立刻用暂存数据
        //   回填一次，避免"进高级页看到空配置、必须手点重新读取"。
        if (lastConfig != null) renderConfig(lastConfig);

        TextView reload = Ui.text(c, "重新读取配置", Design.FS_MICRO, Design.ACCENT());
        Ui.asGhostButton(c, reload);
        reload.setOnClickListener(v -> load(true));
        LinearLayout rrow = Ui.row(c);
        rrow.addView(reload);
        rrow.setPadding(0, Ui.dp(c, Design.GAP_SM), 0, 0);
        card.addView(rrow);

        return card;
    }

    private TextView quickListen(Context c, String label, final String value) {
        TextView t = Ui.text(c, label, Design.FS_MICRO, Design.TEXT_SECONDARY());
        t.setPadding(Ui.dp(c, 10f), Ui.dp(c, 6f), Ui.dp(c, 10f), Ui.dp(c, 6f));
        t.setBackground(Ui.solid(Design.GLASS_FILL(), Design.RADIUS_PILL,
            Design.GLASS_STROKE(), Design.STROKE_HAIR, c));
        t.setOnClickListener(v -> listenBox.setText(value));
        return t;
    }

    private void saveListen() {
        final String listen = listenBox.getText().toString().trim();
        if (listen.isEmpty()) {
            toast("请输入监听地址");
            return;
        }
        // 只做格式预检：真正的合法性由网关判定（端口范围、地址语法）。
        if (!listen.contains(":")) {
            toast("格式应形如 0.0.0.0:7863（含端口）");
            return;
        }
        Bg.run(host, "saveListen", () -> api.configSave(
            Json.object(Json.kv("listen", listen))), (d, err) -> {
            if (err != null) {
                Dialog.info(ctx, "保存失败", DashboardPage.messageOf(err));
                return;
            }
            // 端口必须跟着同步到本地。
            //
            // 面板所有请求走 GatewayApi.port()（读 SharedPreferences），而监听地址
            // 是网关读 config.json 决定的 —— 两个独立真相来源。不同步的话，用户把
            // 端口从 7863 改成 9000、重启网关后，网关在 9000 上好好服务，而面板仍
            // 打 7863，表现为「整个面板失联 + 顶栏红点」，看起来像网关挂了。
            syncLocalPort(listen);
            Dialog.confirm(ctx, "已保存",
                "监听地址已写入配置文件，需要重启网关才会生效。\n\n现在重启吗？",
                "重启", false, yes -> {
                    if (yes) confirmRestartNow();
                });
            load(false);
        });
    }

    /** syncLocalPort 把 "host:port" 里的端口同步到 SharedPreferences。解析不出则不动。 */
    private void syncLocalPort(String listen) {
        int colon = listen.lastIndexOf(':');
        if (colon < 0) return;
        try {
            int p = Integer.parseInt(listen.substring(colon + 1).trim());
            if (p > 0 && p < 65536) api.setPort(p);
        } catch (NumberFormatException ignored) {
            // 端口不是数字：让网关去报错，本地保持原值。
        }
    }

    private void confirmRestartNow() {
        Bg.run(host, "restart", () -> api.gatewayRestart(), (d, err) -> {
            if (err != null) {
                Dialog.info(ctx, "重启请求失败", DashboardPage.messageOf(err));
                return;
            }
            toast("重启中，约 3 秒后恢复");
            tick(() -> load(false), 4000);
        });
    }

    // ── 登录浏览器卡 ────────────────────────────────────────────────────────

    /**
     * browserCard 授权链接用哪个浏览器打开（2.45 重做：交给系统选择器）。
     *
     * 为什么改成"引导用户用系统弹框"而不是自绘列表：
     * 自绘列表无法可靠判定"这是不是浏览器" —— 按 MIME 查询会漏掉 Via/Firefox
     * （它们声明 text/plain）又混入荣耀文档/Operit AI（它们也声明 text/html）。
     * 系统 chooser 由系统按"能否处理该 URL"筛选，UI 原生，且支持勾「始终」永久记住。
     */
    private View browserCard(Context c) {
        LinearLayout card = Ui.card(c);
        LinearLayout head = Ui.row(c);
        head.addView(Ui.heading(c, "授权用哪个浏览器"));
        head.addView(Ui.spacer(c));
        head.addView(Ui.badge(c, "登录跳转", Design.INFO()));
        card.addView(head);

        TextView hint = Ui.text(c,
            "登录时需要一个浏览器打开授权页。点下方按钮会弹出系统的「打开方式」列表，"
                + "选一个并勾选「始终」——之后所有登录都会直接用这个浏览器，不再每次询问。\n\n"
                + "（若已用「始终」定过默认，直接点按钮就会用它打开。）",
            Design.FS_SMALL, Design.TEXT_SECONDARY());
        hint.setLineSpacing(Ui.dp(c, 4f), 1f);
        hint.setPadding(0, Ui.dp(c, Design.GAP_SM), 0, Ui.dp(c, Design.GAP));
        card.addView(hint);

        final TextView cur = Ui.text(c, "当前：" + Browser.labelFor(c, Browser.current(c)),
            Design.FS_SMALL, Design.TEXT_PRIMARY());
        cur.setBackground(Ui.solid(Design.FIELD_BG(), 12f, c));
        cur.setPadding(Ui.dp(c, 12f), Ui.dp(c, 11f), Ui.dp(c, 12f), Ui.dp(c, 11f));
        card.addView(cur);
        card.addView(Ui.gap(c, Design.GAP));

        LinearLayout row = Ui.row(c);
        // 「重新选择浏览器」：清掉当前偏好，下次登录会重新弹自绘选择器让用户选。
        // ★ 不在此处同步枚举候选（O(n) IPC 会卡主线程）——选择器由登录流程懒触发。
        TextView pick = Ui.text(c, "重新选择浏览器", Design.FS_MICRO, Design.TEXT_ON_ACCENT());
        Ui.asPrimaryButton(c, pick);
        pick.setOnClickListener(v -> {
            Browser.setChoice(c, Browser.DEFAULT);   // 清偏好 → 下次登录重新询问
            cur.setText("当前：" + Browser.labelFor(c, Browser.current(c)));
            Dialog.info(c, "已重置", "下次登录时会重新弹出浏览器选择。");
        });
        row.addView(pick);
        row.addView(Ui.gap(c, Design.GAP_SM));
        // 直接用系统浏览器打开一个测试页（验证当前默认浏览器能用）。
        TextView test = Ui.text(c, "测试打开", Design.FS_MICRO, Design.TEXT_SECONDARY());
        Ui.asGhostButton(c, test);
        test.setOnClickListener(v -> {
            if (!Browser.open(c, "https://example.com")) {
                Dialog.info(c, "打不开", "系统里没有可处理网页的应用。");
            }
        });
        row.addView(test);
        row.addView(Ui.spacer(c));
        card.addView(row);

        return card;
    }

    // ── 关于卡 ──────────────────────────────────────────────────────────────

    /**
     * aboutCard 应用简介。
     *
     * ★ 内容纪律：这里列的每一项都必须是**当前真的能用**的。曾经有过
     *   「内网穿透（frps）」和「附加密钥」两条，随着功能下线留在文案里，
     *   用户会照着自己配、配不通再回来问 —— 比不写更糟。所以每次发版前
     *   要能对每一条说出「哪个页面能用到它」。
     *
     * 顺序按新人真正会问的来：这是什么 → 能干什么 → 支持哪些上游
     * → 怎么接进来 → 常见卡点。
     */
    private View aboutCard(Context c) {
        LinearLayout card = Ui.card(c);
        LinearLayout head = Ui.row(c);
        head.addView(Ui.heading(c, "WB2Hub"));
        head.addView(Ui.spacer(c));
        // 注：这里不放版本号 —— 面板顶部的网关卡已显示"版本 v…"（那是**网关**版本，
        // 与 APK 自身版本不是一个东西），此处再硬编码一个反而容易过期、也易被误读。
        head.addView(Ui.badge(c, "本机反代", Design.ACCENT()));
        card.addView(head);

        // ① 一句话定位。
        TextView one = Ui.text(c,
            "跑在手机上的 OpenAI 兼容网关：把多个上游账号池合成**一个** API 地址，"
                + "任何支持自定义 base_url 的客户端（IDE 插件 / 聊天 App / 脚本）都能直接用。",
            Design.FS_SMALL, Design.TEXT_PRIMARY());
        one.setLineSpacing(Ui.dp(c, 4f), 1f);
        one.setPadding(0, Ui.dp(c, 6f), 0, Ui.dp(c, Design.GAP_SM));
        card.addView(one);

        // ② 能力清单（每条都能指到具体页面）。
        card.addView(section(c, "能做什么"));
        card.addView(bullet(c, "多账号池", "同域多号加权选号，单号故障自动换号，不掉线"));
        card.addView(bullet(c, "会话粘性", "同一会话固定复用同一个号，避免多轮对话上下文漂移"));
        card.addView(bullet(c, "熔断冷却", "失败达阈值自动冷却/降权，到期自动恢复，不用手工摘号"));
        card.addView(bullet(c, "用量统计", "按天/周累计 token、缓存率、活跃热力与活跃时段"));
        card.addView(bullet(c, "图片生成", "反代 ChatGPT 网页版额度出图，客户端用标准 OpenAI 图片接口即可"));
        card.addView(bullet(c, "内置代理内核", "自带代理内核，填一条订阅就能连上 chatgpt，不用另装 Clash"));

        // ③ 上游域（按真实前缀列，前缀就是请求里要写的）。
        card.addView(section(c, "支持的上游域"));
        TextView realms = Ui.text(c,
            "CodeBuddy（cn:，国内）·  WorkBuddy（global:，国际）·  CodeArts（codearts:）·  "
                + "Trae（trae:）·  Qoder（qoder: / qoder-intl:）·  MiniMax（minimax:）·  "
                + "MonkeyCode（monkeycode: / monkeycode-intl:）·  图片（gpt-image-1）",
            Design.FS_SMALL, Design.TEXT_SECONDARY());
        realms.setLineSpacing(Ui.dp(c, 3f), 1f);
        card.addView(realms);

        // ④ 接入方式（能照抄）。
        card.addView(section(c, "怎么接进来"));
        TextView howto = Ui.text(c,
            "1. 在「账号」页添加账号（浏览器登录的走登录向导；"
                + "CodeArts 放 AK/SK 到 files/auths/）。\n"
                + "2. 客户端里把 base_url 填成本机网关地址，模型名带域前缀。\n"
                + "3. 要出图就再填一条图片上游的 token（见「图片生成」卡）。",
            Design.FS_SMALL, Design.TEXT_SECONDARY());
        howto.setLineSpacing(Ui.dp(c, 4f), 1f);
        card.addView(howto);

        TextView curl = Ui.text(c,
            "curl " + api.baseUrl() + "/v1/chat/completions \\\n"
                + "  -H \"Authorization: Bearer <密钥>\" \\\n"
                + "  -d '{\"model\":\"cn:deepseek-v4.1-flash\",\"messages\":[{\"role\":\"user\","
                + "\"content\":\"hi\"}]}'",
            Design.FS_MICRO, Design.TEXT_PRIMARY());
        curl.setTypeface(android.graphics.Typeface.MONOSPACE);
        curl.setTextIsSelectable(true);
        curl.setBackground(Ui.solid(Design.CODE_BG(), Design.RADIUS_INPUT, c));
        curl.setPadding(Ui.dp(c, 10f), Ui.dp(c, 10f), Ui.dp(c, 10f), Ui.dp(c, 10f));
        LinearLayout curlWrap = Ui.column(c);
        curlWrap.setPadding(0, Ui.dp(c, Design.GAP_XS), 0, 0);
        curlWrap.addView(curl);
        card.addView(curlWrap);

        // ⑤ 常见卡点。
        card.addView(section(c, "常见问题"));
        card.addView(faq(c, "账号池是空的怎么办？",
            "到「账号」页点「＋ 添加账号」，按平台选对应的登录方式。"
                + "CodeArts 需要 AK/SK，凭据文件放入应用的 files/auths/ 后网关自动加载。"));
        card.addView(faq(c, "为什么日志里看不到我的请求？",
            "「调试」页的日志流按频道分类，「对话」频道只收 chat 相关行。"
                + "若网关刚重启，日志环是空的，需要重新产生日志。"));
        card.addView(faq(c, "熄屏后还能用吗？",
            "网关跑在前台服务里、持有唤醒锁，正常熄屏不受影响。"
                + "但部分国产 ROM 需额外放行「自启动/后台运行」，见「后台保活」卡。"));
        card.addView(Ui.gap(c, Design.GAP_SM));

        LinearLayout links = Ui.row(c);
        TextView src2 = Ui.text(c, "查看使用说明", Design.FS_MICRO, Design.ACCENT());
        Ui.asGhostButton(c, src2);
        src2.setOnClickListener(v -> showReadme());
        links.addView(src2);
        links.addView(Ui.gap(c, Design.GAP_SM));
        TextView upd = Ui.text(c, "检查网关版本", Design.FS_MICRO, Design.ACCENT());
        Ui.asGhostButton(c, upd);
        upd.setOnClickListener(v -> checkVersion());
        links.addView(upd);
        card.addView(links);
        return card;
    }

    /** section 卡内小节标题（比 Ui.section 更紧凑，用于简介卡内部）。 */
    private View section(Context c, String s) {
        TextView t = Ui.text(c, s, Design.FS_SMALL, Design.TEXT_PRIMARY());
        t.setTypeface(android.graphics.Typeface.create(
            android.graphics.Typeface.DEFAULT, android.graphics.Typeface.BOLD));
        t.setPadding(0, Ui.dp(c, Design.GAP), 0, Ui.dp(c, Design.GAP_XS));
        return t;
    }

    /** bullet 简介卡里的一行"粗标题 + 说明"。 */
    private View bullet(Context c, String title, String desc) {
        LinearLayout row = Ui.row(c);
        row.setGravity(Gravity.TOP);
        View dot = new View(c);
        dot.setBackground(Ui.solid(Design.ACCENT(), Design.RADIUS_PILL, c));
        LinearLayout.LayoutParams dp = Ui.lp(Ui.dp(c, 5f), Ui.dp(c, 5f));
        dp.topMargin = Ui.dp(c, 7f);
        row.addView(dot, dp);
        row.addView(Ui.gap(c, Design.GAP_SM));
        TextView t = Ui.text(c, title + "  ", Design.FS_SMALL, Design.TEXT_PRIMARY());
        t.setTypeface(android.graphics.Typeface.create(
            android.graphics.Typeface.DEFAULT, android.graphics.Typeface.BOLD));
        TextView d = Ui.text(c, desc, Design.FS_SMALL, Design.TEXT_SECONDARY());
        LinearLayout wrap = Ui.row(c);
        wrap.addView(t);
        wrap.addView(d);
        row.addView(wrap, Ui.lpw(1f));
        LinearLayout box = Ui.column(c);
        box.setPadding(0, Ui.dp(c, 2f), 0, Ui.dp(c, 2f));
        box.addView(row);
        return box;
    }

    private View faq(Context c, String q, String a) {
        LinearLayout box = Ui.column(c);
        box.setPadding(0, Ui.dp(c, Design.GAP_SM), 0, 0);
        TextView qt = Ui.text(c, q, Design.FS_SMALL, Design.TEXT_PRIMARY());
        box.addView(qt);
        TextView at = Ui.micro(c, a);
        at.setLineSpacing(Ui.dp(c, 3f), 1f);
        at.setPadding(0, Ui.dp(c, 3f), 0, 0);
        box.addView(at);
        return box;
    }

    private void showReadme() {
        // 说明文档随 APK 打包在 assets，但免 Gradle 链下 assets 打包需额外处理；
        // 这里直接展示内置要点（与 assets 内容保持一致），避免因缺文件而失败。
        Dialog.info(ctx, "快速上手", README);
    }

    private static final String README =
        "1. 添加账号\n"
        + "   · 「账号」页 → ＋ 添加账号 → 选择 CodeBuddy / WorkBuddy / Trae / Qoder → 浏览器授权\n"
        + "   · CodeArts 用 AK/SK（放入 files/auths/，5 秒内自动热加载）\n\n"
        + "2. 验证链路\n"
        + "   · 「调试」页 → 发送请求，能收到回复即网关正常\n\n"
        + "3. 日常运维\n"
        + "   · 「任务」页 → 签到 / 保活 / 活跃，可放心切后台，回来能看到结果\n"
        + "   · 「账号」页长按卡片可停用、复活、移除单个账号\n\n"
        + "4. 对外提供服务\n"
        + "   · 「设置」页把监听地址改为 0.0.0.0:" + GatewayApi.DEFAULT_PORT + "\n"
        + "   · 重启网关 → 「总览」页接入地址卡给出局域网地址与密钥\n\n"
        + "5. 调用方式（OpenAI 兼容）\n"
        + "   · POST http://<地址>/v1/chat/completions\n"
        + "   · Header: Authorization: Bearer <密钥>\n"
        + "   · 模型前缀：cn: / global: / codearts: / trae: / qoder: / minimax:";

    private void checkVersion() {
        Bg.run(host, "version", () -> api.overview(), (d, err) -> {
            if (err != null) {
                Dialog.info(ctx, "无法读取", DashboardPage.messageOf(err));
                return;
            }
            Dialog.info(ctx, "网关版本", "版本：" + Json.str(d, "version", "?")
                + "\n服务标识：" + Json.str(d, "service", "?")
                + "\n已运行：" + DashboardPage.humanDuration(Json.num(d, "uptime_sec", 0)));
        });
    }

    // ── 生命周期 ────────────────────────────────────────────────────────────

    @Override
    public void onEnter() {
        // 进页时刷新图片上游状态（它在后台由探针线程维持，这里只读快照）
        refreshImageState();
        load(false);
        refreshKeepAlive();
    }

    @Override
    public void onLeave() {
        stopAll();
    }

    // ── 高级设置（2.69 拆分出来的部分）─────────────────────────────────────

    /**
     * buildAdvancedContent 构建「高级设置」页的全部内容。
     *
     * ★ 只构建、**不挂到设置页自己的树上**：构建完成后内容暂存在 advContent 里，
     * 由 AdvancedSettingsPage 调 attachAdvancedTo(box) 接管。这样设置页与高级页
     * 任一时刻只有一个是它的父级，不会出现 "child already has a parent"。
     *
     * 首次 attach 时挂上"设置页入口"按钮 —— 放在高级页**顶部**（高级 → 返回设置
     * 是比 设置 → 高级 更常见的回头路径，按钮放顶部不用滚到底）。
     */
    private View buildAdvancedContent(Context c) {
        LinearLayout col = Ui.column(c);
        col.setPadding(0, 0, 0, 0);

        TextView back = Ui.text(c, "← 返回设置", Design.FS_SMALL, Design.ACCENT());
        Ui.asGhostButton(c, back);
        back.setOnClickListener(v -> main.openSettings());
        LinearLayout backRow = Ui.row(c);
        backRow.addView(back);
        col.addView(backRow);
        col.addView(Ui.gap(c, Design.GAP));

        // ★ 2.72：分区标签（眉毛）已删除，理由见 SettingsPage.build 的注释。
        col.addView(configCard(c));
        col.addView(Ui.gap(c, Design.GAP));

        col.addView(browserCard(c));
        col.addView(Ui.gap(c, Design.GAP));

        col.addView(rotateCard(c));
        col.addView(Ui.gap(c, Design.GAP));
        col.addView(quotaCard(c));
        col.addView(Ui.gap(c, Design.GAP));

        col.addView(Ui.gap(c, Design.GAP));

        col.addView(Ui.gap(c, Design.GAP));

        // 高级页也放外观，避免"外观"在两个地方各有一半入口造成困惑（见设置页摘要卡）。
        col.addView(appearanceCard(c));
        return col;
    }

    /** advContent 构建好的高级内容（挂在高级设置页下）。 */
    private View advContent;

    /** attachAdvancedTo 由 AdvancedSettingsPage 调用：把高级内容挂到它的容器上。 */
    public void attachAdvancedTo(LinearLayout box) {
        if (advContent == null) {
            advContent = buildAdvancedContent(ctx);
        }
        if (advContent.getParent() != null) {
            ((android.view.ViewGroup) advContent.getParent()).removeView(advContent);
        }
        box.addView(advContent);
    }

    /** refreshAdvanced 高级页进入时刷新（对应设置页 onEnter 里对同一批控件的刷新）。 */
    public void refreshAdvanced() {
        refreshKeepAlive();
        // ★ 2.89：refreshAppearanceSummary() 已随摘要行一起删除（设置页不再回显背景状态）。
    }


    private void load(final boolean manual) {
        Bg.run(host, "config", () -> api.config(), (d, err) -> {
            if (err != null) {
                if (gatewayInfo != null) {
                    gatewayInfo.setText("读取配置失败：" + DashboardPage.messageOf(err));
                    gatewayInfo.setTextColor(Design.DANGER());
                }
                return;
            }
            // gatewayInfo 属设置页（核心），正常非空；空值守卫仅为防御（视图未构建）。
            if (gatewayInfo != null) gatewayInfo.setTextColor(Design.TEXT_SECONDARY());
            renderConfig(d);
            if (manual) toast("已刷新");
        });
        Bg.run(host, "overviewSettings", () -> api.overview(), (d, err) -> {
            if (err != null || gatewayInfo == null) return;
            String version = Json.str(d, "version", "?");
            long uptime = Json.num(d, "uptime_sec", 0);
            int total = (int) Json.num(d, "total", 0);
            gatewayInfo.setText("版本 v" + version
                + "\n已运行 " + DashboardPage.humanDuration(uptime)
                + "\n账号池 " + total + " 个"
                + "\n监听 " + api.baseUrl());
        });
    }

    private void renderConfig(Map<String, Object> d) {
        lastConfig = d;
        // ★ 2.69：运行配置已搬到「高级设置」页。设置页只调 load()（总要渲染网关信息，
        //   见 gatewayCard），但 configBox/listenBox 此时还没被构建 —— 之前直接解引用
        //   会 NPE。这里做空值守卫：高级页未构建过时只更新 lastConfig，等它构建时
        //   自己用 lastConfig 回填。
        if (configBox == null) {
            renderRotate(d);   // rotateSummary 可能已建（也在高级页），内部自会判空
            return;
        }
        configBox.removeAllViews();

        String listen = Json.str(d, "listen", "");
        if (!listen.isEmpty() && listenBox != null
            && listenBox.getText().toString().trim().isEmpty()) {
            listenBox.setText(listen);
        }

        addConfigRow("监听地址", listen, Design.ACCENT());
        addConfigRow("密钥", Json.str(d, "api_key_masked", "—"),
            Json.bool(d, "has_api_key", false) ? Design.OK() : Design.DANGER());
        addConfigRow("管理端点", Json.bool(d, "admin_enabled", false) ? "已启用" : "已关闭",
            Json.bool(d, "admin_enabled", false) ? Design.OK() : Design.WARN());
        addConfigRow("国际版上游", Json.bool(d, "global_enabled", false) ? "已启用" : "已关闭",
            Json.bool(d, "global_enabled", false) ? Design.OK() : Design.MUTED());
        addConfigRow("会话粘性", Json.bool(d, "session_sticky_enabled", false) ? "已启用" : "已关闭",
            Json.bool(d, "session_sticky_enabled", false) ? Design.OK() : Design.MUTED());
        // 提示词模式（2.30）：从**只读行**改为**可点击编辑**。
        //
        // 为什么值得做成可编辑：它直接决定"角色卡设定还在不在"——
        //   custom      网关用自有工程提示词**替换**客户端 system（角色卡会被丢掉）
        //   append      两者并用：客户端 system 之后追加网关提示词（角色卡保留）
        //   passthrough 完全不动（默认）
        // 用户改这个是为了控制"网关要不要插一嘴"，属于随时可能来回切的开关，
        // 让它必须去改 config.json 或重启网关不合理。
        //
        // 注意：写配置只落盘，**需重启网关才生效** —— 文案里必须说清，
        // 否则用户以为点了就变了（与面板"重启网关"按钮同一套预期管理）。
        addPromptModeRow(d);
        addConfigRow("凭证目录", Json.str(d, "auth_dir", "—"), Design.TEXT_SECONDARY());
        addConfigRow("状态文件", Json.str(d, "state_file", "—"), Design.TEXT_SECONDARY());

        renderRotate(d);
        renderQuota(d); //额度口径摘要（quotaSummary可能未建，内部判空）
    }

    /**
     * addPromptModeRow 渲染「提示词模式」为可点击行（2.30）。
     *
     * 交互选择：用 Dialog.prompt 而不是三个按钮 —— 手机窄屏上摆三个带说明的
     * 按钮会很挤，而模式名本身很短（custom/append/passthrough），输入框更省地方，
     * 且能在同一处给出三种模式的差异说明与校验。
     */
    private void addPromptModeRow(Map<String, Object> d) {
        final String cur = Json.str(d, "prompt_mode", "passthrough");

        // 第一版做成了「值 + ›」的细行 —— 太隐蔽，用户找不到（反馈：「没看到可改配置」）。
        // 现在改成**明确的按钮**，与「轮换密钥」同一套视觉语言：
        //   · 边框 + 内边距 → 一眼看出"这是个能点的东西"
        //   · 文案直接写「修改提示词模式（当前 custom）」→ 不用猜点了会怎样
        LinearLayout row = Ui.row(ctx);
        row.setGravity(Gravity.CENTER_VERTICAL);
        row.setPadding(0, Ui.dp(ctx, 3f), 0, Ui.dp(ctx, 3f));

        TextView btn = Ui.text(ctx, "修改提示词模式（当前 " + cur + "）",
            Design.FS_TINY, Design.ACCENT());
        btn.setBackground(Ui.solid(Design.GLASS_FILL(), Design.RADIUS_INPUT,
            Design.alpha(Design.ACCENT(), 0.35f), Design.STROKE_HAIR, ctx));
        btn.setPadding(Ui.dp(ctx, 12f), Ui.dp(ctx, 9f), Ui.dp(ctx, 12f), Ui.dp(ctx, 9f));
        btn.setGravity(Gravity.CENTER);
        btn.setOnClickListener(v -> editPromptMode(cur));
        row.addView(btn, Ui.lpw(1f));

        configBox.addView(row);

        // 说明放在按钮下：三种模式的差异必须写出来，尤其 custom 会覆盖角色卡。
        TextView hint = Ui.micro(ctx, "custom 替换客户端 system（角色卡若在 system 里会丢）· "
            + "append 两者并存 · passthrough 原样透传");
        hint.setLineSpacing(Ui.dp(ctx, 2f), 1f);
        hint.setPadding(0, Ui.dp(ctx, 4f), 0, Ui.dp(ctx, 6f));
        configBox.addView(hint);

        // 末尾重申开关（2.39）：与模式正交的独立开关。
        addReinforceRow(d);
    }

    /**
     * addReinforceRow 「末尾重申」开关（2.39）。
     *
     * 为什么单独一行、且文案要说清"它不保证听话"：
     * LLM 有近因偏好（越靠末尾的指令越易遵循），而网关提示词放在**开头** ——
     * 客户端把角色卡写在靠后的 user 消息时，人设反而"更近"，表现为「custom 设了
     * 但 AI 老违反指令」。末尾重申把规则再钉到最近处，是**唯一有依据**能提升
     * 遵循度的手段（prompt 本身没有强制力）。但它**不能**保证模型一定服从，
     * 面板必须如实说，否则用户会以为"开了就万事大吉"。
     */
    private void addReinforceRow(Map<String, Object> d) {
        final boolean on = Json.bool(d, "prompt_reinforce", false);

        LinearLayout row = Ui.row(ctx);
        row.setGravity(Gravity.CENTER_VERTICAL);
        row.setPadding(0, Ui.dp(ctx, 3f), 0, Ui.dp(ctx, 3f));

        TextView btn = Ui.text(ctx, (on ? "✓ " : "○ ") + "末尾重申系统规则（"
            + (on ? "已开启" : "已关闭") + "）", Design.FS_TINY,
            on ? Design.OK() : Design.TEXT_SECONDARY());
        btn.setBackground(Ui.solid(on ? Design.OK_SOFT() : Design.GLASS_FILL(), Design.RADIUS_INPUT,
            on ? Design.OK() : Design.GLASS_STROKE(), Design.STROKE_HAIR, ctx));
        btn.setPadding(Ui.dp(ctx, 12f), Ui.dp(ctx, 9f), Ui.dp(ctx, 12f), Ui.dp(ctx, 9f));
        btn.setGravity(Gravity.CENTER);
        btn.setOnClickListener(v -> toggleReinforce(!on));
        row.addView(btn, Ui.lpw(1f));
        configBox.addView(row);

        TextView hint = Ui.micro(ctx, "在对话末尾追加一条系统规则重申，补偿「开头放规则」"
            + "的位置劣势 —— 用于缓解「AI 老违反指令」。⚠️ 不能让模型一定服从；"
            + "角色卡写在 user 消息里时它仍参与竞争。改后需重启网关。");
        hint.setLineSpacing(Ui.dp(ctx, 2f), 1f);
        hint.setPadding(0, Ui.dp(ctx, 4f), 0, Ui.dp(ctx, 6f));
        configBox.addView(hint);
    }

    /** toggleReinforce 打开/关闭末尾重申。 */
    private void toggleReinforce(final boolean want) {
        // 整体写回 prompt 段（mode 保持现值、file 原样带上）。
        writePrompt(curPromptMode(), curPromptFile(), want, want
            ? "末尾重申已开启。"
            : "末尾重申已关闭。");
    }

    /** curPromptMode 最近一次 /admin/config 里的 prompt_mode（缺省 passthrough）。 */
    private String curPromptMode() {
        return Json.str(lastConfig, "prompt_mode", "passthrough");
    }

    /** curPromptFile 最近一次 /admin/config 里的 prompt_file（缺省空）。 */
    private String curPromptFile() {
        return Json.str(lastConfig, "prompt_file", "");
    }

    /**
     * editPromptMode 弹出输入框改提示词模式，校验后写回配置。
     *
     * 三种模式的取舍在提示文案里讲清 —— 尤其 custom 会**覆盖掉客户端的角色卡设定**，
     * 这是最容易被误选的一个（用户以为"加个提示词"，实际是"换掉整个 system"）。
     */
    private void editPromptMode(final String cur) {
        Dialog.prompt(ctx, "提示词模式",
            "custom / append / passthrough" + "\n\n",
            cur, new Dialog.OnInput() {
                @Override
                public void onInput(String input) {
                    final String mode = input == null ? "" : input.trim().toLowerCase();
                    if (!mode.equals("custom") && !mode.equals("append") && !mode.equals("passthrough")) {
                        toast("只能是 custom / append / passthrough");
                        return;
                    }
                    if (mode.equals(cur)) {
                        toast("未变化");
                        return;
                    }
                    // custom 会把客户端 system 整段换掉 → 角色卡/人设会消失，二次确认。
                    if (mode.equals("custom")) {
                        Dialog.confirm(ctx, "改用 custom？",
                            "custom 会用网关自带的工程提示词**替换**客户端的 system 消息。\n\n"
                                + "也就是说：客户端**写在 system 里**的角色卡 / 人设 / 项目规范会被丢掉，"
                                + "只保留网关那份。若想两者并存请选 append。\n\n"
                                + "（注意：若角色卡是客户端塞在 user 消息里的，custom 管不到它。）",
                            "仍要 custom", true, yes -> {
                                if (yes) writePrompt(mode, curPromptFile(), false, "提示词模式已改为 " + mode + "。");
                            });
                        return;
                    }
                    writePrompt(mode, curPromptFile(), false, "提示词模式已改为 " + mode + "。");
                }
            });
    }

    /**
     * writePrompt 写回整个 prompt 段（mode + file + reinforce 三字段）。
     *
     * ★ 为什么必须**整体**写（2.39 修的真实缺陷）：adminConfigSave 按**顶层键**
     * 整体替换 `prompt` 的值。2.30~2.37 的 writePromptMode 只写 `{"mode":...}`，
     * 于是用户每改一次提示词模式，配置里已设的 `prompt.file` 就被**静默抹掉** ——
     * 用户的自定义提示词文件从此不再生效，且没有任何提示。加重申开关时发现
     * （多一个字段就多一次丢文件的机会），改为一次带全三个字段。
     *
     * 同理，两个入口（改 mode / 切 reinforce）都必须带上另两个字段的**当前值**。
     */
    private void writePrompt(final String mode, final String file,
                             final boolean reinforce, final String okMsg) {
        // ⚠️ 不能用 Json.kv("prompt", ...)：kv 只接受 String/long/boolean，
        // 传进去会产出 `"prompt":"{...}"` —— 一个**带引号的字符串**，而
        // adminConfigSave 期望的是 JSON 对象（它按顶层键收 json.RawMessage，
        // 反序列化 `"prompt":"{...}"` 会因类型不符直接 400）。
        //
        // 正解是 Json.raw(key, rawJsonValue)：它就是为"值是嵌套 JSON 而非字符串"
        // 准备的（见其实现 `"key":<原样字面量>`）。内层字符串用 Json.kv 让
        // esc() 负责转义，避免手拼引号漏转义。
        final String body = Json.object(Json.raw("prompt", Json.object(
            Json.kv("mode", mode),
            Json.kv("file", file == null ? "" : file),
            Json.kv("reinforce", reinforce))));
        Bg.run(host, "promptMode", () -> api.configSave(body),
            (d, err) -> {
                if (err != null) {
                    Dialog.info(ctx, "保存失败", DashboardPage.messageOf(err));
                    return;
                }
                // 与后端 adminConfigSave 的语义一致：写盘成功但**不热生效**。
                // 面板这里必须如实说，否则用户改完发现没效果会以为坏了。
                Dialog.confirm(ctx, "已保存",
                    okMsg + "\n\n配置已写入文件，**需重启网关才生效**。\n\n现在重启吗？",
                    "重启", false, yes -> {
                        if (yes) confirmRestartNow();
                    });
                load(false);
            });
    }

    // ── 模型轮转卡（2.31）───────────────────────────────────────────────────

        /**
     * quotaCard额度上限策略卡（3.27）。
     *
     *为什么需要用户能改：模型页的额度百分比分母 =单号额度 ×该域账号数。
     * 「单号额度」上游从不公布，缺省用实测值（每账号200M：用户5个 CodeBuddy
     *账号合计约900M时撞限额）。额度可能随套餐/活动变化，所以给三档。
     *
     *容差的作用：实测值落在基准 ±容差内视为测量误差，仍用基准 ——这样
     *账本里不会出现197M、203M这种让人怀疑的怪数字。
     */
    private View quotaCard(Context c) {
        LinearLayout card = Ui.card(c);
        LinearLayout head = Ui.row(c);
        head.addView(Ui.heading(c, "额度上限"));
        head.addView(Ui.spacer(c));
        head.addView(Ui.badge(c, "口径", Design.ACCENT()));
        card.addView(head);
        TextView hint = Ui.micro(c, "模型页的额度百分比 =已用 ÷（单号额度 ×该域账号数）。"
            + "单号额度上游不公布，缺省按实测的每账号200M计算。"
            + "撞过429的账号会留下参考值，动态模式用它们修正常数。");
        hint.setLineSpacing(Ui.dp(c,3f),1f);
        hint.setPadding(0, Ui.dp(c,4f),0, Ui.dp(c, Design.GAP_SM));
        card.addView(hint);
        quotaSummary = Ui.text(c, "读取中…", Design.FS_SMALL, Design.TEXT_SECONDARY());
        quotaSummary.setLineSpacing(Ui.dp(c,3f),1f);
        card.addView(quotaSummary);
        card.addView(Ui.gap(c, Design.GAP));
        TextView edit = Ui.text(c, "调整额度口径", Design.FS_SMALL, Design.TEXT_ON_ACCENT());
        Ui.asPrimaryButton(c, edit);
        edit.setOnClickListener(v -> openQuotaEditor());
        card.addView(edit);
        return card;
    }

    /** quotaSummary额度卡摘要（配置加载回来时刷新）。 */
    private TextView quotaSummary;

    /** renderQuota把 /admin/config的 quota段渲染成摘要。 */
    private void renderQuota(Map<String, Object> d) {
        if (quotaSummary == null) return;
        Map<String, Object> q = Json.map(d, "quota");
        String mode = Json.str(q, "mode", "fixed");
        long base = Json.num(q, "base",0);
        if (base <=0) base =200_000_000L;
        long tol = Json.num(q, "tolerance",0);
        if (tol <=0) tol =10_000_000L;
        int samples = (int) Json.num(q, "samples",0);
        if (samples <=0) samples =5;
        StringBuilder b = new StringBuilder();
        if ("dynamic".equals(mode)) {
            b.append("动态调整 ·基准 ").append(fmtTokensApp(base))
             .append(" ± ").append(fmtTokensApp(tol))
             .append("\n取最近 ").append(samples).append("次429参考值的平均；")
             .append("落在容差内仍用基准，低于下沿视为频率限制而丢弃。");
        } else if ("manual".equals(mode)) {
            long m = Json.num(q, "manual",0);
            b.append("手动设定 · ").append(m >0 ? fmtTokensApp(m) : "（未填，回落基准）");
            b.append("\n每账号额度固定为这个数，不参考实测值。");
        } else {
            b.append("固定 ·每账号 ").append(fmtTokensApp(base));
            b.append("\n恒用基准值，不参考实测值。撞429只记录参考值，不影响分母。");
        }
        quotaSummary.setText(b.toString());
        quotaSummary.setTextColor(Design.TEXT_SECONDARY());
    }

    /** openQuotaEditor三档额度口径的编辑弹层。 */
    private void openQuotaEditor() {
        new android.app.AlertDialog.Builder(this.ctx)
         .setTitle("额度上限口径")
         .setView(buildQuotaEditor())
         .setPositiveButton("关闭", null)
         .show();
    }

    /** buildQuotaEditor构建额度编辑表单。 */
    private View buildQuotaEditor() {
        final Context c = this.ctx;
        LinearLayout box = Ui.column(c);
        int pad = Ui.dp(c,20f);
        box.setPadding(pad, Ui.dp(c,8f), pad, Ui.dp(c,8f));
        Map<String, Object> q = Json.map(lastConfig, "quota");
        final String curMode = Json.str(q, "mode", "fixed");
        long curBase = Json.num(q, "base",0);
        if (curBase <=0) curBase =200_000_000L;
        long curTol = Json.num(q, "tolerance",0);
        if (curTol <=0) curTol =10_000_000L;
        long curManual = Json.num(q, "manual",0);
        int curSamples = (int) Json.num(q, "samples",0);
        if (curSamples <=0) curSamples =5;
        TextView title = Ui.text(c, "额度上限怎么算", Design.FS_TITLE, Design.TEXT_PRIMARY());
        title.setTypeface(Typeface.create(Typeface.DEFAULT, Typeface.BOLD));
        box.addView(title);
        TextView sub = Ui.micro(c, "分母 =单号额度 ×该域账号数");
        sub.setPadding(0, Ui.dp(c,2f),0, Ui.dp(c, Design.GAP));
        box.addView(sub);
        final EditText baseBox = keyInput(String.valueOf(curBase /1_000_000L));
        box.addView(Ui.micro(c, "每账号基准额度（单位 M token）"));
        box.addView(baseBox);
        box.addView(Ui.gap(c, Design.GAP_SM));
        final EditText tolBox = keyInput(String.valueOf(curTol /1_000_000L));
        box.addView(Ui.micro(c, "容差：实测值在基准 ±此范围内仍用基准（M token）"));
        box.addView(tolBox);
        box.addView(Ui.gap(c, Design.GAP_SM));
        final EditText manualBox = keyInput(curManual >0 ? String.valueOf(curManual /1_000_000L) : "");
        box.addView(Ui.micro(c, "手动额度（M token，仅「手动」档生效）"));
        box.addView(manualBox);
        box.addView(Ui.gap(c, Design.GAP_SM));
        final EditText sampleBox = keyInput(String.valueOf(curSamples));
        box.addView(Ui.micro(c, "动态模式取最近几次429"));
        box.addView(sampleBox);
        box.addView(Ui.gap(c, Design.GAP));
        String[] labels = {"固定（默认）", "动态调整", "手动设定"};
        String[] modes = {"fixed", "dynamic", "manual"};
        for (int i =0; i < labels.length; i++) {
            final String m = modes[i];
            boolean on = m.equals(curMode);
            TextView btn = Ui.text(c, (on ? "● " : "○ ") + labels[i],
             Design.FS_SMALL, on ? Design.ACCENT() : Design.TEXT_SECONDARY());
            Ui.asGhostButton(c, btn);
            btn.setOnClickListener(v -> saveQuota(m,
             parseLongSafe(baseBox.getText().toString()) *1_000_000L,
             parseLongSafe(tolBox.getText().toString()) *1_000_000L,
             parseLongSafe(manualBox.getText().toString()) *1_000_000L,
             (int) parseLongSafe(sampleBox.getText().toString())));
            box.addView(btn);
            box.addView(Ui.gap(c, Design.GAP_SM));
        }
        ScrollView sc = new ScrollView(c);
        sc.addView(box);
        new android.app.AlertDialog.Builder(c).setView(sc).setPositiveButton("关闭", null).show();
        return box;
    }

    /** saveQuota写回 quota段（后端 SetQuotaPolicy即时生效，无需重启）。 */
    private void saveQuota(String mode, long base, long tol, long manual, int samples) {
        if (base <=0) base =200_000_000L;
        final String body = Json.object(Json.raw("quota", Json.object(
            Json.kv("mode", mode),
            Json.kv("base", base),
            Json.kv("tolerance", tol <0 ?0 : tol),
            Json.kv("manual", manual),
            Json.kv("samples", samples <=0 ?5 : samples))));
        Bg.run(host, "quotaSave", () -> api.configSave(body), (d, err) -> {
            if (err != null) {
             Dialog.info(ctx, "保存失败", DashboardPage.messageOf(err));
             return;
            }
            String label = "dynamic".equals(mode) ? "动态调整"
             : ("manual".equals(mode) ? "手动设定" : "固定");
            Dialog.info(ctx, "已保存",
             "额度口径已改为「" + label + "」。\n\n"
             + "模型页的额度百分比会在下一次刷新时按新口径计算。");
            load(true);
        });
    }
/**
     * rotateCard 「模型轮转」卡。
     *
     * 需求原话：「可以在软件里自选轮转的多个模型，然后设置成一个模型叫轮转」。
     * 所以这一页只做三件事：把**当前**配置如实显示出来、提供一个多选入口、
     * 写回配置。轮转逻辑全在网关侧（internal/server/rotate.go），面板不参与决策 ——
     * 面板一旦自己算「下一个是谁」，就会和网关的计数器各说各话。
     *
     * 为什么不做成一整页（第 6 个底部 Tab）：底部导航是自绘的 5 格布局，
     * 加到 6 格每格只有 ~60dp，中文标签会挤到换行。而轮转是**一次配好就不常动**的
     * 设置项，天然属于设置页。
     */
    private View rotateCard(Context c) {
        LinearLayout card = Ui.card(c);

        LinearLayout head = Ui.row(c);
        head.addView(Ui.heading(c, "模型路由"));
        head.addView(Ui.spacer(c));
        head.addView(Ui.badge(c, "实验", Design.ACCENT()));
        card.addView(head);

        TextView hint = Ui.micro(c, "自选多个模型（可跨域）聚合成一个虚拟模型名。客户端选这个名字，"
            + "请求就会按策略在候选间路由：轮询分摊限流与额度、随机混用、"
            + "或「按域健康度」做跨域故障转移（cn 池冷却时自动用 global 顶上）。");
        hint.setLineSpacing(Ui.dp(c, 3f), 1f);
        hint.setPadding(0, Ui.dp(c, 4f), 0, Ui.dp(c, Design.GAP_SM));
        card.addView(hint);

        rotateSummary = Ui.text(c, "读取中…", Design.FS_SMALL, Design.TEXT_SECONDARY());
        rotateSummary.setLineSpacing(Ui.dp(c, 3f), 1f);
        card.addView(rotateSummary);
        card.addView(Ui.gap(c, Design.GAP));

        LinearLayout row = Ui.row(c);
        TextView edit = Ui.text(c, "选择模型（可搜索）", Design.FS_SMALL, Design.TEXT_ON_ACCENT());
        Ui.asPrimaryButton(c, edit);
        edit.setOnClickListener(v -> openRotateEditor());
        row.addView(edit);
        row.addView(Ui.gap(c, Design.GAP_SM));
        card.addView(row);

        return card;
    }

    /**
     * appearanceCard 外观卡（2.67）：自定义背景图 + 遮罩强度。
     *
     * 为什么给"遮罩强度"：直接铺图会毁掉可读性（白卡/深字压在花哨图上糊成一团）。
     * 遮罩用与设计系统同色系的暖底 + 可调不透明度，既保留氛围又不牺牲对比度。
     */
    private View appearanceCard(Context c) {
        LinearLayout card = Ui.card(c);
        LinearLayout head = Ui.row(c);
        head.addView(Ui.heading(c, "背景"));
        head.addView(Ui.spacer(c));
        // 2.70：去掉"新"字角标（用户要求：功能右上角不要挂"新"）。
        card.addView(head);

        TextView hint = Ui.text(c,
            "可选一张图片作背景。为了让卡片与文字始终清晰，会在图上叠一层可调强度的"
                + "暖色遮罩。图片会复制到应用内（卸载即清除）。",
            Design.FS_SMALL, Design.TEXT_SECONDARY());
        hint.setLineSpacing(Ui.dp(c, 4f), 1f);
        hint.setPadding(0, Ui.dp(c, 4f), 0, Ui.dp(c, Design.GAP_SM));
        card.addView(hint);

        final TextView state = Ui.text(c, "", Design.FS_SMALL, Design.TEXT_PRIMARY());
        state.setBackground(Ui.solid(Design.FIELD_BG(), 12f, c));
        state.setPadding(Ui.dp(c, 12f), Ui.dp(c, 11f), Ui.dp(c, 12f), Ui.dp(c, 11f));
        card.addView(state);

        // 遮罩强度：用一排预设药丸而非系统 SeekBar（本工程 UI 全自绘，系统 SeekBar
        // 在各 ROM 主题下着色不一致；预设档位也比连续滑块更好点中）。
        card.addView(Ui.gap(c, Design.GAP_SM));
        TextView dimLabel = Ui.micro(c, "遮罩强度（越强越清晰，越弱越显图）");
        dimLabel.setPadding(0, 0, 0, Ui.dp(c, 4f));
        card.addView(dimLabel);
        LinearLayout dimRow = Ui.row(c);
        final float[] levels = {0.60f, 0.78f, 0.90f};
        final String[] levelNames = {"弱", "中", "强"};
        final TextView[] pills = new TextView[levels.length];
        for (int i = 0; i < levels.length; i++) {
            final float lv = levels[i];
            final TextView p = Ui.text(c, levelNames[i], Design.FS_TINY, Design.ACCENT());
            pills[i] = p;
            p.setOnClickListener(v -> {
                Appearance.setDim(ctx, lv);
                main.refreshBackground();
                refreshDimPills(pills, levels, ctx);
            });
            dimRow.addView(p);
            if (i < levels.length - 1) dimRow.addView(Ui.gap(c, Design.GAP_SM));
        }
        card.addView(dimRow);

        card.addView(Ui.gap(c, Design.GAP));
        LinearLayout row = Ui.row(c);
        TextView pick = Ui.text(c, "选择图片", Design.FS_MICRO, Design.TEXT_ON_ACCENT());
        Ui.asPrimaryButton(c, pick);
        pick.setOnClickListener(v -> main.pickBackgroundImage());
        row.addView(pick);
        row.addView(Ui.gap(c, Design.GAP_SM));
        TextView reset = Ui.text(c, "恢复默认", Design.FS_MICRO, Design.TEXT_SECONDARY());
        Ui.asGhostButton(c, reset);
        reset.setOnClickListener(v -> {
            main.clearBackgroundImage();
            refreshAppearanceState(state);
            refreshDimPills(pills, levels, ctx);
        });
        row.addView(reset);
        card.addView(row);

        refreshAppearanceState(state);
        refreshDimPills(pills, levels, ctx);
        // 从系统选择器返回后此处不会自动刷新（Activity 回调已重铺背景），
        // 故每次进设置页 onEnter 时再读一次即可 —— 见 SettingsPage.onEnter。
        return card;
    }

    /** refreshAppearanceState 刷新"当前背景"这行文案。 */
    private void refreshAppearanceState(TextView state) {
        if (state == null) return;
        if (Appearance.hasCustomBg(ctx)) {
            state.setText("当前：自定义图片");
            state.setTextColor(Design.OK());
        } else {
            state.setText("当前：默认渐变底色");
            state.setTextColor(Design.TEXT_SECONDARY());
        }
    }

    /** refreshDimPills 按当前遮罩强度重着色三颗档位药丸。 */
    private void refreshDimPills(TextView[] pills, float[] levels, Context c) {
        float cur = Appearance.dim(c);
        for (int i = 0; i < pills.length; i++) {
            boolean on = Math.abs(cur - levels[i]) < 0.01f;
            paintChoice(pills[i], on);
        }
    }


    /** keyInput 弹层里的小输入框。 */
    private EditText keyInput(String hint) {
        EditText e = new EditText(ctx);
        e.setHint(hint);
        e.setSingleLine(true);
        e.setTextSize(Design.FS_SMALL);
        e.setTextColor(Design.TEXT_PRIMARY());
        e.setHintTextColor(Design.TEXT_TERTIARY());
        e.setBackground(Ui.solid(Design.GLASS_FILL(), Design.RADIUS_INPUT,
            Design.GLASS_STROKE(), Design.STROKE_HAIR, ctx));
        e.setPadding(Ui.dp(ctx, 13f), Ui.dp(ctx, 10f), Ui.dp(ctx, 13f), Ui.dp(ctx, 10f));
        return e;
    }

    /** parseLongSafe 宽松解析（非法输入按 0 = 不限）。 */
    private static long parseLongSafe(String s) {
        try {
            return Long.parseLong((s == null ? "" : s).trim());
        } catch (Throwable t) {
            return 0;
        }
    }

    /** fmtTokensApp 大数紧凑显示（1234567 → 1.2M）。 */
    private static String fmtTokensApp(long n) {
        if (n >= 1_000_000) return String.format(java.util.Locale.US, "%.1fM", n / 1_000_000.0);
        if (n >= 1_000) return String.format(java.util.Locale.US, "%.1fK", n / 1_000.0);
        return Long.toString(n);
    }


    /** apiPort 本机网关端口（穿透的本地目标）。 */
    private int apiPort() {
        int port = 7863;
        try {
            port = main.getApi().port();
        } catch (Throwable ignored) {}
        return port;
    }

    /** renderRotate 把 /admin/config 的 rotate 段渲染成一行摘要。 */
    private void renderRotate(Map<String, Object> d) {
        if (rotateSummary == null) return;
        Map<String, Object> rot = Json.map(d, "rotate");
        boolean on = rot != null && Json.bool(rot, "enabled", false);
        String name = rot == null ? "" : Json.str(rot, "name", "");
        List<Object> models = rot == null ? null : Json.arr(rot, "models");
        int n = models == null ? 0 : models.size();

        if (!on || n == 0) {
            rotateSummary.setText("未启用\n\n开启后可把多个模型合并成一个虚拟模型名，按策略路由。");
            rotateSummary.setTextColor(Design.TEXT_SECONDARY());
            return;
        }
        String strategy = Json.str(rot, "strategy", "round_robin");
        StringBuilder b = new StringBuilder();
        b.append("已启用 · 虚拟模型名 ").append(name).append('\n');
        b.append("候选 ").append(n).append(" 个 · 策略 ").append(strategyLabel(strategy));
        // 列出候选（最多 8 个，超出用省略号；手机上再多也看不下）。
        b.append('\n');
        for (int i = 0; i < n && i < 8; i++) {
            Object m = models.get(i);
            if (i > 0) b.append(" · ");
            b.append(m);
        }
        if (n > 8) b.append(" …");
        b.append("\n\n客户端选「").append(name).append("」即触发路由。改后需重启网关生效。");
        rotateSummary.setText(b.toString());
        rotateSummary.setTextColor(Design.OK());
    }

    /** strategyLabel 策略代号 → 中文名。 */
    private static String strategyLabel(String s) {
        switch (s) {
            case "random": return "随机";
            case "health": return "按域健康度（跨域故障转移）";
            default: return "轮询";
        }
    }

    /** RotateEditor 编辑弹层的可变状态（点「确定」才写回，取消即丢弃）。 */
    private static final class RotateEditor {
        boolean enabled;
        String name = "rotate";
        String strategy = "round_robin";
        /** 候选：id → 是否选中。用 LinkedHashMap 保序去重（清单里去重靠它）。 */
        final LinkedHashMap<String, Boolean> models = new LinkedHashMap<>();
    }

    private void openRotateEditor() {
        final RotateEditor ed = new RotateEditor();
        Map<String, Object> rot = Json.map(lastConfig, "rotate");
        if (rot != null) {
            ed.enabled = Json.bool(rot, "enabled", false);
            ed.name = Json.str(rot, "name", "rotate");
            ed.strategy = Json.str(rot, "strategy", "round_robin");
            for (Object o : Json.arr(rot, "models", true)) {
                if (o instanceof String) ed.models.put((String) o, Boolean.TRUE);
            }
        }
        // 拉一份真实模型清单让用户勾选。**合并**而非替换：已配置但当前清单里没有的
        // 模型（例如 trae 账号被停用导致 trae: 前缀消失）必须留在列表里，
        // 否则用户一进一出的保存就会把它悄悄删掉。
        Bg.run(host, "rotateModels", () -> api.models(), (d, err) -> {
            if (err == null) {
                for (Map<String, Object> m : Json.arrOfMaps(d, "data")) {
                    String id = Json.str(m, "id", "");
                    // 排除虚拟模型自身：轮转到自己没有意义，且会与 applyRotate 打转。
                    if (id.isEmpty() || "rotate".equals(Json.str(m, "owned_by", ""))) continue;
                    if (!ed.models.containsKey(id)) ed.models.put(id, Boolean.FALSE);
                }
            }
            post(() -> showRotateEditor(ed, err != null));
        });
    }

    /**
     * showRotateEditor 渲染编辑弹层。
     *
     * @param noModels true 表示模型清单拉取失败（网关未就绪/无账号）。此时仍允许编辑 ——
     *                 已配置的候选仍在列表里，且提供手动输入兜底，不让用户卡住。
     */
    private void showRotateEditor(final RotateEditor ed, final boolean noModels) {
        LinearLayout col = Ui.column(ctx);

        // ── 启用开关（用可点药丸而非系统 Switch：本工程 UI 全部自绘，
        //    系统 Switch 在不同 ROM 主题下的着色不一致）──
        final TextView enablePill = Ui.text(ctx, "", Design.FS_SMALL, Design.TEXT_ON_ACCENT());
        enablePill.setGravity(Gravity.CENTER);
        final Runnable paintEnable = () -> {
            enablePill.setText(ed.enabled ? "已启用轮转" : "未启用轮转");
            if (ed.enabled) {
                Ui.asPrimaryButton(ctx, enablePill); // 内部会设 padding
            } else {
                // 未选中分支必须自己设 padding：asPrimaryButton 在选中态设过，
                // 但首次渲染就是未选中态时它没跑过，padding 会是 0（文字贴边）。
                enablePill.setTextColor(Design.TEXT_SECONDARY());
                enablePill.setBackground(Ui.solid(Design.GLASS_FILL(), Design.RADIUS_INPUT,
                    Design.GLASS_STROKE(), Design.STROKE_HAIR, ctx));
                enablePill.setPadding(Ui.dp(ctx, 16f), Ui.dp(ctx, 12f),
                    Ui.dp(ctx, 16f), Ui.dp(ctx, 12f));
            }
        };
        enablePill.setOnClickListener(v -> {
            ed.enabled = !ed.enabled;
            // 重新着色前先把颜色复位，否则 asPrimaryButton 内部的配色会被上一次覆盖。
            enablePill.setTextColor(Design.TEXT_ON_ACCENT());
            paintEnable.run();
        });

        LinearLayout enRow = Ui.row(ctx);
        enRow.addView(enablePill);
        col.addView(enRow);
        col.addView(Ui.gap(ctx, Design.GAP));

        // ── 虚拟模型名 ──
        col.addView(Ui.micro(ctx, "虚拟模型名（客户端选这个名字即触发轮转）"));
        final EditText nameBox = new EditText(ctx);
        nameBox.setSingleLine(true);
        nameBox.setText(ed.name);
        nameBox.setTextSize(Design.FS_SMALL);
        nameBox.setTextColor(Design.TEXT_PRIMARY());
        nameBox.setHintTextColor(Design.TEXT_TERTIARY());
        nameBox.setHint("rotate");
        nameBox.setBackground(Ui.solid(Design.GLASS_FILL(), Design.RADIUS_INPUT,
            Design.GLASS_STROKE(), Design.STROKE_HAIR, ctx));
        nameBox.setPadding(Ui.dp(ctx, 13f), Ui.dp(ctx, 10f), Ui.dp(ctx, 13f), Ui.dp(ctx, 10f));
        col.addView(nameBox, Ui.lp(ViewGroup.LayoutParams.MATCH_PARENT,
            ViewGroup.LayoutParams.WRAP_CONTENT));
        col.addView(Ui.gap(ctx, Design.GAP));

        // ── 策略 ──
        col.addView(Ui.micro(ctx, "路由策略"));
        final TextView rrPill = Ui.text(ctx, "轮询（依次）", Design.FS_TINY, Design.ACCENT());
        final TextView rndPill = Ui.text(ctx, "随机", Design.FS_TINY, Design.ACCENT());
        final TextView hpPill = Ui.text(ctx, "按域健康度", Design.FS_TINY, Design.ACCENT());
        final Runnable paintStrategy = () -> {
            paintChoice(rrPill, !"random".equals(ed.strategy) && !"health".equals(ed.strategy));
            paintChoice(rndPill, "random".equals(ed.strategy));
            paintChoice(hpPill, "health".equals(ed.strategy));
        };
        rrPill.setOnClickListener(v -> { ed.strategy = "round_robin"; paintStrategy.run(); });
        rndPill.setOnClickListener(v -> { ed.strategy = "random"; paintStrategy.run(); });
        hpPill.setOnClickListener(v -> { ed.strategy = "health"; paintStrategy.run(); });
        LinearLayout stRow = Ui.row(ctx);
        stRow.setPadding(0, Ui.dp(ctx, 4f), 0, Ui.dp(ctx, 2f));
        stRow.addView(rrPill);
        stRow.addView(Ui.gap(ctx, Design.GAP_SM));
        stRow.addView(rndPill);
        stRow.addView(Ui.gap(ctx, Design.GAP_SM));
        stRow.addView(hpPill);
        // 三个药丸在窄屏可能放不下 → 用横向滚动容器兜底（不换行更整齐）。
        android.widget.HorizontalScrollView stScroll = new android.widget.HorizontalScrollView(ctx);
        stScroll.setHorizontalScrollBarEnabled(false);
        stScroll.addView(stRow);
        col.addView(stScroll);

        // 「按域健康度」的解释：这条策略会按声明顺序找第一个域可服务的候选，
        // 是最容易困惑的一项，单列一行说明。
        TextView hpTip = Ui.micro(ctx, "「按域健康度」：按候选顺序取第一个域当前可用的模型"
            + "（如先 cn 后 global，cn 冷却时自动用 global 顶上）；全不可用时回落轮询。");
        hpTip.setLineSpacing(Ui.dp(ctx, 2f), 1f);
        hpTip.setPadding(0, Ui.dp(ctx, 2f), 0, Ui.dp(ctx, Design.GAP_SM));
        col.addView(hpTip);

        // ── 搜索框（2.63）：模型上百个时靠滚动找不现实，必须能过滤 ──
        final EditText searchBox = new EditText(ctx);
        searchBox.setSingleLine(true);
        searchBox.setTextSize(Design.FS_SMALL);
        searchBox.setTextColor(Design.TEXT_PRIMARY());
        searchBox.setHintTextColor(Design.TEXT_TERTIARY());
        searchBox.setHint("搜索模型名（如 glm / deepseek / trae:）");
        searchBox.setBackground(Ui.solid(Design.GLASS_FILL(), Design.RADIUS_INPUT,
            Design.GLASS_STROKE(), Design.STROKE_HAIR, ctx));
        searchBox.setPadding(Ui.dp(ctx, 13f), Ui.dp(ctx, 10f), Ui.dp(ctx, 13f), Ui.dp(ctx, 10f));
        col.addView(searchBox, Ui.lp(ViewGroup.LayoutParams.MATCH_PARENT,
            ViewGroup.LayoutParams.WRAP_CONTENT));

        // ── 候选模型（可点选）──
        TextView pickLabel = Ui.micro(ctx, "候选模型（点一下选中／取消，可跨域混选）");
        pickLabel.setPadding(0, Ui.dp(ctx, Design.GAP_SM), 0, Ui.dp(ctx, 4f));
        col.addView(pickLabel);
        if (noModels) {
            TextView warn = Ui.micro(ctx, "⚠️ 模型清单读取失败（网关未就绪或无可用账号），"
                + "下面是已配置的候选。可先保存，待网关卡就绪后再回来挑选。");
            warn.setTextColor(Design.WARN());
            warn.setLineSpacing(Ui.dp(ctx, 2f), 1f);
            col.addView(warn);
        }

        final LinearLayout modelBox = Ui.column(ctx);
        col.addView(modelBox);

        final Runnable paintModels;
        {
            // 自引用：点击 chip 后要整体重绘（换 ✓/○ 与配色），所以 paintModels 必须
            // 能被自己调用。Java 的 lambda 不能在其初始化表达式里引用自身，用数组
            // holder 绕开（比抽出静态方法传一堆参数更可读）。
            final Runnable[] holder = new Runnable[1];
            holder[0] = () -> {
                String q = searchBox.getText().toString().trim().toLowerCase();
                modelBox.removeAllViews();
                if (ed.models.isEmpty()) {
                    modelBox.addView(Ui.micro(ctx, "（模型清单为空：先在「账号」页添加账号，"
                        + "或手动输入模型名）"));
                    return;
                }
                // 搜索过滤（2.63）：命中的模型才列出。**已选中的永远列出**，否则用户
                // 一搜索就会"看不到自己选了啥"，反而更慌。
                int shown = 0;
                for (Map.Entry<String, Boolean> e : ed.models.entrySet()) {
                    final String id = e.getKey();
                    boolean on = Boolean.TRUE.equals(e.getValue());
                    if (!q.isEmpty() && !on && !id.toLowerCase().contains(q)) continue;
                    shown++;
                    TextView chip = Ui.text(ctx, (on ? "✓ " : "○ ") + id,
                        Design.FS_TINY, on ? Design.OK() : Design.TEXT_SECONDARY());
                    chip.setPadding(Ui.dp(ctx, 12f), Ui.dp(ctx, 8f),
                        Ui.dp(ctx, 12f), Ui.dp(ctx, 8f));
                    chip.setBackground(Ui.solid(on ? Design.OK_SOFT() : Design.GLASS_FILL(),
                        Design.RADIUS_INPUT,
                        on ? Design.OK() : Design.GLASS_STROKE(), Design.STROKE_HAIR, ctx));
                    chip.setOnClickListener(v -> {
                        ed.models.put(id, !Boolean.TRUE.equals(ed.models.get(id)));
                        holder[0].run();
                    });
                    LinearLayout line = Ui.row(ctx);
                    line.setPadding(0, Ui.dp(ctx, 2f), 0, Ui.dp(ctx, 2f));
                    line.addView(chip, Ui.lpw(1f));
                    modelBox.addView(line);
                }
                if (shown == 0) {
                    TextView none = Ui.micro(ctx, "没有匹配「" + q + "」的模型");
                    none.setTextColor(Design.TEXT_TERTIARY());
                    modelBox.addView(none);
                }
            };
            paintModels = holder[0];
        }
        // 输入即过滤：TextWatcher 里重绘候选列表（数据量在百级，重建开销可接受）。
        searchBox.addTextChangedListener(new android.text.TextWatcher() {
            @Override public void beforeTextChanged(CharSequence s, int a, int b, int c) {}
            @Override public void onTextChanged(CharSequence s, int a, int b, int c) {
                paintModels.run();
            }
            @Override public void afterTextChanged(android.text.Editable s) {}
        });

        // 手动补一个模型名：清单拉不到、或用户想用清单里没有的名字（例如新模型
        // 尚未进 /v1/models）时的兜底。不加这个，用户就只能干看着。
        TextView manual = Ui.text(ctx, "＋ 手动添加模型名", Design.FS_MICRO, Design.ACCENT());
        Ui.asGhostButton(ctx, manual);
        manual.setPadding(0, Ui.dp(ctx, Design.GAP_SM), 0, 0);
        manual.setOnClickListener(v -> Dialog.prompt(ctx, "手动添加模型",
            "形如 cn:glm-4.6 / global:gpt-5.4 / trae:Doubao-Seed-2.1-Pro / qoder:qfmodel / minimax:MiniMax-M3.1-Flash",
            "", input -> {
                String m = input == null ? "" : input.trim();
                if (m.isEmpty()) return;
                ed.models.put(m, Boolean.TRUE);
                paintModels.run();
            }));
        col.addView(manual);

        paintEnable.run();
        paintStrategy.run();
        paintModels.run();

        Dialog.custom(ctx, "模型轮转", col, "保存", () -> {
            final String name = nameBox.getText().toString().trim();
            if (name.isEmpty()) {
                toast("请填写虚拟模型名");
                return false; // 保持弹层打开，用户不用重来
            }
            if (ed.enabled && !ed.models.containsValue(Boolean.TRUE)) {
                toast("启用轮转至少要选一个候选模型");
                return false;
            }
            ed.name = name;
            writeRotate(ed);
            return true;
        });
    }

    /** paintChoice 把一颗选择药丸画成「选中/未选中」两态。 */
    private void paintChoice(TextView v, boolean on) {
        if (on) {
            Ui.asPrimaryButton(ctx, v); // 内部设 padding + TEXT_ON_ACCENT
        } else {
            // 未选中分支同样要自己设 padding（理由见 paintEnable）。
            v.setTextColor(Design.TEXT_SECONDARY());
            v.setBackground(Ui.solid(Design.GLASS_FILL(), Design.RADIUS_INPUT,
                Design.GLASS_STROKE(), Design.STROKE_HAIR, ctx));
            v.setPadding(Ui.dp(ctx, 16f), Ui.dp(ctx, 12f), Ui.dp(ctx, 16f), Ui.dp(ctx, 12f));
        }
    }

    /** writeRotate 写回整个 rotate 段（见 writePromptMode 关于 Json.raw 的说明）。 */
    private void writeRotate(final RotateEditor ed) {
        // 字符串数组：Json 没有数组构造器，用 esc 拼（值里可能有引号/反斜杠）。
        StringBuilder arr = new StringBuilder("[");
        boolean first = true;
        for (Map.Entry<String, Boolean> e : ed.models.entrySet()) {
            if (!Boolean.TRUE.equals(e.getValue())) continue;
            if (!first) arr.append(',');
            arr.append('"').append(Json.esc(e.getKey())).append('"');
            first = false;
        }
        arr.append(']');

        final String body = Json.object(Json.raw("rotate", Json.object(
            Json.kv("enabled", ed.enabled),
            Json.kv("name", ed.name),
            Json.kv("strategy", ed.strategy),
            Json.raw("models", arr.toString()))));
        Bg.run(host, "rotateSave", () -> api.configSave(body), (d, err) -> {
            if (err != null) {
                Dialog.info(ctx, "保存失败", DashboardPage.messageOf(err));
                return;
            }
            // 与 adminConfigSave 的语义一致：写盘成功但不热生效，必须如实说。
            Dialog.confirm(ctx, "已保存",
                "模型轮转已" + (ed.enabled ? "启用" : "停用") + "，候选 "
                    + count(ed) + " 个。\n\n"
                    + "配置已写入文件，**需重启网关才生效**。\n\n现在重启吗？",
                "重启", false, yes -> {
                    if (yes) confirmRestartNow();
                });
            load(false);
        });
    }

    private static int count(RotateEditor ed) {
        int n = 0;
        for (Boolean b : ed.models.values()) if (Boolean.TRUE.equals(b)) n++;
        return n;
    }

    private void addConfigRow(String k, String v, int color) {
        LinearLayout row = Ui.row(ctx);
        row.setGravity(Gravity.TOP);
        row.setPadding(0, Ui.dp(ctx, 3f), 0, Ui.dp(ctx, 3f));
        TextView key = Ui.micro(ctx, k);
        key.setWidth(Ui.dp(ctx, 84f));
        row.addView(key);
        TextView val = Ui.text(ctx, v == null || v.isEmpty() ? "—" : v,
            Design.FS_TINY, color);
        val.setTextIsSelectable(true);
        row.addView(val, Ui.lpw(1f));
        configBox.addView(row);
    }

    private void copy(String text) {
        if (text == null || text.isEmpty() || "—".equals(text)) return;
        android.content.ClipboardManager cm = (android.content.ClipboardManager)
            ctx.getSystemService(Context.CLIPBOARD_SERVICE);
        if (cm == null) return;
        cm.setPrimaryClip(android.content.ClipData.newPlainText("wb2hub", text));
        toast("已复制");
    }
}
