// AccountsPage.java — 账号池看板。
//
// 这是面板的主体功能：把池里每个账号的状态、冷却原因、积分、成功率摊开给运维看，
// 并就地提供单账号操作（签到 / 刷余额 / 保活 / 停用 / 复活 / 移除）。
//
// 关键工程约束 —— **状态保持不能被刷新打断**：
//   账号卡片是多层展开的（基础行 / 冷却详情 / 成本台账），运维点开一张卡看详情时
//   轮询可能正好回来，如果整页重建视图，展开态、滚动位置全部丢失，体验很差。
//   因此这里维护一个 key→AccountCard 的映射，刷新时**复用已有卡片实例**、
//   就地更新内容，只为新出现的 uid 建卡、为消失的 uid 删卡。
//
// 触觉反馈：长按卡片弹出操作表单（比每张卡塞六个按钮更清爽，手机屏幕放不下）。
package com.wb2hub.app.ui;

import android.content.Context;
import android.graphics.Typeface;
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
import java.util.Collections;
import java.util.HashMap;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;

public class AccountsPage extends Page {

    private static final long POLL_MS = 5000;
    /**
     * BALANCE_POLL_MS 余额自动刷新周期（1 分钟）。
     *
     * 为什么单独一条轮询、而不是并入 POLL_MS：两者拉的是**不同层的数据**——
     *   · POLL_MS 拉 /admin/accounts，读的是**网关内存里的池状态**（本地，零上游开销）；
     *   · 本循环拉 /admin/accounts/{uid}/balance，**每个号都会打一次上游**取实时积分。
     * 前者 5 秒一次无所谓，后者 5 秒一次会把上游请求量放大 12 倍，故周期必须分设。
     *
     * 上游请求量核算（按实际用法估算，而非按 7×24 常驻）：本循环靠 onLeave → stopAll
     * 随页面离开停止，**不看就不刷**。按每次打开看几分钟、每天看几次算，
     * 每天约几十次上游请求，与纯签到（≈8 次/天）同量级。
     */
    private static final long BALANCE_POLL_MS = 60_000;
    /**
     * BALANCE_POLL_MAX_MS 余额轮询退避上限（10 分钟）。
     *
     * 上游 billing 接口（/v2/billing/meter/get-user-resource）在网关层就做鉴权，
     * 一旦整批号被拦，每次轮询都会稳定失败。若无退避，页面停留期间会持续以
     * 每分钟 N 次的频率空打上游——既拿不到数据，又在持续制造风控信号。
     *
     * 退避策略：连续失败则周期翻倍（60s → 120s → 240s → …），封顶 10 分钟；
     * 一旦**有任意一个号成功**即立刻复位为 60s（说明链路已恢复）。
     */
    private static final long BALANCE_POLL_MAX_MS = 600_000;
    /** 卡片展开态与渲染内容缓存的键前缀（用于跨刷新保持）。 */
    private static final String EXPAND_PREFIX = "wb2hub.expand.";

    private final GatewayApi api;
    private final MainActivity main;

    private LinearLayout listBox;
    private TextView countView;
    private EditText searchBox;
    private LinearLayout filterRow;
    /** regionRow 二级筛选（区域）的药丸行；当前平台无多区域时整行隐藏。 */
    private LinearLayout regionRow;
    private android.widget.HorizontalScrollView regionScroll;
    private TextView emptyView;

    /** uid → 卡片实例（跨刷新复用，保住展开态）。 */
    private final Map<String, AccountCard> cards = new LinkedHashMap<>();
    private final Map<String, Boolean> expanded = new HashMap<>();

    /**
     * platformFilter 一级筛选：**平台**（3.45）。
     *
     * 取值 all / wb / codearts / trae / qoder / minimax / monkeycode。
     *
     * ★ 为什么不直接列 8 个 realm：cn 与 global 是同一个产品的国内站与国际站
     * （CodeBuddy / WorkBuddy），monkeycode 与 monkeycode-intl 同理。平铺成 8 个药丸
     * 会让「国内 / 国际」看起来像两个不相干的平台，而且窄屏一屏放不下。
     */
    /**
     * accKind 顶层分类："text"（默认，走 pool 的账号）/ "image"（ChatGPT 网页版 token）。
     *
     * 两者**不是同一类东西**：文本账号是 pool 里按 realm 轮询的凭据；图片账号是
     * chatgpt2api 那张 token 表，走 /v1/images/* 而不是 chat。所以顶层分开，
     * 不混在同一个列表里（混起来筛选、冷却、余额全都不适用）。
     */
    private String accKind = "text";
    /** kindRow 顶层分类药丸行。 */
    private LinearLayout kindRow;
    private String platformFilter = "all";
 /** regionFilter二级筛选：所选平台下的**区域**（realm值，或 "all"）。
 *
 *只在平台确实有多个区域时才有意义（WorkBuddy / MonkeyCode）；单一区域的平台
 *整行隐藏，值恒为 "all"。取 realm名做键而不是另编一套 id，是为了让
 * activeRealm()能直接把区域名当 realm用。
 */
 private String regionFilter = "all";

 /**
 * pillKeys已经创建过的一级药丸 key（3.76）。
 *
 *为什么要记：openai-compat的实例名来自**服务端配置**（lobsterai /
 * tokenrouter /任意），编译期不可能枚举。所以药丸要**动态补**——
 *从 /admin/accounts返回的 realm里发现没见过的，就补一个。
 *
 *用集合去重而不是每次重建整行：重建会让用户正在点的药丸闪一下、
 *也会丢掉滚动位置。
 */
 private final java.util.Set<String> pillKeys = new java.util.HashSet<>();
    private String query = "";
    /** loadGen 请求世代号：搜索/切域时自增，用于丢弃乱序返回的过期响应。 */
    private int loadGen;
    /** loadDebounce 搜索防抖定时器（连续输入只发最后一次）。 */
    private Runnable loadDebounce;
    private Runnable loop;
    /** balanceLoop 余额自动刷新循环（1 分钟一轮，逐号串行刷）。 */
    private Runnable balanceLoop;
    /**
     * balanceBusy 本轮余额刷新是否在途。防止上一轮还没刷完（上游慢 / 超时）
     * 下一轮就又进来——否则慢上游会把请求堆叠，越堆越多。
     */
    private boolean balanceBusy;
    /**
     * balanceNextMs 下一次余额轮询的间隔（退避后动态变化）。
     *
     * 初始为 BALANCE_POLL_MS。一整轮里**一个号都没成功**时翻倍，封顶
     * BALANCE_POLL_MAX_MS；有任一成功即复位。见 BALANCE_POLL_MAX_MS 注释。
     */
    private long balanceNextMs = BALANCE_POLL_MS;
 /**
 * balanceRound余额轮询的轮次计数（3.42）。
 *
 *只用于算"这一轮从列表的哪个位置开始刷"：固定从头部开始会让末尾的账号
 *长期轮不到（MiniMax就是这样一直显示「—」）。见 refreshBalances。
 */
 private long balanceRound;
    /** 本轮余额刷新是否至少有一个号成功（用于决定下一轮退避还是复位）。 */
    private boolean balanceAnyOK;

    public AccountsPage(MainActivity host, GatewayApi api) {
        super(host);
        this.main = host;
        this.api = api;
    }

    @Override
    public String title() { return "账号"; }

    @Override
    protected View build(Context c) {
        LinearLayout col = Ui.column(c);
        int p = Ui.dp(c, Design.PAD_PAGE);
        col.setPadding(p, p, p, Ui.dp(c, 24f));

        // ── 工具条：搜索 + 域过滤 ────────────────────────────────────────────
        searchBox = new EditText(c);
        searchBox.setHint("搜索昵称或 UID");
        searchBox.setSingleLine(true);
        searchBox.setTextSize(Design.FS_SMALL);
        searchBox.setTextColor(Design.TEXT_PRIMARY());
        searchBox.setHintTextColor(Design.TEXT_TERTIARY());
        searchBox.setBackground(Ui.solid(Design.GLASS_FILL(), Design.RADIUS_INPUT,
            Design.GLASS_STROKE(), Design.STROKE_HAIR, c));
        searchBox.setPadding(Ui.dp(c, 14f), Ui.dp(c, 11f), Ui.dp(c, 14f), Ui.dp(c, 11f));
        // 输入即筛选（本地节流交给轮询周期：打字期间不发请求，松手后自然生效）。
        searchBox.addTextChangedListener(new android.text.TextWatcher() {
            @Override public void beforeTextChanged(CharSequence s, int a, int b, int d) {}
            @Override public void onTextChanged(CharSequence s, int a, int b, int d) {}
            @Override public void afterTextChanged(android.text.Editable e) {
                query = e.toString().trim();
                if (query.length() == 0 || query.length() >= 2) load(false);
            }
        });
    // 顶层分类：文本账号 / 图片账号（GPT）
    kindRow = Ui.row(c);
    col.addView(kindRow);
    renderKindRow(c);
    col.addView(Ui.gap(c, Design.GAP_SM));
        col.addView(searchBox, Ui.lp(ViewGroup.LayoutParams.MATCH_PARENT, Ui.dp(c, 46f)));
        col.addView(Ui.gap(c, Design.GAP));

        // ── 一级筛选：平台（3.45）────────────────────────────────────────
        //
        // 不列 8 个 realm、只列 7 个平台的原因见 platformFilter 字段注释。
        // 药丸用横滑容器装：7 个在 320dp 窄屏上放不下（从第 6 个开始就被挤出屏幕点不到）。
        filterRow = Ui.row(c);
        mkPlatformPill(c, filterRow, "all", "全部");
        mkPlatformPill(c, filterRow, "wb", "WorkBuddy");
        mkPlatformPill(c, filterRow, "codearts", "CodeArts");
        mkPlatformPill(c, filterRow, "trae", "Trae");
        mkPlatformPill(c, filterRow, "qoder", "Qoder");
        mkPlatformPill(c, filterRow, "minimax", "MiniMax");
        mkPlatformPill(c, filterRow, "monkeycode", "MonkeyCode");
		// 3.79：两个新平台。**药丸是固定存在的**，不依赖「有没有账号」——
		// 否则用户导入账号前根本看不到入口，也就无法确认这个域已经接好了。
		// （3.76 的动态补丸仍保留，用于 openai-compat 那种配置里才有的实例名。）
		mkPlatformPill(c, filterRow, "xiaohuanxiong", "小浣熊");
		mkPlatformPill(c, filterRow, "lobsterai", "LobsterAI");
        android.widget.HorizontalScrollView filterScroll = new android.widget.HorizontalScrollView(c);
        filterScroll.setHorizontalScrollBarEnabled(false);
        filterScroll.addView(filterRow);
        col.addView(filterScroll);

        // ── 二级筛选：区域（3.45）────────────────────────────────────────
        //
        // 只在所选平台**确实有多个区域**时显示（WorkBuddy 的 cn+global、
        // MonkeyCode 的 .com+.net）；其余平台整行 GONE —— 否则白多一行。
        // 内容由 rebuildRegionRow() 按平台重建。
        regionRow = Ui.row(c);
        regionScroll = new android.widget.HorizontalScrollView(c);
        regionScroll.setHorizontalScrollBarEnabled(false);
        regionScroll.addView(regionRow);
        regionScroll.setVisibility(View.GONE);
        col.addView(regionScroll);
        // 页面重建时按当前平台恢复二级行：否则切到 WorkBuddy、离开页面再回来，
        // 一级药丸还亮着「WorkBuddy」但二级区域行不见了 —— 筛选状态与 UI 不一致。
        rebuildRegionRow(c);
        col.addView(Ui.gap(c, Design.GAP));

        LinearLayout head = Ui.row(c);
        countView = Ui.label(c, "加载中…");
        // ★ 宽度约束（2.31 修）：countView 在加载失败时会变成很长的一句
        // （如「读取失败：missing or invalid API key」）。它原本没有任何宽度
        // 约束，加上 spacer 把按钮推到右边，于是长文案会**把「＋ 添加账号」
        // 顶出屏幕**（用户实测：按钮只露出一半、点不到）。
        //
        // 修法：让它占满剩余空间（weight=1）并在超长时省略号截断 —— 文字再多
        // 也只吃自己的那份宽度，按钮永远贴右可见。spacer 随之不再需要。
        countView.setSingleLine(true);
        countView.setEllipsize(android.text.TextUtils.TruncateAt.END);
        head.addView(countView, Ui.lpw(1f));
        TextView refresh = Ui.text(c, "刷新", Design.FS_MICRO, Design.ACCENT());
        Ui.asGhostButton(c, refresh);
        refresh.setOnClickListener(v -> load(true));
        head.addView(refresh);
        head.addView(Ui.gap(c, Design.GAP_SM));
        TextView add = Ui.text(c, "＋ 添加账号", Design.FS_MICRO, Design.TEXT_ON_ACCENT());
        Ui.asPrimaryButton(c, add);
        add.setOnClickListener(v -> main.openLoginWizard());
        head.addView(add);
        col.addView(head);
        col.addView(Ui.gap(c, Design.GAP_SM));

        // 第二行：导出 / 导入。
        //
        // 为什么单独占一行而不挤进上面那行：head 行已有「刷新 + 添加账号」两个按钮，
        // 再塞两个会在窄屏（320dp）上换行错位；而这两个是**低频高风险**操作
        // （导出会把 token 明文带出设备），与高频的刷新/添加分开也更符合视觉层级。
        LinearLayout ioRow = Ui.row(c);
        TextView exportAll = Ui.text(c, "导出全部", Design.FS_MICRO, Design.TEXT_SECONDARY());
        Ui.asGhostButton(c, exportAll);
        exportAll.setOnClickListener(v -> exportAllAccounts());
        ioRow.addView(exportAll);
        ioRow.addView(Ui.gap(c, Design.GAP_SM));
        TextView importBtn = Ui.text(c, "导入", Design.FS_MICRO, Design.TEXT_SECONDARY());
        Ui.asGhostButton(c, importBtn);
        importBtn.setOnClickListener(v -> importAccounts());
        ioRow.addView(importBtn);
        ioRow.addView(Ui.spacer(c));
        // 「清全部冷却」：一键清掉全池的冷却 + 连败降权（2.25）。
        //
        // 放在这一行（低频/全局操作行）而不是每张卡片里：它是"大面积中招"的应对 ——
        // 切网/断网会让多个号在同一分钟内被喂满连败降权，面板上一排倒计时，
        // 逐个点太慢。单号入口在卡片展开区的"清冷却"。
        TextView clearAll = Ui.text(c, "清全部冷却", Design.FS_MICRO, Design.WARN());
        Ui.asGhostButton(c, clearAll);
        clearAll.setOnClickListener(v -> confirmClearAllCooling());
        ioRow.addView(clearAll);
        col.addView(ioRow);

        emptyView = Ui.label(c, "");
        emptyView.setPadding(Ui.dp(c, 4f), Ui.dp(c, Design.GAP), 0, 0);
        emptyView.setVisibility(View.GONE);
        col.addView(emptyView);

        listBox = Ui.column(c);
        col.addView(listBox);

        ScrollView sv = new ScrollView(c);
        sv.setClipToPadding(false);
        sv.addView(col);
        return sv;
    }

/**
 * fmtPoints积分显示：整数就显示整数，有小数保留1位（上游给的是字符串"771.248"）。
 *
 *★必须放在外层类：AccountCard是**内部非静态类**，Java不允许在其中声明
 * static方法（Illegal static declaration in inner class）。
 */
 static String fmtPoints(double v) {
 if (v <0) return "—";
 if (Math.abs(v - Math.rint(v)) <1e-6) return String.valueOf((long) Math.rint(v));
 return String.format(java.util.Locale.US, "%.1f", v);
 }

    /**
     * mkPill 造一个未绑定点击的筛选药丸（样式与几何统一）。
     *
     * ★ 3.42 的两条硬约定，改这里之前先读：
     *   ① setFocusable(false)：可点击的 TextView 默认会抢焦点，父容器随即「把焦点
     *     滚进可视区」—— 表现就是点一下整块内容跳一下。药丸是纯筛选按钮，不需要焦点。
     *   ② 固定 minHeight：选中态换的是背景 drawable（实心 ↔ 描边），若两者 inset 不同
     *     就会让药丸高度变一点，整行随之上下移几像素 —— 多点几次就「越点越往下」。
     */
    private TextView mkPill(Context c, String label) {
        TextView pill = Ui.text(c, label, Design.FS_MICRO, Design.TEXT_SECONDARY());
        pill.setPadding(Ui.dp(c, 12f), Ui.dp(c, 7f), Ui.dp(c, 12f), Ui.dp(c, 7f));
        pill.setGravity(Gravity.CENTER);
        pill.setFocusable(false);
        pill.setFocusableInTouchMode(false);
        pill.setMinHeight(Ui.dp(c, 30f));
        return pill;
    }

    /** mkPlatformPill一级药丸：切平台时重置二级区域并重载列表。 */
    private void mkPlatformPill(Context c, LinearLayout row, final String key, String label) {
 final TextView pill = mkPill(c, label);
 pill.setTag(key);
 pillKeys.add(key);
 paintFilter(c, pill, key.equals(platformFilter));
        pill.setOnClickListener(v -> {
            if (key.equals(platformFilter)) return; // 重复点不重建、不重载
            platformFilter = key;
            regionFilter = "all";                 // 换平台后二级回到「全部区域」
            repaintPills(row, platformFilter);
 rebuildRegionRow(c);
 load(false);
 });
 row.addView(pill);
 row.addView(Ui.gap(c, Design.GAP_SM -2f));
 }

 /**
 * ensureDynamicPills从账号列表里发现未知 realm，动态补一级药丸（3.76）。
 *
 * ──为什么需要它 ──────────────────────────────────────────────
 *
 * openai-compat的实例名来自**服务端配置**（config.json的
 * openai_compat.instances[].name），编译期不可能枚举。而面板的一级
 *筛选药丸是写死的7个平台 ——于是用户配了实例、导入了 Key、模型广场
 *也能用，**筛选栏里却永远看不到那个平台**，只能从「全部」里翻。
 *
 * ──为什么从 accounts推断而不是另开接口 ────────────────────────
 *
 * /admin/accounts返回的每条账号都带 realm字段，而 compat账号的
 * realm就是实例名（导入时由 SetRealmForCompat设）。所以「账号列表里
 *出现过的 realm」就是「当前真有账号的域」——比另加一个 /realms
 *接口少一次往返，也不会出现两边不一致。
 *
 *代价：**该域一个账号都没有时，药丸不会出现**。这是刻意的 ——空药丸
 *点进去必然是空列表，反而让用户以为坏了。域存在但没号的情况，
 *首页「上游域」卡片会显示「未配置」。
 */
 private void ensureDynamicPills(List<Map<String, Object>> accounts) {
 if (accounts == null || accounts.isEmpty()) return;
 boolean added = false;
 for (Map<String, Object> a : accounts) {
 String r = Json.str(a, "realm", "");
 if (r.isEmpty() || pillKeys.contains(r)) continue;
 //已知的合并平台子域：它们的药丸是 wb / qoder / monkeycode，
 //再为子域单独出一个药丸会让同一个号出现两次筛选入口。
 if ("cn".equals(r) || "global".equals(r)
 || "qoder-intl".equals(r) || "monkeycode-intl".equals(r)) continue;
 //药丸标签直接用 realm名：实例名本身就是用户起的标识（lobsterai /
 // tokenrouter），再编一个中文名反而要靠映射表维护。
 mkPlatformPill(ctx, filterRow, r, r);
 added = true;
 }
 if (!added) return;
 //补完后重画一遍选中态：新药丸是默认未选中样式，旧药丸要保持高亮。
 repaintPills(filterRow, platformFilter);
 }

    /** mkRegionPill 二级药丸：只改区域过滤，不动一级。 */
    private void mkRegionPill(Context c, LinearLayout row, final String key, String label) {
        final TextView pill = mkPill(c, label);
        pill.setTag(key);
        paintFilter(c, pill, key.equals(regionFilter));
        pill.setOnClickListener(v -> {
            if (key.equals(regionFilter)) return;
            regionFilter = key;
            repaintPills(row, regionFilter);
            load(false);
        });
        row.addView(pill);
        row.addView(Ui.gap(c, Design.GAP_SM - 2f));
    }

    /**
     * repaintPills 按选中值重绘一行药丸，并**保持横向滚动位置**。
     *
     * 改背景会触发重新测量，HorizontalScrollView 可能把 scrollX 归零 ——
     * 在用户眼里就是「点一下整行左右跳」。所以重绘前后把 scrollX 再压回去。
     */
    private void repaintPills(LinearLayout row, String selected) {
        final android.view.ViewParent vp = row.getParent();
        final int keepX = vp instanceof android.widget.HorizontalScrollView
            ? ((android.widget.HorizontalScrollView) vp).getScrollX() : 0;
        for (int i = 0; i < row.getChildCount(); i++) {
            View child = row.getChildAt(i);
            if (!(child instanceof TextView)) continue;
            TextView t = (TextView) child;
            paintFilter(ctx, t, selected.equals(String.valueOf(t.getTag())));
        }
        if (vp instanceof android.widget.HorizontalScrollView) {
            final android.widget.HorizontalScrollView hs = (android.widget.HorizontalScrollView) vp;
            hs.post(() -> hs.scrollTo(keepX, 0));
        }
    }

    /**
     * rebuildRegionRow 按当前平台重建二级区域行，并决定是否显示。
     *
     * 单一区域的平台（CodeArts / Trae / Qoder / MiniMax / 全部）整行隐藏：
     * 多一行只有「全部区域 + 唯一区域」两个药丸的筛选栏，除了占地方没有信息。
     */
    private void rebuildRegionRow(Context c) {
        regionRow.removeAllViews();
        String[] regions = platformRegions(platformFilter);
        if (regions == null) {
            regionScroll.setVisibility(View.GONE);
            return;
        }
        regionScroll.setVisibility(View.VISIBLE);
        mkRegionPill(c, regionRow, "all", "全部区域");
        for (String r : regions) mkRegionPill(c, regionRow, r, regionLabel(r));
    }

    /** platformRealms 平台 → 其下**所有** realm（逗号拼接，直接作为 ?realm= 的取值）。 */
    private static String platformRealms(String platform) {
        switch (platform) {
            case "wb":         return "cn,global";
            case "qoder":      return "qoder,qoder-intl";
            case "monkeycode": return "monkeycode,monkeycode-intl";
            case "all":        return "all";
            default:             return platform; // codearts/trae/qoder/minimax 与 realm 同名
        }
    }

    /** platformRegions 平台下的区域键（realm 值）；null = 单一区域，不出二级行。 */
    private static String[] platformRegions(String platform) {
        switch (platform) {
            case "wb":         return new String[]{"cn", "global"};
            case "qoder":      return new String[]{"qoder", "qoder-intl"};
            case "monkeycode": return new String[]{"monkeycode", "monkeycode-intl"};
            default:             return null;
        }
    }

    /**
     * regionLabel 区域键 → 展示名。
     *
     * 带上站点域名而不是只写「国内 / 国际」：两个平台下都有国内与国际，
     * 只用方向词会让用户分不清点的是哪个产品的哪一站。
     */
    private static String regionLabel(String realm) {
        switch (realm) {
            case "cn":              return "国内 CodeBuddy";
            case "global":          return "国际 WorkBuddy";
            case "qoder":            return "国内 .cn";
            case "qoder-intl":       return "国际 .com";
            case "monkeycode":      return "国内 .com";
            case "monkeycode-intl": return "国际 .net";
            default:                  return Design.realmLabel(realm);
        }
    }

    /**
     * activeRealm 当前两级筛选实际要请求的 realm 串。
     *
     * 二级选「全部区域」时把该平台的所有 realm 拼成逗号串（服务端支持多值，
     * 见 parseRealmFilter）；选了具体区域就只发那一个。过滤仍然只发生在服务端，
     * 客户端不做第二套筛选 —— 否则「筛选出 N / M」的口径会有两份。
     */
    private String activeRealm() {
        if ("all".equals(platformFilter)) return "all";
        if ("all".equals(regionFilter)) return platformRealms(platformFilter);
        return regionFilter;
    }


    private void paintFilter(Context c, TextView t, boolean on) {
        if (on) {
            t.setTextColor(Design.TEXT_ON_ACCENT());
            t.setBackground(Ui.solid(Design.ACCENT(), Design.RADIUS_PILL, c));
        } else {
            t.setTextColor(Design.TEXT_SECONDARY());
            t.setBackground(Ui.solid(Design.GLASS_FILL(), Design.RADIUS_PILL,
                Design.GLASS_STROKE(), Design.STROKE_HAIR, c));
        }
    }

    // ── 生命周期 ────────────────────────────────────────────────────────────

    @Override
    public void onEnter() {
        if (loop == null) {
            loop = new Runnable() {
                @Override
                public void run() {
                    load(false);
                    tick(this, POLL_MS);
                }
            };
        }
        if (balanceLoop == null) {
            balanceLoop = new Runnable() {
                @Override
                public void run() {
                    refreshBalances();
                    // 用动态周期（退避后变长），而非固定 BALANCE_POLL_MS。
                    tick(this, balanceNextMs);
                }
            };
        }
        tick(loop, 0);
        // 首次进入立即刷一轮余额（不等 60 秒），让运维一眼看到实时积分。
        // 后续每 BALANCE_POLL_MS 一轮。
        tick(balanceLoop, 0);
    }

    @Override
    public void onLeave() {
        // stopAll 会一并清掉 balanceLoop 与在途的 per-account 回调——
        // 页面离开后**不再产生任何上游请求**（这是"不看就不刷"的落点）。
        // balanceBusy 需手工复位：它记录的是"在途"语义，若离开时恰好有请求在跑，
        // 其回调被清掉后再也不会复位，下次进页面就会永久卡在 busy 而不再刷新。
        stopAll();
        balanceBusy = false;
        // 退避状态一并复位：下次进页面按正常周期从头来，不继承上次的惩罚。
        balanceNextMs = BALANCE_POLL_MS;
        balanceAnyOK = false;
    }

    /**
     * refreshBalances 逐号刷新实时积分（静默：不弹 toast，不打断展开态）。
     *
     * 为什么**逐个串行**而不是并发打全部号：本循环每分钟一轮，并发打 N 个号会在
     * 上游侧形成同相位的小脉冲（齐步走的请求最容易触发频控）。串行 + 每号完成后再发
     * 下一个，天然把请求摊开。代价是 4 个号要几秒才刷完，但界面是就地更新，
     * 用户看到的是逐个数字跳动，体验反而更自然。
     *
     * 只刷**当前列表里已存在的卡片**：列表为空（未加载完 / 搜不到）时什么都不做，
     * 避免为屏幕上都看不到的账号白白打上游。
     */
    private void refreshBalances() {
        if (balanceBusy) return;                 // 上一轮未完成：跳过本轮，不堆叠
        List<String> uids = new ArrayList<>(cards.keySet());
 if (uids.isEmpty()) return;
 //★3.42：轮转起点，别每轮都从第1个号开始。
 //
 //原来固定从列表头刷到尾，16个号串行——MiniMax排在最后，前面的慢号
 //（qoder/trae的余额接口常要1~3秒）把本轮时间吃光，它经常整轮轮不到，
 //卡片上就一直显示「—」（用户报「余额显示时间有点久/刷新没用」）。
 //按轮次把起点推一位，每个号都有机会排第一，最坏等待从"永远"变成 N轮一次。
 balanceRound++;
 Collections.rotate(uids, -(int)(balanceRound % uids.size()));
        balanceBusy = true;
        balanceAnyOK = false;                    // 每轮开头复位，由回调置位
        refreshBalanceAt(uids, 0);
    }

    /**
     * refreshBalanceAt 刷新 uids 中第 i 个账号的余额，完成后递归处理 i+1。
     *
     * 用递归而非 for + 阻塞等待：Bg.run 是异步的（回调在主线程），
     * 串行语义只能靠"上一个的回调里发起下一个"来表达。
     */
    private void refreshBalanceAt(final List<String> uids, final int i) {
        if (i >= uids.size()) {
            balanceBusy = false;
            // 本轮结束：整轮全失败则退避翻倍（封顶），有任一成功则立即复位。
            // 这样上游整体 401 时不会无限空打，恢复后又能马上回到 60s。
            if (balanceAnyOK) {
                balanceNextMs = BALANCE_POLL_MS;
            } else {
                long doubled = balanceNextMs * 2;
                balanceNextMs = doubled > BALANCE_POLL_MAX_MS ? BALANCE_POLL_MAX_MS : doubled;
            }
            return;
        }
        final String uid = uids.get(i);
        Bg.run(host, "balance:" + uid, () -> api.accountBalance(uid), (d, err) -> {
            // 页面已离开：回调已由 stopAll 清掉，这里只是防御（Bg 回调可能已在途）。
            // 不置 balanceBusy，交给 onLeave 的统一复位负责。
            if (err == null && d != null) {
                long credits = Json.num(d, "credits", -1);
                // 就地把卡片上的数字改掉，**不调 render()**：整表重绘会重建视图、
                // 打断展开态与滚动位置（见类头注释的"状态保持"约束）。
AccountCard card = cards.get(uid);
 //★3.42：MiniMax域的余额接口回的是「今日签到积分」（没有 credits）。
 //用户反馈「刷新积分也没有用」——因为原来只读 credits字段，而本域
 //根本没有这个字段，界面永远是0/—。这里顺手把数字写到卡片上。
 //余额（真实总剩余）：本域卡片显示的就是这个数。
 //★3.42：**先写余额再写今日积分**——反过来的话，余额到达前会先闪一下
 //今日积分（用户实测"先显示400再显示总余额"）。
 double ptsBal = Json.num(d, "points_balance", -1);
 if (card != null && ptsBal >=0) {
 card.setSigninBalance(ptsBal);
 }
 long signinPts = Json.num(d, "today_points", -1);
 if (card != null && signinPts >=0) {
 card.setSigninPoints(signinPts);
 }
 if (card != null && credits >=0) {
                    // 无 balance_error 才是"读到权威值"——此时 0 算真实确认。
                    boolean ok0 = Json.str(d, "balance_error", "").isEmpty();
                    card.setCreditsConfirmed(credits, ok0);
                    // ★ 积分构成（buckets）+ plan 层级（2.43）：Qoder 的积分分桶
                    // （userQuota 订阅额 + addOnQuota 签到/活动），只显示总量看不出
                    // "哪个桶有、各自多少"。plan 解释"为何签不到"（Free 无签到资格）。
                    card.setBalanceDetail(Json.str(d, "plan", ""), Json.map(d, "buckets"));
                }
                balanceAnyOK = true;             // 有号成功：本轮不算全败
            }
            // 单个号失败（上游超时 / 号已失效）不中断整轮：继续刷下一个，
            // 下一轮自然重试（若整轮全败，下一轮周期已退避拉长）。
            refreshBalanceAt(uids, i + 1);
        });
    }

    /**
     * load 拉账号列表。
     *
     * 用**世代号（loadGen）+ 防抖**，而不是直接发请求：
     *
     *   1. 搜索框每次按键都会触发 load。Bg.run 的去重 key 含 query，因此每个
     *      不同的关键词都是独立请求，连打 "abc" 会发 3 个。
     *   2. 这些请求**无法取消**，且返回顺序无保证。若 "ab" 的响应晚于 "abc"
     *      到达，它会把列表覆盖成"ab 的结果"—— 用户看到搜索结果闪回、与输入
     *      不一致。
     *
     * 世代号让过期的响应被丢弃；防抖让连续输入只发最后一个（也能省流量）。
     */
    /** 顶层分类（文本账号 / 图片账号 GPT）。 */
    private void renderKindRow(Context c) {
        if (kindRow == null) return;
        kindRow.removeAllViews();
        String[][] kinds = {{"text", "文本账号"}, {"image", "图片账号 GPT"}};
        for (int i = 0; i < kinds.length; i++) {
            final String key = kinds[i][0];
            TextView t = Ui.text(c, kinds[i][1], Design.FS_MICRO, Design.TEXT_SECONDARY());
            t.setPadding(Ui.dp(c, 14f), Ui.dp(c, 8f), Ui.dp(c, 14f), Ui.dp(c, 8f));
            t.setGravity(android.view.Gravity.CENTER);
            t.setFocusable(false);
            t.setFocusableInTouchMode(false);
            t.setMinHeight(Ui.dp(c, 30f));
            paintFilter(c, t, key.equals(accKind));
            t.setOnClickListener(v -> {
                if (key.equals(accKind)) return;
                accKind = key;
                renderKindRow(c);
                load(false);
            });
            kindRow.addView(t);
            if (i < kinds.length - 1) kindRow.addView(Ui.gap(c, Design.GAP_SM - 2f));
        }
    }

    /** 拉图片账号（ChatGPT token 池，网关代出去取）。 */
    private void loadImages(final boolean manual) {
        countView.setText("加载中…");
        Bg.run(host, "img-tokens", () -> api.imagesTokens(), (d, err) -> {
            if (err != null) {
                countView.setText("读取失败：" + DashboardPage.messageOf(err));
                countView.setTextColor(Design.DANGER());
                return;
            }
            countView.setTextColor(Design.TEXT_SECONDARY());
            renderImageTokens(d);
            if (manual) toast("已刷新");
        });
    }


    /** 渲染 token 池：说明 + 添加入口 + 每个 token 一张卡。 */
    private void renderImageTokens(Map<String, Object> d) {
        listBox.removeAllViews();
        cards.clear();

        Map<String, Object> stats = Json.map(d, "stats");
        int total = (int) Json.num(stats, "total", 0);
        int active = (int) Json.num(stats, "active", 0);
        int cooling = (int) Json.num(stats, "cooling", 0);
        countView.setText("ChatGPT 账号 " + total + " 个 · 可用 " + active
            + (cooling > 0 ? " · 冷却 " + cooling : ""));

        listBox.addView(Ui.micro(ctx,
            "图片账号 = ChatGPT 网页版的 accessToken。它只在生成图片时用到，"
            + "与文本账号的轮询/冷却账本互不影响；额度耗尽时上游会自动让它冷却。"));
        listBox.addView(Ui.gap(ctx, Design.GAP));

        TextView add = Ui.text(ctx, "＋ 添加 ChatGPT 账号", Design.FS_MICRO, Design.TEXT_ON_ACCENT());
        Ui.asPrimaryButton(ctx, add);
        add.setOnClickListener(v -> showAddImageToken());
        LinearLayout addRow = Ui.row(ctx);
        addRow.addView(add);
        listBox.addView(addRow);
        listBox.addView(Ui.gap(ctx, Design.GAP));

        java.util.List<Map<String, Object>> list = Json.arrOfMaps(Json.map(d, "tokens"), "default");
        if (list.isEmpty()) {
            listBox.addView(Ui.label(ctx, "还没有 ChatGPT 账号。点上面的按钮贴一个 accessToken 即可。"));
            return;
        }
        for (Map<String, Object> t : list) {
            listBox.addView(imageTokenCard(t));
            listBox.addView(Ui.gap(ctx, Design.GAP_SM));
        }
    }

    /** 一个 token 的摘要卡（token 已由上游打码，可安全展示）。 */
    private View imageTokenCard(Map<String, Object> t) {
        LinearLayout card = Ui.card(ctx);
        LinearLayout row = Ui.row(ctx);
        String note = Json.str(t, "note", "");
        String st = Json.str(t, "status", "");
        row.addView(Ui.text(ctx, note.isEmpty() ? "ChatGPT 账号" : note,
            Design.FS_BODY, Design.TEXT_PRIMARY()), Ui.lpw(1f));
        int color = "active".equals(st) ? Design.OK()
            : ("cooling".equals(st) ? Design.WARN() : Design.MUTED());
        String label = "active".equals(st) ? "可用"
            : ("cooling".equals(st) ? "冷却中" : ("expired".equals(st) ? "已过期" : st));
        row.addView(Ui.badge(ctx, label, color));
        card.addView(row);
        card.addView(Ui.gap(ctx, Design.GAP_XS));
        card.addView(Ui.micro(ctx, "已用 " + (long) Json.num(t, "use_count", 0)
            + " 次 · 失败 " + (long) Json.num(t, "fail_count", 0)
            + " · " + Json.str(t, "token", "")));
        return card;
    }


    /** 弹输入框贴 accessToken（免费号没有可编程登录，只能从浏览器取）。 */
    private void showAddImageToken() {
        final EditText input = new EditText(ctx);
        input.setHint("粘贴 accessToken（eyJhbGciOiJSUz…，约 2000 字符）");
        input.setTextSize(Design.FS_MICRO);
        input.setSingleLine(false);
        input.setMaxLines(4);

        final EditText noteIn = new EditText(ctx);
        noteIn.setHint("备注（可选，便于区分多个号）");
        noteIn.setTextSize(Design.FS_MICRO);
        noteIn.setSingleLine(true);

        LinearLayout box = Ui.column(ctx);
        box.setPadding(Ui.dp(ctx, 20f), Ui.dp(ctx, 8f), Ui.dp(ctx, 20f), 0);
        box.addView(input);
        box.addView(Ui.gap(ctx, Design.GAP_SM));
        box.addView(noteIn);

        new android.app.AlertDialog.Builder(host)
            .setTitle("添加 ChatGPT 账号")
            .setView(box)
            .setPositiveButton("添加", (dg, w) -> {
                String tk = input.getText().toString().trim();
                if (tk.isEmpty()) {
                    toast("先贴 accessToken");
                    return;
                }
                Bg.run(host, "img-add",
                    () -> api.imagesTokenAdd(tk, noteIn.getText().toString().trim()),
                    (d, err) -> {
                        if (err != null) {
                            toast("添加失败：" + DashboardPage.messageOf(err));
                            return;
                        }
                        toast("已添加");
                        load(true);
                    });
            })
            .setNegativeButton("取消", null)
            .show();
    }


    private void load(final boolean manual) {
 // 图片账号走另一张表（chatgpt2api 的 token 池），与 pool 无关。
 if ("image".equals(accKind)) {
  loadImages(manual);
  return;
 }
        // 两级筛选 → 一个 realm 串（多值用逗号，服务端会拆开）。
        final String rf = activeRealm();
        final String q = query;

        if (manual) {
            // 手动刷新（下拉/点按钮）立即执行，不等防抖。
            handler.removeCallbacks(loadDebounce);
            doLoad(rf, q, true);
            return;
        }
        // 自动触发（搜索输入、轮询）：延迟一小段，期间若又有输入则重置计时。
        // 320ms 约等于一次连续打字的间隔，够合并掉中间态。
        loadDebounce = () -> doLoad(rf, q, false);
        handler.removeCallbacks(loadDebounce);
        tick(loadDebounce, 320);
    }

    private void doLoad(final String rf, final String q, final boolean manual) {
        final int gen = ++loadGen;
        Bg.run(host, "accounts:" + rf + ":" + q,
            () -> api.accounts(rf, q), (d, err) -> {
                // 期间又发起了新请求（含改关键词/切域）→ 本次结果已过期，丢弃。
                if (gen != loadGen) return;
                if (err != null) {
                    countView.setText("读取失败：" + DashboardPage.messageOf(err));
                    countView.setTextColor(Design.DANGER());
                    return;
                }
                countView.setTextColor(Design.TEXT_SECONDARY());
                render(d, rf, q);
                if (manual) toast("已刷新");
            });
    }

    private void render(Map<String, Object> d, String rf, String q) {
 List<Map<String, Object>> accounts = Json.arrOfMaps(d, "accounts");
 // ★3.76：从账号里发现**没见过的 realm**，动态补一级药丸。
 //
 //为什么放在 render（而不是 build）：实例名来自服务端配置，build时
 //根本不知道有哪些。只有拿到账号列表才可能知道。
 ensureDynamicPills(accounts);
 int count = (int) Json.num(d, "count", accounts.size());
        int total = (int) Json.num(d, "total", accounts.size());

        boolean filtered = !"all".equals(rf) || !q.isEmpty();
        countView.setText(filtered
            ? "筛选出 " + count + " / " + total + " 个账号"
            : "共 " + total + " 个账号");

        if (accounts.isEmpty()) {
            emptyView.setVisibility(View.VISIBLE);
            emptyView.setText(total == 0
                ? "账号池为空。点「＋ 添加账号」登录 CodeBuddy / WorkBuddy / Trae / Qoder / MiniMax"
                    + " / MonkeyCode，或到「设置」页查看 CodeArts AK/SK 配置说明。"
                : "没有匹配的账号，试试换个关键词或切回「全部」。");
            removeAllCards();
            return;
        }
        emptyView.setVisibility(View.GONE);

        // 复用卡片：先标记旧卡，按新数据更新/新建，最后删掉未被访问的旧卡。
        Map<String, AccountCard> seen = new LinkedHashMap<>();
        // 选号权重（2.61）：服务端在顶层 weights map 里给 uid→权重，注入每条账号
        // 便于卡片详情直接读（避免改 AccountCard 的签名）。
        Map<String, Object> weights = Json.map(d, "weights");
        for (Map<String, Object> a : accounts) {
            String uid = Json.str(a, "uid", "");
            if (uid.isEmpty()) continue;
            if (weights != null && weights.get(uid) instanceof Number) {
                a.put("weight", weights.get(uid));
            }
            AccountCard card = cards.get(uid);
 if (card == null) {
 card = new AccountCard(uid);
 cards.put(uid, card);
 //★3.42：间距用**卡片自己的 bottomMargin**，绝不再额外 addView(Ui.gap)。
 //
 //这就是用户报的「卡片自己往下掉」的真因：原来每新增一张卡都
 // listBox.addView(Ui.gap(GAP_SM))，而删卡时只 removeView(card.root)——
 //**gap没人删**。于是每切一次筛选（或每轮增量里新建/回收卡片）就攒下
 //一批空 gap；过滤到只剩1个号时，那张卡被前面十几个空 gap顶到底部，
 //看起来就是"自己往下飘"。margin跟着卡片走，删卡即删距，不会累积。
 LinearLayout.LayoutParams cardLp = new LinearLayout.LayoutParams(
 LinearLayout.LayoutParams.MATCH_PARENT,
 LinearLayout.LayoutParams.WRAP_CONTENT);
 cardLp.bottomMargin = Ui.dp(ctx, Design.GAP_SM);
 listBox.addView(card.root, cardLp);
 }
 Boolean ex = expanded.get(uid);
            // 先记住本次数据再 bind：bind() 内部会依据展开态重绘详情区，
            // 展开时需要立刻用这份最新数据渲染（否则要等下一次轮询才有内容）。
            // 注意顺序 —— 这里若漏调 remember，lastData 恒为 null，会导致
            // 「展开详情空白」「长按菜单永远判定为未停用」「查看原始 JSON 显示 null」
            // 三个连带故障（曾真实发生过）。
            card.remember(a);
            card.bind(a, ex != null && ex);
            seen.put(uid, card);
        }
        for (Map.Entry<String, AccountCard> e : new ArrayList<>(cards.entrySet())) {
 if (!seen.containsKey(e.getKey())) {
 listBox.removeView(e.getValue().root);
 cards.remove(e.getKey());
 expanded.remove(e.getKey());
 }
 }
 //★3.42防御：清掉任何**不属于当前卡片**的残留子视图。
 //
 //历史实现往 listBox里额外塞过 Ui.gap间距视图，而删卡时只删 root，
 //空 gap会一直留在容器里把后面的卡片往下顶（用户报的「自己会往下掉」）。
 //根因已改成卡片 margin，这里再兜一层：容器只允许装卡片本身。
 for (int i = listBox.getChildCount() -1; i >=0; i--) {
 View ch = listBox.getChildAt(i);
 boolean owned = false;
 for (AccountCard ac : cards.values()) {
 if (ac.root == ch) { owned = true; break; }
 }
 if (!owned) listBox.removeViewAt(i);
 }
 }

    private void removeAllCards() {
        listBox.removeAllViews();
        cards.clear();
    }

    // ── 卡片 ────────────────────────────────────────────────────────────────

    /** AccountCard 单个账号的卡片视图 + 数据绑定。 */
    private final class AccountCard {
        final String uid;
        final LinearLayout root;
        private final TextView realmBadge;
        private final TextView nameView;
        private final TextView uidView;
        private final TextView creditsView;
        private final TextView stateBadge;
        private final LinearLayout detailBox;
        private final LinearLayout actionsRow;
        private final TextView chevron;

        /**
         * displayName 最近一次 bind 拿到的**原始**昵称（未脱敏）。
         *
         * 为什么单独存一份而不是从 nameView.getText() 取：卡片标题是脱敏后的
         * （maskAccount），而导出提示需要知道"是不是手机号"才能给出合适的文案。
         * 从脱敏文本反推只能靠数星号个数，脆弱且易错。
         */
        private String displayName = "";

        /** displayName 返回原始昵称（仅用于文案，绝不直接展示给用户）。 */
        String displayName() { return displayName; }

        AccountCard(String uid) {
            this.uid = uid;
            Context c = ctx;

            root = Ui.column(c);
            root.setBackground(Ui.glass(c, 20f, false));
            root.setPadding(Ui.dp(c, 15f), Ui.dp(c, 13f), Ui.dp(c, 15f), Ui.dp(c, 13f));
            // ★ 触摸反馈（2.66）：整张卡可点（展开详情），此前按下去毫无反馈 ——
            // 这是"手感欠佳"最直接的来源（审计：Ui.ripple 定义在但全工程 0 调用）。
            Ui.tappable(root);
            // 卡片高度层级：列表项用普通档。
            root.setElevation(0f);   // 2.69：取消系统阴影（角部会糊灰，见 Ui.card 注释）

            LinearLayout head = Ui.row(c);
            realmBadge = Ui.badge(c, "?", Design.MUTED());
            head.addView(realmBadge);
            head.addView(Ui.gap(c, Design.GAP_SM));

            LinearLayout names = Ui.column(c);
            nameView = Ui.text(c, uid, Design.FS_BODY, Design.TEXT_PRIMARY());
            nameView.setTypeface(Typeface.create(Typeface.DEFAULT, Typeface.BOLD));
            uidView = Ui.micro(c, uid);
            names.addView(nameView);
            names.addView(uidView);
            head.addView(names, Ui.lpw(1f));

            LinearLayout right = Ui.column(c);
            right.setGravity(Gravity.END);
            // ★ 2.75：余额是每 60s 轮询刷新的数值（AccountsPage 有余额自动刷新），
            //   走等宽数字，避免刷新时数字宽度跳动导致整块卡片重排。
            creditsView = Ui.tnum(Ui.text(c, "—", Design.FS_BODY, Design.TEXT_PRIMARY()));
            creditsView.setGravity(Gravity.END);
            stateBadge = Ui.micro(c, "");
            right.addView(creditsView);
            right.addView(stateBadge);
            head.addView(right);

            chevron = Ui.text(c, "▾", Design.FS_SMALL, Design.TEXT_TERTIARY());
            chevron.setPadding(Ui.dp(c, Design.GAP_SM), 0, 0, 0);
            head.addView(chevron);
            root.addView(head);

            detailBox = Ui.column(c);
            detailBox.setVisibility(View.GONE);
            root.addView(detailBox);

            actionsRow = Ui.row(c);
            actionsRow.setVisibility(View.GONE);
            buildActions(c);
            root.addView(actionsRow);

            // 短按 = 展开详情；长按 = 操作菜单（避免误触：操作都改状态）。
            root.setOnClickListener(v -> toggle());
            root.setOnLongClickListener(v -> {
                showActionSheet();
                return true;
            });
        }

        private void buildActions(Context c) {
            actionsRow.setPadding(0, Ui.dp(c, Design.GAP), 0, 0);
            actionsRow.addView(action(c, "签到", Design.ACCENT(), v -> singleOp("checkin")));
            actionsRow.addView(Ui.gap(c, 6f));
            actionsRow.addView(action(c, "余额", Design.INFO(), v -> singleOp("balance")));
            actionsRow.addView(Ui.gap(c, 6f));
            actionsRow.addView(action(c, "保活", Design.OK(), v -> singleOp("keepalive")));
            actionsRow.addView(Ui.gap(c, 6f));
            // 「清冷却」：清掉冷却域 + 连败降权（2.25）。
            //
            // 为什么单独给一个按钮（而不是塞进"更多"菜单）：这是**高频、低风险、
            // 时间敏感**的操作 —— 切网后一排号显示"冷却 9 分 xx 秒"，用户每次都想
            // 立刻清掉继续用，藏进二级菜单每次多点两下。而降权的成因常是网络抖动
            // 而非账号真坏（成功率可能仍是 100%），清掉几乎没有副作用。
            // 用 WARN 色：提示它改状态，但不至于是"危险操作"。
            actionsRow.addView(action(c, "清冷却", Design.WARN(), v -> singleOp("clearCooling")));
            actionsRow.addView(Ui.gap(c, 6f));
            actionsRow.addView(action(c, "更多", Design.MUTED(), v -> showActionSheet()));
        }

        private TextView action(Context c, String label, int color, View.OnClickListener l) {
            TextView t = Ui.text(c, label, Design.FS_MICRO, color);
            t.setPadding(Ui.dp(c, 11f), Ui.dp(c, 7f), Ui.dp(c, 11f), Ui.dp(c, 7f));
            t.setGravity(Gravity.CENTER);
            t.setBackground(Ui.solid(Design.alpha(color, 0.16f), Design.RADIUS_PILL,
                Design.alpha(color, 0.34f), Design.STROKE_HAIR, c));
            // ★ 触摸反馈（2.66）：账号卡上的操作药丸（复登/清冷却/更多…）是**最高频**
            // 的点击区，此前按下去毫无反馈。涟漪色跟随该按钮的语义色，视觉上更贴合。
            Ui.tappable(t, color);
            t.setOnClickListener(l);
            return t;
        }

        void bind(Map<String, Object> a, boolean isExpanded) {
            Context c = ctx;
            String realm = Json.str(a, "realm", "");
            String nickname = Json.str(a, "nickname", "");
            long credits = Json.num(a, "credits", 0);

            realmBadge.setText(Design.realmLabel(realm));
            int rc = Design.realmColor(realm);
            realmBadge.setTextColor(rc);
            realmBadge.setBackground(Ui.pill(rc, c));

            nameView.setText(nickname.isEmpty() ? shortUid(uid) : maskAccount(nickname));
            uidView.setText(shortUid(uid));
            // ★3.42：MiniMax域不显示 credit数字，改显示「今日签到积分」。
 //原因：本域没有 credit概念，池里 credits恒为0 ——显示「0」会被读成
 //"额度用完了/号是空的"，而真相是"按天领的积分还没刷新"。未知时显示「—」。
 //★3.42：服务端会把最近一次签到面板读数随账号带下来（signin_points），
 //所以首屏就有数字，不必等余额轮询轮到它（MiniMax号在列表末尾）。
 long sp = Json.num(a, "signin_points", -1);
 if (sp >=0) signinPoints = sp;
 //★3.42：余额（真实总剩余）来自 membership_info，随账号带下来（signin_balance）。
 //卡片优先显示它——用户问的是"我还剩多少"，不是"今天领了多少"。
 double sb = Json.num(a, "signin_balance", -1);
 if (sb >=0) signinBalance = sb;
 // ★ 3.45：monkeycode（国内/国际）也是“积分域”：没有 WorkBuddy 的 credit 概念，
 // 池里 credits 恒为 0。卡片要显示 /wallet 的积分余额，不能落进「0」分支
 // （用户会把 0 读成“额度用完了”）。
 boolean pointsRealm = "minimax".equals(realm) || "monkeycode".equals(realm)
     || "monkeycode-intl".equals(realm);
 if (pointsRealm) {
 if (signinBalance >=0) {
 creditsView.setText(fmtPoints(signinBalance));
 } else if (signinPoints >=0) {
 creditsView.setText(String.valueOf(signinPoints));
 } else {
 creditsView.setText("—");
 }
 } else {
 creditsView.setText(formatCredits(credits));
 }
 displayName = nickname;


            // 状态徽章优先级：手动停用 > 系统禁用 > 冷却 > 连败降权 > 正常。
            // 顺序不可换：一个号可能同时"手动停用 + 冷却"，先报运维主动做的那件事。
            boolean manual = Json.bool(a, "manual_disabled", false);
            boolean disabled = Json.bool(a, "disabled", false);
            boolean cooling = Json.bool(a, "cooling", false);
            // 降权判据：字段**存在即降权**。服务端已把时间字段改成指针（pool.Status），
            // 零值直接缺省、不再是 "0001-01-01T00:00:00Z"，所以这里不需要再硬编码比对
            // 那个字面量——那是对协议缺陷的绕过补丁（同一处补丁当年漏打了 last_err，
            // 导致「最近失败」恒显示 01-01 00:00）。hasTime 是统一口径，见其注释。
            boolean degraded = hasTime(a, "degrade_until");
            // ★ 2.97：区分「凭证已死」与「暂时冷却」。两者此前都只显示一个「冷却 N秒」，
            // 用户分不清该「等一会」还是该「重新登录」——实测就踩过：三个号凭证早被上游
            // 作废（12153 invalid_grant），面板上却只是黄色冷却倒计时，等完了照样不可用。
            //
            // 判据用 disabled_reason 里的 session dead 标记（后端 pool.sessionDeadReason
            // = "12153 session dead"，无对话路径会写同样的字样），不新增协议字段。
            String disabledReason = Json.str(a, "disabled_reason", "");
            boolean sessionDead = disabled && disabledReason.contains("session dead");
            int sc;
            String st;
            if (manual) {
                sc = Design.MUTED();
                st = "已停用";
            } else if (sessionDead) {
                // 凭证失效是**终态**：等到期也没用，必须人工重新登录。用 DANGER 而非
                // WARN，避免和"等一会就好"的冷却混淆成同一类可自愈状态。
                sc = Design.DANGER();
                st = "需重新登录";
            } else if (disabled) {
                sc = Design.DANGER();
                st = "系统禁用";
            } else if (cooling) {
                sc = Design.WARN();
                long rem = Json.num(a, "cool_remaining_sec", 0);
                st = "冷却 " + (rem > 0 ? DashboardPage.humanDuration(rem) : "中");
            } else if (degraded) {
                sc = Design.WARN();
                st = "降权中";
            } else {
                sc = Design.OK();
                st = "可用";
            }
            stateBadge.setText(st);
            stateBadge.setTextColor(sc);

            detailBox.removeAllViews();
            detailBox.setVisibility(isExpanded ? View.VISIBLE : View.GONE);
            actionsRow.setVisibility(isExpanded ? View.VISIBLE : View.GONE);
            chevron.setText(isExpanded ? "▴" : "▾");
            if (isExpanded) buildDetail(a);

            // 不可用账号整体降透明度：一眼区分"能用的"和"要看一眼的"。
            root.setAlpha(manual || disabled ? 0.62f : 1f);
        }

        private void buildDetail(Map<String, Object> a) {
            Context c = ctx;
            detailBox.setPadding(0, Ui.dp(c, Design.GAP_SM), 0, 0);

            String reason = Json.str(a, "reason", "");
            if (!reason.isEmpty()) {
                detailBox.addView(kv(c, "冷却原因", reason, Design.WARN()));
            }
            String manualReason = Json.str(a, "manual_reason", "");
            if (!manualReason.isEmpty()) {
                detailBox.addView(kv(c, "停用原因", manualReason, Design.MUTED()));
            }
            String disabledReason = Json.str(a, "disabled_reason", "");
            if (!disabledReason.isEmpty()) {
                // ★ 2.97：session dead 的 reason 是给排障用的机器串（"12153 session dead"），
                // 直接摆给用户看没意义。这里翻成人话并说明动作，原始码用括号保留——
                // 既让用户知道该做什么，又不丢排障信息。
                if (disabledReason.contains("session dead")) {
                    detailBox.addView(kv(c, "禁用原因",
                        "上游会话已失效，需重新登录该账号恢复（" + disabledReason + "）",
                        Design.DANGER()));
                } else {
                    detailBox.addView(kv(c, "禁用原因", disabledReason, Design.DANGER()));
                }
            }
            if (Json.bool(a, "cooling", false)) {
                detailBox.addView(kv(c, "冷却类型",
                    Json.str(a, "cool_kind", "—"), Design.TEXT_SECONDARY()));
            }
            // 积分构成（buckets）+ plan 层级（2.43）：余额刷新拿到后写入 lastData。
            // Qoder 的积分分桶（userQuota 订阅额 / addOnQuota 签到活动），只显示总量
            // 看不出"签到攒的进没进";plan 直接解释"为何这个号签不到"（Free 无资格）。
            Map<String, Object> buckets = Json.map(a, "buckets");
            if (buckets != null && !buckets.isEmpty()) {
                StringBuilder sb = new StringBuilder();
                for (Map.Entry<String, Object> e : buckets.entrySet()) {
                    if (sb.length() > 0) sb.append(" + ");
                    long v = 0;
                    Object ov = e.getValue();
                    if (ov instanceof Number) v = ((Number) ov).longValue();
                    sb.append(bucketLabel(e.getKey())).append(' ').append(formatCredits(v));
                }
                detailBox.addView(kv(c, "积分构成", sb.toString(), Design.TEXT_SECONDARY()));
            }
            String plan = Json.str(a, "plan", "");
            if (!plan.isEmpty()) {
                detailBox.addView(kv(c, "套餐层级", plan + planHint(plan),
                    plan.toUpperCase().contains("FREE") ? Design.WARN() : Design.OK()));
            }

            detailBox.addView(kv(c, "成功率", successRate(a), successRateColor(a)));
            detailBox.addView(kv(c, "连续失败",
                Long.toString(Json.num(a, "consecutive_fails", 0)),
                Json.num(a, "consecutive_fails", 0) >= 3 ? Design.WARN() : Design.TEXT_SECONDARY()));
            detailBox.addView(kv(c, "在途 / 熔断", Json.num(a, "in_flight", 0)
                + " / " + Json.num(a, "breaker_fails", 0), Design.TEXT_SECONDARY()));

            long ok = Json.num(a, "success_count", 0);
            long err = Json.num(a, "err_total", 0);
            detailBox.addView(kv(c, "累计成功 / 失败", ok + " / " + err, Design.TEXT_SECONDARY()));

            String lastOk = Json.str(a, "last_success", "");
            if (hasTime(a, "last_success")) {
                detailBox.addView(kv(c, "最近成功", shortTime(lastOk), Design.TEXT_SECONDARY()));
            }
            String lastErr = Json.str(a, "last_err", "");
            if (hasTime(a, "last_err")) {
                detailBox.addView(kv(c, "最近失败", shortTime(lastErr), Design.DANGER()));
            }

            // 选号权重（2.61）：面板显示"为什么常选它"。三因子 = 积分比例×10 +
            // 快过期积分加成 + 闲置补偿（见 pool.weightOf）。权重越高越常被选中。
            if (a.get("weight") instanceof Number) {
                double w = ((Number) a.get("weight")).doubleValue();
                detailBox.addView(kv(c, "选号权重",
                    String.format(java.util.Locale.US, "%.2f", w)
                        + "（积分比例 + 快过期加成 + 闲置补偿）",
                    Design.INFO()));
            }

            // 模型避让台账（2.62 改）：原统一显示为"限额模型"是语义错位 —— 这里混了两类：
            //   · 6004「模型级限流」：真限额，上游给重置时刻（reason "6004 model rate limit"）；
            //   · 11102「该后端无此模型」：确定性答复，重试无意义（reason "11102 model not available"）。
            // 两者语义与处置都不同，必须分开显示、各自带 reason，否则用户看到
            // "限额 nonexist-xyz" 会以为账号被限制了（实际是某外部客户端发了个不存在的模型名）。
            List<Map<String, Object>> limited = Json.arrOfMaps(a, "rate_limited_models");
            StringBuilder rateLimited = new StringBuilder();
            StringBuilder modelBlocked = new StringBuilder();
            for (Map<String, Object> lm : limited) {
                String model = Json.str(lm, "model", "?");
                String lmReason = Json.str(lm, "reason", "");
                if (lmReason.startsWith("11102")) {
                    if (modelBlocked.length() > 0) modelBlocked.append("，");
                    modelBlocked.append(model);
                } else {
                    if (rateLimited.length() > 0) rateLimited.append("，");
                    rateLimited.append(model);
                }
            }
            if (rateLimited.length() > 0) {
                detailBox.addView(kv(c, "限额模型", rateLimited.toString(), Design.WARN()));
            }
            if (modelBlocked.length() > 0) {
                detailBox.addView(kv(c, "该后端无此模型", modelBlocked.toString(),
                    Design.TEXT_TERTIARY()));
            }

            List<Map<String, Object>> costs = Json.arrOfMaps(a, "model_costs");
            if (!costs.isEmpty()) {
                StringBuilder b = new StringBuilder();
                for (int i = 0; i < costs.size() && i < 4; i++) {
                    if (i > 0) b.append("，");
                    double per1k = Json.dbl(costs.get(i), "cost_per_1k", 0);
                    // tier 由 cost_per_1k 推出（≤0 即实测免费），不额外落字段。
                    b.append(Json.str(costs.get(i), "model", "?"))
                        .append(per1k <= 0 ? "（免费）" : "（" + trim(per1k) + "/1k）");
                }
                detailBox.addView(kv(c, "成本台账", b.toString(), Design.TEXT_SECONDARY()));
            }

            // ★3.22：模型用量块已移到**模型页**（每个模型卡下方的「本窗口额度」）。
            //
            // 为什么搬走：这里原来在账号展开区里逐模型列用量，问题是
            //   · 要回答「这个模型整体还能用多少」得挨个账号展开看
            //   · 18 个账号 × 每个几个模型 = 一堆碎片，拼不出全局
            // 而模型页的聚合视图（总量 + 展开看各账号）才是选模型时的视角。
            // 账号页保留「单号管理」的定位，不再重复展示额度。
        }


        private View kv(Context c, String k, String v, int color) {
            LinearLayout row = Ui.row(c);
            row.setPadding(0, Ui.dp(c, 2f), 0, Ui.dp(c, 2f));
            row.setGravity(Gravity.TOP);
            TextView key = Ui.micro(c, k);
            key.setWidth(Ui.dp(c, 92f));
            row.addView(key);
            TextView val = Ui.text(c, v, Design.FS_TINY, color);
            row.addView(val, Ui.lpw(1f));
            return row;
        }

        private String successRate(Map<String, Object> a) {
            long ok = Json.num(a, "success_count", 0);
            long err = Json.num(a, "err_total", 0);
            long n = ok + err;
            if (n == 0) return "无请求记录";
            return String.format(java.util.Locale.US, "%.1f%%（%d 次）", ok * 100.0 / n, n);
        }

        private int successRateColor(Map<String, Object> a) {
            long ok = Json.num(a, "success_count", 0);
            long err = Json.num(a, "err_total", 0);
            long n = ok + err;
            if (n == 0) return Design.TEXT_SECONDARY();
            double r = (double) ok / n;
            if (r >= 0.9) return Design.OK();
            if (r >= 0.6) return Design.WARN();
            return Design.DANGER();
        }

        private void toggle() {
            boolean now = !(expanded.containsKey(uid) && expanded.get(uid));
            expanded.put(uid, now);
            detailBox.setVisibility(now ? View.VISIBLE : View.GONE);
            actionsRow.setVisibility(now ? View.VISIBLE : View.GONE);
            chevron.setText(now ? "▴" : "▾");
            if (now) {
                // 展开时立即用最近一次数据重绘详情，避免等到下次轮询才有内容。
                AccountCard.this.bind(lastData == null
                    ? new HashMap<>() : lastData, true);
            }
        }

        private Map<String, Object> lastData;

        /** hasCredits 本卡是否已显示过一次 >0 的积分（用于忽略刷新中途的可疑 0）。 */
        private boolean hasCredits = false;
        /** creditsZeroConfirmed 是否已确认该号"确实是 0"（读取成功且无错误）—— */
        /** 置真后才允许把显示值降到 0（否则保留上次真值，避免假掉零）。 */
        private boolean creditsZeroConfirmed = false;

 /**
 * signinPoints MiniMax域「今日签到积分」的快照（-1 =还没读到）。
 *
 *为什么单独存一个字段而不是塞进 credits：积分与 credit**不同源**
 *（前者每天签到发、30天有效；后者是 WorkBuddy的计费单位），
 *混用会让"等价换算"那套账本算出一个没有依据的数。这里只做展示。
 */
 private long signinPoints = -1;

 /**
 * signinBalance MiniMax积分**总余额**（-1 =还没读到）。
 *
 *与 signinPoints（今日那格）/已领累计的区别：余额才是"现在还能用多少"，
 *来自 membership_info的 op_credit_summary.total_remaining_amount。
 *卡片显示它；今日/已领只在详情与弹窗里说明构成。
 */
 private double signinBalance = -1;

/** setSigninBalance更新余额并就地改数字（不重绘整表）。 */
 void setSigninBalance(double v) {
 signinBalance = v;
 if (lastData != null) lastData.put("signin_balance", v);
 if (creditsView != null) creditsView.setText(fmtPoints(v));
 }

 /** setSigninPoints更新 MiniMax今日积分并就地改数字（不重绘整表）。 */
 void setSigninPoints(long p) {
 signinPoints = p;
 if (lastData != null) lastData.put("signin_points", p);
 //★3.42：**已有余额时不要用今日积分覆盖卡片数字**。
 //实测现象：点「刷新」会先闪一下400再变771——因为这两个数分两次写进
 //同一个 TextView。今日积分只作"余额还没读到时"的兜底，不参与抢写。
 if (creditsView != null && signinBalance <0) {
 creditsView.setText(p >=0 ? String.valueOf(p) : "—");
 }
 }

        void remember(Map<String, Object> a) { lastData = a; }

        /**
         * setCredits 就地更新本卡片的积分显示（自动刷新用）。
         *
         * 必须**同时**改两处，否则会出现"卡片右侧是新值、展开详情里是旧值"的矛盾：
         *   · creditsView —— 卡片右侧那行数字；
         *   · lastData["credits"] —— 展开详情区（查看详情 / 原始 JSON）读的就是它。
         *
         * 注意这里刻意**不调 bind()**：bind 会重设状态徽章、背景等全部字段，
         * 而自动刷新只拿到了 credits 一个字段，用它去 bind 会把其他字段冲成默认值。
         */
        void setCredits(long v) {
            // ★ 刷新中途不要把已显示的数字打回 0（2.50 修用户反馈"Qoder 一刷新
            //   积分先显示 0，然后提示免费号"）：余额刷新是逐号串行、期间若上游
            //   瞬时返回空桶会拿到 0，直接 setText(0) 会让用户看到"积分没了"的假象。
            //   这里维护"是否已拿到过一次有效值"：拿到过非 0 后，后续 0 值**不覆盖**
            //   （宁保留上次真值），直到本次刷新明确报错才由调用方另行处理。
            if (v <= 0 && hasCredits && !creditsZeroConfirmed) {
                return;   // 保留上次真值，忽略这次可疑的 0
            }
            if (v > 0) { hasCredits = true; creditsZeroConfirmed = false; }
            creditsView.setText(formatCredits(v));
            if (lastData != null) {
                lastData.put("credits", v);
            }
            // 展开态下详情区也要跟着更新（它读 lastData，但已渲染的文本不会自动重画）。
            if (expandedDetailVisible()) {
                bind(lastData == null ? new HashMap<>() : lastData, true);
            }
        }

        /**
         * setCreditsConfirmed 带"是否权威读到"标记的积分数更新（2.50）。
         *
         * @param confirmed true = 本次读取成功且无 balance_error，则该值（含 0）可信，
         *                  允许把显示降到 0；false = 读取异常，0 视为可疑，保留上次真值。
         */
        void setCreditsConfirmed(long v, boolean confirmed) {
            if (confirmed) creditsZeroConfirmed = true;   // 放行本次（含 0）
            setCredits(v);
            if (confirmed) creditsZeroConfirmed = false;  // 复位，避免影响后续
        }

        /** expandedDetailVisible 报告详情区当前是否可见（决定要不要重画）。 */
        private boolean expandedDetailVisible() {
            return Boolean.TRUE.equals(expanded.get(uid));
        }

        /**
         * setBalanceDetail 记录并展示「积分构成（buckets）+ plan 层级」（2.43）。
         *
         * 为什么需要：余额刷新拿到的不只是总量，还有分桶与 plan ——
         *   · buckets：Qoder 的积分分在 userQuota（订阅额度）与 addOnQuota（签到/活动攒的）
         *     两个桶里；只显示总量，用户看不出"我签到攒的分数到底进没进去"。
         *   · plan：PLAN_TIER_FREE / PRO_TRIAL / …，直接解释"为何这个号签不到"
         *     （Free 无签到资格，Pro Trial 有）。
         * 同 setCredits：不调 bind()（那只为 credits 一个字段服务），只更新 lastData
         * 的两个字段并在展开态下重画详情区。
         */
        void setBalanceDetail(String plan, Map<String, Object> buckets) {
            if (lastData != null) {
                if (plan != null && !plan.isEmpty()) lastData.put("plan", plan);
                if (buckets != null && !buckets.isEmpty()) lastData.put("buckets", buckets);
            }
            if (expandedDetailVisible()) {
                bind(lastData == null ? new HashMap<>() : lastData, true);
            }
        }

        /** singleOp 执行单账号操作（在工作线程，完成后弹结果）。 */
        private void singleOp(final String kind) {
            toast(opLabel(kind) + "中…");
            Bg.run(host, "op:" + kind + ":" + uid, () -> {
                if ("checkin".equals(kind)) return api.accountCheckin(uid);
                if ("balance".equals(kind)) return api.accountBalance(uid);
                if ("clearCooling".equals(kind)) return api.accountClearCooling(uid);
                return api.accountKeepalive(uid);
            }, (d, err) -> {
                if (err != null) {
                    Dialog.info(ctx, opLabel(kind) + "失败", DashboardPage.messageOf(err));
                    return;
                }
                if ("clearCooling".equals(kind)) {
                    // 冷却类操作没有 credits/checkin_message 之类的回显，直接给结论 +
                    // 让列表立刻重拉（倒计时会从卡片上消失，这就是最直观的反馈）。
                    toast("已清除冷却");
                    load(false);
                    return;
                }
                StringBuilder b = new StringBuilder();
                // ★3.19：用 containsKey 区分「本次操作不含积分」与「积分是 -1」。
                //
                // 原实现 long credits = Json.num(d, "credits", -1) 把两者混成一个数：
                //   · 保活接口只回 {ok, uid}（本来就没有 credits 字段）
                //   · 面板拿到默认值 -1 → credits>0 为假、readFailed 为假
                //     → 落入 else 分支，弹出「当前积分：-1」
                //
                // 实测（2026-10-25）：点「Token 保活」后必弹 -1。这不是积分算错了，
                // 是**把「没这个字段」当成了「值是 -1」**。
                // 修法：字段缺失 = 本次不显示积分，而不是显示一个负数。
                boolean hasCredits = d != null && d.containsKey("credits");
 long credits = Json.num(d, "credits", -1);
 //★3.42：MiniMax域走自己的口径（签到积分），不能落到下面「当前积分：0」
 //那条链上——本域没有 credit概念，池里恒为0，说"当前积分0"是假信息。
 // 3.45：minimax 与 monkeycode（国内/国际）共用这条“积分余额”通道。
 final String ptsRealm = d == null ? "" : Json.str(d, "realm", "");
 final boolean isMinimax = "minimax".equals(ptsRealm) || "monkeycode".equals(ptsRealm)
     || "monkeycode-intl".equals(ptsRealm);
 final long todayPoints = d == null ? -1 : Json.num(d, "today_points", Json.num(d, "points", -1));
 final boolean claimedToday = d != null && Json.bool(d, "claimed_today", false);
                // ★ 顺序很重要（2.50 修）：先判"读取失败"，再判"真 0"。
                // 旧代码只要 credits==0 就说"多为免费号"，但刷新期间上游瞬时失败
                // 也会回 credits=0 —— 于是**明明有积分的号被误报成免费号**。
                String be = Json.str(d, "balance_error", "");
                boolean readFailed = !be.isEmpty();
                if (isMinimax) {
 //MiniMax：卡片显示的是**积分余额**（总剩余），今日/本周只在弹窗里说明构成。
 double bal = Json.num(d, "points_balance", -1);
 long earned = Json.num(d, "signin_earned", -1);
 //★3.42：day/claimed要**兼容两个接口的字段名**——签到接口顶层曾缺这两个键，
 //面板取默认值0/false，于是弹窗出现「今天未签到（第0天）」与
 //「今天已签到：第2天」自相矛盾的文案（用户截图就是这个）。
 long dayNoShown = Json.num(d, "today_day_no", Json.num(d, "day_no", -1));
 boolean claimedShown = d.containsKey("claimed_today")
 ? Json.bool(d, "claimed_today", false)
 : Json.bool(Json.map(d, "signin_panel"), "claimed_today", false);
 if (bal >=0) b.append("积分余额：").append(fmtPoints(bal)).append('\n');
 if (earned >=0) {
 b.append("本周已领：").append(earned)
 .append(todayPoints >=0 ? "（今天 +" + todayPoints + "" : "")
 .append(todayPoints >=0 ? "）" : "").append('\n');
 }
 if (dayNoShown >0) {
 b.append(claimedShown ? "今天已签到" : "今天未签到")
 .append("（第").append(dayNoShown).append("天）\n");
 }
 if (bal <0 && earned <0 && todayPoints <0) {
 b.append("积分：本次未读取\n");
 }
 //顺手把卡片上的数字更新掉（用户点签到/余额就是为了看这个数）。
 AccountCard card0 = cards.get(uid);
 if (card0 != null && bal >=0) card0.setSigninBalance(bal);
 if (card0 != null && todayPoints >=0) card0.setSigninPoints(todayPoints);
 } else if (!hasCredits) {
 //本次操作不涉及积分（保活/清冷却）：什么都不写，让对话框只显示
 //操作本身的结论。**不写"当前积分：-1"，也不写"未能读取"**——
 //后者同样错误，它暗示"本该读到却失败了"。
 } else if (credits >0) {
 b.append("当前积分：").append(formatCredits(credits)).append('\n');
 } else if (readFailed) {
 //读到0或读不到：**不下"免费号"结论**，如实报"没读到"。
 b.append("积分：未能读取（").append(be).append("）\n"
 + "可能是上游瞬时不可用，稍后再点一次「余额」刷新即可。\n");
 } else if (credits ==0) {
 b.append("当前积分：").append(formatCredits(credits)).append('\n');
 } else {
 // ★3.32：credits是负数（-1）时**不要显示**。
 //
 // -1不是真实积分，而是「本次没拿到余额」的哨兵值。3.19修过
 // 「字段缺失当 -1」那一半，但漏了这一半：字段存在且值就是 -1时，
 // credits>0假、readFailed空、credits==0也假 →落到最后的
 // else，直接把 -1打给用户。签到失败时上游返回的就是这个形态，
 //于是弹窗写着「当前积分：-1」，看起来像积分被扣成负数。
 //
 //负数的唯一正确表达是「没读到」，而且不该给任何"免费号"推断。
 b.append("积分：本次未读取（签到未成功，余额未刷新）\n");
 }
                String msg = Json.str(d, "checkin_message", "");
                if (!msg.isEmpty()) b.append("签到结果：").append(msg).append('\n');
                // ★ 只在**确有积分证据**（无读取错误）且签到后仍为 0 时，才说
                // "免费号/无资格"；有任何读取错误都不下这个结论（避免误伤有分号）。
                if (!isMinimax && "checkin".equals(kind) && credits ==0 && !readFailed) {
                    b.append("（该账号当前积分为 0：多为免费号、未获签到积分资格，"
                        + "签到活动未开放；这属正常状态，非故障）\n");
                }
if (b.length() ==0) b.append("操作成功。");
 // ★3.32：标题不能一律写「完成」。
 //
 //截图暴露：签到因 TOKEN_EXPIRE失败，弹窗标题却是「签到完成」，
 //下面的「签到结果」才是错误串——**标题在替失败背书**。
 //现在按实际结果分三档：失败 /已签 /完成。
 String title;
 String detail = b.toString().trim();
 boolean failed = detail.contains("签到失败")
 || detail.contains("session_dead")
 || detail.contains("TOKEN_EXPIRE")
 || detail.contains("需重新登录")
 || detail.contains("http401");
 if (failed) {
 title = opLabel(kind) + "失败";
 } else if (detail.contains("今天已签到")) {
 title = opLabel(kind) + "（今天已签）";
 } else {
 title = opLabel(kind) + "完成";
 }
 Dialog.info(ctx, title, detail);
 load(false);
            });
        }

        private String opLabel(String kind) {
            switch (kind) {
                case "checkin": return "签到";
                case "balance": return "余额刷新";
                case "keepalive": return "保活";
                case "clearCooling": return "清除冷却";
                case "enable": return "恢复记账";
                case "disable": return "停用";
                case "revive": return "复活";
                case "remove": return "移除";
                default: return kind;
            }
        }

        /** showActionSheet 长按/更多 弹出全部操作（含危险操作二次确认）。 */
        private void showActionSheet() {
            final boolean manual = lastData != null && Json.bool(lastData, "manual_disabled", false);
            final boolean disabled = lastData != null && Json.bool(lastData, "disabled", false);

            String[] labels = {
                manual ? "恢复记账（解除手动停用）" : "停用（保留记录，不再被选中）",
                disabled ? "复活（清除系统禁用）" : null,
                "导出凭证（复制到剪贴板）",
                "移除账号（删除凭证文件，不可撤销）",
                "查看原始 JSON",
            };

            LinearLayout sheet = Ui.column(ctx);
            for (final String label : labels) {
                if (label == null) continue;
                TextView item = Ui.body(ctx, label);
                item.setPadding(Ui.dp(ctx, 6f), Ui.dp(ctx, 13f), Ui.dp(ctx, 6f), Ui.dp(ctx, 13f));
                boolean danger = label.startsWith("移除");
                if (danger) item.setTextColor(Design.DANGER());
                item.setOnClickListener(v -> {
                    closeSheet();
                    if (label.startsWith("停用")) {
                        Dialog.prompt(ctx, "停用原因", "例如：额度用完 / 换号", "panel",
                            reason -> doDisable(reason));
                    } else if (label.startsWith("恢复记账")) {
                        doSimple("enable", "已恢复记账");
                    } else if (label.startsWith("复活")) {
                        doSimple("revive", "已复活");
                    } else if (label.startsWith("导出凭证")) {
                        exportOneAccount(uid);
                    } else if (danger) {
                        Dialog.confirm(ctx, "移除账号",
                            "将把该账号移出池并删除其凭证文件，无法撤销。\n\nUID：" + uid,
                            "移除", true, yes -> {
                                if (yes) doSimple("remove", "已移除");
                            });
                    } else {
                        Dialog.info(ctx, "原始数据", prettyJson(lastData));
                    }
                });
                sheet.addView(item);
                View line = new View(ctx);
                line.setBackgroundColor(Design.DIVIDER());
                sheet.addView(line, Ui.lp(LinearLayout.LayoutParams.MATCH_PARENT, Ui.dp(ctx, 1f)));
            }
            showSheet(sheet);
        }

        private void doDisable(String reason) {
            Bg.run(host, "op:disable:" + uid,
                () -> api.accountDisable(uid, reason == null || reason.isEmpty() ? "panel" : reason),
                (d, err) -> {
                    if (err != null) {
                        Dialog.info(ctx, "停用失败", DashboardPage.messageOf(err));
                        return;
                    }
                    toast("已停用");
                    load(false);
                });
        }

        private void doSimple(final String kind, final String okMsg) {
            Bg.run(host, "op:" + kind + ":" + uid, () -> {
                switch (kind) {
                    case "enable": return api.accountEnable(uid);
                    case "revive": return api.accountRevive(uid);
                    default: return api.accountRemove(uid);
                }
            }, (d, err) -> {
                if (err != null) {
                    Dialog.info(ctx, opLabel(kind) + "失败", DashboardPage.messageOf(err));
                    return;
                }
                // enable/revive 可能"没变化"（例如账号本就未被禁用），如实提示。
                boolean changed = Json.bool(d, "changed", true);
                if ("remove".equals(kind)) {
                    cards.remove(uid);
                    expanded.remove(uid);
                    listBox.removeView(root);
                }
                toast(changed ? okMsg : "无变化（账号当前状态已是目标状态）");
                load(false);
            });
        }
    }

    // ── 凭证导出 / 导入 ─────────────────────────────────────────────────────
    //
    // 手机端加账号的主路径是 OAuth 登录向导，但换机 / 重装 / 刷机时它全部断掉：
    // APK 卸载会带走 app 私有目录里的 auths（网关进程与凭证同在该目录），
    // 而账号在上游并没失效。导出/导入就是补这条路。
    //
    // 安全约束（本组方法的核心）：
    //   · 导出物含 refreshToken 明文，**只写剪贴板**，不落文件、不进日志、不进 toast；
    //   · 复制后必须明确提示"等同密码"，避免用户随手发到群里；
    //   · 导入支持"从剪贴板粘贴"，因为用户的实际动作就是复制一段 JSON。

/**
     * exportAllAccounts 导出全部账号。
     *
     * ★ 2.93：改为「先选保存位置，再写文件」，剪贴板降为备选。
     *
     * 旧设计（只写剪贴板）的三条理由，在"换机"这个真实场景下都不成立：
     *   ① 「保存文件要申请存储权限 + 处理 SAF」—— 用 SAF 的
     *      ACTION_CREATE_DOCUMENT 根本不需要任何存储权限；
     *   ② 「用户拿到导出物的用途是粘到备忘录」—— 换机时剪贴板带不过去，
     *      这恰恰是导出功能最主要的使用场景；
     *   ③ 「落盘会把明文留在存储里」—— 这条仍然成立，但选择权在用户：
     *      系统文件选择器让他自己决定放哪（SD 卡、网盘目录、或取消）。
     *      App 自己不缓存、不常驻、不自动落盘。
     *
     * 所以现在的默认流程是 SAF 写文件；用户取消选择时**不**静默改成剪贴板，
     * 而是明确问一句「要不要复制到剪贴板」—— 让他知道发生了降级。
     */
    void exportAllAccounts() {
        Bg.run(host, "export-all", () -> api.accountsExportAllRaw(), (body, err) -> {
            if (err != null) {
                Dialog.info(ctx, "导出失败", DashboardPage.messageOf(err));
                return;
            }
            if (body == null || body.trim().isEmpty()) {
                Dialog.info(ctx, "导出失败", "网关返回了空内容。");
                return;
            }
            offerSaveToFile(body, "全部账号");
        });
    }

    /** exportOneAccount 导出单个账号（卡片长按菜单入口）。 */
    void exportOneAccount(final String uid) {
        Bg.run(host, "export:" + uid, () -> api.accountExportRaw(uid), (body, err) -> {
            if (err != null) {
                Dialog.info(ctx, "导出失败", DashboardPage.messageOf(err));
                return;
            }
            // 单条导出时把昵称脱敏后再用于提示文案：提示会显示在弹窗/文件名上，
            // 而昵称往往就是手机号（本页 maskAccount 的既有口径）。
            offerSaveToFile(body, "账号 " + maskAccount(accountLabel(uid)));
        });
    }

    /**
     * offerSaveToFile 弹系统文件选择器保存凭证 JSON（2.93）。
     *
     * ★ 为什么用 ACTION_CREATE_DOCUMENT 而不是直接写到某个固定目录：
     *   · 不需要任何存储权限（SAF 由系统授予临时写权限）；
     *   · 位置由用户定 —— 他可能想直接存到网盘挂载目录，那比我们猜的目录强；
     *   · 文件名由我们给默认值，用户可改。
     *
     * 明文只在**用户选定的位置**出现一次，App 内部不落盘、不缓存。
     */
    private void offerSaveToFile(final String body, final String what) {
        try {
            String ts = new java.text.SimpleDateFormat("yyyyMMdd-HHmmss",
                java.util.Locale.US).format(new java.util.Date());
            android.content.Intent i = new android.content.Intent(
                android.content.Intent.ACTION_CREATE_DOCUMENT);
            i.addCategory(android.content.Intent.CATEGORY_OPENABLE);
            // MIME 用 application/json；部分 ROM 的文件管理器对自定义类型不友好，
            // 但 json 是标准类型，实测可用。
            i.setType("application/json");
            i.putExtra(android.content.Intent.EXTRA_TITLE, "wb2hub-accounts-" + ts + ".json");
            pendingExportBody = body;
            pendingExportWhat = what;
            host.startActivityForResult(i, MainActivity.REQ_SAVE_CREDENTIALS);
        } catch (Throwable t) {
            // 没有文件管理器 / 系统拒绝：不静默丢数据，转剪贴板并说明原因。
            Dialog.confirm(ctx, "无法打开文件选择器",
                "系统没有可用的文件保存界面（" + t.getClass().getSimpleName() + "）。\n\n"
                    + "是否改为复制到剪贴板？",
                "复制", false, yes -> {
                    if (yes) copyCredential(body, what);
                });
        }
    }

    /** pendingExportBody 等待写入文件的导出体（onActivityResult 里消费）。 */
    private String pendingExportBody;
    /** pendingExportWhat 等待写文件时的用途说明（用于提示文案）。 */
    private String pendingExportWhat;

    /**
     * finishSaveToFile 由 MainActivity 在 onActivityResult 里回调（2.93）。
     *
     * 写成公开方法而不是让 Activity 直接操作字段：导出体的生命周期属于本页，
     * Activity 只该"通知可以写了"，不该知道 body 存在哪。
     *
     * @param uri 系统返回的写入目标；null 表示用户取消
     */
    public void finishSaveToFile(android.net.Uri uri) {
        final String body = pendingExportBody;
        final String what = pendingExportWhat;
        pendingExportBody = null;
        pendingExportWhat = null;
        if (body == null) return;

        if (uri == null) {
            // 用户主动取消：**不自动**改成剪贴板，而是问一句。
            // 静默降级会让用户以为已经存成文件，下次换机才发现没有。
            Dialog.confirm(ctx, "已取消保存",
                what + " 的凭证没有保存。\n\n是否改为复制到剪贴板（换机时不方便带走）？",
                "复制", false, yes -> {
                    if (yes) copyCredential(body, what);
                });
            return;
        }

        try {
            java.io.OutputStream os = ctx.getContentResolver().openOutputStream(uri);
            if (os == null) throw new java.io.IOException("openOutputStream 返回 null");
            os.write(body.getBytes("UTF-8"));
            os.flush();
            os.close();
        } catch (Throwable t) {
            Dialog.info(ctx, "写入失败",
                "文件没有写成：" + t.getClass().getSimpleName()
                    + "\n\n可以改用「复制到剪贴板」。");
            return;
        }
        Dialog.info(ctx, "已保存文件",
            what + " 的凭证已写入你选择的位置。\n\n"
                + "⚠️ 这个文件包含登录凭证，等同于账号密码：\n"
                + "· 用完请删除，不要留在网盘/共享目录；\n"
                + "· 换机后在另一台设备上用「导入 → 选择文件」读回来。");
    }

    /** accountLabel 取账号的显示名（卡片标题用的同一口径）。 */
    private String accountLabel(String uid) {
        AccountCard card = cards.get(uid);
        String n = card == null ? "" : card.displayName();
        return n == null || n.isEmpty() ? shortUid(uid) : n;
    }

    /**
     * copyCredential 把导出体写进剪贴板并给出安全提示。
     *
     * 为什么用「剪贴板 + 警告弹窗」而不是「保存到文件」：
     *   ① 手机端保存文件要申请存储权限 + 处理 SAF，链路长、失败面大；
     *   ② 用户拿到导出物的实际用途是「粘到备忘录/聊天窗口带过去」，剪贴板正好是这一步；
     *   ③ 落盘会把凭证明文留在可信度更低的存储位置，剪贴板至少是用户主动决定去向。
     *
     * Android 12+ 会系统提示"某应用读取了剪贴板"，这正好是我们要的：用户对
     * 凭证明文离开应用有感知。
     */
    private void copyCredential(String body, String what) {
        if (!putClipboard(body)) {
            Dialog.info(ctx, "复制失败", "无法访问系统剪贴板，请重试。");
            return;
        }
        Dialog.info(ctx, "已复制到剪贴板",
            what + " 的凭证 JSON 已复制。\n\n"
                + "⚠️ 这段文本包含登录凭证，等同于账号密码：\n"
                + "· 请勿发到群聊或公开渠道；\n"
                + "· 粘贴到备忘录时注意不要同步到共享空间；\n"
                + "· 在另一台设备上用「导入」粘贴回来即可恢复账号。");
    }

    /**
     * importAccounts 导入凭证：让用户选「从文件读」还是「粘贴文本」（2.93）。
     *
     * 旧实现直接弹粘贴框（预填剪贴板）。换机场景下剪贴板里什么都没有，
     * 用户会看到一个空框却不知道该怎么办 —— 所以先给两条明确的路。
     */
    void importAccounts() {
        final String clip = getClipboard();
        final boolean hasClip = looksLikeCredentialJson(clip);
        Dialog.confirm(ctx, "导入账号",
            (hasClip
                ? "剪贴板里看起来有账号 JSON。\n\n"
                : "")
                + "· 「选择文件」读取之前导出的 .json；\n"
                + "· 「粘贴文本」手动贴一段 JSON。",
            hasClip ? "用剪贴板内容" : "粘贴文本", false, yes -> {
                if (yes) {
                    // 剪贴板有内容就直接用（用户点这个按钮的意图很明确）；
                    // 没有则进粘贴框。
                    if (hasClip) {
                        doImport(clip);
                    } else {
                        promptPasteImport("");
                    }
                } else {
                    // 取消分支 = 另一条路。Dialog.confirm 只有两态，
                    // 所以把「选文件」放在这里，并在文案里写清顺序。
                    pickImportFile();
                }
            });
    }

    /** promptPasteImport 弹粘贴框（保留旧路径，供剪贴板不可用时使用）。 */
    private void promptPasteImport(String initial) {
        Dialog.promptBig(ctx, "粘贴导入",
            "粘贴导出的 JSON（单条或全部导出文件均可）",
            initial, this::doImport);
    }

    /**
     * pickImportFile 用 SAF 选一个 JSON 文件导入（2.93）。
     *
     * 与导出对称：ACTION_OPEN_DOCUMENT，不需要存储权限。
     * 只读一次，读完即丢，App 不留副本。
     */
    private void pickImportFile() {
        try {
            android.content.Intent i = new android.content.Intent(
                android.content.Intent.ACTION_OPEN_DOCUMENT);
            i.addCategory(android.content.Intent.CATEGORY_OPENABLE);
            // 不限定 application/json：用户可能存成了 .txt，或被文件管理器
            // 改成了 octet-stream。限定太严会导致"文件选不中"。
            // 读进来之后再按 JSON 解析，解析失败给明确提示。
            i.setType("*/*");
            host.startActivityForResult(i, MainActivity.REQ_OPEN_CREDENTIALS);
        } catch (Throwable t) {
            Dialog.info(ctx, "无法打开文件选择器",
                "系统没有可用的文件选择界面（" + t.getClass().getSimpleName()
                    + "）。\n\n可以改用粘贴文本。");
        }
    }

    /**
     * finishImportFile 由 MainActivity 在 onActivityResult 里回调（2.93）。
     *
     * @param uri 选中的文件；null 表示用户取消
     */
    public void finishImportFile(android.net.Uri uri) {
        if (uri == null) return;
        String text;
        try {
            java.io.InputStream is = ctx.getContentResolver().openInputStream(uri);
            if (is == null) throw new java.io.IOException("openInputStream 返回 null");
            java.io.ByteArrayOutputStream buf = new java.io.ByteArrayOutputStream();
            byte[] tmp = new byte[8192];
            int n;
            // 设上限：凭证 JSON 正常几 KB～几百 KB，超过 8MB 一定不是它，
            // 避免误选大文件把内存吃光。
            int total = 0;
            while ((n = is.read(tmp)) > 0) {
                total += n;
                if (total > 8 * 1024 * 1024) {
                    is.close();
                    Dialog.info(ctx, "文件过大", "超过 8MB，不像是账号导出文件。");
                    return;
                }
                buf.write(tmp, 0, n);
            }
            is.close();
            text = buf.toString("UTF-8");
        } catch (Throwable t) {
            Dialog.info(ctx, "读取失败",
                "文件没有读成：" + t.getClass().getSimpleName());
            return;
        }
        if (!looksLikeCredentialJson(text)) {
            // 不做静默尝试：直接把前 60 字符回显，用户能看出选错文件了。
            String head = text.trim();
            if (head.length() > 60) head = head.substring(0, 60) + "…";
            Dialog.info(ctx, "文件内容不像账号 JSON",
                "读到的是：\n" + head
                    + "\n\n请确认选的是导出时保存的 .json 文件。");
            return;
        }
        doImport(text);
    }

    /**
     * confirmClearAllCooling 一键清除全池冷却 + 连败降权（2.25）。
     *
     * 为什么要二次确认：它会改动**所有**账号的状态（虽然是"解除不可用"这种良性方向），
     * 而且用户可能是想清某一个号却点到了这里。一次确认能拦住误触，成本很低。
     */
    void confirmClearAllCooling() {
        Dialog.confirm(ctx, "清除全部冷却",
            "将解除**所有账号**的冷却与连败降权，让它们立刻回到可选状态。\n\n" +
            "熔断、禁用等真实故障状态不受影响。",
            "清除", false, yes -> {
                if (!yes) return;
                Bg.run(host, "clearCoolingAll", () -> api.accountsClearCooling(), (d, err) -> {
                    if (err != null) {
                        Dialog.info(ctx, "清除失败", DashboardPage.messageOf(err));
                        return;
                    }
                    long n = Json.num(d, "cleared", -1);
                    toast(n >= 0 ? ("已清除 " + n + " 个账号的冷却") : "已清除冷却");
                    load(false);
                });
            });
    }

    /** doImport 执行导入并汇报逐条结果。 */
    private void doImport(final String json) {
        final String body = json == null ? "" : json.trim();
        if (body.isEmpty()) {
            Dialog.info(ctx, "导入失败", "内容为空，请先粘贴导出的 JSON。");
            return;
        }
        Bg.run(host, "import", () -> api.accountsImport(body), (d, err) -> {
            if (err != null) {
                Dialog.info(ctx, "导入失败", DashboardPage.messageOf(err));
                return;
            }
            long total = Json.num(d, "total", 0);
            long saved = Json.num(d, "saved", 0);
            long failed = Json.num(d, "failed", 0);
            StringBuilder b = new StringBuilder();
            b.append("成功 ").append(saved).append(" / ").append(total).append(" 个账号。");
            if (failed > 0) {
                b.append("\n\n有 ").append(failed).append(" 个未能导入：");
                for (Object o : Json.arr(d, "results", true)) {
                    Map<String, Object> row = Json.map(o);
                    if (row == null || Json.bool(row, "ok", false)) continue;
                    String label = Json.str(row, "uid", "");
                    b.append("\n· ").append(shortUid(label))
                        .append("：").append(Json.str(row, "error", "未知错误"));
                }
            }
            if (saved > 0) {
                b.append("\n\n账号已进池，正在刷新列表…");
            }
            Dialog.info(ctx, "导入完成", b.toString());
            // 导入走的是「落盘 + Pool.Add 立即进池」，但仍刷一次列表让卡片立刻出现
            // （不让用户对着旧列表等 5 秒目录轮询）。
            load(false);
        });
    }

    // ── 剪贴板与内容嗅探 ────────────────────────────────────────────────────

    private boolean putClipboard(String text) {
        android.content.ClipboardManager cm = (android.content.ClipboardManager)
            ctx.getSystemService(Context.CLIPBOARD_SERVICE);
        if (cm == null) return false;
        cm.setPrimaryClip(android.content.ClipData.newPlainText("wb2hub-account", text));
        return true;
    }

    private String getClipboard() {
        android.content.ClipboardManager cm = (android.content.ClipboardManager)
            ctx.getSystemService(Context.CLIPBOARD_SERVICE);
        if (cm == null || !cm.hasPrimaryClip()) return "";
        android.content.ClipData clip = cm.getPrimaryClip();
        if (clip == null || clip.getItemCount() == 0) return "";
        CharSequence cs = clip.getItemAt(0).coerceToText(ctx);
        return cs == null ? "" : cs.toString();
    }

    /**
     * looksLikeCredentialJson 粗判文本是否像本网关的导出物。
     *
     * 只看两个必要条件（去空白后以 { 或 [ 开头、且含 accessToken 或 codearts 或 accounts
     * 三者之一）——**刻意不做完整 JSON 解析**：真解析要引 JSONObject，而且解析成功
     * 也不代表内容有意义（一坨合法的 {} 也是合法 JSON）。这里的作用只是"要不要
     * 预填到输入框"，判错了用户也能自己改，不值得过度设计。
     */
    static boolean looksLikeCredentialJson(String s) {
        if (s == null) return false;
        String t = s.trim();
        if (t.isEmpty()) return false;
        char first = t.charAt(0);
        if (first != '{' && first != '[') return false;
        return t.contains("accessToken") || t.contains("access_token")
            || t.contains("codearts") || t.contains("accounts")
            || t.contains("refreshToken");
    }

    // ── 底部动作弹层（复用 Dialog 的视觉语言，但内容是可选项列表）────────────

    private android.app.Dialog sheet;

    private void showSheet(View content) {
        closeSheet();
        LinearLayout box = Ui.column(ctx);
        box.setBackground(Ui.glass(ctx, Design.RADIUS_CARD, true));
        int p = Ui.dp(ctx, 10f);
        box.setPadding(p, p, p, p);
        box.addView(content);

        sheet = new android.app.Dialog(ctx);
        sheet.requestWindowFeature(android.view.Window.FEATURE_NO_TITLE);
        sheet.setContentView(box);
        android.view.Window w = sheet.getWindow();
        if (w != null) {
            w.setBackgroundDrawable(new android.graphics.drawable.ColorDrawable(0x00000000));
            w.addFlags(android.view.WindowManager.LayoutParams.FLAG_DIM_BEHIND);
            android.view.WindowManager.LayoutParams attrs = w.getAttributes();
            attrs.dimAmount = 0.6f;
            w.setAttributes(attrs);
            int want = Ui.dp(ctx, 320f);
            int max = ctx.getResources().getDisplayMetrics().widthPixels - Ui.dp(ctx, 32f);
            w.setLayout(want > max ? max : want,
                android.view.WindowManager.LayoutParams.WRAP_CONTENT);
        }
        sheet.show();
    }

    private void closeSheet() {
        if (sheet != null) {
            sheet.dismiss();
            sheet = null;
        }
    }

    @Override
    public boolean onBack() {
        if (sheet != null) {
            closeSheet();
            return true;
        }
        return false;
    }

    // ── 工具 ────────────────────────────────────────────────────────────────

    /** formatCredits 积分千分位（数字大了不分组读不出量级）。 */
    static String formatCredits(long v) {
        if (v < 1000) return Long.toString(v);
        return String.format(java.util.Locale.US, "%,d", v);
    }

    /** bucketLabel 积分桶名 → 中文可读名（Qoder 分桶展示用）。 */
    static String bucketLabel(String key) {
        if (key == null) return "?";
        switch (key) {
            case "userQuota":      return "订阅额度";
            case "addOnQuota":     return "活动/签到";
            case "bonusQuota":     return "奖励";
            case "packageQuota":   return "套餐";
            case "subscriptionQuota": return "订阅";
            default:               return key;
        }
    }

    /** planHint plan 层级 → 中文补充说明（解释"为何签不到"）。
     *
     * ★3.22：删掉「Free = 无签到资格」这个结论 —— **它是错的**。
     *
     * 记忆里有实测证据（2.43）：CN Free 号的 campaigns 里**确实有**
 * CLAIM_BENEFIT活动（活动列表里确实有该项），Free号能签到。
     *
     * 所以 plan 层级**不能用来解释「为什么签不到」**：
     *   - 签不到的真实原因通常是「今天已领」或「活动未开放」
     *   - 这些信息在签到结果的 message 里，不在 plan 上
     *
     * 旧文案把一个「层级」硬说成「资格」，属于**用代理指标代替事实**：
     * plan 是上游给的套餐名，它不包含任何签到资格信息。
     */
    static String planHint(String plan) {
        if (plan == null) return "";
        String u = plan.toUpperCase();
        // 只做层级翻译，**不附加任何资格判断**。
        if (u.contains("FREE")) return "（免费版）";
        if (u.contains("TRIAL")) return "（试用版）";
        if (u.contains("PRO")) return "（专业版）";
        return "";
    }

    /** shortUid 长 uid 中间省略，保留首尾便于肉眼比对。 */
    static String shortUid(String uid) {
        if (uid == null) return "?";
        if (uid.length() <= 16) return uid;
        return uid.substring(0, 8) + "…" + uid.substring(uid.length() - 6);
    }

    /**
     * maskAccount 账号显示名脱敏：昵称是手机号时保留首 3 尾 1、中间打码。
     *
     * 为什么只对手机号动手、而不是对所有昵称：昵称既可能是邮箱（形如 user@example.com）、
     * 也可能是中文昵称（"示例昵称甲"）或纯标识符。无条件打码会把可读昵称毁掉，
     * 排障时反而认不出号。只有**纯 11 位数字**（中国大陆手机号形态）才脱敏——
     * 这个形态既敏感、又一眼可辨，且脱敏后仍保留"是不是同一个号"的比对能力。
     *
     * 为什么保留末 1 位而不是常见的末 4 位：末 4 位是顺序号里信息量最大的一段，
     * 同号段连号可被枚举缩小范围。留末 1 位已足够人工核对。
     *
     * 邮箱与其它昵称原样返回（邮箱在账号列表里是主要的认人依据，脱敏会显著降低可用性）。
     */
    public static String maskAccount(String nickname) {
        if (nickname == null) return "";
        String s = nickname.trim();
        if (s.length() != 11) return nickname;
        for (int i = 0; i < 11; i++) {
            char ch = s.charAt(i);
            if (ch < '0' || ch > '9') return nickname;   // 含非数字 → 不是手机号，原样返回
        }
        // 纯 11 位数字：首 3 + 中间 7 个 '*' + 末 1
        StringBuilder b = new StringBuilder(11);
        b.append(s, 0, 3);
        for (int i = 0; i < 7; i++) b.append('*');
        b.append(s.charAt(10));
        return b.toString();
    }

    /**
     * hasTime 时间字段的**统一存在性判据**：字段存在、非空、且不是 Go 的零值时间字面量。
     *
     * 为什么需要这一层，以及为什么不该在调用点硬编码字符串：
     * 服务端 pool.Status 的时间字段已全部改成 *time.Time（见 pool/entry.go 的 omitempty
     * 说明块），零值直接**缺省**——现在正常响应里根本不会再出现零值时间戳。
     * 但"缺省"这件事只有在服务端是 2.18+ 时才成立；用户可能连的是旧网关（或将来又有人
     * 往 Status 里加了值类型的 time.Time）。所以这里保留对零值字面量的识别，作为**降级
     * 兼容**，而收在一个函数里——上一版把这段比对直接内联写死在 degrade_until 那一行，
     * 结果是每多一个时间字段就要记得多打一次同样的补丁，漏打的 last_err 就一直显示
     * 「01-01 00:00」（日期是公元 1 年）。
     */
    static boolean hasTime(Map<String, Object> a, String key) {
        String iso = Json.str(a, key, "");
        if (iso.isEmpty()) return false;
        return !ZERO_TIME_ISO.equals(iso);
    }

    /**
     * ZERO_TIME_ISO Go time.Time 零值的 JSON 序列化形态。
     * **全文件只此一处定义**——回归用例 zeroTimeNeverReachesTheScreen 会数字面量出现
     * 次数（注释里的不算，它剥注释后再数），多一处即判定"又有人内联硬编码绕过了"。
     */
    static final String ZERO_TIME_ISO = "0001-01-01T00:00:00Z";

    /**
     * shortTime ISO 时间戳 → "09-19 14:32"（**北京时间 UTC+8**）。零值/缺省返回空串
     * （调用方据 isEmpty 决定是否渲染整行）。格式不合（长度不足）时原样返回，宁可显示
     * 生值也不静默吞掉。
     *
     * ★ 为什么必须转换：后端时间戳是 UTC（ISO 带 Z / +00:00），而设备系统时钟可能
     * 就是 UTC（本机实测 date = UTC+0000）。早期这里直接 substring 截取字符串 →
     * 显示的是 UTC 时刻，比北京时间小 8 小时（用户实测"最近成功 08:12"实际是 16:12）。
     * 这里显式按 UTC 解析再转到 UTC+8，与后端分桶口径（metrics.cstZone）一致。
     */
    static String shortTime(String iso) {
        if (iso == null || iso.isEmpty() || ZERO_TIME_ISO.equals(iso)) return "";
        if (iso.length() < 16) return iso;    // 非常规形态：原样透出，便于排查
        try {
            java.text.SimpleDateFormat in =
                new java.text.SimpleDateFormat("yyyy-MM-dd'T'HH:mm:ss", java.util.Locale.US);
            in.setTimeZone(java.util.TimeZone.getTimeZone("UTC"));
            java.util.Date d = in.parse(iso.substring(0, 19));
            if (d == null) return iso;
            java.text.SimpleDateFormat out =
                new java.text.SimpleDateFormat("MM-dd HH:mm", java.util.Locale.US);
            out.setTimeZone(java.util.TimeZone.getTimeZone("GMT+8"));
            return out.format(d);
        } catch (Throwable t) {
            // 解析失败：退回原字符串截取（宁可显示生值）。
            return iso.substring(5, 10) + " " + iso.substring(11, 16);
        }
    }

    /** fmtCst 把 UTC 时刻（epoch 秒/毫秒或 ISO 串）格式化为北京时间字符串。 */
    static String fmtCst(long epochMs, String pattern) {
        java.text.SimpleDateFormat f =
            new java.text.SimpleDateFormat(pattern, java.util.Locale.US);
        f.setTimeZone(java.util.TimeZone.getTimeZone("GMT+8"));
        return f.format(new java.util.Date(epochMs));
    }

    private static String trim(double v) {
        String s = String.format(java.util.Locale.US, "%.3f", v);
        while (s.endsWith("0")) s = s.substring(0, s.length() - 1);
        if (s.endsWith(".")) s = s.substring(0, s.length() - 1);
        return s;
    }

    /** prettyJson 把 Map 重新序列化（用于"原始数据"查看）。 */
    @SuppressWarnings("unchecked")
    private static String prettyJson(Object v) {
        StringBuilder b = new StringBuilder();
        write(b, v, 0);
        return b.toString();
    }

    @SuppressWarnings("unchecked")
    private static void write(StringBuilder b, Object v, int depth) {
        String pad = repeat("  ", depth);
        if (v == null) {
            b.append("null");
        } else if (v instanceof Map) {
            Map<String, Object> m = (Map<String, Object>) v;
            if (m.isEmpty()) { b.append("{}"); return; }
            b.append("{\n");
            int i = 0;
            for (Map.Entry<String, Object> e : m.entrySet()) {
                b.append(pad).append("  \"").append(e.getKey()).append("\": ");
                write(b, e.getValue(), depth + 1);
                if (++i < m.size()) b.append(',');
                b.append('\n');
            }
            b.append(pad).append('}');
        } else if (v instanceof List) {
            List<Object> l = (List<Object>) v;
            if (l.isEmpty()) { b.append("[]"); return; }
            b.append("[\n");
            for (int i = 0; i < l.size(); i++) {
                b.append(pad).append("  ");
                write(b, l.get(i), depth + 1);
                if (i < l.size() - 1) b.append(',');
                b.append('\n');
            }
            b.append(pad).append(']');
        } else if (v instanceof String) {
            b.append('"').append(v).append('"');
        } else {
            b.append(v.toString());
        }
    }

    private static String repeat(String s, int n) {
        StringBuilder b = new StringBuilder();
        for (int i = 0; i < n; i++) b.append(s);
        return b.toString();
    }
}
