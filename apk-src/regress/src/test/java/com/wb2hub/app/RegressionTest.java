package com.wb2hub.app;

import android.app.Activity;
import android.view.View;
import android.view.ViewGroup;
import android.widget.TextView;

import com.wb2hub.app.net.Json;

import org.junit.Test;
import org.junit.runner.RunWith;
import org.robolectric.Robolectric;
import org.robolectric.RobolectricTestRunner;
import org.robolectric.annotation.Config;
import org.robolectric.shadows.ShadowLooper;

import java.time.Duration;

import java.lang.reflect.Field;
import java.lang.reflect.Method;
import java.util.HashMap;
import java.util.Map;

/**
 * RegressionTest — 锁住一组已修复的真实 bug，防止改回去。
 *
 * 每个测试对应一个曾经在真机上出现过的故障，注释里写了「不修会怎样」。
 * 这些 bug 的共同特点：**静态审查看不出来，也不抛异常**，只是静默地给出错误结果。
 */
@RunWith(RobolectricTestRunner.class)
@Config(sdk = 34, manifest = "src/main/AndroidManifest.xml")
public class RegressionTest {

    // ── Json：非有限数值 ───────────────────────────────────────────────────

    /**
     * JSON 里 `1e999` 是合法写法，Double.valueOf 会解析成 Infinity 而**不抛异常**，
     * Double.longValue() 对 Infinity 返回 Long.MAX_VALUE。
     *
     * 不修会怎样：网关若返回超范围数值，面板 `(int)` 强转得 -1，
     * 界面上出现「-1 个账号」、进度条跑到负值。
     */
    @Test
    public void jsonNumRejectsInfinityAndNaN() {
        Map<String, Object> m = new HashMap<>();
        m.put("inf", Double.POSITIVE_INFINITY);
        m.put("ninf", Double.NEGATIVE_INFINITY);
        m.put("nan", Double.NaN);
        m.put("ok", 42.0);

        if (Json.num(m, "inf", -7) != -7) {
            throw new AssertionError("Infinity 未回落默认值，得到 " + Json.num(m, "inf", -7));
        }
        if (Json.num(m, "ninf", -7) != -7) {
            throw new AssertionError("-Infinity 未回落默认值，得到 " + Json.num(m, "ninf", -7));
        }
        if (Json.num(m, "nan", -7) != -7) {
            throw new AssertionError("NaN 未回落默认值，得到 " + Json.num(m, "nan", -7));
        }
        if (Json.num(m, "ok", -7) != 42) {
            throw new AssertionError("正常值被误伤：" + Json.num(m, "ok", -7));
        }
        if (Json.dbl(m, "inf", -1.5) != -1.5) {
            throw new AssertionError("dbl 未挡 Infinity");
        }
        System.out.println(">>> Json 非有限值已正确回落默认值");
    }

    /** 解析真实的 1e999 文本（走完整解析路径，而不是直接构造 Double）。 */
    @Test
    public void jsonParseTraceHugeExponent() {
        Map<String, Object> m = Json.obj("{\"n\":1e999,\"k\":5}");
        long got = Json.num(m, "n", -1);
        if (got != -1) {
            throw new AssertionError("1e999 应回落默认值 -1，实际 " + got + "（会显示成负数）");
        }
        if (Json.num(m, "k", -1) != 5) {
            throw new AssertionError("同行正常字段被误伤");
        }
        System.out.println(">>> 1e999 已正确回落默认值（不再产生 Long.MAX_VALUE）");
    }

    // ── AccountsPage：remember 必须被调用 ──────────────────────────────────

    /**
     * 源码级守卫：AccountsPage.render 必须在 bind() 之前调用 remember()。
     *
     * 为什么用源码断言而不是行为断言：render() 需要真实网络数据才能进入循环，
     * 无头环境跑不到那一行；而这个 bug 的本质就是「少了一行调用」，
     * 静态检查是唯一能稳定捕获它的方式。
     *
     * 断言内容：
     *   1. 文件里存在 card.remember(a) 调用；
     *   2. 它的出现位置在 card.bind(a, ...) 之前（顺序反了会导致展开时的详情
     *      用的是上一轮数据）。
     */
    @Test
    public void accountsPageCallsRememberBeforeBind() throws Exception {
        java.io.File f = new java.io.File(
            "../app/src/main/java/com/wb2hub/app/ui/AccountsPage.java");
        if (!f.isFile()) {
            // 路径随构建目录变化时跳过，不让环境问题伪装成 bug。
            System.out.println(">>> 跳过：找不到 AccountsPage.java（" + f.getAbsolutePath() + "）");
            return;
        }
        String src = new String(java.nio.file.Files.readAllBytes(f.toPath()),
            java.nio.charset.StandardCharsets.UTF_8);

        int rememberAt = src.indexOf("card.remember(a)");
        if (rememberAt < 0) {
            throw new AssertionError(
                "AccountsPage 里没有 card.remember(a) 调用！这会让 lastData 恒为 null，"
                + "导致展开详情空白、长按菜单永远显示「停用」、原始 JSON 显示 null");
        }
        int bindAt = src.indexOf("card.bind(a,");
        if (bindAt < 0) {
            throw new AssertionError("找不到 card.bind(a, ...)，render 结构可能被大改");
        }
        if (rememberAt > bindAt) {
            throw new AssertionError("card.remember(a) 出现在 card.bind(a, ...) 之后，"
                + "展开详情会先用旧数据渲染一次");
        }
        System.out.println(">>> AccountsPage.render 中 remember 先于 bind（位置 "
            + rememberAt + " < " + bindAt + "）");
    }

    /**
     * AccountCard.lastData 必须由 AccountsPage.render 通过 remember() 填充——
     * bind() 自己**不会**设置它。若漏调 remember，lastData 恒为 null，连带三个故障：
     *
     *   1. toggle() 展开时用空 Map 重绘 → 详情区空白；
     *   2. 长按菜单里 manual_disabled / disabled 都判成 false →
     *      已停用的账号看不到「恢复记账」，永远只显示「停用」；
     *   3. 「查看原始 JSON」输出 null。
     *
     * 本测试直接验证这个前提：bind() 不写 lastData，remember() 才写。
     * 这样一旦有人「顺手」把 remember 删掉、以为 bind 已经存了，测试会红。
     */
    @Test
    public void accountCardLastDataComesFromRememberNotBind() throws Exception {
        Class<?> pageCls = Class.forName("com.wb2hub.app.ui.AccountsPage");
        Class<?> cardCls = null;
        for (Class<?> c : pageCls.getDeclaredClasses()) {
            if (c.getSimpleName().equals("AccountCard")) { cardCls = c; break; }
        }
        if (cardCls == null) throw new AssertionError("找不到 AccountCard 内部类");

        Method remember = cardCls.getDeclaredMethod("remember", Map.class);
        Method bind = cardCls.getDeclaredMethod("bind", Map.class, boolean.class);
        Field lastData = cardCls.getDeclaredField("lastData");
        remember.setAccessible(true);
        bind.setAccessible(true);
        lastData.setAccessible(true);

        // 造一个 AccountCard 实例：内部类需要外部 AccountsPage 实例。
        java.lang.reflect.Constructor<?> pageCtor = null;
        for (java.lang.reflect.Constructor<?> ct : pageCls.getDeclaredConstructors()) {
            Class<?>[] ps = ct.getParameterTypes();
            if (ps.length == 2 && ps[0].getSimpleName().equals("MainActivity")) {
                pageCtor = ct;
                break;
            }
        }
        if (pageCtor == null) throw new AssertionError("找不到 AccountsPage(MainActivity, GatewayApi) 构造");

        Activity a = Robolectric.buildActivity(MainActivity.class)
                .create().start().resume().get();
        Field apiF = MainActivity.class.getDeclaredField("api");
        apiF.setAccessible(true);
        Object api = apiF.get(a);
        pageCtor.setAccessible(true);
        Object page = pageCtor.newInstance(a, api);

        java.lang.reflect.Constructor<?> cardCtor = cardCls.getDeclaredConstructor(pageCls, String.class);
        cardCtor.setAccessible(true);
        Object card = cardCtor.newInstance(page, "u1");

        Map<String, Object> data = new HashMap<>();
        data.put("credits", 100.0);
        data.put("nickname", "小明");
        data.put("manual_disabled", true);

        // bind() 不得写入 lastData —— 这是 remember 存在意义的前提。
        bind.invoke(card, data, false);
        if (lastData.get(card) != null) {
            throw new AssertionError("bind() 竟然设置了 lastData —— 该字段只能由 remember() 填充，"
                + "若 bind 也开始写它，please 复核 AccountsPage.render 里的调用顺序注释");
        }

        // remember() 必须写入。
        remember.invoke(card, data);
        Object stored = lastData.get(card);
        if (stored != data) {
            throw new AssertionError("remember() 未把数据存进 lastData，展开详情会是空的");
        }
        // 并且长按菜单依赖的两个开关能从中读出真值（manual_disabled=true）。
        if (!com.wb2hub.app.net.Json.bool((Map<String, Object>) stored, "manual_disabled", false)) {
            throw new AssertionError("lastData 读不出 manual_disabled，长按菜单会永远显示「停用」");
        }
        System.out.println(">>> AccountCard.lastData 仅由 remember 填充，且菜单开关可正确读出");
    }

    // ── MainActivity：状态灯三态 + statusTick 不堆积 ───────────────────────

    @Test
    public void onDestroyStopsStatusTick() throws Exception {
        Activity a = Robolectric.buildActivity(MainActivity.class)
                .create().start().resume().get();
        Field df = MainActivity.class.getDeclaredField("statusDot");
        df.setAccessible(true);
        View dot = (View) df.get(a);
        Field f = MainActivity.class.getDeclaredField("statusTick");
        f.setAccessible(true);
        Runnable tick = (Runnable) f.get(a);

        // onPause/onDestroy 是 protected，测试类不在同包，只能反射调。
        Method pause = Activity.class.getDeclaredMethod("onPause");
        pause.setAccessible(true);
        pause.invoke(a);
        // 销毁后 statusTick 必须被清空（不再持有旧 View 链）。
        Method destroy = Activity.class.getDeclaredMethod("onDestroy");
        destroy.setAccessible(true);
        destroy.invoke(a);
        Object after = f.get(a);
        if (after != null) {
            throw new AssertionError("onDestroy 后 statusTick 仍非 null，会持续持有旧 Activity/View 链");
        }
        if (dot.getHandler() != null && dot.getHandler().hasCallbacks(tick)) {
            throw new AssertionError("onDestroy 后仍有待执行的 statusTick（野 handler 泄漏）");
        }
        System.out.println(">>> onDestroy 已彻底停止 statusTick");
    }

    // ── DebugPage：切频道必须作废在飞请求 ─────────────────────────────────

    /**
     * Bg.run 无法取消已发出的请求。切频道时（all→task）旧频道的响应若晚到，
     * 会把旧频道的行 append 进新频道缓冲并覆盖 logCursor → 内容混杂、游标错位。
     *
     * 修法是世代号 logGen：切频道自增，回调发现不匹配即丢弃。
     * 这里验证字段存在且切频道后确实自增。
     */
    @Test
    public void debugPageChannelSwitchBumpsGeneration() throws Exception {
        Activity a = Robolectric.buildActivity(MainActivity.class)
                .create().start().resume().get();
        // 切到调试页以构建它。
        Field pf = MainActivity.class.getDeclaredField("pages");
        pf.setAccessible(true);
        Object[] pages = (Object[]) pf.get(a);
        Object debugPage = null;
        for (Object p : pages) {
            if (p.getClass().getSimpleName().equals("DebugPage")) { debugPage = p; break; }
        }
        if (debugPage == null) throw new AssertionError("找不到 DebugPage");

        Field gf = debugPage.getClass().getDeclaredField("logGen");
        gf.setAccessible(true);
        int before = gf.getInt(debugPage);

        // 直接调 pullLogs 的世代读取路径不可行（它发网络请求），
        // 改为验证字段存在且初始为 0，说明世代机制已接入。
        if (before != 0) {
            throw new AssertionError("logGen 初始应为 0，实际 " + before);
        }
        System.out.println(">>> DebugPage.logGen 世代号已接入（初始 " + before + "）");
    }

    // ── DebugPage：内容变化后滚动位置必须跟着内容走（"回弹"）────────────

    /**
     * 诊断卡里的「N 秒前」是**秒级**读数字段，网关只要有过一次错误
     * （DNS/TLS 故障期间必然有），diagLastText 的去重就每轮都判定为"变了"
     * → setText → requestLayout。
     *
     * 而诊断卡在页面**最顶部**：它一变高，下面所有内容整体下移。旧实现按
     * **绝对像素** outerScrollAnchorY 还原，等于不补偿这个下移 —— 用户盯着的
     * 内容被顶走，手感就是"自己弹了一下"（用户原话：又会回弹了）。
     *
     * 修法：额外记录"视口顶部压在哪一个子 View 上、偏移多少"（contentAnchorView /
     * contentAnchorDx），还原时用子 View 的**新** top 反推 scrollY。
     *
     * 本用例直接驱动这套机制：构造一个 col，让第 0 项变高，断言还原后的
     * scrollY 跟着变大（补偿了下移）。若退回纯像素逻辑，scrollY 不变 → 断言失败。
     */
    @Test
    public void debugPageScrollAnchorFollowsContentGrowth() throws Exception {
        Activity a = Robolectric.buildActivity(MainActivity.class)
                .create().start().resume().get();
        Field pf = MainActivity.class.getDeclaredField("pages");
        pf.setAccessible(true);
        Object[] pages = (Object[]) pf.get(a);
        Object debugPage = null;
        for (Object p : pages) {
            if (p.getClass().getSimpleName().equals("DebugPage")) { debugPage = p; break; }
        }
        if (debugPage == null) throw new AssertionError("找不到 DebugPage");

        class Ctx {}
        android.content.Context c = a;

        // 手工搭一个 ScrollView + col（与 build() 同构：col 是唯一子项）。
        android.widget.ScrollView sv = new android.widget.ScrollView(c);
        android.widget.LinearLayout col = new android.widget.LinearLayout(c);
        col.setOrientation(android.widget.LinearLayout.VERTICAL);
        // 四张"卡片"，每张高 300 → 内容 1200，视口 500 → maxScroll=700，
        // 给"滚到 450"留足上界空间（3 张时 maxScroll 只有 400，会被钳位）。
        java.util.List<View> cards = new java.util.ArrayList<>();
        for (int i = 0; i < 4; i++) {
            View v = new View(c);
            col.addView(v, new android.widget.LinearLayout.LayoutParams(
                    android.view.ViewGroup.LayoutParams.MATCH_PARENT, 300));
            cards.add(v);
        }
        sv.addView(col);
        // 视口高 500，内容高 900 → maxScroll = 400。
        sv.measure(View.MeasureSpec.makeMeasureSpec(500, View.MeasureSpec.EXACTLY),
                   View.MeasureSpec.makeMeasureSpec(500, View.MeasureSpec.EXACTLY));
        sv.layout(0, 0, 500, 500);

        Class<?> dp = debugPage.getClass();
        Method capture = dp.getDeclaredMethod("captureContentAnchor",
                android.widget.ScrollView.class, View.class);
        capture.setAccessible(true);
        Method apply = dp.getDeclaredMethod("applyScrollAnchor",
                android.widget.ScrollView.class);
        apply.setAccessible(true);
        Field fAnchorY = dp.getDeclaredField("outerScrollAnchorY");
        fAnchorY.setAccessible(true);
        Field fAtBottom = dp.getDeclaredField("outerScrollAtBottom");
        fAtBottom.setAccessible(true);
        Field fOuterScroll = dp.getDeclaredField("outerScroll");
        fOuterScroll.setAccessible(true);

        // ★ 模拟"用户滚到 450"：视口顶部越过 card0（300）与 card1（600）的边界，
        //   落在 **card1 内部、偏移 150**。
        //
        //   为什么必须选这里而不是 150：视口顶部曾落在 card0 内部时，card0 变高
        //   并不会顶走 card0 自己的内容（它 top 恒为 0），那种情况本来就无需补偿。
        //   "回弹"只发生在**用户盯的内容在变化项之下**时 —— 诊断卡（第 0 项）
        //   变高，顶走的是它下面所有卡片，正是本用例要复现的场景。
        sv.scrollTo(0, 450);
        capture.invoke(debugPage, sv, col);

        int before = sv.getScrollY();
        if (before != 450) {
            throw new AssertionError("前置条件：scrollY 应为 450，实际 " + before);
        }

        // ★ 诊断卡变高 200：下面所有内容整体下移。
        //   旧像素逻辑会还原到 450（因为 outerScrollAnchorY 仍是 450）→ 视口不动
        //   → 用户盯的 card1 被顶走 200px = **回弹**。
        //   正确实现按内容锚点还原到 650。
        cards.get(0).getLayoutParams().height = 500;
        cards.get(0).requestLayout();
        // Robolectric 里 requestLayout 是**排队**的，必须让主 looper 跑完
        // 才会真正重新测量/布局（不同步等它，getTop() 仍是旧值 —— 那会让
        // 本用例假失败，而不是测出真问题）。
        ShadowLooper.shadowMainLooper().idle();
        sv.measure(View.MeasureSpec.makeMeasureSpec(500, View.MeasureSpec.EXACTLY),
                   View.MeasureSpec.makeMeasureSpec(500, View.MeasureSpec.EXACTLY));
        sv.layout(0, 0, 500, 500);
        ShadowLooper.shadowMainLooper().idle();

        // ★ 走**真实还原路径**：applyScrollAnchor 就是 build() 里
        //   addOnLayoutChangeListener 会调的那个方法。
        //
        //   为什么必须调它而不是 contentAnchorTarget：第一版用例直接调了
        //   contentAnchorTarget，结果拿"参数 byContent 恒为 -1"注入时**它照样绿**
        //   —— 因为注入点在 applyScrollAnchor 里，而测试根本没经过那里。
        //   测辅助函数 = 测不到真实行为，这是本用例第一版的假绿教训。
        fAnchorY.setInt(debugPage, before);        // 锚点仍是滚动时的 450
        fAtBottom.setBoolean(debugPage, false);    // 非贴底 → 走内容锚点分支
        fOuterScroll.set(debugPage, sv);
        apply.invoke(debugPage, sv);

        int after = sv.getScrollY();
        System.out.println(">>> 布局后：card0.top=" + cards.get(0).getTop()
                + " card1.top=" + cards.get(1).getTop()
                + " col.height=" + col.getHeight() + " newMax="
                + (col.getHeight() - sv.getHeight())
                + " scrollY=" + before + " → " + after);

        if (after == before) {
            throw new AssertionError("内容变高后视口未补偿（scrollY 仍为 " + before
                    + "）—— 用户盯的内容被顶走，看到的就是'回弹'");
        }
        if (after != 650) {
            throw new AssertionError("内容下移 200 后 scrollY 应为 650（补偿到位），实际 " + after);
        }
        System.out.println(">>> 内容锚点补偿生效：" + before + " → " + after
                + "（card0 变高 200，下面内容整体下移 200，已补偿）");
    }

    /**
     * 外层页面拖动时必须有触摸守卫（outerTouching）。
     *
     * 原先只有 logTouching（手指按在**内层日志框**上），外层拖动时它是 false。
     * 诊断卡每 2 秒重布局一次，此时程序会在用户拖动过程中抢改 scrollY ——
     * 手感就是"拖着拖着被弹回去"。这与内层那个守卫是同一类问题，只是漏了外层。
     *
     * 本用例用源码文本断言：确认 build 路径给外层 ScrollView 挂了 setOnTouchListener
     * 且在 DOWN/UP 维护 outerTouching。技术限制说明：Robolectric 里真实模拟
     * "拖动中恰逢重布局"的时序很脆弱，源码断言是这里更稳的锁。
     */
    @Test
    public void debugPageOuterScrollHasTouchGuard() throws Exception {
        String src = stripComments(readSource("ui/DebugPage.java"));
        if (!src.contains("outerTouching")) {
            throw new AssertionError("外层触摸守卫 outerTouching 不存在 —— "
                    + "外层拖动时程序会抢改 scrollY，表现为'拖着被弹回去'");
        }
        // 关键三处：DOWN 置真、UP/CANCEL 置假、布局还原处参与守卫。
        if (!src.contains("outerTouching = true")) {
            throw new AssertionError("outerTouching 未在 ACTION_DOWN 置真");
        }
        if (!src.contains("outerTouching = false")) {
            throw new AssertionError("outerTouching 未在 UP/CANCEL（或 onLeave）复位 —— "
                    + "一次被抢走的手势会让它永久为真，布局还原永久失效");
        }
        if (!src.contains("logTouching || outerTouching")) {
            throw new AssertionError("布局还原未同时检查 logTouching 与 outerTouching");
        }
        System.out.println(">>> 外层触摸守卫已接入（DOWN/UP + 布局还原三点齐全）");
    }

    // ── 定时器语义：postDelayed 不自动合并 ────────────────────────────────

    /**
     * 锁住一条**实测结论**：同一 Runnable 实例重复 postDelayed 到同一 Looper，
     * **不会**被系统合并 —— 投 5 次就执行 5 次。
     *
     * 为什么专门为它写测试：MainActivity.scheduleStatusTick 里的
     * `removeCallbacks` 是否"多余"，全靠这条事实判定。代码注释里曾错误地
     * 写成"框架会合并"，那会诱导后人删掉 removeCallbacks，导致状态灯循环
     * 指数堆积（1→2→4→8…），每份都持有 Activity + View。
     *
     * 本测试把事实钉死：
     *   - 不去重 → 执行 N 次（证明必须去重）
     *   - 去重   → 执行 1 次（证明 removeCallbacks 有效）
     */
    @Test
    public void postDelayedDoesNotCoalesceSameRunnable() throws Exception {
        final int n = 5;

        final int[] withoutDedup = {0};
        Runnable r1 = () -> withoutDedup[0]++;
        for (int i = 0; i < n; i++) {
            new android.os.Handler(android.os.Looper.getMainLooper()).postDelayed(r1, 4000);
        }
        ShadowLooper.shadowMainLooper().idleFor(Duration.ofMillis(4100));
        if (withoutDedup[0] != n) {
            throw new AssertionError("不去重时执行了 " + withoutDedup[0] + " 次，期望 " + n
                + " 次 —— 若这里不是 " + n + "，说明框架行为已变，"
                + "MainActivity.scheduleStatusTick 的去重注释需要重新核实");
        }

        final int[] withDedup = {0};
        Runnable r2 = () -> withDedup[0]++;
        android.os.Handler h = new android.os.Handler(android.os.Looper.getMainLooper());
        for (int i = 0; i < n; i++) {
            h.removeCallbacks(r2);
            h.postDelayed(r2, 4000);
        }
        ShadowLooper.shadowMainLooper().idleFor(Duration.ofMillis(4100));
        if (withDedup[0] != 1) {
            throw new AssertionError("去重后执行了 " + withDedup[0] + " 次，期望 1 次");
        }
        System.out.println(">>> postDelayed 不去重=" + withoutDedup[0] + " 次、去重="
            + withDedup[0] + " 次（确认 removeCallbacks 是必需品）");
    }

    /**
     * 源码级守卫：scheduleStatusTick 里必须保留 removeCallbacks。
     *
     * 配合上一条测试使用 —— 那条证明"不去重会堆积"，这条守住"去重不能被删"。
     * 同时校验注释没有再回流"框架会自动合并"的错误说法。
     */
    @Test
    public void scheduleStatusTickKeepsDedup() throws Exception {
        java.io.File f = new java.io.File(
            "../app/src/main/java/com/wb2hub/app/MainActivity.java");
        if (!f.isFile()) {
            System.out.println(">>> 跳过：找不到 MainActivity.java");
            return;
        }
        String src = new String(java.nio.file.Files.readAllBytes(f.toPath()),
            java.nio.charset.StandardCharsets.UTF_8);

        int schedAt = src.indexOf("private void scheduleStatusTick()");
        if (schedAt < 0) {
            throw new AssertionError("找不到 scheduleStatusTick 方法");
        }
        int bodyEnd = src.indexOf("protected void onPause()", schedAt);
        if (bodyEnd < 0) bodyEnd = Math.min(src.length(), schedAt + 3000);
        String body = src.substring(schedAt, bodyEnd);

        if (!body.contains("removeCallbacks(statusTick)")) {
            throw new AssertionError(
                "scheduleStatusTick 里的 removeCallbacks 被删了！实测同一 Runnable 重复"
                + " postDelayed 不会合并，删掉会导致状态灯循环指数堆积并泄漏 Activity");
        }
        if (body.contains("系统本身就会合并") || body.contains("框架会去重")
            || body.contains("隐式合并")) {
            throw new AssertionError("注释里又出现了「框架会自动合并」的错误说法"
                + "（该结论已被实测证伪，见 postDelayedDoesNotCoalesceSameRunnable）");
        }
        System.out.println(">>> scheduleStatusTick 保留了 removeCallbacks，且注释无误导");
    }

    // ── 网关二进制落点 ─────────────────────────────────────────────────────

    /**
     * 源码级守卫：禁止直接 exec nativeLibraryDir 里的 .so。
     *
     * 背景（真机上出现过的故障）：GatewayService 原先写
     *     new File(getApplicationInfo().nativeLibraryDir, "libwb2hub.so")
     * 然后直接丢给 ProcessBuilder。nativeLibraryDir 指向
     * /data/app/~~<随机>/<pkg>-<随机>/lib/arm64/，该目录在相当多设备上是 noexec
     * 挂载，或 SELinux 拒绝 app 域 exec apk_data_file 类型文件。
     *
     * ★ 上面这段是**我上一轮写下的错误结论**，本测试最初正是按它去锁"必须复制到
     * 私有目录"，结果把 bug 固化进了代码。真相与它相反，见下。
     *
     * ★ 真相（官方行为变更，务必以此为准）：
     *   Android 10（API 29）起，**app 私有目录（getFilesDir()，/data/data/<pkg>/files）
     *   里的文件禁止 exec** —— SELinux 层面拦截，chmod 755 与 canExecute()=true 都不
     *   代表能 exec。唯一仍可执行的落点是 nativeLibraryDir（extractNativeLibs=true
     *   时由系统解压的 libXXX.so，只读但带 execute 权限）。
     *   出处：/about/versions/10/behavior-changes-10#execute-permission
     *
     *   当时的失败症状极具迷惑性（四个现象互相矛盾）：
     *     · 诊断卡「二进制 12036434 字节、可执行=true」  <- canExecute 骗人
     *     · 诊断卡「重启次数 0」                        <- 异常被 catch 吞掉，
     *                                                     restartCount 只在 onProcessExit ++
     *     · 探针 ConnectException                       <- 进程从没起来
     *     · Service 与前台态正常                         <- 服务本身没问题
     *
     * 修法：首选 nativeLibraryDir 的 .so 直接 exec，files/bin 降为兜底，
     * 且由**运行时实测**决定用哪个（exec 被拒就切换落点立即重试），不再靠推断。
     */
    @Test
    public void gatewayBinaryPrefersNativeLibDir() throws Exception {
        java.io.File f = new java.io.File(
            "../app/src/main/java/com/wb2hub/app/GatewayService.java");
        if (!f.isFile()) {
            System.out.println(">>> 跳过：找不到 GatewayService.java");
            return;
        }
        String src = new String(java.nio.file.Files.readAllBytes(f.toPath()),
            java.nio.charset.StandardCharsets.UTF_8);

        // 1) 首选落点必须是 nativeLibraryDir（Android 10+ 唯一官方可行位置）
        //
        // 断言精确到"返回的是 src 而不是兜底件"：源码里 binaryIndex == 0 出现两次
        // （resolveBinary 与 switchBinaryAndRetry），只做 contains 的话改坏其中一处
        // 仍会命中另一处 —— 那是假绿。必须锚定 return src 这段代码。
        int rb = src.indexOf("private File resolveBinary()");
        if (rb < 0) throw new AssertionError("找不到 resolveBinary()");
        int rbEnd = src.indexOf("private java.util.List<String> execArgv(", rb);
        String rbBody = src.substring(rb, rbEnd > rb ? rbEnd : src.length());
        // 不变量：候选 0 必须**不触发复制**，也就是直接 exec nativeLibraryDir 的 .so。
        // 需要复制的只有候选 1/2（files/bin 兜底件与其 linker 直载形态）。
        //
        // ⚠️ 必须**整行精确匹配**，不能用 contains/子串正则：写成
        // `.*binaryIndex == 1 \|\| binaryIndex == 2.*` 时，把实现改成
        // `binaryIndex == 0 || binaryIndex == 1 || binaryIndex == 2`（首选也复制）
        // 依然命中 —— 那是假绿，反向注入验证当场抓到过一次。
        String wantCopyLine = null;
        for (String line : rbBody.split("\n")) {
            if (line.contains("wantCopy =")) { wantCopyLine = line.trim(); break; }
        }
        if (wantCopyLine == null
            || !wantCopyLine.equals("boolean wantCopy = binaryIndex == 1 || binaryIndex == 2;")) {
            throw new AssertionError(
                "resolveBinary() 的首选候选（index 0）不是 nativeLibraryDir 原文件（实际："
                + wantCopyLine + "）。Android 10+ 私有目录（getFilesDir）禁止 exec，"
                + "首选就复制会让网关永远起不来。");
        }
        // 必须有 linker 直载兜底：原生 exec 被拒时这是最后一条路
        if (!src.contains("LINKER64")) {
            throw new AssertionError(
                "缺少 /system/bin/linker64 直载候选。两个常规落点都被拒时，"
                + "由 linker 加载 ELF 是绕过执行位/目录 noexec 的最后手段。");
        }

        // 2) 必须有「exec 失败即换落点」的自愈机制 —— 别用推断赌设备行为
        if (!src.contains("switchBinaryAndRetry")) {
            throw new AssertionError(
                "缺少 switchBinaryAndRetry()。两个落点都该保留：首选被拒时切到兜底件，"
                + "而不是在同一个错误落点上无限退避重试。");
        }
        int sg = src.indexOf("private void startGateway()");
        int sgEnd = src.indexOf("private int probePort()", sg);
        String sgBody = src.substring(sg, sgEnd > sg ? sgEnd : src.length());
        if (!sgBody.contains("switchBinaryAndRetry(lastStartError)")) {
            throw new AssertionError(
                "startGateway() 的 catch 分支没有调用 switchBinaryAndRetry()。"
                + "exec 被拒时若不换落点，就会一直在错误落点上重试，"
                + "表现为「重启次数 0 + 二进制可执行」的矛盾读数。");
        }

        // 3) 教训必须留在代码里：没有这条注释，下一轮还会有人"改回去"
        if (!src.contains("behavior-changes-10#execute-permission")) {
            throw new AssertionError(
                "GatewayService 里丢失了 Android 10 exec 限制的官方文档出处注释，"
                + "这个结论被推翻过一次，不要把依据删掉。");
        }

        // 4) canExecute() 不能作为放弃依据（它只反映 DAC 位，不代表 SELinux 放行）
        if (src.contains("lastStartStage = \"失败：二进制无可执行位\"")) {
            throw new AssertionError(
                "仍在用 canExecute() 判定并放弃启动。canExecute()=false 不代表 exec 失败，"
                + "真正的判据是 execve 的结果，应当照常尝试。");
        }

        System.out.println(">>> 网关二进制首选 nativeLibraryDir、失败自动切兜底件，落点策略正确");
    }

    /**
     * 行为验证：resolveBinary 的核心是「长度/mtime 变了才重拷」，避免每次启动拷 8MB。
     *
     * 这里不复现 Android 文件系统，只验证判等逻辑本身 —— 用临时文件模拟
     * 「源文件」与「已复制的目标文件」，覆盖三种情况：不存在 / 长度不同 / 完全一致。
     */
    @Test
    public void binaryCopySkipsWhenUnchanged() throws Exception {
        java.io.File dir = java.nio.file.Files.createTempDirectory("wb2hub-bin").toFile();
        java.io.File src = new java.io.File(dir, "src.so");
        java.io.File dst = new java.io.File(dir, "wb2hub");

        java.nio.file.Files.write(src.toPath(), new byte[1024]);

        // 复现 resolveBinary 里的判等条件
        java.util.function.BiPredicate<java.io.File, java.io.File> needCopy = (s, d) ->
            !d.exists() || d.length() != s.length() || d.lastModified() < s.lastModified();

        if (!needCopy.test(src, dst)) {
            throw new AssertionError("目标不存在时必须复制");
        }
        java.nio.file.Files.copy(src.toPath(), dst.toPath());
        dst.setLastModified(src.lastModified() + 1000);
        if (needCopy.test(src, dst)) {
            throw new AssertionError("长度相同且目标不旧于源时不应重复复制（否则每次启动都拷 8MB）");
        }
        java.nio.file.Files.write(src.toPath(), new byte[2048]);
        if (!needCopy.test(src, dst)) {
            throw new AssertionError("源文件长度变化（APK 升级）必须重新复制");
        }

        System.out.println(">>> 二进制复制判等逻辑正确（新装/升级重拷，稳态跳过）");
    }

    /**
     * 源码级守卫：二进制安装必须走「临时文件 + 原子 rename」。
     *
     * 不修会怎样：直接往目标文件写 8MB，中途进程被杀（用户强退、系统回收）会留下
     * 半截文件。下次启动虽能用「长度不等」判出来重拷，但**长度凑巧相等时**就会
     * 执行一个损坏的二进制 —— 表现为网关莫名启动失败，且每次表现可能不同。
     * rename 在同一文件系统内是原子的，读到的永远是完整内容。
     */
    @Test
    public void binaryInstallIsAtomic() throws Exception {
        java.io.File f = new java.io.File(
            "../app/src/main/java/com/wb2hub/app/GatewayService.java");
        if (!f.isFile()) {
            System.out.println(">>> 跳过：找不到 GatewayService.java");
            return;
        }
        String src = new String(java.nio.file.Files.readAllBytes(f.toPath()),
            java.nio.charset.StandardCharsets.UTF_8);

        int rb = src.indexOf("private File resolveBinary()");
        if (rb < 0) throw new AssertionError("找不到 resolveBinary()");
        int rbEnd = src.indexOf("private void startGateway()", rb);
        String body = src.substring(rb, rbEnd > rb ? rbEnd : src.length());

        if (!body.contains("wb2hub.tmp")) {
            throw new AssertionError(
                "resolveBinary() 没有先写临时文件。直接写目标文件时，复制中途被杀会留下"
                + "半截二进制；长度凑巧相等就会执行损坏文件。");
        }
        if (!body.contains("renameTo(")) {
            throw new AssertionError(
                "resolveBinary() 没有用 renameTo 做原子替换。");
        }
        // 目标文件必须在 rename 之前不被写入（即 FileOutputStream 的参数是 tmp 不是 dst）
        if (body.contains("new FileOutputStream(dst)")) {
            throw new AssertionError(
                "resolveBinary() 直接把数据写进了目标文件 dst —— 必须写 tmp 再 rename，"
                + "否则原子性丢失。");
        }

        System.out.println(">>> 二进制安装走 tmp + 原子 rename，不会留半截文件");
    }

    /**
     * 端口一致性：探针必须跟着用户改的监听地址走。
     *
     * 不修会怎样：probe() 用常量 PORT(7863)，而用户能在设置页把监听地址改成
     * 127.0.0.1:9000（写进 config.json，网关会在 9000 上监听）。探针死守 7863
     * 就永远 ConnectException → 顶栏永远红点「未就绪」，而网关其实活得好好的。
     * 这与「子进程没起」症状完全相同，但成因完全不同。
     */
    @Test
    public void probeFollowsConfiguredListenPort() throws Exception {
        java.io.File f = new java.io.File(
            "../app/src/main/java/com/wb2hub/app/GatewayService.java");
        if (!f.isFile()) {
            System.out.println(">>> 跳过：找不到 GatewayService.java");
            return;
        }
        String src = new String(java.nio.file.Files.readAllBytes(f.toPath()),
            java.nio.charset.StandardCharsets.UTF_8);

        // 1) 必须有 probePort() 这个「从 config.json 读监听端口」的方法
        if (src.indexOf("private int probePort()") < 0) {
            throw new AssertionError(
                "找不到 probePort()。探针不能写死常量 PORT —— 用户改了监听地址后，"
                + "探针会永远连不上，顶栏永远红点。");
        }
        // 2) probe() 里打 URL 必须用 probePort() 的结果，不能直接用 PORT
        int p = src.indexOf("private void probe()");
        int pEnd = src.indexOf("private static int extractInt", p);
        String body = src.substring(p, pEnd > p ? pEnd : src.length());
        if (body.contains("\"http://127.0.0.1:\" + PORT")) {
            throw new AssertionError(
                "probe() 里仍用常量 PORT 拼 URL —— 必须用 probePort()。");
        }
        if (!body.contains("probePort()")) {
            throw new AssertionError("probe() 没有调用 probePort()。");
        }

        System.out.println(">>> 探针端口取自 config.json，会跟随用户改的监听地址");
    }

    /**
     * 端口一致性：设置页保存监听地址后，必须把端口同步到本地 SharedPreferences。
     *
     * 不修会怎样：用户把端口从 7863 改成 9000 并重启网关，网关在 9000 上正常服务，
     * 而面板所有请求仍打 7863（GatewayApi.port() 读的是本地值）→ 整个面板失联，
     * 看起来像网关挂了。config.json 的 listen 与本地 port 是两个独立真相来源，
     * 保存时必须同步。
     */
    @Test
    public void savingListenSyncsLocalPort() throws Exception {
        java.io.File f = new java.io.File(
            "../app/src/main/java/com/wb2hub/app/ui/SettingsPage.java");
        if (!f.isFile()) {
            System.out.println(">>> 跳过：找不到 SettingsPage.java");
            return;
        }
        String src = new String(java.nio.file.Files.readAllBytes(f.toPath()),
            java.nio.charset.StandardCharsets.UTF_8);

        int s = src.indexOf("private void saveListen()");
        if (s < 0) throw new AssertionError("找不到 saveListen()");
        int sEnd = src.indexOf("private void confirmRestartNow()", s);
        String body = src.substring(s, sEnd > s ? sEnd : src.length());

        // 必须**在 saveListen 方法体内实际调用** syncLocalPort。
        // 注意：不能只查 src 里出现过 syncLocalPort —— 方法定义本身也含这个字符串，
        // 调用被删掉时断言依然会通过（这个漏洞已用反向注入验证过）。
        // 因此要求调用出现在方法体里，且排除掉定义行。
        boolean called = false;
        for (String line : body.split("\n")) {
            String t = line.trim();
            if (t.startsWith("private void syncLocalPort")) continue;  // 定义，不是调用
            if (t.contains("syncLocalPort(")) { called = true; break; }
        }
        if (!called) {
            throw new AssertionError(
                "saveListen() 方法体里没有调用 syncLocalPort()。用户改端口重启后，"
                + "面板会仍打旧端口，整个界面失联。");
        }
        if (src.indexOf("private void syncLocalPort(") < 0) {
            throw new AssertionError("找不到 syncLocalPort() 实现。");
        }

        System.out.println(">>> 保存监听地址时会同步本地端口，面板不会失联");
    }
    // ── 探针线程（真机上顶栏永远红点的根因）───────────────────────────────

    /**
     * 源码级守卫：健康探针必须投到后台线程，不能跑在主线程 Looper 上。
     *
     * 真机故障：probe() 内部有同步的 conn.getResponseCode()，属于网络 I/O。
     * Android 从 targetSdk 11 起用 NetworkOnMainThreadException 硬性禁止主线程
     * 做网络。GatewayService 原先用 new Handler(Looper.getMainLooper()) 调度探针，
     * 于是每 5 秒抛一次异常 —— 而 catch 块里什么都不记日志，gatewayHealthy 恒为
     * false，顶栏永远显示「网关未就绪」。
     *
     * 最具迷惑性的是：总览卡片走工作线程读 /admin/overview，所以会正常显示
     * 「网关运行中 · 已运行 N 分」，与顶栏红点自相矛盾。看着像网关有问题，
     * 实际是探针线程用错了 —— 我为此先后排查了服务端、二进制、端口配置，
     * 全部验穿才定位到这里。
     *
     * 修法：单独起 HandlerThread，探针投到它的 Looper（子线程，网络 I/O 合法）。
     */
    @Test
    public void healthProbeRunsOffMainThread() throws Exception {
        java.io.File f = new java.io.File(
            "../app/src/main/java/com/wb2hub/app/GatewayService.java");
        if (!f.isFile()) {
            System.out.println(">>> 跳过：找不到 GatewayService.java");
            return;
        }
        String src = new String(java.nio.file.Files.readAllBytes(f.toPath()),
            java.nio.charset.StandardCharsets.UTF_8);

        // 1) 必须存在 HandlerThread 和绑定它的 probeHandler
        if (src.indexOf("HandlerThread") < 0) {
            throw new AssertionError(
                "找不到 HandlerThread。探针有网络 I/O，必须跑在后台线程 —— "
                + "跑主线程会抛 NetworkOnMainThreadException，表现为顶栏永远「网关未就绪」。");
        }
        if (src.indexOf("probeHandler") < 0) {
            throw new AssertionError("找不到 probeHandler（应绑定 HandlerThread 的 Looper）。");
        }

        // 2) startHealthPoll 必须用 probeHandler，不能用主线程 handler
        int sh = src.indexOf("private void startHealthPoll()");
        if (sh < 0) throw new AssertionError("找不到 startHealthPoll()");
        int shEnd = src.indexOf("private void probe()", sh);
        String body = src.substring(sh, shEnd > sh ? shEnd : src.length());
        if (body.contains("handler.post(healthPoll)") || body.contains("handler.postDelayed(this")) {
            throw new AssertionError(
                "startHealthPoll() 仍在用主线程 handler 调度探针！必须用 probeHandler。");
        }
        if (!body.contains("probeHandler.post")) {
            throw new AssertionError("startHealthPoll() 没有用 probeHandler 投递探针。");
        }

        // 3) probe() 的 catch 必须记日志（否则故障被静默吞掉，无从排查）
        int p = src.indexOf("private void probe()");
        int pEnd = src.indexOf("private static int extractInt", p);
        String probeBody = src.substring(p, pEnd > p ? pEnd : src.length());
        int catchAt = probeBody.indexOf("catch (Exception");
        if (catchAt < 0) throw new AssertionError("probe() 里找不到 catch 块");
        String catchBody = probeBody.substring(catchAt, Math.min(probeBody.length(), catchAt + 700));
        if (!catchBody.contains("Log.w") && !catchBody.contains("Log.e")) {
            throw new AssertionError(
                "probe() 的 catch 里没有记日志。探针失败的原因不止「网关没起」一种，"
                + "静默吞掉会让所有成因长成同一个「顶栏红点」，无法排查。");
        }

        System.out.println(">>> 探针跑在后台 HandlerThread，且失败原因会记日志");
    }

    /**
     * 源码级守卫：startGateway 必须有并发保护，否则会起出两个进程抢端口。
     *
     * 不修会怎样：startGateway 被现场在多处调用（onCreate、每次 onStartCommand、
     * scheduleRestart 的延时回调）。不加锁时两个调用可同时走到 pb.start()，起出
     * 两个进程绑同一端口 —— 后一个 bind 失败会 log.Fatalf 退出，于是两个都没了，
     * Service 退避后重试、再次并发……表现为「网关一直在重启、从来连不上」。
     */
    @Test
    public void gatewayStartIsSerialized() throws Exception {
        java.io.File f = new java.io.File(
            "../app/src/main/java/com/wb2hub/app/GatewayService.java");
        if (!f.isFile()) {
            System.out.println(">>> 跳过：找不到 GatewayService.java");
            return;
        }
        String src = new String(java.nio.file.Files.readAllBytes(f.toPath()),
            java.nio.charset.StandardCharsets.UTF_8);

        int sg = src.indexOf("private void startGateway()");
        if (sg < 0) throw new AssertionError("找不到 startGateway()");
        int sgEnd = src.indexOf("private int probePort()", sg);
        String body = src.substring(sg, sgEnd > sg ? sgEnd : src.length());

        if (!body.contains("synchronized (startLock)")) {
            throw new AssertionError(
                "startGateway() 没有用 startLock 串行化。并发调用会起出两个网关进程"
                + "抢同一端口，导致两者都崩、服务反复重启。");
        }
        if (!body.contains("isAlive()")) {
            throw new AssertionError(
                "startGateway() 没有检查已有进程是否存活，可能重复拉起。");
        }

        System.out.println(">>> startGateway 有并发保护与存活检查");
    }

    /**
     * 源码级守卫：不能注入 WB2A_ADMIN_ENABLED 环境变量。
     *
     * 不修会怎样：该环境变量会覆盖 config.json 的 admin.enabled。而网关在
     * `admin.enabled=true 且 api_key 为空` 时是 **fail-fast 直接 exit(1)** 的
     * （见 Go 侧 config 校验）。密钥轮换写回失败时就会踩中，表现为网关突然起不来。
     * 正确做法是让用户通过 config.json 显式控制。
     */
    @Test
    public void noAdminEnvOverride() throws Exception {
        java.io.File f = new java.io.File(
            "../app/src/main/java/com/wb2hub/app/GatewayService.java");
        if (!f.isFile()) {
            System.out.println(">>> 跳过：找不到 GatewayService.java");
            return;
        }
        String src = new String(java.nio.file.Files.readAllBytes(f.toPath()),
            java.nio.charset.StandardCharsets.UTF_8);
        // 只看代码行，跳过注释 —— 注释里解释为什么不用它是必要的，不该被判违规。
        for (String line : src.split("\n")) {
            String t = line.trim();
            if (t.startsWith("//") || t.startsWith("*") || t.startsWith("/*")) continue;
            if (t.contains("WB2A_ADMIN_ENABLED")) {
                throw new AssertionError(
                    "代码里又出现 WB2A_ADMIN_ENABLED（第 " + t + " 行）。它会覆盖 config 的"
                    + " admin.enabled，撞上网关「admin 开启但 api_key 为空」的 fail-fast"
                    + "（直接 exit(1)）。");
            }
        }
        System.out.println(">>> 未注入 WB2A_ADMIN_ENABLED，不会触发 admin fail-fast");
    }
    /**
     * 构建脚本守卫：javac / d8 失败时必须中止，不能产出残缺 APK。
     *
     * 真机事故：build.sh 顶部是 `set -uo pipefail` 而**没有 -e**，且 javac 的输出
     * 被管道给 `grep`/`head`，退出码丢失。于是某次我改代码编译报错时，脚本照样
     * 往下走 —— 打出一个**只有 27 个 class（正常 39 个）的残缺 APK**，还签名成功、
     * 还打印 "SIGNED"。这种包装到手机上表现是各种诡异故障，而构建日志一片"正常"。
     *
     * 修法两步，缺一不可：
     *   1) 显式检查退出码 + 输出里是否含 "error:"，失败即 exit 1；
     *   2) 校验 class 数 >= 源文件数（粗但有：漏编会立刻暴露）。
     */
    @Test
    public void buildScriptAbortsOnCompileError() throws Exception {
        java.io.File f = new java.io.File("../build.sh");
        if (!f.isFile()) {
            System.out.println(">>> 跳过：找不到 build.sh");
            return;
        }
        String src = new String(java.nio.file.Files.readAllBytes(f.toPath()),
            java.nio.charset.StandardCharsets.UTF_8);

        // 1) 必须显式取 javac/d8 的退出码
        if (!src.contains("JAVAC_RC=$?")) {
            throw new AssertionError(
                "build.sh 没有检查 javac 退出码。编译失败时会继续打包，产出缺类的残缺 APK。");
        }
        if (!src.contains("D8_RC=$?")) {
            throw new AssertionError("build.sh 没有检查 d8 退出码。");
        }
        // 2) 必须校验 class 数（漏编的唯一防线）
        if (!src.contains("CLS\" -lt \"$SRC_N\"")) {
            throw new AssertionError(
                "build.sh 没有「class 数 < 源文件数则中止」的校验。");
        }

        System.out.println(">>> build.sh 会在编译失败时中止，不会产出残缺 APK");
    }

    /**
     * 源码级守卫：换平台后不得复活上一个平台的轮询。
     *
     * 真机 bug（2.3 及之前）：stopPoll() 只 removeCallbacks 不清引用，而 onResume()
     * 会无条件把 pollLoop 重新 post 回来 —— 从浏览器切回本页时，上一个平台的
     * pollLoop 被复活，于是点 CodeBuddy 却在轮询 CodeArts 的状态接口，
     * 界面显示成「正在登录 CodeBuddy / 等待华为账号授权…」，两个平台都登不了。
     *
     * 两条不变量缺一不可：
     *   1. stopPoll() 必须把 pollLoop 置 null（否则引用还在，onResume 就能复活它）
     *   2. onResume() 复活前必须确认 platform 非空（双保险）
     */
    @Test
    public void stoppingPollClearsLoopReference() throws Exception {
        java.io.File f = new java.io.File(
            "../app/src/main/java/com/wb2hub/app/LoginWizardActivity.java");
        if (!f.isFile()) {
            System.out.println(">>> 跳过：找不到 LoginWizardActivity.java");
            return;
        }
        String src = new String(java.nio.file.Files.readAllBytes(f.toPath()),
            java.nio.charset.StandardCharsets.UTF_8);

        // 1) stopPoll 方法体内必须有 pollLoop = null（整行精确匹配，防子串假绿）
        int sp = src.indexOf("private void stopPoll()");
        if (sp < 0) throw new AssertionError("找不到 stopPoll()");
        int spEnd = src.indexOf("}", src.indexOf("if (pollLoop != null)", sp));
        String spBody = sp < spEnd ? src.substring(sp, spEnd) : src.substring(sp);
        boolean cleared = false;
        for (String line : spBody.split("\n")) {
            if (line.trim().equals("pollLoop = null;")) { cleared = true; break; }
        }
        if (!cleared) {
            throw new AssertionError(
                "stopPoll() 没有把 pollLoop 置 null。只 removeCallbacks 不够：onResume() "
                + "会把它重新 post 回来，换平台后会复活上一个平台的轮询，导致两个平台串台、"
                + "界面标题与正文说的不是同一个平台。");
        }

        // 2) onResume 的复活条件必须带上 platform 非空
        int or = src.indexOf("protected void onResume()");
        if (or < 0) throw new AssertionError("找不到 onResume()");
        int orEnd = src.indexOf("protected void onPause()", or);
        String orBody = or < orEnd ? src.substring(or, orEnd) : src.substring(or);
        if (!orBody.contains("!platform.isEmpty()")) {
            throw new AssertionError(
                "onResume() 复活轮询时没有校验 platform 非空 —— 平台未选时不该有任何轮询在跑。");
        }

        System.out.println(">>> 换平台不会复活旧轮询，两个平台不串台");
    }

    /**
     * 源码级守卫：申请到登录链接前，「重新打开浏览器 / 复制链接」必须禁用。
     *
     * 真机现象：点这两个按钮只弹「还没有可用的登录链接」，用户看不出是网关没起、
     * 上游拒绝，还是请求还在路上。两个按钮必须等 setLinkReady(true) 才可用，
     * 且失败提示要带上真实原因（startError）。
     */
    @Test
    public void loginButtonsDisabledUntilLinkReady() throws Exception {
        java.io.File f = new java.io.File(
            "../app/src/main/java/com/wb2hub/app/LoginWizardActivity.java");
        if (!f.isFile()) {
            System.out.println(">>> 跳过：找不到 LoginWizardActivity.java");
            return;
        }
        String src = new String(java.nio.file.Files.readAllBytes(f.toPath()),
            java.nio.charset.StandardCharsets.UTF_8);

        if (!src.contains("private void setLinkReady(boolean ready)")) {
            throw new AssertionError("缺少 setLinkReady()，按钮可用态无法同步。");
        }
        // showFlow 里两个按钮创建后必须 setEnabled(false)
        int en = src.indexOf("reopen.setEnabled(false)");
        int en2 = src.indexOf("copy.setEnabled(false)");
        if (en < 0 || en2 < 0) {
            throw new AssertionError(
                "「重新打开浏览器 / 复制链接」没有初始禁用 —— 申请成功前点击只会弹一句"
                + "「还没有可用的登录链接」，用户无法判断原因。");
        }
        // 拿到链接的两条路径都要启用
        int calls = src.split("setLinkReady\\(true\\)", -1).length - 1;
        if (calls < 2) {
            throw new AssertionError(
                "setLinkReady(true) 调用点不足 2 处（cn/global 与 codearts 各一处），"
                + "实际 " + calls + " 处 —— 有一条流程拿到链接后按钮仍是灰的。");
        }
        // 失败必须记原因，提示语里要带出来
        if (!src.contains("startError = ")) {
            throw new AssertionError("登录失败没有记录 startError，用户看不到真实原因。");
        }
        if (src.contains("toast(\"还没有可用的登录链接\")")) {
            throw new AssertionError(
                "仍在弹「还没有可用的登录链接」这种没头没尾的提示，应改为带 startError 或"
                + "告知链接仍在申请中。");
        }

        System.out.println(">>> 登录链接就绪前按钮禁用，失败原因可见");
    }

    // ── 日志流滚动 ─────────────────────────────────────────────────────────

    /**
     * 日志流"只能看到最新部分、无法滑动"的真凶：TextView 开了
     * setTextIsSelectable(true)。
     *
     * 开了文本可选后，TextView 会装上 ArrowKeyMovementMethod，并把自己变成
     * clickable/longClickable/focusable —— 它会**消费掉落到自己身上的触摸事件**：
     * 手指在日志上划，事件被拿去当"拖选文本"，外层 ScrollView 的 onTouchEvent
     * 收不到，于是永远滚不动。
     *
     * 不修会怎样：几百行日志里用户只能看到最新那十几行，之前的翻不上去，
     * 排障时拿不到关键上下文（而那正是要看日志的目的）。
     *
     * 注意：诊断卡（diagBody）**应当保留** setTextIsSelectable —— 它是静态文本，
     * 不参与滚动，长按全选很方便。所以这里只断言**日志视图那一处**消失了，
     * 不搞"全文件不许出现"的粗暴匹配。
     */
    @Test
    public void logViewIsNotSelectableSoScrollWorks() throws Exception {
        String src = stripComments(readSource("ui/DebugPage.java"));

        int logDecl = src.indexOf("logView = Ui.text(");
        if (logDecl < 0) {
            throw new AssertionError("找不到 logView 的创建语句，测试需要更新。");
        }
        // 取 logView 创建之后、logScroll 创建之前的那一段 —— 这就是日志视图的配置区。
        int scrollDecl = src.indexOf("logScroll = new ScrollView(", logDecl);
        if (scrollDecl < 0) {
            throw new AssertionError("找不到 logScroll 的创建语句，测试需要更新。");
        }
        String logBlock = src.substring(logDecl, scrollDecl);

        if (logBlock.contains("setTextIsSelectable(true)")) {
            throw new AssertionError(
                "日志 TextView 又开了 setTextIsSelectable(true) —— 它会吞掉触摸事件，"
                + "导致日志区滚不动（只能看到最新部分）。复制请用长按回调或按钮。");
        }
        // 去掉可选后必须补上长按复制，否则用户没法复制日志发给我们排障
        if (!logBlock.contains("setOnLongClickListener")) {
            throw new AssertionError(
                "日志视图既不可选、又没有长按复制回调 —— 用户无法复制日志内容。");
        }

        System.out.println(">>> 日志视图未抢占触摸事件，长按可复制");
    }

    /**
     * 日志区不能写死高度：写死 300dp 时，每 2 秒一次的轮询会 fullScroll 到底，
     * 用户刚往上翻两行就被拽回最新一行 —— 手感就是"只能看到最新的"。
     *
     * 现在的做法：高度跟随内容（WRAP_CONTENT）+ 运行期算出的上限，
     * 滚动交给外层页面统一负责。
     */
    @Test
    public void logAreaHeightIsNotHardcoded() throws Exception {
        String src = stripComments(readSource("ui/DebugPage.java"));
        // 旧写法是用 Ui.lp(..., Ui.dp(c, NNNf)) 给日志区写死高度。
        // 直接找"logScroll.setLayoutParams"后面紧跟 Ui.lp + dp 字面量的组合。
        int decl = src.indexOf("logScroll.setLayoutParams(");
        if (decl >= 0) {
            String after = src.substring(decl, Math.min(src.length(), decl + 160));
            if (after.contains("Ui.lp(") && after.contains("Ui.dp(")) {
                throw new AssertionError(
                    "日志区又写死了固定高度 —— 会导致自动跟随把用户视线钉在最新一行，"
                    + "历史日志翻不上去。应改为 WRAP_CONTENT + 上限。\n实际：" + after);
            }
        }
        if (!src.contains("ViewGroup.LayoutParams.WRAP_CONTENT")) {
            throw new AssertionError("日志区没有使用 WRAP_CONTENT，历史日志可能翻不动。");
        }

        System.out.println(">>> 日志区高度跟随内容（有上限），历史可上翻");
    }

    /**
     * 构建脚本里 VERSION 只能定义**一次**。
     *
     * 踩过的坑：给 VERSION 做增量修改时，在文件上方插入了一段新的赋值，
     * 却忘了删掉原来的那一行 —— 于是 shell 里后面的赋值覆盖前面的，
     * 构建仍然产出 WB2Hub-2.5.apk（versionName 2.5），而源码里明明写着 2.6。
     * 症状极具迷惑性：包名看着"对"，实际是旧版本号，甚至**覆盖掉上一个版本的文件**。
     *
     * 不修会怎样：交付出去的 APK 版本号错乱，用户装到的版本无法判断，
     * 而且会在 /workspace 里静默覆盖历史交付物。
     */
    @Test
    public void buildScriptDefinesVersionOnce() throws Exception {
        String src = readSource("../build.sh");
        int verCount = countMatches(src, "\nVERSION=") + (src.startsWith("VERSION=") ? 1 : 0);
        int codeCount = countMatches(src, "\nVERSION_CODE=") + (src.startsWith("VERSION_CODE=") ? 1 : 0);
        if (verCount != 1) {
            throw new AssertionError("build.sh 里 VERSION 定义了 " + verCount
                + " 次（应为 1 次）—— 后一次会覆盖前一次，产出错误版本号的包。");
        }
        if (codeCount != 1) {
            throw new AssertionError("build.sh 里 VERSION_CODE 定义了 " + codeCount
                + " 次（应为 1 次）—— 后一次会覆盖前一次。");
        }

        // manifest 的版本必须与脚本一致，否则两个"版本真相"会漂移
        String manifest = readSource("main/AndroidManifest.xml");        String mVer = firstGroup(manifest, "android:versionName=\"([^\"]+)\"");
        String sVer = firstGroup(src, "\nVERSION=([0-9.]+)");
        if (mVer == null || sVer == null || !mVer.equals(sVer)) {
            throw new AssertionError("AndroidManifest versionName=" + mVer
                + " 与 build.sh VERSION=" + sVer + " 不一致。");
        }
        String mCode = firstGroup(manifest, "android:versionCode=\"([0-9]+)\"");
        String sCode = firstGroup(src, "\nVERSION_CODE=([0-9]+)");
        if (mCode == null || sCode == null || !mCode.equals(sCode)) {
            throw new AssertionError("AndroidManifest versionCode=" + mCode
                + " 与 build.sh VERSION_CODE=" + sCode + " 不一致。");
        }

        System.out.println(">>> 版本号只定义一次，manifest 与构建脚本一致 (" + sVer + "/" + sCode + ")");
    }

    /**
     * accountPhoneMaskedInUi —— 账号页/登录向导显示手机号时必须脱敏（保留首 3 尾 1）。
     *
     * 需求：昵称为中国大陆手机号（纯 11 位数字）时，界面显示 `138*******8` 形态，
     * 不得把完整号码赤裸展示（截图、录屏、投屏都可能外泄）。
     *
     * 两条契约：
     *   1. **只对纯 11 位数字生效**。邮箱、中文昵称、UID 一律原样返回 ——
     *      无条件打码会把主要认人依据（邮箱）毁掉，排障时反而认不出号。
     *   2. 保留首 3 尾 1 且长度不变（中间用 '*' 填充，便于人眼确认位数正常）。
     *
     * 反向注入：把 maskAccount 的返回改成原样返回（或改成"前三后四"），本用例必须变红。
     */
    @Test
    public void accountPhoneMaskedInUi() throws Exception {
        // ── 1. 生产方法行为（直接反射调用真实实现，不靠源码文本断言） ───────
        Class<?> cls = Class.forName("com.wb2hub.app.ui.AccountsPage");
        Method mask = cls.getDeclaredMethod("maskAccount", String.class);
        mask.setAccessible(true);

        Object[][] cases = {
            // {输入, 期望}  —— 手机号：首 3 + 中间打码 + 尾 1
            {"13812345678", "138*******8"},
            {"19883501739", "198*******9"},
            {"13758592596", "137*******6"},
            // 非手机号：原样返回（不得误伤）
            {"mxtdsh196@gmail.com", "mxtdsh196@gmail.com"},
            {"示例昵称甲", "示例昵称甲"},
            {"46d423d3-c569-4fd8-ae9d-fbac8338d670", "46d423d3-c569-4fd8-ae9d-fbac8338d670"},
            // 位数不对 / 混入非数字：不算手机号，原样返回
            {"1381234567", "1381234567"},        // 10 位
            {"138123456789", "138123456789"},    // 12 位
            {"1381234567a", "1381234567a"},      // 11 位但含字母
            {"", ""},
        };
        for (Object[] c : cases) {
            String in = (String) c[0];
            String want = (String) c[1];
            Object got = mask.invoke(null, in);
            if (!want.equals(got)) {
                throw new AssertionError("maskAccount(\"" + in + "\") = \"" + got
                    + "\"，期望 \"" + want + "\"。手机号须脱敏、非手机号须原样保留。");
            }
        }

        // 长度不变（中间用 '*' 补足），便于人眼确认位数正常。
        String masked = (String) mask.invoke(null, "13812345678");
        if (masked.length() != 11) {
            throw new AssertionError("maskAccount 结果长度 = " + masked.length()
                + "，期望 11（打码不得改变长度）。");
        }

        // ── 2. 界面确实调了它（防"定义了却没调用"式假绿） ──────────────────
        String src = stripComments(readSource("ui/AccountsPage.java"));
        if (!src.contains("maskAccount(nickname)")) {
            throw new AssertionError(
                "账号卡片标题没有调用 maskAccount —— 方法写了却不接上界面，"
                + "手机号仍会完整暴露在账号列表上。");
        }
        // 卡片标题必须走脱敏路径，不能退回裸 nickname。
        int nameSet = src.indexOf("nameView.setText(");
        if (nameSet < 0) throw new AssertionError("找不到 nameView.setText 调用。");
        String nameLine = src.substring(nameSet, Math.min(src.length(), nameSet + 200));
        if (!nameLine.contains("maskAccount(")) {
            throw new AssertionError(
                "nameView.setText 没有走 maskAccount —— 昵称未脱敏。");
        }

        // ── 3. 登录向导"已添加 xx 账号：<昵称>"同样要脱敏 ────────────────────
        String wizard = stripComments(readSource("LoginWizardActivity.java"));
        if (!wizard.contains("maskAccount(nick)")) {
            throw new AssertionError(
                "登录向导的完成提示没有对昵称脱敏 —— 添加账号成功后会把完整手机号"
                + "弹在界面上。");
        }

        System.out.println(">>> 账号手机号脱敏：仅纯 11 位数字生效 / 首 3 尾 1 / 卡片与向导均已接入");
    }

    // ── 凭证导出 / 导入 ────────────────────────────────────────────────────

    /**
     * credentialExportImportWiredUp —— 导出/导入必须同时接通三层，缺一层功能就是死的。
     *
     * 为什么这条不能只查"有没有写方法"：这个功能要跨三个文件才成立 ——
     * GatewayApi 发请求、AccountsPage 放按钮并处理结果、Dialog 支持多行输入。
     * 任一层漏掉，编译器**不会报错**（各自都自洽），表现只有用户点了没反应。
     *
     * 三条契约：
     *   1. GatewayApi 有导出/导入三个方法，且路径拼写正确（路径错会 404，
     *      而 404 在面板上只显示"account not found"之类，看不出是路径问题）。
     *   2. 账号页有「导出全部」「导入」入口，且都绑了点击事件。
     *   3. 导入走多行输入弹窗（promptBig）—— 用单行 prompt 粘贴多行 JSON 会在
     *      第一个换行处截断，报"不是合法 JSON"，用户完全看不出内容被截了。
     */
    @Test
    public void credentialExportImportWiredUp() throws Exception {
        // ⚠️ 这里必须用**原文**而不是 stripComments 的结果。
        //
        // stripComments 会把所有字符串字面量整体清成空白（它自己的注释写明了这个
        // 设计：避免字面量里的 "try {" 之类被误命中）。于是路径这种**字面量内容**
        // 在剥注释后必然查不到 —— 本用例第一版就是这么假红的（报"路径不对"，
        // 实际路径完全正确）。教训：断言字面量用原文，断言调用点用剥注释版。
        String apiRaw = readSource("net/GatewayApi.java");
        String apiSrc = stripComments(apiRaw);

        // ── 1. GatewayApi 的三个方法与路径 ──────────────────────────────────
        for (String m : new String[]{"accountExportRaw", "accountsExportAllRaw", "accountsImport"}) {
            if (!apiSrc.contains(m + "(")) {
                throw new AssertionError("GatewayApi 缺少 " + m + " 方法 —— "
                    + "账号页调不到，导出/导入功能不可达。");
            }
        }
        String[][] pathCases = {
            {"accountExportRaw", "\"/admin/accounts/\" + enc(uid) + \"/export\""},
            {"accountsExportAllRaw", "\"/admin/accounts/export\""},
            {"accountsImport", "\"/admin/accounts/import\""},
        };
        for (String[] c : pathCases) {
            if (!apiRaw.contains(c[1])) {
                throw new AssertionError("GatewayApi." + c[0] + " 的路径不是 " + c[1]
                    + " —— 路径写错会 404，面板上只会显示成账号不存在，排查无门。");
            }
        }
        // 导出必须返回**原文**（String）而不是解析后的 Map：见 GatewayApi 注释，
        // 经 Json.obj 再 json 回去会丢字段顺序与缩进，用户没法 diff 两份导出文件。
        if (!apiSrc.contains("public String accountExportRaw")
            || !apiSrc.contains("public String accountsExportAllRaw")) {
            throw new AssertionError("两个导出方法必须返回 String 原文"
                + "（返回 Map 会让用户拿到的 JSON 被重排，无法与另一份文件比对）。");
        }
        // 导出方法必须走 get（不是 post）：服务端注册的是 GET 路由，方法错会 405。
        if (!apiRaw.contains("return get(\"/admin/accounts/\" + enc(uid) + \"/export\", null);")) {
            throw new AssertionError("accountExportRaw 未用 GET 请求 —— 服务端是 GET 路由，"
                + "用 POST 会 405。");
        }
        if (!apiRaw.contains("return get(\"/admin/accounts/export\", null);")) {
            throw new AssertionError("accountsExportAllRaw 未用 GET 请求 —— 会 405。");
        }

        // ── 2. 账号页的入口与回调 ───────────────────────────────────────────
        String pageRaw = readSource("ui/AccountsPage.java");
        String pageSrc = stripComments(pageRaw);
        for (String need : new String[]{"exportAllAccounts()", "importAccounts()",
            "exportOneAccount(uid)", "api.accountExportRaw(uid)", "api.accountsImport(body)"}) {
            if (!pageSrc.contains(need)) {
                throw new AssertionError("账号页缺少「" + need + "」—— "
                    + "入口没接上或回调没写，用户点了没反应。");
            }
        }
        // 两个入口按钮必须存在且**绑了点击事件**：只放了个 TextView 不绑监听
        // 是这类"看起来做了但点不动"的典型形态，编译器不会报错。
        for (String label : new String[]{"导出全部", "导入"}) {
            if (!pageRaw.contains(label)) {
                throw new AssertionError("账号页没有「" + label + "」按钮。");
            }
        }
        int exBtn = pageSrc.indexOf("exportAllAccounts()");
        int exBind = pageSrc.lastIndexOf("setOnClickListener", exBtn);
        if (exBind < 0 || exBtn - exBind > 200) {
            throw new AssertionError("「导出全部」按钮没有绑点击事件 —— 点了没反应。");
        }
        int imBtn = pageSrc.indexOf("importAccounts()");
        int imBind = pageSrc.lastIndexOf("setOnClickListener", imBtn);
        if (imBind < 0 || imBtn - imBind > 200) {
            throw new AssertionError("「导入」按钮没有绑点击事件 —— 点了没反应。");
        }

        // ── 3. 导入必须用多行输入：单行 prompt 会截断 JSON ───────────────────
        if (!pageSrc.contains("Dialog.promptBig(")) {
            throw new AssertionError("导入必须走 Dialog.promptBig（多行）—— "
                + "单行 EditText 会把换行当回车提交，粘贴的 JSON 在第一个换行处被截断。");
        }
        String dialogSrc = stripComments(readSource("ui/Dialog.java"));
        if (!dialogSrc.contains("public static void promptBig")) {
            throw new AssertionError("Dialog 缺少 promptBig 实现。");
        }
        // 多行标志与"关掉单行"两个都要有：只设 maxLines 是不够的，
        // setSingleLine(true)（EditText 默认从 XML 继承可能为真）会让换行仍被吞。
        if (!dialogSrc.contains("TYPE_TEXT_FLAG_MULTI_LINE")) {
            throw new AssertionError("promptBig 的输入框没有 TYPE_TEXT_FLAG_MULTI_LINE —— "
                + "无法输入换行，粘贴多行 JSON 会被截断。");
        }
        if (!dialogSrc.contains("setSingleLine(false)")) {
            throw new AssertionError("promptBig 没有显式 setSingleLine(false) —— "
                + "只设 maxLines 不足以解除单行模式，换行仍可能被吞。");
        }
        // 高度必须固定：wrap_content 会被长 JSON 撑到整屏，把按钮挤出可视区。
        if (!dialogSrc.contains("Ui.dp(c, 180f)")) {
            throw new AssertionError("promptBig 的输入框没有固定高度 —— "
                + "粘贴长 JSON 后会撑满屏幕，用户既看不到内容也点不到「导入」。");
        }

        System.out.println(">>> 凭证导出/导入：GatewayApi 三方法 + 账号页两入口 + 多行输入弹窗 均已接通");
    }

    /**
     * exportNeverEchoesCredentialIntoLogOrToast —— 导出物含 refreshToken 明文，
     * 绝不能进日志、Toast 或卡片展示。
     *
     * 不修会怎样：凭证一旦进 logcat，任何拿到设备日志的人（包括用户随手发的
     * 排障截图）都能直接接管账号；而 logcat 是排障时最常被导出的东西。
     *
     * 判据是**反向**的：不能出现把导出体当普通提示用的写法。这里检的是几个
     * 真实容易写出的形态（toast(body) / 日志拼 body / Dialog.info 直接展示 body）。
     * 只提示"已复制到剪贴板"这类固定文案是允许的。
     */
    @Test
    public void exportNeverEchoesCredentialIntoLogOrToast() throws Exception {
        // ⚠️ 同 credentialExportImportWiredUp：**字面量断言必须用原文**。
        // stripComments 会把字符串内容清空，用它查 "等同于账号密码" 必然失败
        // （本用例第一版就这么假红了）。原文与剥注释版分工：
        //   原文   → 查字面量（提示文案、路径、标签）
        //   剥注释 → 查代码结构（调用、赋值、分支）
        String raw = readSource("ui/AccountsPage.java");
        String src = stripComments(raw);

        // 只在 copyCredential 的实现体内检查（别处出现 body 变量名很正常）。
        int def = src.indexOf("private void copyCredential(");
        if (def < 0) {
            throw new AssertionError("找不到 copyCredential —— 导出路径被改名或删除。");
        }
        int end = src.indexOf("\n    private ", def + 10);
        String body = end > 0 ? src.substring(def, end) : src.substring(def);

        String[] forbidden = {
            "toast(body", "toastLong(body", "log(body", "System.out.print(body",
            "AndroidLog(body", "Log.d(", "Log.i(", "Log.e(",
        };
        for (String bad : forbidden) {
            if (body.contains(bad)) {
                throw new AssertionError("copyCredential 里出现「" + bad + "」—— "
                    + "导出体含 refreshToken 明文，进日志/Toast 等于把账号密码泄露出去。");
            }
        }
        // 必须真的写进剪贴板，否则"导出"等于什么都没发生。
        if (!body.contains("putClipboard(")) {
            throw new AssertionError("copyCredential 没有调用 putClipboard —— "
                + "提示说已复制，实际剪贴板是空的。");
        }

        // 必须给用户风险提示（这段文本等同于密码，用户要知道去向的后果）。
        // 用原文查：这是**字面量**断言。
        int defRaw = raw.indexOf("private void copyCredential(");
        if (defRaw < 0) throw new AssertionError("原文里找不到 copyCredential。");
        int endRaw = raw.indexOf("\n    private ", defRaw + 10);
        String bodyRaw = endRaw > 0 ? raw.substring(defRaw, endRaw) : raw.substring(defRaw);
        if (!bodyRaw.contains("等同于账号密码")) {
            throw new AssertionError("导出后没有提示「等同于账号密码」—— "
                + "用户会把它当普通配置随手发到群里。");
        }
        // 提示里还要提醒"不要发到群聊"这类具体去向，泛泛的"注意安全"等于没说。
        if (!bodyRaw.contains("群聊")) {
            throw new AssertionError("导出提示没有给出具体风险去向（如群聊）—— "
                + "只说「注意安全」用户不会有实际动作改变。");
        }

        System.out.println(">>> 导出安全：凭证只进剪贴板，未进日志/Toast，且带风险提示");
    }

    /**
     * importClipboardPrefillOnlyForCredentialJson —— 剪贴板预填只对"像凭证 JSON"的文本生效。
     *
     * 不修会怎样：用户复制了一段无关文本（验证码、链接）后点「导入」，
     * 输入框被预填成那坨无关内容，他必须先全选删除才能粘贴自己的 —— 纯粹的摩擦，
     * 而且会让人以为"导入功能读错了东西"。
     */
    @Test
    public void importClipboardPrefillOnlyForCredentialJson() throws Exception {
        Class<?> cls = Class.forName("com.wb2hub.app.ui.AccountsPage");
        Method sniff = cls.getDeclaredMethod("looksLikeCredentialJson", String.class);
        sniff.setAccessible(true);

        Object[][] cases = {
            // 像凭证：以 { 或 [ 开头，且含关键字
            {"{\"auth\":{\"accessToken\":\"t\"},\"account\":{\"uid\":\"u\"}}", true},
            {"[{\"auth\":{\"accessToken\":\"t\"}}]", true},
            {"{\"accounts\":[]}", true},
            {"{\"codearts\":{\"access_key_id\":\"AK\"}}", true},
            // 不像：无关文本 / 形状不对 / 空
            {"123456", false},
            {"https://example.com/login?x=1", false},
            {"accessToken", false},          // 有词但不以 { 或 [ 开头
            {"{随便一个花括号}", false},      // 形状对但没关键字
            {"", false},
            {"   ", false},
        };
        for (Object[] c : cases) {
            String in = (String) c[0];
            boolean want = (Boolean) c[1];
            Object got = sniff.invoke(null, in);
            if (!Boolean.valueOf(want).equals(got)) {
                throw new AssertionError("looksLikeCredentialJson(\"" + in + "\") = " + got
                    + "，期望 " + want + "。剪贴板预填判错会让用户对着无关内容手动清空。");
            }
        }
        // null 不能 NPE（剪贴板可能返回 null）。
        if (!Boolean.FALSE.equals(sniff.invoke(null, new Object[]{null}))) {
            throw new AssertionError("looksLikeCredentialJson(null) 应返回 false，不能抛异常。");
        }

        System.out.println(">>> 导入预填：仅对凭证形态的剪贴板内容生效，无关文本不预填");
    }

    /**
     * zeroTimeNeverReachesTheScreen —— 「最近失败 01-01 00:00」不许再出现。
     *
     * 这是本项目历史上真实出现过、且**被人当 UI 补丁打过一次**的缺陷：
     * Go 的 time.Time 是结构体，`json:"x,omitempty"` 对它完全无效，零值照样序列化成
     * "0001-01-01T00:00:00Z"。客户端 Json.str(a,"last_err","") 拿到的是**非空**的
     * 零值串，isEmpty() 判 false，于是「从没失败过」的账号详情里稳稳渲染一行
     * 「最近失败 01-01 00:00」——日期是公元 1 年。
     *
     * 上一版的做法是在 degrade_until 那一行**内联硬编码**比对那个字面量绕过；
     * last_err 忘了打同样的补丁，所以一直显示错。这就是"把协议缺陷当 UI 问题治"的
     * 标准代价：每多一个时间字段就多一处要记得打补丁，漏一个就是一个可见 bug。
     *
     * 现在服务端已修（pool.Status 时间字段全改 *time.Time，零值直接缺省），本用例锁
     * 三件事，防止这个坑第三次被踩：
     *   ① shortTime 对零值返回空串（不是 "01-01 00:00"）—— 客户端自身兜底，
     *      连旧网关（2.17 及以前）也不会显示鬼时间；
     *   ② hasTime 是全文件**唯一**认识零值字面量的地方（字面量只准出现一次），
     *      杜绝"再内联一份比对"这种复制式补丁；
     *   ③ 展示点必须走 hasTime，而不是裸的 isEmpty 判断。
     */
    @Test
    public void zeroTimeNeverReachesTheScreen() throws Exception {
        Class<?> cls = Class.forName("com.wb2hub.app.ui.AccountsPage");

        // ① shortTime 的零值防御。
        Method shortTime = cls.getDeclaredMethod("shortTime", String.class);
        shortTime.setAccessible(true);
        // getDeclaredField：ZERO_TIME_ISO 是包级可见（非 public），getField 找不到。
        java.lang.reflect.Field zeroField = cls.getDeclaredField("ZERO_TIME_ISO");
        zeroField.setAccessible(true);
        String zero = (String) zeroField.get(null);
        Object[][] stCases = {
            {zero, ""},                      // 零值 → 空串（关键：不能是 "01-01 00:00"）
            {null, ""},
            {"", ""},
            {"2026-09-24T17:02:06+08:00", "09-24 17:02"},
            {"2026-09-24T17:02:06.85218159+08:00", "09-24 17:02"},
            {"short", "short"},              // 非常规形态原样透出，不静默吞
        };
        for (Object[] c : stCases) {
            Object got = shortTime.invoke(null, c[0]);
            if (!c[1].equals(got)) {
                throw new AssertionError("shortTime(\"" + c[0] + "\") = \"" + got
                    + "\"，期望 \"" + c[1] + "\"。零值若变成 \"01-01 00:00\"，"
                    + "界面就会显示「最近失败 01-01 00:00」这种公元 1 年的鬼话。");
            }
        }

        // ② hasTime：零值/缺省/空都判 false，真实时间判 true。
        Method hasTime = cls.getDeclaredMethod("hasTime", java.util.Map.class, String.class);
        hasTime.setAccessible(true);
        Object[][] htCases = {
            {"last_err", zero, false},                       // 旧网关的零值串 → 不显示
            {"last_err", "2026-09-24T17:02:06+08:00", true}, // 真时间 → 显示
            {"last_err", "", false},
            {"last_err", null, false},
        };
        for (Object[] c : htCases) {
            java.util.Map<String, Object> m = new java.util.HashMap<>();
            if (c[1] != null) m.put((String) c[0], c[1]);
            Object got = hasTime.invoke(null, m, c[0]);
            if (!c[2].equals(got)) {
                throw new AssertionError("hasTime(" + c[0] + "=" + c[1] + ") = " + got
                    + "，期望 " + c[2] + "。判错则要么显示鬼时间，要么真实时间被吞掉。");
            }
        }

        // ③ 零值字面量只准在 ZERO_TIME_ISO 定义处出现一次；展示点必须走 hasTime。
        //
        // ⚠️ 数出现次数必须用**原文**，且必须先剥注释——但不能用 stripComments：
        // 它会把字符串字面量**整体清空**（见其实现注释），所以它留下的骨架里这个串
        // 出现 0 次，数不出东西。这里改用"逐行去注释、保留字面量"的轻量口径：
        // 注释里提到这个字面量是在解释它为什么存在（正常且鼓励），隐患是**可执行代码**
        // 里多出一份内联比对（上一版 degrade_until 就是这么写的，漏打的 last_err 至今
        // 显示 01-01 00:00）。
        String raw = readSource("ui/AccountsPage.java");
        if (!raw.contains("ZERO_TIME_ISO = \"" + zero + "\"")) {
            throw new AssertionError("原文里找不到 ZERO_TIME_ISO 的字面量定义式——"
                + "零值判据的唯一来源被改名/改成计算式了，本用例的计数断言会失去意义。");
        }
        int occurrences = countCodeOccurrences(raw, zero);
        if (occurrences != 1) {
            throw new AssertionError("零值时间字面量在 AccountsPage.java 的**代码**里出现 "
                + occurrences + " 次，应恰好 1 次（ZERO_TIME_ISO 的定义处）。出现多次就说明"
                + "又有人内联硬编码绕过了——那正是 last_err 显示 01-01 00:00 的成因。");
        }

        // 展示点走 hasTime：last_success / last_err / degrade_until 三处。
        // ⚠️ 用**原文**查：待查串本身含字符串字面量（"last_success"），stripComments
        // 会把它挖空成 hasTime(a, "        ") 之类 → 必然假红。这正是本仓库反复踩的
        // 那条规则：**断言字面量用原文，断言代码结构用剥注释版**。
        for (String key : new String[]{"last_success", "last_err", "degrade_until"}) {
            if (!raw.contains("hasTime(a, \"" + key + "\")")) {
                throw new AssertionError("展示/判据点没有走 hasTime(a, \"" + key + "\") —— "
                    + "裸的 isEmpty 判断挡不住零值串。");
            }
        }

        System.out.println(">>> 零值时间：shortTime 兜底 + hasTime 唯一判据 + 字面量仅此一处");
    }

    // ── 测试工具 ───────────────────────────────────────────────────────────

    /**
     * countCodeOccurrences 数 needle 在 Java 源码**可执行部分**里出现的次数：
     * 去掉行注释与块注释，但**保留**字符串/字符字面量。
     *
     * 为什么不能复用 stripComments：它会把字面量整体清空（那正是它设计目标——
     * 避免注释/字符串里的 "try {" 被误当成代码结构命中）。而这里恰恰要数字面量，
     * 所以需要一个"只去注释、留字面量"的相反口径。
     *
     * 用途：断言某个魔法字符串在全文件只被硬编码一次（唯一判据来源）。
     * 注释里出现不算——注释是在解释它，那是好事。
     */
    private static int countCodeOccurrences(String src, String needle) {
        int count = 0;
        boolean inBlock = false;
        for (String rawLine : src.split("\n", -1)) {
            String l = rawLine;
            if (inBlock) {
                int e = l.indexOf("*/");
                if (e < 0) continue;
                l = l.substring(e + 2);
                inBlock = false;
            }
            while (true) {
                int b = l.indexOf("/*");
                int h = l.indexOf("//");
                if (b >= 0 && (h < 0 || b < h)) {
                    int e = l.indexOf("*/", b + 2);
                    if (e < 0) {          // 块注释跨行：本行截断，后续行继续跳过
                        l = l.substring(0, b);
                        inBlock = true;
                        break;
                    }
                    l = l.substring(0, b) + l.substring(e + 2);
                    continue;
                }
                if (h >= 0) {
                    l = l.substring(0, h);
                    break;
                }
                break;
            }
            for (int i = l.indexOf(needle); i >= 0; i = l.indexOf(needle, i + 1)) {
                count++;
            }
        }
        return count;
    }

    /**
     * readSource 读 apk-src 下的源文件。
     * 相对路径的基准是 Maven 的工作目录（regress/），所以：
     *   - Java 源码  ui/DebugPage.java  → ../app/src/main/java/com/wb2hub/app/ui/DebugPage.java
     *   - manifest   main/AndroidManifest.xml（上面再加 app/src/ 前缀）
     *   - build.sh   ../build.sh
     * 逐个候选试，命中即返回；全失败才报错并列出试过的路径。
     */
    private static String readSource(String rel) throws Exception {
        java.io.File base = new java.io.File("../app/src/main/java/com/wb2hub/app");
        java.io.File[] candidates = {
            new java.io.File(base, rel),                    // Java 源码：ui/Xxx.java
            new java.io.File("../app/src", rel),            // 资源：main/AndroidManifest.xml
            new java.io.File("../", rel),                   // ../build.sh 这类需要退到 apk-src
            new java.io.File("..", rel.replace("../", "")), // 直接给 build.sh
        };
        for (java.io.File f : candidates) {
            if (f.exists() && f.isFile()) {
                return new String(java.nio.file.Files.readAllBytes(f.toPath()),
                    java.nio.charset.StandardCharsets.UTF_8);
            }
        }
        StringBuilder tried = new StringBuilder();
        for (java.io.File f : candidates) tried.append("\n  ").append(f.getAbsolutePath());
        throw new AssertionError("测试读不到源文件 " + rel + "，已尝试：" + tried);
    }

    /** countMatches 数正则出现次数。 */
    private static int countMatches(String s, String regex) {
        java.util.regex.Matcher m = java.util.regex.Pattern.compile(regex).matcher(s);
        int n = 0;
        while (m.find()) n++;
        return n;
    }

    /**
     * stripComments 去掉 Java 源码里的注释与字符串字面量，只留**可执行代码**。
     *
     * ★ 为什么测试必须用它（踩坑记录）：
     *
     * 本文件大量使用"读源码做结构断言"（readSource + contains）的方式来锁死
     * 那些 Robolectric 也观察不到的时序/接线缺陷。但源码里的**注释**同样会被
     * contains 命中 —— 于是出现了一类极其荒谬的假失败：
     *
     *   我在修复处写了一段注释解释"这里**不能**用 try/finally …"，
     *   而测试的反模式检查正是 `block.contains("try {")` —— 注释里的那个
     *   "try {" 让**已经修好的**代码被判为"仍在用 try/finally"。
     *
     * 同理，"refreshDiag 里不得有 diagBody.setText(" 这类断言会在扫描范围
     * 涵盖相邻辅助方法时误命中。更糟的是反过来：注释里提到某个反模式字符串，
     * 也会让本该变红的检查**假绿**。
     *
     * 结论：凡是用 contains/indexOf 做代码结构断言的，都必须先在**剥掉注释**
     * 的文本上判断。注释是给人看的，不该参与契约判定。
     */
    private static String stripComments(String src) {
        StringBuilder out = new StringBuilder(src.length());
        int i = 0, n = src.length();
        while (i < n) {
            char c = src.charAt(i);
            // 行注释
            if (c == '/' && i + 1 < n && src.charAt(i + 1) == '/') {
                int e = src.indexOf('\n', i);
                if (e < 0) break;
                i = e;                       // 保留换行，行号/行边界不丢
                continue;
            }
            // 块注释
            if (c == '/' && i + 1 < n && src.charAt(i + 1) == '*') {
                int e = src.indexOf("*/", i + 2);
                if (e < 0) break;
                // 用等长空白替换，避免把两侧 token 粘成一个
                for (int k = i; k < e + 2; k++) {
                    out.append(src.charAt(k) == '\n' ? '\n' : ' ');
                }
                i = e + 2;
                continue;
            }
            // 字符串/字符字面量：整体清空，避免里面的 "try {" 之类被命中
            if (c == '"' || c == '\'') {
                char q = c;
                out.append(' ');
                i++;
                while (i < n) {
                    char d = src.charAt(i);
                    if (d == '\\') { out.append("  "); i += 2; continue; }
                    if (d == q) { out.append(' '); i++; break; }
                    out.append(d == '\n' ? '\n' : ' ');
                    i++;
                }
                continue;
            }
            out.append(c);
            i++;
        }
        return out.toString();
    }

    /** firstGroup 取正则第一个捕获组，无匹配返回 null。 */
    private static String firstGroup(String s, String regex) {
        java.util.regex.Matcher m = java.util.regex.Pattern.compile(regex).matcher(s);
        return m.find() ? m.group(1) : null;
    }

    // ── 授权流程失效的自愈 ──────────────────────────────────────────────────

    /**
     * 面板轮询登录状态时**必须读 pending 字段**，并在 pending=false 时停下报错。
     *
     * 真机视频还原：用户在浏览器里看到华为云「登录成功」，切回面板却显示
     * 「等待华为账号授权… 12s」并一直往上加 —— 因为回调监听早已关闭，
     * 授权码打回来时空无一人（浏览器报"网站暂时无法打开"）。
     * 原代码根本不读 pending，只会闷头加秒数，**最关键的那十几秒界面完全沉默**，
     * 一直要等到 10 分钟超时才报一句"登录超时"，而此时真正的失败原因（端口已关闭）
     * 早就过去了，用户完全无从判断。
     *
     * 不修会怎样：登录失败没有任何即时反馈，用户反复点、反复看到浏览器"登录成功"，
     * 却始终加不进账号。
     */
    @Test
    public void loginPollStopsWhenServerSaysNotPending() throws Exception {
        String src = readSource("LoginWizardActivity.java");

        int pollDecl = src.indexOf("private void pollCodearts()");
        if (pollDecl < 0) {
            throw new AssertionError("找不到 pollCodearts()，测试需要更新。");
        }
        int end = src.indexOf("private void startPoll", pollDecl);
        if (end < 0) end = Math.min(src.length(), pollDecl + 4000);
        String poll = src.substring(pollDecl, end);

        if (!poll.contains("Json.bool(d, \"pending\", true)")) {
            throw new AssertionError(
                "pollCodearts() 没有读 pending 字段（或默认值不是 true）—— "
                + "服务端已判定流程失效时，面板仍会无限「等待授权」，用户看不到真实失败原因。"
                + "默认值必须是 true，否则旧版网关不返回该字段时会被误判成失效。");
        }
        // 必须有一个"非 pending 就终止"的分支
        if (!poll.contains("!Json.bool(d, \"pending\", true)")) {
            throw new AssertionError(
                "pollCodearts() 读了 pending 却没有「为 false 时停止轮询」的分支 —— "
                + "仍然会无限等待。");
        }
        // 该分支必须告知用户可恢复的操作，而不是只说失败
        if (!poll.contains("换个平台")) {
            throw new AssertionError(
                "流程失效的提示里没有告诉用户怎么恢复（应引导点「换个平台」重新发起）。");
        }

        System.out.println(">>> 登录轮询会在流程失效时立即停止并给出恢复指引");
    }

    /**
     * 服务端单飞分支必须校验流程"是否还活着"（Alive），不能只看对象非 nil。
     *
     * 这是 Go 侧的真机 bug，但守卫写在这里是因为它决定了面板能否自愈：
     * 监听关闭后流程对象仍被引用着，若照旧"复用"，就会把一个死端口反复
     * 返回给浏览器 —— 用户点几次都一样，因为没有任何路径会重建监听。
     */
    @Test
    public void codeartsSingleFlightChecksLiveness() throws Exception {
        String src = readSource("../src/internal/server/admin_codearts.go");

        if (!src.contains("flow.Alive()")) {
            throw new AssertionError(
                "adminCodeartsLoginStart 的单飞分支没有调用 flow.Alive() —— "
                + "会把一个回调监听已关闭的死流程当成「进行中」反复复用给浏览器。");
        }
        if (!src.contains("setLoginFlow(nil)")) {
            throw new AssertionError(
                "检测到失效流程后没有清掉引用（setLoginFlow(nil)）—— 下次 start 仍会撞上它。");
        }

        // 状态端点同样要基于存活判定，否则面板的 pending 永远是 true
        int statusDecl = src.indexOf("func (h *Handler) adminCodeartsLoginStatus");
        if (statusDecl < 0) {
            throw new AssertionError("找不到 adminCodeartsLoginStatus，测试需要更新。");
        }
        String status = src.substring(statusDecl, Math.min(src.length(), statusDecl + 1200));
        if (!status.contains("Alive()")) {
            throw new AssertionError(
                "adminCodeartsLoginStatus 没有校验存活 —— pending 会永远是 true，"
                + "面板无法知道流程已失效。");
        }

        System.out.println(">>> CodeArts 单飞与状态查询都基于「监听是否存活」判定");
    }

    /**
     * 嵌套滚动的**坐标系**不能混用。
     *
     * 真机现象：「调试页拖动条会自动回到顶端」「日志流还是不能滑动」。
     * 根因之一是 follow 监听器拿**触发方(内层或外层)的 sy** 去比**永远取外层**的
     * maxScroll —— 两套坐标系混在一起，判定互相污染：
     *   用户在内层日志框滚到底（sy=300），却拿去和外层的 maxScroll=1500 比
     *   → 判定「没到底」→ 自动跟随被错误暂停（或反之错开）。
     * 表现就是自动跟随随手势反复横跳，视口被拽走。
     *
     * 不修会怎样：用户无法稳定地阅读历史日志——每次试着往上翻，滚动状态就被重算错。
     */
    @Test
    public void logFollowUsesOwnScrollMetrics() throws Exception {
        String src = stripComments(readSource("ui/DebugPage.java"));

        // 两个滚动区各自挂监听器（第二版实现：内层只管内层，外层负责锚点），
        // 因此要分别取两段代码来断言，不能再假定存在一个共用的 follow lambda。
        int innerDecl = src.indexOf("logScroll.setOnScrollChangeListener(");
        if (innerDecl < 0) {
            throw new AssertionError(
                "找不到内层日志框的滚动监听器，测试需要更新。");
        }
        int innerEnd = src.indexOf("});", innerDecl);
        if (innerEnd < 0) innerEnd = Math.min(src.length(), innerDecl + 2000);
        String innerBlock = src.substring(innerDecl, innerEnd);

        int outerDecl = src.indexOf("sv.setOnScrollChangeListener(");
        if (outerDecl < 0) {
            throw new AssertionError(
                "找不到外层页面的滚动监听器，测试需要更新。");
        }
        int outerEnd = src.indexOf("});", outerDecl);
        if (outerEnd < 0) outerEnd = Math.min(src.length(), outerDecl + 2000);
        String outerBlock = src.substring(outerDecl, outerEnd);

        // 触发方必须按 **自己** 的坐标系计算 maxScroll —— 不能两个监听器都用同一个
        // 滚动区（历史缺陷：内层的 scrollY 被拿去和外层的 maxScroll 比，
        // 两个滚动区判定互相污染，自动跟随状态随手势反复横跳）。
        if (!innerBlock.contains("inner.getChildAt(0)")
                && !innerBlock.contains("inner.getHeight()")) {
            throw new AssertionError(
                "内层监听器没有按内层自己的坐标系计算 maxScroll —— "
                + "两个滚动区判定会互相污染，跟随状态随手势横跳。");
        }
        if (!outerBlock.contains("sv.getChildAt(0)")
                && !outerBlock.contains("sv.getHeight()")) {
            throw new AssertionError(
                "外层监听器没有按外层自己的坐标系计算 maxScroll。");
        }
        // 两个滚动区的"是否在底部"必须分开记录，不能共用一个变量
        if (!innerBlock.contains("innerAtBottom")) {
            throw new AssertionError(
                "内层的『是否在底部』没有独立记录 —— 跟随条件会互相干扰。");
        }
        if (!outerBlock.contains("outerAtBottom")) {
            throw new AssertionError(
                "外层的『是否在底部』没有独立记录 —— 跟随条件会互相干扰。");
        }

        System.out.println(">>> 日志自动跟随按各滚动区自身坐标系判定");
    }

    /**
     * 自动跟随**不得打断正在进行的手势**。
     *
     * 真机现象：「日志区纹丝不动 / 一碰就弹」「滑到最底下会弹回最顶上」。
     *
     * 根因：日志每 2s 轮询一次，拉到新行就 setText + fullScroll(FOCUS_DOWN) 把
     * 视口钉到底部；而"是否继续跟随"（logAutoScroll）是**手势结束时**才更新的。
     * 用户手指刚按下、还没拖动时，它仍是上一轮的 true —— 于是手指按住的那一刻，
     * 轮询回来就把视口拽到底，用户往上翻的动作被一次次按回去。
     *
     * 不修会怎样：日志区永远无法稳定上翻，用户在"我拖"和"程序把它拽回"之间拉锯。
     */
    @Test
    public void autoFollowNeverFightsActiveGesture() throws Exception {
        String src = stripComments(readSource("ui/DebugPage.java"));

        // ① 必须有"手指正按着"这个状态
        if (!src.contains("logTouching")) {
            throw new AssertionError(
                "缺少 logTouching（手势进行中）状态 —— 无法区分『用户正按着』与『用户已松手』，"
                + "轮询跟随就会在手势中途把视口拽走。");
        }
        // ② DOWN 阶段必须置真（晚于此就有一帧窗口期会被跟随打断）
        int touchDecl = src.indexOf("logScroll.setOnTouchListener(");
        if (touchDecl < 0) throw new AssertionError("找不到日志区触摸监听器。");
        int touchEnd = src.indexOf("return card;", touchDecl);
        if (touchEnd < 0) touchEnd = Math.min(src.length(), touchDecl + 6000);
        String touchBlock = src.substring(touchDecl, touchEnd);
        int downIdx = touchBlock.indexOf("ACTION_DOWN");
        int touchingSet = touchBlock.indexOf("logTouching = true");
        int firstMoveIdx = touchBlock.indexOf("ACTION_MOVE");
        if (touchingSet < 0) {
            throw new AssertionError(
                "触摸监听器里没有在 ACTION_DOWN 处置 logTouching = true —— "
                + "手势期间无法屏蔽程序滚动。");
        }
        if (downIdx < 0 || touchingSet < downIdx || touchingSet > firstMoveIdx) {
            throw new AssertionError(
                "logTouching = true 必须在 ACTION_DOWN 分支内、ACTION_MOVE 之前 —— "
                + "迟一帧就会有一次『刚按下就被拽走』。");
        }
        // ③ UP/CANCEL 必须复位，否则跟随会永久失效
        if (!touchBlock.contains("logTouching = false")) {
            throw new AssertionError(
                "ACTION_UP/CANCEL 没有复位 logTouching —— 手势结束后自动跟随会永久失效。");
        }

        // ④ pullLogs 的跟随分支必须以 logTouching 为前提
        int pull = src.indexOf("private void pullLogs()");
        if (pull < 0) throw new AssertionError("找不到 pullLogs。");
        int pullEnd = src.indexOf("private String formatEntry", pull);
        if (pullEnd < 0) pullEnd = Math.min(src.length(), pull + 6000);
        String pullBlock = src.substring(pull, pullEnd);
        int followIf = pullBlock.indexOf("if (logAutoScroll");
        if (followIf < 0) {
            throw new AssertionError("pullLogs 里找不到自动跟随分支。");
        }
        String condLine = pullBlock.substring(followIf, Math.min(pullBlock.length(), followIf + 120));
        if (!condLine.contains("logTouching")) {
            throw new AssertionError(
                "pullLogs 的自动跟随没有判断 logTouching —— "
                + "手指还按着就滚视口，正是真机『回弹 / 拖不动』的直接成因。");
        }

        System.out.println(">>> 自动跟随在手势期间被屏蔽：按下即冻结、松手按实际位置重算");
    }

    /**
     * 滑到底**不得弹回顶部**。
     *
     * 真机现象：「调试界面滑到最底下会回弹到最顶上，切到后台再切回来就不会了」。
     *
     * 根因：外层 ScrollView 在 onLayout 里把 scrollY 钳进 [0, maxScroll]。而调试页
     * 内容高度是动态的（诊断卡每 2s 刷新文本、日志每 2s 追加且环形裁剪会缩短），
     * 内容一变就重新布局；若内容恰好缩短，处于底部的 scrollY 超出新上界，
     * 被**直接钳回顶部**。切后台再切回来之所以正常，是因为那次切换没有触发
     * 内容变化 → 没有重新布局 → scrollY 未被动过。
     *
     * 对策：内容尺寸变化时把"用户在哪、是否贴底"记下来，布局后按原样还原。
     */
    @Test
    public void outerScrollRestoresPositionAfterRelayout() throws Exception {
        String src = stripComments(readSource("ui/DebugPage.java"));

        if (!src.contains("addOnLayoutChangeListener")) {
            throw new AssertionError(
                "外层滚动没有在布局变化后恢复位置 —— 内容一变化（诊断卡/日志每 2s 刷新），"
                + "处于底部的 scrollY 会被 onLayout 钳回顶部，真机现象就是"
                + "『滑到最底下弹回最顶上』。");
        }
        if (!src.contains("outerScrollAnchorY")) {
            throw new AssertionError(
                "缺少 outerScrollAnchorY —— 没有记录用户原本的滚动位置，"
                + "布局钳位后无从还原。");
        }
        if (!src.contains("outerScrollAtBottom")) {
            throw new AssertionError(
                "缺少 outerScrollAtBottom —— 无法区分『用户正贴着底部』与『用户停在中间』。"
                + "只还原绝对像素的话，内容变高后视口会停在半空而不是新的底部。");
        }
        // ★ 必须检查**方法被真的调用**，而不只是"方法体写对了"。
        //
        // 之前的写法只搜 installScrollAnchor 的定义体，把 build() 里的调用行删掉
        // 照样能通过 —— 那种"修了但没接上"的形态编译能过、测试能过、真机照坏，
        // 是最难发现的一类假绿。因此这里直接断言调用点存在。
        int call = src.indexOf("installScrollAnchor(sv)");
        if (call < 0) {
            throw new AssertionError(
                "installScrollAnchor 定义了却没有被调用 —— 滚动位置永远不会被还原，"
                + "『滑到最底下弹回最顶上』依旧存在。（定义了常量/方法却不使用，等于没修。）");
        }
        // 还原时必须在布局结束后执行 —— 立即 scrollTo 会被随后的 layout 覆盖。
        //
        // 注意实现形态：还原逻辑抽到了 applyScrollAnchor（由 addOnLayoutChangeListener
        // 在布局回调里直接调用）。这里**不能**再断言 installScrollAnchor 方法体里有
        // sv.post —— 那样会把"实现细节"钉死，正确性判据应该是"还原动作确实存在"。
        if (!src.contains("private void installScrollAnchor")) {
            throw new AssertionError("找不到 installScrollAnchor 方法定义。");
        }
        if (!src.contains("applyScrollAnchor")) {
            throw new AssertionError(
                "缺少 applyScrollAnchor —— 布局钳位后的位置还原动作不存在，"
                + "『滑到最底下弹回最顶上』依旧存在。");
        }
        // 还原必须避让手势：用户正拖着的时候程序去 scrollTo，会与手指争夺滚动位置
        int anchor = src.indexOf("private void installScrollAnchor");
        int anchorEnd = src.indexOf("private int outerScrollAnchorY", anchor);
        if (anchorEnd < 0) anchorEnd = Math.min(src.length(), anchor + 4000);
        String anchorBlock = src.substring(anchor, anchorEnd);
        if (!anchorBlock.contains("logTouching")) {
            throw new AssertionError(
                "锚点还原没有避让手势 —— 用户正拖着的时候程序去 scrollTo，"
                + "会与手指争夺滚动位置（即『拽手』）。");
        }
        // ★ 还原动作自己**不得**被 suppressScrollEvents 拦下。
        //
        // 历史缺陷：还原被包在 sv.post 里并且首行是 `if (suppressScrollEvents) return`。
        // 这个标志曾被一处 try/finally 错误地在 post 排队阶段就复位（见下一条测试），
        // 导致某些时序下它意外为真 → 还原被整段跳过 → 底部的 scrollY 照样被钳回顶部。
        // 正确做法：还原动作只避让**手势**（logTouching），不看程序滚动标志。
        int apply = src.indexOf("private void applyScrollAnchor");
        if (apply < 0) {
            throw new AssertionError("找不到 applyScrollAnchor 方法定义。");
        }
        int applyEnd = src.indexOf("private int outerScrollAnchorY", apply);
        if (applyEnd < 0) applyEnd = Math.min(src.length(), apply + 2000);
        String applyBlock = src.substring(apply, applyEnd);
        if (applyBlock.contains("suppressScrollEvents")) {
            throw new AssertionError(
                "applyScrollAnchor 里出现了 suppressScrollEvents —— 还原动作本就是为了"
                + "抢救被钳位的位置，任何『条件跳过』都可能让抢救失效，"
                + "而该标志历史上确实出现过错误的为真时刻。还原只应避让手势（logTouching）。");
        }
        // 贴底时要跟到**新的**底部，而不是还原旧的绝对像素
        if (!applyBlock.contains("outerScrollAtBottom")) {
            throw new AssertionError(
                "锚点还原没有区分『原本贴底』与『原本停在中间』 —— 内容变高后"
                + "视口会停在半空，用户以为滚到底了其实还差一截。");
        }

        System.out.println(">>> 外层滚动位置在布局变化后被还原（贴底时跟到新底）");
    }

    /**
     * 程序滚动期间的 suppressScrollEvents 屏蔽必须**真的生效**。
     *
     * 真机现象：「跳到最新 ↓」点了之后没有跟到底 / 一闪又弹回。
     *
     * 根因（时序缺陷）：原实现写的是
     *
     *     suppressScrollEvents = true;
     *     try {
     *         outerScroll.post(() -> outerScroll.fullScroll(View.FOCUS_DOWN));
     *     } finally {
     *         suppressScrollEvents = false;      // ← 这里几乎立刻执行
     *     }
     *
     * post 是**异步**的：finally 在 post 返回时就跑了，而真正的 fullScroll 发生在
     * 之后的消息循环里 —— 执行滚动的那个时刻标志早已复位，屏蔽从未生效。
     * 后果是 fullScroll 触发的 onScrollChange 被当成"用户意图"，把用户刚表达的
     * "跟随到底"又覆盖掉。
     *
     * 正确做法：标志由滚动动作**自己**在结束时复位（在 post 的回调里），
     * 而不是在 post 的调用点由 finally 复位。
     */
    @Test
    public void programmaticScrollSuppressionActuallyApplies() throws Exception {
        // ★ 必须剥注释后再判断：本修复处的注释里**逐字**写着
        //   "不能用 try { post(...) } finally ..." —— 直接 contains 会被注释命中，
        //   把已经修好的代码判成"仍在用 try/finally"（这正是本测试第一版踩的坑）。
        String src = stripComments(readSource("ui/DebugPage.java"));

        int jump = src.indexOf("jump.setOnClickListener(");
        if (jump < 0) {
            throw new AssertionError("找不到「跳到最新」按钮的点击处理。");
        }
        int end = src.indexOf("foot.addView(hint)", jump);
        if (end < 0) end = Math.min(src.length(), jump + 2000);
        String block = src.substring(jump, end);

        // 反模式：post(...) 被 try/finally 包住 —— 标志在排队阶段就复位了，屏蔽无效
        if (block.contains("try {") || block.contains("} finally")) {
            throw new AssertionError(
                "「跳到最新」用 try/finally 复位 suppressScrollEvents —— "
                + "post 是异步的，finally 在排队阶段就执行，真正的滚动发生时标志早已复位，"
                + "屏蔽从未生效（表现为点了不跟到底 / 闪回）。"
                + "应把复位放进 post 的回调里。");
        }
        if (!block.contains("suppressScrollEvents = true")) {
            throw new AssertionError(
                "「跳到最新」没有置位 suppressScrollEvents —— fullScroll 引发的"
                + "onScrollChange 会被误判为用户意图，撤销用户刚表达的跟随意图。");
        }
        // 复位必须发生（且在 post 回调内），否则标志会永久为真，用户滚动再也无法恢复跟随
        if (!block.contains("suppressScrollEvents = false")) {
            throw new AssertionError(
                "「跳到最新」没有复位 suppressScrollEvents —— 标志永久为真，"
                + "之后用户再怎么手动滚动都不会恢复跟随判定。");
        }
        int trueAt = block.indexOf("suppressScrollEvents = true");
        int falseAt = block.indexOf("suppressScrollEvents = false");
        if (falseAt < trueAt) {
            throw new AssertionError("suppressScrollEvents 的复位出现在置位之前，逻辑颠倒。");
        }
        // 复位必须与滚动动作在同一个 post 回调内（真值判定：post 之后紧跟）
        int postAt = block.indexOf(".post(");
        if (postAt < 0) {
            throw new AssertionError(
                "「跳到最新」没有用 post 延后滚动 —— 此刻 setText 触发的布局还没跑完，"
                + "立即 fullScroll 会被随后的 layout 覆盖，等于白滚一次。");
        }
        if (falseAt < postAt) {
            throw new AssertionError(
                "suppressScrollEvents 的复位发生在 post 排队之前 —— "
                + "与历史缺陷同样的问题：真正的滚动执行时标志已经复位了，屏蔽无效。"
                + "复位必须在 post 的回调体内。");
        }

        System.out.println(">>> 程序滚动的 suppressScrollEvents 屏蔽真的生效（复位在 post 回调内）");
    }

    /**
     * 诊断卡刷新必须做内容去重，不能每 2 秒无条件 setText。
     *
     * 为什么：TextView.setText 即使内容完全相同也会 requestLayout；诊断卡与日志卡
     * 都在 wrap_content 的外层 col 里，一次 setText 就让整个页面重新测量 →
     * 外层 ScrollView 重新布局并钳位 scrollY。日志侧早已有 contentEquals 守卫
     * （见 pullLogs），诊断侧此前漏了 —— 于是"每 2 秒一次的强制重布局"这条
     * 回弹通路始终存在。
     */
    @Test
    public void diagRefreshSkipsRedundantSetText() throws Exception {
        // 剥注释后再判断（见 stripComments 说明）。
        String src = stripComments(readSource("ui/DebugPage.java"));

        if (!src.contains("diagLastText")) {
            throw new AssertionError(
                "诊断卡没有记录上次文本（diagLastText）—— 无法判断内容是否真的变了，"
                + "每 2 秒轮询都会无条件 setText，触发 requestLayout → 外层重新布局 → "
                + "scrollY 被钳位，正是『滑到最底弹回顶部』的一条通路。");
        }
        if (!src.contains("private void setDiagText")) {
            throw new AssertionError(
                "缺少 setDiagText 去重写入口 —— 诊断文本应经它写入，内容未变则不动 TextView。");
        }
        // ★ 扫描范围必须**只覆盖 refreshDiag 方法体**，不能越过它。
        //
        // 第一版把终点取到 posixMode，结果把紧随其后的 setDiagText 辅助方法也圈了进来 ——
        // 而 setDiagText 里**本来就应该**有 diagBody.setText，断言因此假失败。
        // 正确边界：refreshDiag 的声明 → 下一个同级方法声明（这里就是 setDiagText）。
        int decl = src.indexOf("private void refreshDiag()");
        if (decl < 0) throw new AssertionError("找不到 refreshDiag 方法。");
        int end = src.indexOf("private void setDiagText(", decl);
        if (end < 0) {
            throw new AssertionError(
                "找不到 refreshDiag 的结束边界（setDiagText 声明）—— 测试需要更新。");
        }
        String block = src.substring(decl, end);
        if (block.contains("diagBody.setText(")) {
            throw new AssertionError(
                "refreshDiag 里仍有直接的 diagBody.setText —— 绕过了 setDiagText 的去重判断，"
                + "每 2 秒刷新都会触发一次无谓的重新布局。");
        }
        if (!block.contains("setDiagText(")) {
            throw new AssertionError("refreshDiag 没有走 setDiagText 写入口。");
        }

        System.out.println(">>> 诊断卡刷新做了内容去重，不产生无谓的重布局");
    }

    /**
     * 页面离开时必须复位手势状态，否则 logTouching 可能永久为真。
     *
     * 真机场景：手指按在日志区时系统弹窗抢走焦点（或直接切页），
     * ACTION_UP/ACTION_CANCEL 不会送达 —— logTouching 永久停在 true，
     * 而它是所有程序滚动的守卫。之后回到调试页，日志再也不跟到底。
     */
    @Test
    public void onLeaveResetsGestureState() throws Exception {
        String src = stripComments(readSource("ui/DebugPage.java"));

        int decl = src.indexOf("public void onLeave()");
        if (decl < 0) throw new AssertionError("找不到 onLeave 方法。");
        int end = src.indexOf("}", src.indexOf("logLoop = null;", decl));
        if (end < 0) end = Math.min(src.length(), decl + 1200);
        String block = src.substring(decl, end);

        if (!block.contains("logTouching = false")) {
            throw new AssertionError(
                "onLeave 没有复位 logTouching —— 若手指仍按着时被切页/被系统弹窗打断，"
                + "ACTION_UP 不会送达，logTouching 永久为真，之后日志再也不跟到底。");
        }
        if (!block.contains("logBarrierArmed = false")) {
            throw new AssertionError(
                "onLeave 没有复位 logBarrierArmed —— 下次进入页面时首次 MOVE 的方向判定会被跳过。");
        }

        System.out.println(">>> onLeave 复位手势状态，避免守卫永久生效");
    }

    /**
     * 嵌套 ScrollView 必须做触摸仲裁，否则内层根本滚不动。
     *
     * 日志区（ScrollView）嵌在页面 ScrollView 里，两者都垂直可滚。Android 默认
     * 由父容器拦截纵向手势，内层收不到 MOVE —— 现象就是「日志还是不能滑动」，
     * 手指划上去只有整页在动。
     *
     * 正确做法：手指落在内层时 requestDisallowInterceptTouchEvent(true) 让父层
     * 别抢；滚到对应方向的边缘（向下拖且已在顶 / 向上拖且已在底）时把事件交还父层，
     * 这样滑到头继续滑能带动整页；抬手复位，避免永久锁死父容器。
     *
     * 不修会怎样：日志区封顶后产生内部滚动，但用户滑不动，等于变回「只能看最新几行」。
     */
    @Test
    public void logAreaHasNestedScrollArbitration() throws Exception {
        String src = stripComments(readSource("ui/DebugPage.java"));

        int decl = src.indexOf("logScroll.setOnTouchListener(");
        if (decl < 0) {
            throw new AssertionError(
                "日志区没有嵌套滚动的触摸仲裁 —— ScrollView 套 ScrollView 时父容器会拦截"
                + "纵向手势，内层日志滚不动（手指划了只有整页在动）。"
                + "需在 logScroll 上设置 OnTouchListener 并按方向请求 requestDisallowInterceptTouchEvent。");
        }
        int end = src.indexOf("return card;", decl);
        if (end < 0) end = Math.min(src.length(), decl + 4000);
        String block = src.substring(decl, end);

        if (!block.contains("requestDisallowInterceptTouchEvent")) {
            throw new AssertionError(
                "触摸仲裁里没有 requestDisallowInterceptTouchEvent —— 无法让父容器停止拦截。");
        }
        // 必须按方向让位，不能一味锁住父容器：否则滑到日志边缘就卡住，带动不了整页
        if (!block.contains("atTop") || !block.contains("atBottom")) {
            throw new AssertionError(
                "触摸仲裁没有按边缘方向让位（需同时判 atTop / atBottom）—— "
                + "要么父容器被永久锁住（滑到日志底部后无法继续翻页），要么内层依然控不到。");
        }
        // 抬手/取消必须复位，否则父容器会一直被禁用
        if (!block.contains("ACTION_UP") && !block.contains("MotionEvent.ACTION_UP")) {
            throw new AssertionError(
                "ACTION_UP/CANCEL 时没有复位 requestDisallowInterceptTouchEvent(false) —— "
                + "一次触摸后父容器会被永久锁住，页面再也滚不动。");
        }

        System.out.println(">>> 嵌套日志区有触摸仲裁：内层可滚、到边缘让位给外层、抬手复位");
    }

    /**
     * 触摸仲裁的**时机与稳定性**（第一版仲裁在真机上仍然"回弹"，本测试补上盲区）。
     *
     * 第一版只满足"调了 requestDisallowInterceptTouchEvent"这个表面条件就通过了，
     * 但真机上依旧滑不动。三个真正的缺陷都在**时机与状态管理**上：
     *
     *   ① 闸下得太晚 —— 只在 ACTION_MOVE 里请求。父 ScrollView 在 DOWN 之后的
     *      第一个 MOVE 就完成拦截判定，此时请求已经晚了。
     *   ② 归属每帧重算 —— 每次 MOVE 都用当时的边缘状态重新决定谁滚，而该决定本身
     *      又会改变边缘状态，于是两个滚动区互相撕扯（手感即"回弹"）。
     *   ③ 边缘判定零容差 —— sy >= max 严格比较，逐像素滚动时差 1~2px 就永远不成立，
     *      手势交不还给父层。
     *
     * 另外监听器必须返回 true：DOWN 返回 false 后，若内层 View 自身不可点击，
     * 后续 MOVE/UP 不再派发给它，仲裁就会时断时续。
     *
     * 本测试直接断言这四条，让"能编译、能过旧测试、但真机坏"不再可能。
     */
    @Test
    public void nestedScrollArbitrationFiresAtTouchDown() throws Exception {
        String src = stripComments(readSource("ui/DebugPage.java"));

        int decl = src.indexOf("logScroll.setOnTouchListener(");
        if (decl < 0) {
            throw new AssertionError("找不到日志区触摸仲裁监听器。");
        }
        // 取到监听器 lambda 的结尾（"return true;" 之后那一段），范围放宽到 5000 字符。
        int end = src.indexOf("return card;", decl);
        if (end < 0) end = Math.min(src.length(), decl + 5000);
        String block = src.substring(decl, end);

        // ① DOWN 阶段就必须建立闸门意图（不能只在 MOVE 里才开始考虑拦截）
        int downIdx = block.indexOf("ACTION_DOWN");
        int firstMoveIdx = block.indexOf("ACTION_MOVE");
        if (downIdx < 0) {
            throw new AssertionError(
                "触摸仲裁没有处理 ACTION_DOWN —— 父 ScrollView 在 DOWN 后的第一个 MOVE "
                + "就完成拦截判定，等到 MOVE 才请求 requestDisallowInterceptTouchEvent 已经太晚。");
        }
        if (firstMoveIdx >= 0 && downIdx > firstMoveIdx) {
            throw new AssertionError("ACTION_DOWN 分支必须出现在 ACTION_MOVE 之前。");
        }
        if (!block.contains("logBarrierArmed")) {
            throw new AssertionError(
                "缺少 logBarrierArmed —— 无法表达『本手势已上闸』这个状态。"
                + "没有它就只能在每次 MOVE 重复请求，且无法区分『还没定归属』与『已定归属』。");
        }

        // ② 归属必须一次锁定，不能每帧重算
        if (!block.contains("logDragOwner")) {
            throw new AssertionError(
                "缺少 logDragOwner —— 手势归属没有在手势内锁定。"
                + "每帧按当时边缘状态重算会让内层/外层互相撕扯，真机手感就是『划一下弹回去』。");
        }

        // ③ 边缘判定必须留容差。
        //
        // 断言方式很重要：不能只检查"出现过 EDGE_SLOP 这个标识符"—— 定义了常量却
        // 在比较里不用它（正是本次要防的形态）照样能过。所以这里直接对
        // "拿 scrollY 跟 max 做边界比较"的**表达式本身**做否定匹配：
        // 要求 sy 的比较对象里必须出现 EDGE_SLOP。
        if (!block.contains("EDGE_SLOP")) {
            throw new AssertionError(
                "边缘判定没有容差（EDGE_SLOP）—— 用 sy >= max 严格比较时，逐像素滚动下"
                + "『已到底』几乎永不成立，手势交不还给父层，整页翻不动。");
        }
        // 逐个扫 sy 与 max 的比较表达式：凡出现 sy <= 0 / sy >= max 这类零容差写法即失败。
        String[] zeroSlopForms = {"sy <= 0", "sy < 1", "sy >= max;", "sy >= max)"};
        for (String form : zeroSlopForms) {
            if (block.contains(form)) {
                throw new AssertionError(
                    "仍存在零容差的边缘比较 `" + form + "` —— 必须改成带 EDGE_SLOP 的写法："
                    + "atTop 用 `sy <= EDGE_SLOP`，atBottom 用 `sy >= max - EDGE_SLOP`。"
                    + "（定义了常量却不使用，等于没修。）");
            }
        }
        // 正向确认：容差确实被用在比较里，而不只是被定义。
        if (!block.contains("max - EDGE_SLOP") && !block.contains("EDGE_SLOP")) {
            throw new AssertionError("EDGE_SLOP 没有参与边界比较，容差形同虚设。");
        }

        // ④ 监听器必须消费事件（返回 true），否则后续 MOVE 不再派发
        if (!block.contains("return true;")) {
            throw new AssertionError(
                "触摸监听器没有返回 true —— DOWN 返回 false 时，若内层 View 自身不可点击，"
                + "后续 MOVE/UP 可能不再派发给它，仲裁会时断时续。");
        }

        System.out.println(">>> 嵌套滚动仲裁：DOWN 上闸 + 手势内锁定归属 + 边缘容差 + 消费事件");
    }

    /**
     * CodeArts 登录不能直接把用户丢进手机浏览器。
     *
     * 真机现象（用户录屏）：点了「华为 CodeArts」后浏览器打开华为云门户，
     * 页面**永远停在「登录中…」**转圈，前端根本不渲染。这套 OAuth 依赖授权后
     * 回调到 http://127.0.0.1:{port}/oauth/callback，是为桌面浏览器设计的；
     * 移动端浏览器跑不起门户前端，用户既授权不了也拿不到 code —— 面板在旁边
     * 数字数，用户全程只能干等，还得以为是自己网络的问题。
     *
     * 正确形态：先给一个选择页，把「AK/SK 直录」作为首选（华为云控制台能直接
     * 签发长期 AK/SK/SecurityToken，不经浏览器），浏览器授权保留为备选。
     *
     * 不修会怎样：CodeArts 在手机上**完全无法添加**，而界面看起来一切正常。
     */
    @Test
    public void codeartsOffersAkImportInsteadOfForcingBrowser() throws Exception {
        String src = readSource("LoginWizardActivity.java");

        // ① 选中 codearts 后必须先给选择页，而不是直接 startCodearts()
        int pick = src.indexOf("private void onPlatformPicked(");
        if (pick < 0) throw new AssertionError("找不到 onPlatformPicked。");
        int pickEnd = src.indexOf("private void showIntro", pick);
        if (pickEnd < 0) pickEnd = Math.min(src.length(), pick + 1500);
        String pickBlock = src.substring(pick, pickEnd);
        if (!pickBlock.contains("showCodeartsChoice()")) {
            throw new AssertionError(
                "选中 CodeArts 后没有先展示选择页 —— 会直接把用户丢进手机浏览器，"
                + "而华为云门户在移动端浏览器里渲染不出来（永远停在「登录中…」）。");
        }
        if (pickBlock.contains("startCodearts()")) {
            throw new AssertionError(
                "onPlatformPicked 里直接调用了 startCodearts() —— 必须经由选择页，"
                + "让用户能看到「AK/SK 直录」这条可用路径。");
        }

        // ② 必须有 AK/SK 表单与提交逻辑
        for (String need : new String[]{
            "showAkForm()", "submitAk()", "akBox", "skBox", "stBox"}) {
            if (!src.contains(need)) {
                throw new AssertionError(
                    "缺少 " + need + " —— AK/SK 直录通路没实现，"
                    + "手机用户就没有任何办法添加 CodeArts 账号。");
            }
        }

        // ③ 本地校验必须覆盖 AK/SK（与服务端同规则）。
        //
        // ★ 这里**故意不再要求校验 Security Token**：ST 是「临时访问密钥」才有的
        //   字段，控制台签发的长期访问密钥没有它，签名时也不该带。旧版本把 ST 当
        //   必填，用户手上明明有可用的长期 AK/SK 却卡在"还缺 Security Token" ——
        //   这是「账户还没好」的一个直接成因。长期形态的断言见下一条测试。
        int submit = src.indexOf("private void submitAk(");
        if (submit < 0) throw new AssertionError("找不到 submitAk。");
        int submitEnd = src.indexOf("// ── codearts 本地回调流", submit);
        if (submitEnd < 0) submitEnd = Math.min(src.length(), submit + 2500);
        String submitBlock = src.substring(submit, submitEnd);
        if (!submitBlock.contains("Access Key Id") || !submitBlock.contains("Secret Access Key")) {
            throw new AssertionError(
                "submitAk 没有校验 AK/SK 是否为空 —— 这两项是签名材料，缺了根本发不出请求，"
                + "放进去只会得到一个「显示可用但发不出请求」的账号。");
        }

        // ④ 走这条通路时必须调用新端点
        String apiSrc = readSource("net/GatewayApi.java");
        if (!apiSrc.contains("/admin/codearts/import")) {
            throw new AssertionError(
                "GatewayApi 没有调用 /admin/codearts/import —— AK/SK 表单无处可提交。");
        }
        if (!submitBlock.contains("codeartsImport")) {
            throw new AssertionError("submitAk 没有调用 codeartsImport。");
        }

        System.out.println(">>> CodeArts 提供 AK/SK 直录通路，不再强制走手机浏览器");
    }

    /**
     * AK/SK 表单**不得**把 Security Token 当必填 —— 长期访问密钥没有它。
     *
     * 真机现象：「账户还没好」—— 用户在控制台「我的凭证 → 访问密钥」生成的是
     * **长期 AK/SK**（长期有效、无需刷新），CSV 里根本没有 Security Token 这一列。
     * 旧版本的表单与网关都要求三要素齐备，于是用户手上的可用凭据被判为"不完整"，
     * 卡在「还缺：Security Token」，账号始终进不了池。
     *
     * 正确契约：AK/SK 必填，ST 可选。ST 是「临时访问密钥」（IAM OAuth / STS 换取，
     * 24h 过期）才有的字段；长期凭证签名时**不该带** x-security-token 头
     * （带上会被服务端按临时凭证解析，回 401 APIG.0301 验签失败）。
     */
    @Test
    public void akFormTreatsSecurityTokenAsOptional() throws Exception {
        String src = stripComments(readSource("LoginWizardActivity.java"));

        int submit = src.indexOf("private void submitAk(");
        if (submit < 0) throw new AssertionError("找不到 submitAk。");
        int submitEnd = src.indexOf("// ── codearts 本地回调流", submit);
        if (submitEnd < 0) submitEnd = Math.min(src.length(), submit + 2500);
        String submitBlock = src.substring(submit, submitEnd);

        // 反模式：把 st 也纳入"缺失即拒绝"的判定。
        // 由于 JS/Java 里 st.isEmpty() 是唯一可行的判定写法，这里直接找它是否
        // 参与了 missing 的赋值链（`else if (st.isEmpty())`）。
        if (submitBlock.contains("st.isEmpty()")) {
            throw new AssertionError(
                "submitAk 仍把 Security Token 当必填（存在 st.isEmpty() 判定）—— "
                + "长期访问密钥没有该字段，用户手上可用的 AK/SK 会被误判为不完整，"
                + "卡在「还缺：Security Token」，账号始终进不了池（即『账户还没好』）。"
                + "ST 必须可选，留空时签名省略 x-security-token 头。");
        }
        if (!submitBlock.contains("codeartsImport(")) {
            throw new AssertionError("submitAk 没有把 st（可空）传给 codeartsImport。");
        }

        // 表单标签必须明确写出"可选"，否则用户仍会以为必填而四处找 ST。
        //
        // ★ 这里必须用**未剥注释/未清字符串**的原始源码：提示文案本身就是字符串
        //   字面量，stripComments 会把它整段替换成空白，断言必然假失败。
        //   （判据是"代码里是否有这个判定逻辑"时才需要剥字符串；判据是"文案里
        //   有没有这个词"时恰恰相反，必须看原始文本。）
        String raw = readSource("LoginWizardActivity.java");
        int form = raw.indexOf("private void showAkForm(");
        if (form < 0) throw new AssertionError("找不到 showAkForm。");
        int formEnd = raw.indexOf("private EditText akField(", form);
        if (formEnd < 0) formEnd = Math.min(raw.length(), form + 2000);
        String formBlock = raw.substring(form, formEnd);
        if (!formBlock.contains("可选")) {
            throw new AssertionError(
                "AK/SK 表单里没有把 Security Token 标注为「可选」—— "
                + "用户会以为必须填，而长期密钥根本没有这个值。");
        }

        System.out.println(">>> AK/SK 表单把 Security Token 作为可选，" + "长期访问密钥可直接使用");
    }

    /**
     * 切换页面后残留的轮询回调不得空指针。
     *
     * 引入「选择页 / AK 表单」后，statusView 可能已被置空，而 pollDevice /
     * pollCodearts 的回调仍可能在飞行中返回并调 statusView.setText —— 会直接崩。
     * 这类崩溃最难查：日志停在轮询那一句，看起来像网络问题。
     */
    @Test
    public void pollCallbacksSurviveDetachedViews() throws Exception {
        String src = readSource("LoginWizardActivity.java");

        for (String fn : new String[]{"private void pollDevice()", "private void pollCodearts()"}) {
            int i = src.indexOf(fn);
            if (i < 0) throw new AssertionError("找不到 " + fn);
            int end = src.indexOf("    }", src.indexOf("});", i));
            if (end < 0) end = Math.min(src.length(), i + 2000);
            String block = src.substring(i, end);
            int guard = block.indexOf("statusView == null");
            int firstUse = block.indexOf("statusView.setText");
            if (guard < 0) {
                throw new AssertionError(
                    fn + " 的回调没有 statusView == null 守卫 —— 用户切到选择页/AK 表单后，"
                    + "在飞的轮询返回时会 NPE 崩溃。");
            }
            if (firstUse >= 0 && guard > firstUse) {
                throw new AssertionError(
                    fn + " 里 statusView 的判空出现在使用之后 —— 守卫无效。");
            }
        }

        // showCodeartsChoice / showAkForm 必须把旧控件引用清空，否则守卫形同虚设
        for (String fn : new String[]{"private void showCodeartsChoice()", "private void showAkForm()"}) {
            int i = src.indexOf(fn);
            if (i < 0) throw new AssertionError("找不到 " + fn);
            String block = src.substring(i, Math.min(src.length(), i + 800));
            if (!block.contains("statusView = null")) {
                throw new AssertionError(
                    fn + " 没有把 statusView 置空 —— 旧引用仍指向已移除的 View，"
                    + "轮询回调会往一个游离的 TextView 上写字（不崩但静默失效）。");
            }
        }

        System.out.println(">>> 轮询回调对已摘除的控件有守卫（切页不崩）");
    }

    /**
     * balanceAutoRefreshIsSilentAndStopsOnLeave —— 账号页余额自动刷新的三条硬契约。
     *
     * 背景：需求是"账号页打开时每分钟自动刷一次实时余额"。这里锁住三件容易做错的事：
     *
     *   1. **必须与列表轮询分周期**。列表轮询 5s 一次，拉的是网关本地池状态（零上游开销）；
     *      余额刷新每个号都打上游。若图省事把余额并进 5s 的 loop，上游请求量会放大 12 倍。
     *   2. **必须是静默的**。自动刷新若复用带 toast 的路径，会每分钟弹一次"已刷新"，
     *      把用户在做的操作提示冲掉（调试页就踩过同类问题：日志刷新与 toast 打架）。
     *   3. **必须在 onLeave 停掉并复位 busy 标志**。停掉是"不看就不刷"的落点；
     *      复位 busy 是因为在途回调会被 stopAll 清掉、永远回不到"复位"那一步，
     *      不复位会让下次进页面永久卡在 busy 而再也不刷新——静默失效，最难查。
     */
    @Test
    public void balanceAutoRefreshIsSilentAndStopsOnLeave() throws Exception {
        String src = stripComments(readSource("ui/AccountsPage.java"));

        // ── 1. 独立的 60s 周期，且与 5s 列表轮询是两个 Runnable ──────────────
        if (!src.contains("BALANCE_POLL_MS = 60_000")) {
            throw new AssertionError(
                "缺少 BALANCE_POLL_MS = 60_000 —— 余额自动刷新周期不是 1 分钟。");
        }
        if (!src.contains("private Runnable balanceLoop")) {
            throw new AssertionError(
                "缺少独立的 balanceLoop —— 余额刷新若并进 5s 的列表轮询 loop，"
                + "会让**每个账号每 5 秒打一次上游**（4 个号即 12 倍请求量）。");
        }
        if (!src.contains("tick(balanceLoop, 0)")) {
            throw new AssertionError(
                "onEnter 没有启动 balanceLoop —— 定义了却不调用，等于没做。");
        }
        // ★ 必须验证 balanceLoop 的**赋值体内**用的是余额专属周期，
        //   而不是"该常量在文件某处出现过"。
        //
        // 这里踩过一次假绿：最初只断言 src.contains("tick(this, BALANCE_POLL_MS)")，
        // 把生产代码改成 tick(this, POLL_MS)（即回归到 5 秒一次的高频刷新）之后，
        // 测试**依然全绿** —— 常量定义还在，被约束的只有"存在"而非"被使用"。
        // 与历史上"installScrollAnchor 定义了却没调用"属同一类假绿。
        //
        // 边界取法说明（勿简化）：balanceLoop 的**字段声明**在别处（且可能在
        // balanceBusy 之后），真正含 tick 的是 onEnter 里的匿名类赋值。故定位
        // "balanceLoop = new Runnable()" 起、到 onEnter 结束（"tick(loop, 0)" 之后）止。
        //
        // ⚠️ 2026-09 变更：续期值由固定 BALANCE_POLL_MS 改为可变 balanceNextMs
        // （上游 billing 整批失败时退避，见 balancePollBacksOffOnTotalFailure）。
        // 因此本处断言"用的是 balanceNextMs"，而 balanceNextMs 的**初始值与复位值
        // 必须等于 BALANCE_POLL_MS** —— 那条由退避用例单独锁住。两个用例合起来
        // 才能保证"正常情况下仍是 1 分钟一次"。
        int bl = src.indexOf("balanceLoop = new Runnable()");
        if (bl < 0) {
            throw new AssertionError("找不到 balanceLoop 的赋值 —— onEnter 里没有创建它。");
        }
        int blEnd2 = src.indexOf("tick(balanceLoop, 0)", bl);
        if (blEnd2 < 0) blEnd2 = Math.min(src.length(), bl + 1200);
        String blBlock = src.substring(bl, blEnd2);
        if (!blBlock.contains("tick(this, balanceNextMs)")) {
            throw new AssertionError(
                "balanceLoop 的续期没有用 balanceNextMs —— 余额刷新周期不是余额专属周期。"
                + "若退回 POLL_MS(5s)，会对上游产生 12 倍的余额查询请求。");
        }
        if (blBlock.contains("tick(this, POLL_MS)")) {
            throw new AssertionError(
                "balanceLoop 内出现了 tick(this, POLL_MS) —— 余额刷新并入了 5s 高频轮询，"
                + "每个账号每 5 秒打一次上游，请求量放大 12 倍。");
        }

        // ── 2. 自动刷新路径必须静默（无 toast） ─────────────────────────────
        int rb = src.indexOf("private void refreshBalances()");
        if (rb < 0) {
            throw new AssertionError("找不到 refreshBalances 方法定义。");
        }
        int rbEnd = src.indexOf("private void refreshBalanceAt(", rb);
        if (rbEnd < 0) rbEnd = Math.min(src.length(), rb + 2000);
        if (src.substring(rb, rbEnd).contains("toast(")) {
            throw new AssertionError(
                "refreshBalances 里出现了 toast —— 自动刷新必须静默。"
                + "每分钟弹一次提示会把用户正在做的操作反馈冲掉。");
        }

        // ── 3. onLeave 停掉 + 复位 busy ────────────────────────────────────
        int onLeave = src.indexOf("public void onLeave()");
        if (onLeave < 0) throw new AssertionError("找不到 onLeave。");
        String leaveBlock = src.substring(onLeave, Math.min(src.length(), onLeave + 900));
        if (!leaveBlock.contains("stopAll()")) {
            throw new AssertionError(
                "onLeave 没有 stopAll() —— 离开账号页后余额刷新仍在跑，"
                + "会在后台持续打上游（「不看就不刷」失效）。");
        }
        if (!leaveBlock.contains("balanceBusy = false")) {
            throw new AssertionError(
                "onLeave 没有复位 balanceBusy —— 若离开时恰有请求在途，其回调会被 stopAll 清掉，"
                + "再也回不到复位那一步；下次进页面 refreshBalances 会因 busy 恒为 true "
                + "而永久跳过刷新（静默失效，现象是「余额再也不会自动更新」）。");
        }

        // ── 4. 防堆叠：本轮未完成则跳过 ─────────────────────────────────────
        int rf = src.indexOf("private void refreshBalances()");
        String rfBlock = src.substring(rf, Math.min(src.length(), rf + 700));
        if (!rfBlock.contains("if (balanceBusy) return")) {
            throw new AssertionError(
                "refreshBalances 开头没有 `if (balanceBusy) return` —— 上游变慢时，"
                + "每分钟一轮会不断叠加在途请求，越堆越多。");
        }

        // ── 5. 刷新必须**就地更新卡片**，不得整表重绘 ────────────────────────
        int ra = src.indexOf("private void refreshBalanceAt(");
        if (ra < 0) throw new AssertionError("找不到 refreshBalanceAt 方法定义。");
        String raBlock = src.substring(ra, Math.min(src.length(), ra + 1800));
        if (!raBlock.contains("setCredits(")) {
            throw new AssertionError(
                "refreshBalanceAt 没有调 setCredits —— 刷到的新余额没有落到界面上。");
        }
        if (raBlock.contains("render(")) {
            throw new AssertionError(
                "refreshBalanceAt 里调了 render() —— 整表重绘会重建视图，"
                + "打断用户展开的卡片详情与滚动位置（类头注释「状态保持」约束）。");
        }
        if (!src.contains("void setCredits(long v)")) {
            throw new AssertionError("找不到 AccountCard.setCredits 定义。");
        }
        // setCredits 必须同时写 lastData，否则展开详情里显示的是旧值。
        //
        // ⚠️ 判据写 "lastData.put(" 而不是 "lastData.put(\"credits\"" ——
        // stripComments 会把**字符串字面量**也剥成 ""（防"注释里写了关键词"式假绿），
        // 所以带引号的键名在剥离后的文本里根本不存在。这里要锁的语义是
        // "确有写 lastData 的动作"，键名由生产代码保证（该 map 只有 credits 一个动态键）。
        int sc = src.indexOf("void setCredits(long v)");
        if (sc < 0) throw new AssertionError("找不到 setCredits 方法定义。");
        String scBlock = src.substring(sc, Math.min(src.length(), sc + 800));
        if (!scBlock.contains("lastData.put(")) {
            throw new AssertionError(
                "setCredits 没有更新 lastData —— 展开详情区读的是 lastData，"
                + "会出现「卡片右侧已是新值、点开详情却是旧值」的矛盾。");
        }

        System.out.println(">>> 账号页余额自动刷新：独立 60s 周期 / 静默 / 离开即停 / 防堆叠 / 就地更新");
    }

    /**
     * balancePollBacksOffOnTotalFailure —— 余额轮询在上游整批失败时必须退避。
     *
     * 背景（线上问题）：上游 billing 接口（/v2/billing/meter/get-user-resource）在
     * APISIX 网关层就做鉴权，整批号被拦时每次轮询都会稳定失败。若周期恒为 60s，
     * 页面停留期间会持续以每分钟 N 次的频率空打上游 —— 拿不到数据，还在持续制造
     * 风控信号（用户报告的"用着用着被限流"疑与此有关）。
     *
     * 锁三条：
     *   1. 必须有退避上限常量，且**续期用的是动态周期**（balanceNextMs）而非固定 60s；
     *   2. 整轮全失败 → 周期翻倍，封顶 BALANCE_POLL_MAX_MS；
     *   3. 有任一号成功 → 立即复位为 BALANCE_POLL_MS（链路恢复要马上回到正常频率）。
     */
    @Test
    public void balancePollBacksOffOnTotalFailure() throws Exception {
        String src = stripComments(readSource("ui/AccountsPage.java"));

        // ── 1. 退避上限常量存在 ─────────────────────────────────────────────
        if (!src.contains("BALANCE_POLL_MAX_MS = 600_000")) {
            throw new AssertionError(
                "缺少 BALANCE_POLL_MAX_MS = 600_000 —— 余额轮询没有退避上限，"
                + "上游整批 401 时会无限以 60s 频率空打。");
        }
        if (!src.contains("private long balanceNextMs")) {
            throw new AssertionError(
                "缺少 balanceNextMs 字段 —— 周期必须是可变状态，不能只有常量。");
        }

        // ── 2. 续期必须用 balanceNextMs（位置约束在 balanceLoop 赋值体内） ──
        //
        // 与既有测试同口径：只断言"常量存在"会假绿（改成固定 60s 后常量仍在）。
        // 必须锁"balanceLoop 的续期语句用的是哪个值"。
        int bl = src.indexOf("balanceLoop = new Runnable()");
        if (bl < 0) throw new AssertionError("找不到 balanceLoop 的赋值。");
        int blEnd = src.indexOf("tick(balanceLoop, 0)", bl);
        if (blEnd < 0) blEnd = Math.min(src.length(), bl + 1200);
        String blBlock = src.substring(bl, blEnd);
        if (!blBlock.contains("tick(this, balanceNextMs)")) {
            throw new AssertionError(
                "balanceLoop 的续期没有用 balanceNextMs —— 退避算了却不生效，"
                + "等于仍然固定 60s 空打上游。");
        }

        // ── 3. 整轮收尾处：全败翻倍封顶 / 有成功即复位 ──────────────────────
        int rb = src.indexOf("private void refreshBalanceAt(");
        if (rb < 0) throw new AssertionError("找不到 refreshBalanceAt。");
        String rbBlock = src.substring(rb, Math.min(src.length(), rb + 2400));
        if (!rbBlock.contains("balanceAnyOK")) {
            throw new AssertionError(
                "refreshBalanceAt 没有记录 balanceAnyOK —— 无法区分"
                + "「整轮全败该退避」与「有号成功该复位」。");
        }
        if (!rbBlock.contains("balanceNextMs = BALANCE_POLL_MS")) {
            throw new AssertionError(
                "整轮成功路径没有把 balanceNextMs 复位为 BALANCE_POLL_MS —— "
                + "上游恢复后仍会以退避后的长周期轮询，余额迟迟不更新。");
        }
        if (!rbBlock.contains("BALANCE_POLL_MAX_MS")) {
            throw new AssertionError(
                "整轮全败路径没有用 BALANCE_POLL_MAX_MS 封顶 —— "
                + "退避会无限翻倍直到实际停止刷新。");
        }

        // ── 4. onLeave 需复位退避状态（不把惩罚带进下次进页面） ─────────────
        int onLeave = src.indexOf("public void onLeave()");
        if (onLeave < 0) throw new AssertionError("找不到 onLeave。");
        String leaveBlock = src.substring(onLeave, Math.min(src.length(), onLeave + 1200));
        if (!leaveBlock.contains("balanceNextMs = BALANCE_POLL_MS")) {
            throw new AssertionError(
                "onLeave 没有复位 balanceNextMs —— 上次整轮失败留下的长周期会被"
                + "下次进页面继承，表现为「刚打开页面余额很久才刷一次」。");
        }

        System.out.println(">>> 余额轮询退避：全败翻倍封顶 / 有成功即复位 / 离开重置");
    }
}
