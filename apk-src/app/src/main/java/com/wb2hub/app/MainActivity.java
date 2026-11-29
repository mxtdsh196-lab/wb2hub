// MainActivity.java — 面板主框架（顶部标题 + 页面宿主 + 底部导航）。
//
// 页面管理策略：**5 个页面全部提前构建并加进 FrameLayout，只切换可见性**。
//
// 为什么不用 Fragment / Activity 切换：
//   - Fragment 需要 android-support/fragment AAR，直编链解析不了；
//   - Activity 切换会让"页面状态"（滚动位置、展开的账号卡、日志游标）全部丢失，
//     对运维面板来说这是体验灾难（看日志时切一下设置回来，日志要重新滚）。
//   常驻页面视图的内存代价（5 个 View 树）在手机上完全可接受，
//   换来的是"切页零成本、状态全保留"。
//
// 轮询只在**当前可见页**运行：其他页 onLeave 时已停掉各自的 handler 回调，
// 这是本设计省电的关键（5 页同时 3s 轮询会让手机明显发热）。
package com.wb2hub.app;

import android.app.Activity;
import android.content.ComponentName;
import android.content.Context;
import android.content.Intent;
import android.content.ServiceConnection;
import android.os.Build;
import android.os.Bundle;
import android.os.IBinder;
import android.view.Gravity;
import android.view.View;
import android.view.ViewGroup;
import android.widget.FrameLayout;
import android.widget.LinearLayout;
import android.widget.TextView;
import android.widget.Toast;

import com.wb2hub.app.net.GatewayApi;
import com.wb2hub.app.ui.AccountsPage;
import com.wb2hub.app.ui.AdvancedSettingsPage;
import com.wb2hub.app.ui.AboutPage;
import com.wb2hub.app.ui.Appearance;
import com.wb2hub.app.ui.BottomNav;
import com.wb2hub.app.ui.ChangelogPage;
import com.wb2hub.app.ui.DashboardPage;
import com.wb2hub.app.ui.DebugPage;
import com.wb2hub.app.ui.Design;
import com.wb2hub.app.ui.IconButton;
import com.wb2hub.app.ui.ModelsPage;
import com.wb2hub.app.ui.ModelDetailPage;
import com.wb2hub.app.ui.NightMode;
import com.wb2hub.app.ui.Page;
import com.wb2hub.app.ui.PlaygroundPage;
import com.wb2hub.app.ui.SettingsPage;
import com.wb2hub.app.ui.TasksPage;
import com.wb2hub.app.ui.Ui;
import com.wb2hub.app.ui.UsagePage;

public class MainActivity extends Activity {

    private GatewayApi api;
    private BottomNav nav;
    private FrameLayout hostBox;
    private LinearLayout rootBox;      // 根视图（2.67：换背景图时重铺背景）
    private TextView titleView;
    private TextView subTitleView;

    /** REQ_PICK_BG 选背景图的请求码（2.67）。 */
    private static final int REQ_PICK_BG = 4001;
    /** REQ_SAVE_CREDENTIALS 保存账号凭证到文件的请求码（2.93）。 */
    public static final int REQ_SAVE_CREDENTIALS = 4002;
    /** REQ_OPEN_CREDENTIALS 从文件导入账号凭证的请求码（2.93）。 */
    public static final int REQ_OPEN_CREDENTIALS = 4003;
    /** REQ_SAVE_LOG_CSV 保存调试页日志 CSV 的请求码（2.93）。 */
    public static final int REQ_SAVE_LOG_CSV = 4004;

    private Page[] pages;
    private int current = -1;

    /** 网关是否监听非回环地址（供总览页判断局域网可达性）。 */
    private volatile boolean routable = false;

    @Override
    protected void onCreate(Bundle b) {
        super.onCreate(b);
        // ★ 2.78：**必须在构建任何 UI 之前**应用明暗调色板。
        //   Design 的颜色是"取用时求值"（pick → 查 palette[onDark]），一旦视图建好
        //   就把当时的颜色烤进去了；若此处不调，用户上次选的夜间这次启动会丢，
        //   直到他再进抽屉切一次（那种"设置不生效"最难查）。见 NightMode 类头注释。
        NightMode.apply(this);

        api = new GatewayApi(this);

        LinearLayout root = Ui.column(this);
        // ★ 外观（2.67）：有自定义背景图时铺「图 + 可调遮罩」，否则回落原渐变。
        // 统一走 Appearance，避免"有没有背景图"的判断散落多处。
        Appearance.applyTo(root, this);
        this.rootBox = root;

        root.addView(header());

        hostBox = new FrameLayout(this);
        root.addView(hostBox, new LinearLayout.LayoutParams(
            LinearLayout.LayoutParams.MATCH_PARENT, 0, 1f));

        nav = new BottomNav(this);
        // 底部只 4 主项；「任务/调试/设置」走顶栏 ☰ 抽屉（2.57，底部不再拥挤）。
        nav.setOnSelect(this::switchTo);
        root.addView(nav);

        setContentView(root);

        buildPages();
        switchTo(0);

        startGatewayService();
        // 启动后立刻探测一次监听地址（配置可能已被上次会话改成 0.0.0.0）。
        refreshListenState();
    }

    private View header() {
        LinearLayout row = Ui.row(this);
        int p = Ui.dp(this, Design.PAD_PAGE);
        row.setPadding(p, Ui.dp(this, 22f), p, Ui.dp(this, 10f));

        // 左侧菜单按钮（2.57；2.72 改为自绘图标——原为 "☰" 排版字符，
        // 见 IconButton 类头注释：字符冒充图标在不同 ROM 上字形不一、不成套）。
        IconButton menu = new IconButton(this, IconButton.ICON_MENU, Design.TEXT_PRIMARY());
        menu.setContentDescription("更多");
        menu.setOnClickListener(v -> showMoreDrawer());
        row.addView(menu);

        LinearLayout titles = Ui.column(this);
        titleView = Ui.text(this, "WB2Hub", Design.FS_HUGE, Design.TEXT_PRIMARY());
        subTitleView = Ui.micro(this, "正在启动…");
        titles.addView(titleView);
        titles.addView(subTitleView);
        row.addView(titles);
        row.addView(Ui.spacer(this));

        // 右上角全局状态灯：任何页面都能看到网关是否活着。
        statusDot = new View(this);
        statusDot.setBackground(Ui.solid(Design.MUTED(), Design.RADIUS_PILL, this));
        row.addView(statusDot, Ui.lp(Ui.dp(this, 10f), Ui.dp(this, 10f)));
        return row;
    }

    private View statusDot;

    /** getApi 暴露网关 API（供设置页读取端口等，2.68 内网穿透需要）。 */
    public GatewayApi getApi() {
        return api;
    }

    /** openAdvancedSettings 打开「高级设置」页（设置页底部的跳转入口用，2.69）。 */
    public void openAdvancedSettings() {
        switchTo(ADV_INDEX);
    }

    /** openSettings 回到「设置」页（高级设置页顶部的"返回设置"用，2.69）。 */
    public void openSettings() {
        switchTo(SETTINGS_INDEX);
    }

    private void buildPages() {
        // ★ 索引约定（2.77）：
        //   0..3 = 底部导航（总览/账号/模型/用量）—— 保持 4 项不变
        //   4..6 = ☰ 抽屉（任务/对话测试台/调试）
        //   7    = 介绍、8 = 设置   ← 抽屉**底部**的两个入口（不是底栏）
        //   9    = 高级设置（入口在「设置」页内）
        settingsPage = new SettingsPage(this, api);
        pages = new Page[] {
            new DashboardPage(this, api),  // 0 底部-总览
            new AccountsPage(this, api),   // 1 底部-账号
            new ModelsPage(this, api),     // 2 底部-模型
            new UsagePage(this, api),      // 3 底部-用量
            new TasksPage(this, api),      // 4 抽屉-任务
            new PlaygroundPage(this, api), // 5 抽屉-对话测试台（2.67 多轮）
            new DebugPage(this, api),      // 6 抽屉-调试
            // 7 介绍（2.77）：从设置页底部提出来，入口挂在抽屉**底部**。
            new AboutPage(this, api, settingsPage),
            settingsPage,                  // 8 设置
//9高级设置：内容由 settingsPage构建，入口在「设置」页内。
 new AdvancedSettingsPage(this, api, settingsPage),
 //10模型参数详情（2.80）：从模型广场某张卡进入，看该模型全部参数。
 //不是底部/抽屉的常驻页 ——只由 ModelsPage导航进来。
 new ModelDetailPage(this),
 //11更新日志（3.13）：从介绍页底部的「查看完整历史」进入。
 //也不是常驻页 ——只在需要翻旧版本时才去。
 new ChangelogPage(this),
 };
        for (Page page : pages) {
            View v = page.view();
            v.setVisibility(View.GONE);
            hostBox.addView(v, new FrameLayout.LayoutParams(
                FrameLayout.LayoutParams.MATCH_PARENT, FrameLayout.LayoutParams.MATCH_PARENT));
        }
    }

    /** drawerLabel 抽屉项名称。 */
    /** ADV_INDEX 「高级设置」页下标（2.77 起入口在设置页内）。 */
    public static final int ADV_INDEX = 9;

    /** SETTINGS_INDEX 「设置」页下标（2.77：抽屉底部入口）。 */
    public static final int SETTINGS_INDEX = 8;

    /** ABOUT_INDEX 「介绍」页下标（2.77：抽屉底部入口）。 */
    public static final int ABOUT_INDEX = 7;

    /** NAV_COUNT 底部导航项数（2.77：仍是 4）。 */
    private static final int NAV_COUNT = 4;

    /** MODELS_INDEX 「模型广场」页下标（2.80：详情页返回用）。 */
    public static final int MODELS_INDEX = 2;

/** MODEL_DETAIL_INDEX 「模型参数」详情页下标（2.80）。 */
 public static final int MODEL_DETAIL_INDEX =10;

 /** CHANGELOG_INDEX完整更新历史页下标（3.13：入口在介绍页底部）。 */
 public static final int CHANGELOG_INDEX =11;

    // ── 模型参数详情的数据传递（2.80）──────────────────────────────────────
    //
    // ModelsPage 点卡片 → prepareModelDetail(模型, 统计) → switchTo(MODEL_DETAIL_INDEX)。
    // 用**暂存引用**而不是新增网络请求：模型列表与统计都已在 ModelsPage 拉取并缓存，
    // 详情页要的是同一条记录；重新拉一遍既慢又可能拿到不一致的版本。
    // 只读不改，故不深拷贝。
    private java.util.Map<String, Object> pendingModel;
    private java.util.Map<String, Object> pendingModelStats;

    /** prepareModelDetail 由 ModelsPage 调用：暂存要展示的模型与其统计。 */
    public void prepareModelDetail(java.util.Map<String, Object> model,
                                   java.util.Map<String, Object> stats) {
        this.pendingModel = model;
        this.pendingModelStats = stats;
    }

    /** pendingModel 供 ModelDetailPage 取当前选中的模型（可能为 null）。 */
    public java.util.Map<String, Object> pendingModel() { return pendingModel; }

    /** pendingModelStats 该模型的 /v1/stats 记录（可能为 null）。 */
    public java.util.Map<String, Object> pendingModelStats() { return pendingModelStats; }

    /**
     * openModelDetail 打开模型参数详情页（2.80）。
     *
     * switchTo 是 private（内部按索引切页），页面类不能直接调 —— 与
     * openAdvancedSettings/openSettings 同一套做法：给外部一个语义化的入口。
     */
    public void openModelDetail() {
        switchTo(MODEL_DETAIL_INDEX);
    }

/** openModels回到模型广场（详情页"返回广场"用）。 */
 public void openModels() {
 switchTo(MODELS_INDEX);
 }

 /**
 * openChangelog打开完整更新历史页（3.13）。
 *
 *与 openModelDetail同一套做法：switchTo是 private，页面类不能直接调，
 *给外部一个语义化入口。
 */
 public void openChangelog() {
 switchTo(CHANGELOG_INDEX);
 }

 /** openAbout回到「介绍」页（更新日志页返回用）。 */
 public void openAbout() {
 switchTo(ABOUT_INDEX);
 }

    /** settingsPage 设置页实例（高级设置宿主需要它来构建/刷新高级内容）。 */
    private SettingsPage settingsPage;

    private String drawerLabel(int pageIndex) {
        switch (pageIndex) {
            case 4: return "任务";
            case 5: return "对话测试台";
            case 6: return "调试";
            case 7: return "介绍";
            case 8: return "设置";
            default: return "?";
        }
    }

    /**
     * showMoreDrawer 弹「更多」侧边抽屉（2.57）：任务 / 调试 / 设置。
     *
     * 为什么改抽屉而不是继续塞底部：7 个底部项在手机上每个格子只有 ~50px，
     * 文字（2 字）勉强放下，但触控目标过小、视觉拥挤。抽 3 项进抽屉后底部 4 项
     * 每格 ~90px，符合 48dp 最小触控目标。抽屉从左侧滑入、点半透明遮罩关闭。
     */
    private void showMoreDrawer() {
        // ★ 重入守卫（2.69）：菜单按钮可连点，此前会一层层叠出多个 Dialog ——
        // 而只有最后一个是"当前可关闭"的，前面那些既关不掉（onBack 只关最上层）
        // 又一直持有 Activity，是典型的窗口泄漏。开一个就记一个，已开则忽略。
        if (drawerOpen != null) return;
        // 用 Dialog.custom 的变体不方便做侧滑，这里直接构造覆盖层。
        final android.app.Dialog dlg = new android.app.Dialog(this);
        dlg.requestWindowFeature(android.view.Window.FEATURE_NO_TITLE);
        android.widget.FrameLayout overlay = new android.widget.FrameLayout(this);
        overlay.setBackgroundColor(0x66000000);   // 半透明遮罩

        LinearLayout panel = Ui.column(this);
        panel.setBackground(Ui.solid(Design.GLASS_FILL_STRONG(), 0f, this));
        // 2.78 收紧：原来 top 40dp + 下 16dp → 24/12dp，配合行内边距缩小，
        // 整体观感不再"一大坨"（用户反馈"这些卡太大了"）。
        panel.setPadding(Ui.dp(this, 16f), Ui.dp(this, 24f),
            Ui.dp(this, 16f), Ui.dp(this, 12f));
        // ★ 面板本体保留阴影（2.69）：卡片一律去阴影后，抽屉仅靠"白底 + 半透明遮罩"
        // 两层都与背景同色系，边界会糊在一起；给面板 12dp 浮层阴影才能让"抽屉浮在
        // 内容之上"一眼可辨。这里的 outline 是直角矩形（radius 0），系统阴影沿直边
        // 均匀扩散，**不会**出现卡片那种"四角糊灰"。
        panel.setElevation(Ui.dp(this, Design.ELEV_OVERLAY));
        android.widget.FrameLayout.LayoutParams plp = new android.widget.FrameLayout.LayoutParams(
            Ui.dp(this, 240f), android.widget.FrameLayout.LayoutParams.MATCH_PARENT);
        panel.setLayoutParams(plp);

        TextView t = Ui.text(this, "更多", Design.FS_TITLE, Design.TEXT_PRIMARY());
        panel.addView(t);
        panel.addView(Ui.gap(this, Design.GAP));

        // ── 页面项：任务 / 对话测试台 / 调试 ──
        int[] idxs = {4, 5, 6};
        for (final int pi : idxs) {
            panel.addView(drawerItem(dlg, pi));
        }

        // ── 底部操作行（2.78：**横排三格**，用户要求"底部要横的三个"）──
        //
        // 用 spacer(weight=1) 把这一行推到抽屉底部；三格等宽（各 weight=1）。
        // 信息量靠**图标**承载（240dp 宽 ÷ 3 ≈ 70dp，放不下副标题文字）。
        panel.addView(Ui.spacer(this));
        panel.addView(Ui.divider(this));
        panel.addView(Ui.gap(this, Design.GAP_SM));

        LinearLayout actionRow = Ui.row(this);
        actionRow.setGravity(Gravity.CENTER_VERTICAL);

        LinearLayout aboutCell = drawerActionCell(IconButton.ICON_INFO, "介绍", Design.TEXT_SECONDARY());
        aboutCell.setOnClickListener(v -> {
            dlg.dismiss();
            switchTo(ABOUT_INDEX);
        });
        actionRow.addView(aboutCell, Ui.lpw(1f));

        LinearLayout setCell = drawerActionCell(IconButton.ICON_GEAR, "设置", Design.TEXT_SECONDARY());
        setCell.setOnClickListener(v -> {
            dlg.dismiss();
            switchTo(SETTINGS_INDEX);
        });
        actionRow.addView(setCell, Ui.lpw(1f));

        // 夜间：图标随状态切换（日→月牙 / 夜→太阳），文字标出**当前**状态。
        final boolean darkNow = NightMode.isOn(this);
        final LinearLayout nightCell = drawerActionCell(
            darkNow ? IconButton.ICON_SUN : IconButton.ICON_MOON, "夜间", Design.TEXT_SECONDARY());
        final TextView nightLabel = (TextView) nightCell.getChildAt(1);
        if (darkNow) nightLabel.setTextColor(Design.ACCENT());
        nightCell.setOnClickListener(v -> {
            final boolean toDark = !NightMode.isOn(this);
            // 一次有意的过渡：整屏淡出 → 换调色板 → 淡入。
            // 用系统 ViewPropertyAnimator（不引自绘动画框架；直接切会"啪"地闪一下）。
            rootBox.animate().alpha(0f).setDuration(120).withEndAction(() -> {
                NightMode.toggleOn(this, toDark);     // 落盘 + 应用调色板
                Appearance.applyTo(rootBox, this);    // 重铺根背景（渐变/图都会变）
                panel.setBackground(Ui.solid(Design.GLASS_FILL_STRONG(), 0f, this));
                rebuildAllPages();                    // 代码画的页面必须重建才能换色
                // 抽屉留在原地，让用户看到图标/文字变成"当前：夜间"。
                redrawNightCell(nightCell, toDark);
                rootBox.animate().alpha(1f).setDuration(160).start();
            }).start();
        });
        actionRow.addView(nightCell, Ui.lpw(1f));

        panel.addView(actionRow);

        overlay.addView(panel);
        // 点遮罩空白处关闭
        overlay.setOnClickListener(v -> dlg.dismiss());
        panel.setOnClickListener(v -> { /* 吞掉，避免穿透到遮罩 */ });

        dlg.setContentView(overlay);
        android.view.Window win = dlg.getWindow();
        if (win != null) {
            win.setBackgroundDrawable(new android.graphics.drawable.ColorDrawable(0x00000000));
            win.setLayout(android.view.ViewGroup.LayoutParams.MATCH_PARENT,
                android.view.ViewGroup.LayoutParams.MATCH_PARENT);
        }
        dlg.setOnDismissListener(d -> drawerOpen = null);
        dlg.show();
        drawerOpen = dlg;
    }

    /** drawerOpen 当前打开的「更多」抽屉（null = 未开）。用于重入守卫与返回键关闭。 */
    private android.app.Dialog drawerOpen;

    /** drawerItem 一个抽屉页面项（点击后关抽屉并切页）。
     *
     * 2.78 瘦身：原来每项是"FIELD_BG 底的卡片 + 14dp 上下内边距"，三项就占了
     * 近 300px（用户反馈"这些卡太大了"）。改成**无底色的行**：抽屉本身已经是
     * 一张白面，行与行靠间距分隔即可（craft-floor：容器不提供信息时别加容器）。
     * 行高仍保证 ≥48dp 触控目标（12dp 内边距 + 24dp 行高）。
     */
    private TextView drawerItem(final android.app.Dialog dlg, final int pageIndex) {
        TextView item = Ui.text(this, drawerLabel(pageIndex), Design.FS_BODY, Design.TEXT_PRIMARY());
        item.setPadding(Ui.dp(this, 4f), Ui.dp(this, 12f), Ui.dp(this, 4f), Ui.dp(this, 12f));
        item.setLayoutParams(Ui.lp(ViewGroup.LayoutParams.MATCH_PARENT,
            ViewGroup.LayoutParams.WRAP_CONTENT));
        Ui.tappable(item);
        item.setOnClickListener(v -> {
            dlg.dismiss();
            switchTo(pageIndex);
        });
        return item;
    }

    /**
     * drawerActionCell 抽屉底部的一个**横排**操作格（图标 + 文字，两行居中）。
     *
     * ★ 2.78：原来是竖排三张卡（各占一整行），用户要求"底部要横的三个"。
     *   改为等宽三格（每格 weight=1）：抽屉宽 240dp，每格约 70dp —— 放不下
     *   "标题 + 副标题"，故只用**图标 + 单行文字**（60dp 内），信息量靠图标承载。
     */
    private LinearLayout drawerActionCell(int iconKind, String label, int tint) {
        LinearLayout cell = Ui.column(this);
        cell.setGravity(Gravity.CENTER_HORIZONTAL);
        cell.setPadding(0, Ui.dp(this, 6f), 0, Ui.dp(this, 6f));
        Ui.tappable(cell);

        IconButton icon = new IconButton(this, iconKind, tint, 22f);
        // 单元格里图标不需要 48dp 的方形占位（会把行撑高）；但整格高仍 ≥48dp。
        cell.addView(icon, Ui.lp(Ui.dp(this, 26f), Ui.dp(this, 26f)));
        TextView t = Ui.text(this, label, Design.FS_MICRO, Design.TEXT_SECONDARY());
        cell.addView(t);
        return cell;
    }

    /** redrawNightCell 切换后重绘夜间格（图标日/月互换 + 文字高亮表示当前状态）。 */
    private void redrawNightCell(LinearLayout cell, boolean darkNow) {
        if (cell == null || cell.getChildCount() < 2) return;
        View icon = cell.getChildAt(0);
        TextView label = (TextView) cell.getChildAt(1);
        if (icon instanceof IconButton) {
            // 图标只能换"种类"，故用 setTag 存当前种类、重建一个替代（简单可靠）。
            IconButton fresh = new IconButton(this,
                darkNow ? IconButton.ICON_SUN : IconButton.ICON_MOON, Design.TEXT_SECONDARY(), 22f);
            cell.removeViewAt(0);
            cell.addView(fresh, 0, Ui.lp(Ui.dp(this, 26f), Ui.dp(this, 26f)));
        }
        label.setTextColor(darkNow ? Design.ACCENT() : Design.TEXT_SECONDARY());
    }

    /**
     * rebuildAllPages 就地重建全部页面视图（切夜间后必须做）。
     *
     * ★ 为什么必须重建：本工程 UI **全部由代码构建**且大量颜色在**构建时**就读进
     *   TextView/Paint（不像 XML 主题那样能在换主题时自动重解析）。所以换调色板后
     *   旧视图仍持着旧颜色 —— 唯一可靠的办法是重建。
     *
     * 重建方式：把 pages 重新 new 一遍（SettingsPage 及其两个宿主页要一起换，
     * 否则 AboutPage/AdvancedSettingsPage 会指向旧的 settingsPage 实例，
     * 出现"切过去是空的"）。当前页重建后重新 onEnter 拉数据。
     */
    private void rebuildAllPages() {
        if (pages == null || hostBox == null) return;
        final int keep = current;
        for (Page p : pages) p.onLeave();
        hostBox.removeAllViews();
        // 重建（含 settingsPage 这条共享引用，三个页面必须指向同一个实例）。
        buildPages();
        if (keep >= 0 && keep < pages.length) {
            current = -1;                 // 强制 switchTo 走"切页"分支（触发 onEnter）
            // 新页面默认 GONE，switchTo 会置为 VISIBLE。
            pages[keep].view().setVisibility(View.GONE);
            switchTo(keep);
        }
    }

    /** switchTo 切换页面（同页重复点击 = 刷新数据）。 */
    private void switchTo(int index) {
        if (index < 0 || index >= pages.length) return;
        if (current == index) {
            // 重复点当前页：把页面当作"重新进入"以触发一次刷新，符合直觉。
            pages[index].onLeave();
            pages[index].onEnter();
            return;
        }
        if (current >= 0) {
            pages[current].onLeave();
            pages[current].view().setVisibility(View.GONE);
        }
        current = index;
        Page page = pages[index];
        page.view().setVisibility(View.VISIBLE);
        page.onEnter();
        // 底部导航只有 4 格（0..3）；抽屉里的页（索引>=4）不高亮任何底部项。
        // 2.77：底栏变成 6 项，索引 0..5 全在底栏上，直接高亮对应格；
        // 只有抽屉页（6..9）不高亮任何底栏项。
        nav.setSelected(index < NAV_COUNT ? index : -1);
        titleView.setText(page.title());
        updateSubtitle();
        // 页面已切换，顺带刷新一次网关状态灯（轻量：只改一个 View 的颜色）。
        refreshStatusLight();
    }

    /**
     * updateSubtitle 顶部状态栏副标题。
     *
     * 三种状态，别混为一谈（这是曾经出过 bug 的地方）：
     *
     *   1. 网关进程没起          → "网关未就绪"，警示色
     *   2. 网关在跑但账号池为空  → "网关运行中 · 等待添加账号"，**不是错误**
     *   3. 网关在跑且有号可用    → "网关运行中 · N 个账号 · 局域网可用/仅本机"
     *
     * 第 2 种以前会被误显示成第 1 种：/healthz 是存活探针，空池时按设计返回 503
     * （让负载均衡摘流量），而旧代码把"非 200"直接当成"网关没起"。于是出现
     * 顶栏说"未就绪"、下面卡片说"运行中"的自相矛盾。现在按 gatewayHealthy
     * （进程活着）与 gatewayServable（有号可服务）分别取值。
     */
    private void updateSubtitle() {
        GatewayService svc = GatewayService.getInstance();
        if (svc == null || !svc.gatewayHealthy) {
            subTitleView.setText("网关未就绪 · 127.0.0.1:" + api.port());
            subTitleView.setTextColor(Design.WARN());
            return;
        }
        if (!svc.gatewayServable) {
            // 进程是好的，只是没号。用中性色而非警示色 —— 空池是"还没配"，
            // 不是故障，用橙色会让人以为出错了。
            subTitleView.setText("网关运行中 · 等待添加账号 · 127.0.0.1:" + api.port());
            subTitleView.setTextColor(Design.TEXT_SECONDARY());
            return;
        }
        subTitleView.setText("网关运行中 · " + svc.gatewayAccounts + " 个账号 · "
            + (routable ? "局域网可用" : "仅本机"));
        subTitleView.setTextColor(Design.TEXT_TERTIARY());
    }

    private void refreshStatusLight() {
        GatewayService svc = GatewayService.getInstance();
        boolean healthy = svc != null && svc.gatewayHealthy;
        boolean servable = svc != null && svc.gatewayServable;
        if (statusDot != null) {
            // 三态灯：绿=可服务，黄=进程在跑但没号可用，红=进程没起。
            // 不用"healthy?绿:黄"是因为那会让"网关没起"和"网关起了但空池"
            // 显示同一种颜色，运维分不清该去排障还是该去加号。
            int color = !healthy ? Design.DANGER() : (servable ? Design.OK() : Design.WARN());
            statusDot.setBackground(Ui.solid(color, Design.RADIUS_PILL, this));
        }
        updateSubtitle();
    }

    /**
     * refreshListenState 读取配置文件判断监听地址是否含 0.0.0.0。
     *
     * 直接读文件而非加接口：网关监听地址是启动参数，进程内改不了，
     * 面板需要的是"当前生效值"，从 config.json 读最直接且零额外端点。
     */
    private void refreshListenState() {
        Bg.run(this, "listen", () -> {
            java.io.File cfg = new java.io.File(getFilesDir(), "config.json");
            if (!cfg.exists()) return "";
            java.io.BufferedReader r = new java.io.BufferedReader(
                new java.io.InputStreamReader(new java.io.FileInputStream(cfg), "UTF-8"));
            StringBuilder sb = new StringBuilder();
            String line;
            while ((line = r.readLine()) != null) sb.append(line);
            r.close();
            return sb.toString();
        }, (text, err) -> {
            if (err != null || text == null) return;
            routable = text.contains("0.0.0.0");
            updateSubtitle();
        });
    }

    /** isListeningOnAllInterfaces 供总览页判断局域网是否真的可达。 */
    public boolean isListeningOnAllInterfaces() {
        return routable;
    }

    /** defaultModel 调试页的默认模型（按池里实际存在的域挑一个）。 */
    public String defaultModel() {
        return "cn:deepseek-v3";
    }

    /** openLoginWizard 打开登录向导（账号页的"添加账号"按钮）。 */
    public void openLoginWizard() {
        startActivity(new Intent(this, LoginWizardActivity.class));
    }

    private void startGatewayService() {
        // Android 13+ 用前台服务必须持有 POST_NOTIFICATIONS，否则通知不显示；
        // 虽然 startForeground 本身不会因此失败，但没有可见通知的前台服务
        // 在部分 ROM 上更容易被回收（网关随之停掉）。这里在启动前先补授权。
        requestNotifyPermissionIfNeeded();
        Intent svc = new Intent(this, GatewayService.class);
        try {
            if (Build.VERSION.SDK_INT >= 26) {
                startForegroundService(svc);
            } else {
                startService(svc);
            }
        } catch (Exception e) {
            android.util.Log.e("WB2Hub", "start gateway service failed", e);
        }
    }

    /** requestNotifyPermissionIfNeeded 仅 Android 13+ 且未授权时弹一次系统对话框。 */
    private void requestNotifyPermissionIfNeeded() {
        try {
            if (Build.VERSION.SDK_INT < 33) return;
            if (checkSelfPermission("android.permission.POST_NOTIFICATIONS")
                    == android.content.pm.PackageManager.PERMISSION_GRANTED) {
                return;
            }
            requestPermissions(
                new String[]{"android.permission.POST_NOTIFICATIONS"}, 1001);
        } catch (Throwable t) {
            // 权限请求失败不影响主流程 —— 网关该启动还是要启动。
            android.util.Log.w("WB2Hub", "request notify permission failed: " + t);
        }
    }

    @Override
    protected void onResume() {
        super.onResume();
        bindGatewayService();
        // 从登录向导返回：账号可能已进池，让账号页立即刷新。
        if (current >= 0 && pages != null && pages[current] instanceof AccountsPage) {
            pages[current].onLeave();
            pages[current].onEnter();
        }
        refreshListenState();
        // 状态灯每 4s 跟一次前台服务的探活结果。
        Bg.runMain(() -> refreshStatusLight());
        scheduleStatusTick();
    }

    // ── 服务绑定（2.92）：让进程"有客户端" ────────────────────────────────

    /** gatewayBound 是否已持有绑定（避免重复 bindService 产生多条连接）。 */
    private boolean gatewayBound = false;

    /** gatewayConn 绑定连接；只用于持有引用，不消费任何服务 API。 */
    private final ServiceConnection gatewayConn = new ServiceConnection() {
        @Override
        public void onServiceConnected(ComponentName name, IBinder service) {
            gatewayBound = true;
        }

        @Override
        public void onServiceDisconnected(ComponentName name) {
            // 服务进程被杀时走到这里。保持 gatewayBound=true：
            // 系统会自动尝试重连，onServiceConnected 会再次回调。
            // 这里**不**主动 unbind —— 否则会把这个"客户端引用"撤回，
            // 正是我们要避免的状态。
            android.util.Log.w("WB2Hub", "gateway service disconnected, system will rebind");
        }
    };

    /**
     * bindGatewayService 绑定前台服务（2.92）。
     *
     * ★ 为什么需要绑定（这是本轮保活修复的核心）：
     *
     * 实测 dumpsys activity exit-info 显示进程被荣耀 iAware 杀掉时：
     *
     *   reason=10 (USER REQUESTED) subreason=21 (FORCE STOP)
     *   description=stop ... iAwareF[SystemManager]   state=empty
     *
     * 而 dumpsys activity services 显示服务当时：
     *
     *   startRequested=true  callStart=true  bindings=（空）
     *
     * 「bindings 为空」意味着系统眼里**没有任何客户端需要这个服务**，
     * 于是进程被判 PROCESS_STATE_CACHED_EMPTY（19），内存紧张时优先清掉。
     *
     * bindService(BIND_AUTO_CREATE) 建立连接后，系统会认为进程有活跃客户端，
     * 进程状态不会跌到 empty —— 这是 Android 层面的机制，对 iAware 同样有效。
     *
     * ★ 3.39 改策略：**绑定不再随 onPause 解除，退到后台后继续持有**。
     *
     * 旧策略（前台绑、onPause 解绑）的理由是「退到后台还占高优先级等于刻意
     * 对抗系统调度」。但实测把这个理由推翻了：
     *
     *   dumpsys activity processes → 本进程 Proc #0
     *   面板在前台时  fg +50  F/S/FGS   oom_adj=50
     *   面板退后台后  ...    oom_adj=200  ← 比 50 更危险
     *
     * 也就是说：解绑并不能让系统「正常调度」，而是把它降到比前台服务更低的档位，
     * 内存一旦紧张就是第一批被换出/杀掉的（其 VmSwap 已达 45MB，直接表现为
     * 网关响应变慢、最终 TCP 超时）。
     *
     * 而本应用的定位就是**常驻网关**：用户装它就是为了让 API 一直在。面板
     * 退到后台不等于「用户不用了」，网关仍在服务。所以持有连接是本分的语义，
     * 不是对抗调度。
     *
     * 保留 onDestroy 解绑（进程真要退出时应当释放）。
     */
    private void bindGatewayService() {
        if (gatewayBound) return;
        try {
            Intent svc = new Intent(this, GatewayService.class);
            // BIND_AUTO_CREATE：服务已存在则复用，不存在则创建。
            // 不用 BIND_IMPORTANT（那是给系统级常驻用的，普通应用申请无效）。
            bindService(svc, gatewayConn, Context.BIND_AUTO_CREATE);
        } catch (Throwable t) {
            // 绑定失败不影响面板功能 —— 保活是增强，不是前置依赖。
            android.util.Log.w("WB2Hub", "bind gateway service failed: " + t);
        }
    }

    /** unbindGatewayService 解绑（onPause/onDestroy 调用）。重复调用安全。 */
    private void unbindGatewayService() {
        if (!gatewayBound) return;
        try {
            unbindService(gatewayConn);
        } catch (Throwable t) {
            // onServiceDisconnected 之后系统可能已自动解开，重复 unbind 会抛
            // IllegalArgumentException —— 属于正常路径，不值得上报为错误。
            android.util.Log.d("WB2Hub", "unbind gateway service: " + t);
        }
        gatewayBound = false;
    }

    private Runnable statusTick;

    /**
     * scheduleStatusTick 安排状态灯轮询（每 4s 跟一次前台服务的探活结果）。
     *
     * 两条约束，**缺一不可**：
     *
     *  1. **必须 removeCallbacks，否则指数堆积**。
     *     onResume 每次都会调本方法（含从登录向导返回、从后台切回、多 Activity
     *     前台切换），而 statusTick 自续时调用的也是本方法。
     *
     *     ⚠️ 实测结论（别再怀疑这条，已用 Robolectric 验证）：
     *     同一个 Runnable 实例重复 postDelayed 到同一 Looper，**不会自动合并** ——
     *     进 5 次就产生 5 条独立消息、执行 5 次。只有当触发时刻完全相同时才会
     *     被合并，而每次调用的 uptime 都不同，所以必然各占一条。
     *
     *     后果：循环份数翻倍增长（1→2→4→8…），每份都持有 Activity + statusDot，
     *     既费电又造成泄漏。**这行 removeCallbacks 是必需品，不是可读性装饰。**
     *
     *  2. **销毁后不再续**。自续分支跑在 postDelayed 的回调里，不受 Bg.runMain
     *     的存活门禁保护，必须自己判 isFinishing/isDestroyed。若不判，Activity
     *     销毁后定时器仍会一直续下去，持续持有旧的 View 链。
     */
    private void scheduleStatusTick() {
        if (statusDot == null) return;
        if (isFinishing() || isDestroyed()) return;
        if (statusTick == null) {
            statusTick = new Runnable() {
                @Override
                public void run() {
                    refreshStatusLight();
                    scheduleStatusTick();   // 自续（内部已带去重与存活判断）
                }
            };
        }
        // 先清再挂：实测同一 Runnable 重复 postDelayed 不会被系统合并，
        // 少了这行就会每次 resume 多堆一份自续循环。移除前请先读方法注释第 1 条。
        statusDot.removeCallbacks(statusTick);
        statusDot.postDelayed(statusTick, 4000);
    }

    @Override
    protected void onPause() {
        super.onPause();
        // ★ 3.39：**不再在 onPause 解绑**。
        // 实测：解绑后进程 oom_adj 从 50 掉到 200（比前台服务更易被杀），
        // 而本应用是常驻网关，面板退后台不等于停止服务。
        // 解绑只在 onDestroy 做（见该处注释）。
        // 不再保留 unbindGatewayService() 调用，防止后来者顺手加回来。
        // 停掉轮询：页面不可见时没必要刷新状态灯（省电），也避免后台碰 UI。
        if (statusTick != null && statusDot != null) {
            statusDot.removeCallbacks(statusTick);
        }
    }

    @Override
    protected void onDestroy() {
        // 兜底解绑：正常路径 onPause 已解，但配置变更/异常销毁可能跳过 onPause。
        // 漏解绑会让系统一直认为有客户端持有连接，进程退不出去。
        unbindGatewayService();
        // 彻底断开：onPause 之后 Activity 仍可能被销毁（如配置变更、进程回收前的
        // finish），此时不能再让自续循环持有点击链和 View 树。
        if (statusTick != null && statusDot != null) {
            statusDot.removeCallbacks(statusTick);
        }
        statusTick = null;
        // 抽屉若还开着，销毁前关掉，避免窗口泄漏（Dialog 持有 Activity 引用）。
        if (drawerOpen != null) {
            drawerOpen.dismiss();
            drawerOpen = null;
        }
        if (pages != null) {
            for (Page p : pages) p.onLeave();
        }
        super.onDestroy();
        // 注意：退出面板不停止 GatewayService —— 网关要继续为其他客户端服务。
    }

    @Override
    public void onBackPressed() {
        // 抽屉/弹层优先关闭（2.69）：抽屉是独立 Dialog，不关它先切页/退桌面很奇怪。
        if (drawerOpen != null) {
            drawerOpen.dismiss();
            return;
        }
        // 页面先消费返回（收起弹层等）；否则交给系统（退到桌面，网关仍在后台跑）。
        if (current >= 0 && pages[current].onBack()) return;
        if (current != 0) {
            switchTo(0);
            return;
        }
        super.onBackPressed();
    }

    // ── 自定义背景图（2.67）────────────────────────────────────────────────

    /**
     * pickBackgroundImage 让用户选一张图作为背景。
     *
     * 用 ACTION_OPEN_DOCUMENT（SAF）而非 ACTION_PICK：前者不依赖相册权限、
     * 也不会因"用户把图放在下载目录"而选不到（本机实测相册 picker 只列媒体库）。
     */
    public void pickBackgroundImage() {
        try {
            Intent i = new Intent(Intent.ACTION_OPEN_DOCUMENT);
            i.addCategory(Intent.CATEGORY_OPENABLE);
            i.setType("image/*");
            startActivityForResult(i, REQ_PICK_BG);
        } catch (Throwable t) {
            Toast.makeText(this, "无法打开文件选择器：" + t.getMessage(),
                Toast.LENGTH_SHORT).show();
        }
    }

    /** clearBackgroundImage 恢复默认背景。 */
    public void clearBackgroundImage() {
        Appearance.clear(this);
        Appearance.applyTo(rootBox, this);
        Toast.makeText(this, "已恢复默认背景", Toast.LENGTH_SHORT).show();
    }

    /** refreshBackground 重新铺背景（改遮罩强度后调用）。 */
    public void refreshBackground() {
        Appearance.applyTo(rootBox, this);
    }

    @Override
    protected void onActivityResult(int req, int res, Intent data) {
        super.onActivityResult(req, res, data);

        // 凭证导出到文件（2.93）：把选中的 Uri 交回账号页写盘。
        //
        // 取消（res != RESULT_OK）时**也要回调**，并传 null：
        // 账号页需要知道"用户放弃了"，才能问是否改用剪贴板。
        // 早期写法在这里直接 return，会让用户取消后完全没有反馈，
        // 而 pendingExportBody 还留在内存里（成了隐性泄漏）。
        if (req == REQ_SAVE_CREDENTIALS) {
            android.net.Uri uri = (res == RESULT_OK && data != null) ? data.getData() : null;
            AccountsPage p = accountsPage();
            if (p != null) p.finishSaveToFile(uri);
            return;
        }

        // 凭证从文件导入（2.93）
        if (req == REQ_OPEN_CREDENTIALS) {
            android.net.Uri uri = (res == RESULT_OK && data != null) ? data.getData() : null;
            AccountsPage p = accountsPage();
            if (p != null) p.finishImportFile(uri);
            return;
        }

        // 调试页日志 CSV 导出（2.93）
        if (req == REQ_SAVE_LOG_CSV) {
            android.net.Uri uri = (res == RESULT_OK && data != null) ? data.getData() : null;
            DebugPage p = debugPage();
            if (p != null) p.finishSaveLogsCsv(uri);
            return;
        }

        if (req != REQ_PICK_BG) return;
        if (res != RESULT_OK || data == null || data.getData() == null) return;
        // 复制进私有目录（见 Appearance 注释：不记 URI，避免授权失效后图丢失）。
        boolean ok = Appearance.saveFromUri(this, data.getData());
        if (!ok) {
            Toast.makeText(this, "图片读取失败（可能无权限或格式不支持）",
                Toast.LENGTH_LONG).show();
            return;
        }
        Appearance.applyTo(rootBox, this);
        Toast.makeText(this, "背景已更新", Toast.LENGTH_SHORT).show();
    }

    /**
     * accountsPage 找到账号页实例（可能不在 pages 数组里，故按类型扫）。
     *
     * @return 找不到返回 null（调用方需容错：页面可能已被销毁重建）
     */
    private AccountsPage accountsPage() {
        if (pages == null) return null;
        for (Page p : pages) {
            if (p instanceof AccountsPage) return (AccountsPage) p;
        }
        return null;
    }

    /** debugPage 找到调试页实例（同上，找不到返回 null）。 */
    private DebugPage debugPage() {
        if (pages == null) return null;
        for (Page p : pages) {
            if (p instanceof DebugPage) return (DebugPage) p;
        }
        return null;
    }

    // 保留一个未使用的导入引用点，避免不同 SDK 版本下 Gravity 的使用告警。
    static int unused() { return Gravity.START; }
}
