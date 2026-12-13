package com.wb2hub.app;

import android.app.Activity;
import android.content.SharedPreferences;
import android.view.View;
import android.view.ViewGroup;
import android.widget.TextView;

import org.junit.Test;
import org.junit.runner.RunWith;
import org.robolectric.Robolectric;
import org.robolectric.RobolectricTestRunner;
import org.robolectric.annotation.Config;

import java.lang.reflect.Field;

/**
 * GatewayHealthTest — 锁住「网关状态」两处显示不矛盾的语义。
 *
 * 回归的 bug：空账号池时顶部状态栏显示「网关未就绪」，而下面总览卡片显示
 * 「网关运行中」，自相矛盾。
 *
 * 根因：/healthz 是存活探针，空池时按设计返回 **503**（让负载均衡摘流量），
 * 而面板旧代码把「非 200」直接当成「网关没起」。于是进程明明活得好好的，
 * 顶栏却说未就绪。
 *
 * 修法：把两件事拆成两个字段 ——
 *   gatewayHealthy  = 进程活着（响应体 service 字段正确即可，503 也算活）
 *   gatewayServable = 能受理请求（HTTP 200，即池里有号可用）
 *
 * 本测试不依赖真实网关进程，直接构造这两个字段的组合，检查 UI 文案与状态灯
 * 是否按预期区分三态。注意 GatewayService 是 Android Service，Robolectric 下
 * 起不来真实实例，因此这里不测 probe() 本身（那部分靠服务端 Go 测试覆盖
 * /healthz 的状态码语义）；这里测的是**消费方**有没有把两件事用对。
 */
@RunWith(RobolectricTestRunner.class)
@Config(sdk = 34, manifest = "src/main/AndroidManifest.xml")
public class GatewayHealthTest {

    /** 从视图树里按 text 前缀找副标题（避免依赖私有字段名）。 */
    private static String findByPrefix(View v, String... prefixes) {
        if (v instanceof TextView) {
            String t = ((TextView) v).getText().toString();
            for (String p : prefixes) {
                if (t.startsWith(p)) return t;
            }
        }
        if (v instanceof ViewGroup) {
            ViewGroup g = (ViewGroup) v;
            for (int i = 0; i < g.getChildCount(); i++) {
                String r = findByPrefix(g.getChildAt(i), prefixes);
                if (r != null) return r;
            }
        }
        return null;
    }

    /** 反射设置 GatewayService 的实例与两个状态字段（Service 在 Robolectric 下不便真实启动）。 */
    private static void setGatewayState(Object svc, boolean healthy, boolean servable)
            throws Exception {
        Field fh = svc.getClass().getDeclaredField("gatewayHealthy");
        fh.setAccessible(true);
        fh.setBoolean(svc, healthy);
        Field fs = svc.getClass().getDeclaredField("gatewayServable");
        fs.setAccessible(true);
        fs.setBoolean(svc, servable);
    }

    /**
     * 拿到（或创建）GatewayService 实例，并把静态单例指过去。
     *
     * ⚠️ 创建后会**立即停掉健康探针**。
     *
     * 原因：onCreate 里会 startHealthPoll() 投递一个探针任务（跑在 HandlerThread 上）。
     * Robolectric 推进 Looper 时它会真的执行，而测试环境里没有真网关，探针连不上
     * 会把 gatewayHealthy/gatewayServable 刷成 false —— 测试刚设好的状态被覆盖，
     * 表现为"三态灯前两个颜色相同"这类诡异失败。
     *
     * 本测试要验的是**消费方**（UI 有没有把两个字段用对），不是探针本身，
     * 所以把探针停掉，让状态保持测试设置的值。
     */
    private static Object instanceForTest() throws Exception {
        Class<?> cls = Class.forName("com.wb2hub.app.GatewayService");
        Object svc = org.robolectric.Robolectric
                .buildService((Class) cls).create().get();
        Field fi = cls.getDeclaredField("instance");
        fi.setAccessible(true);
        fi.set(null, svc);
        stopProbe(svc);
        return svc;
    }

    /** stopProbe 停掉健康探针的重复投递与已排队任务（测试专用）。 */
    private static void stopProbe(Object svc) throws Exception {
        Class<?> cls = svc.getClass();
        Field fr = cls.getDeclaredField("healthPoll");
        fr.setAccessible(true);
        Object poll = fr.get(svc);
        Field fh = cls.getDeclaredField("probeHandler");
        fh.setAccessible(true);
        Object handler = fh.get(svc);
        if (handler != null) {
            java.lang.reflect.Method rc = handler.getClass()
                .getMethod("removeCallbacksAndMessages", Object.class);
            rc.invoke(handler, (Object) null);
        }
        if (poll != null && handler != null) {
            try {
                handler.getClass().getMethod("removeCallbacks", Runnable.class)
                    .invoke(handler, poll);
            } catch (Exception ignored) {}
        }
    }

    /** 触发一次状态刷新（MainActivity 刷新状态灯时会顺带更新副标题）。 */
    private static void refreshSubtitle(Activity a) throws Exception {
        java.lang.reflect.Method m = a.getClass()
                .getDeclaredMethod("refreshStatusLight");
        m.setAccessible(true);
        m.invoke(a);
    }

    @Test
    public void emptyPoolIsNotReportedAsNotReady() throws Exception {
        Object svc = instanceForTest();
        // 关键组合：进程活着(healthy=true) 但没号可服务(servable=false)。
        // 这正是空池时 /healthz 返回 503 所对应的状态。
        setGatewayState(svc, true, false);

        Activity a = Robolectric.buildActivity(MainActivity.class)
                .create().start().resume().get();
        refreshSubtitle(a);

        String sub = findByPrefix(a.getWindow().getDecorView(),
                "网关未就绪", "网关运行中");
        if (sub == null) {
            throw new AssertionError("找不到状态栏副标题");
        }
        // 空池绝不能显示"未就绪" —— 那会让用户以为网关挂了去排障，
        // 而实际上他只需要去「账号」页加个号。
        if (sub.startsWith("网关未就绪")) {
            throw new AssertionError(
                "空账号池时副标题显示「" + sub + "」，应为「网关运行中 · 等待添加账号 · …」。"
                    + "/healthz 空池返回 503 是设计行为（让 LB 摘流量），不代表进程有问题。");
        }
        if (!sub.contains("等待添加账号")) {
            throw new AssertionError(
                "空池时副标题应给出明确指引「等待添加账号」，实际是「" + sub + "」");
        }
        System.out.println(">>> 空池副标题（正确）: " + sub);
    }

    @Test
    public void gatewayDownIsReportedAsNotReady() throws Exception {
        Object svc = instanceForTest();
        setGatewayState(svc, false, false);   // 进程真没起

        Activity a = Robolectric.buildActivity(MainActivity.class)
                .create().start().resume().get();
        refreshSubtitle(a);

        String sub = findByPrefix(a.getWindow().getDecorView(),
                "网关未就绪", "网关运行中");
        if (sub == null || !sub.startsWith("网关未就绪")) {
            throw new AssertionError(
                "进程真没起时应显示「网关未就绪」，实际是「" + sub + "」");
        }
        System.out.println(">>> 网关未起副标题（正确）: " + sub);
    }

    @Test
    public void servablePoolShowsAccountCount() throws Exception {
        Object svc = instanceForTest();
        setGatewayState(svc, true, true);
        // 顺带塞个账号数，验证有号时文案回到"运行中 · N 个账号"。
        Field fa = svc.getClass().getDeclaredField("gatewayAccounts");
        fa.setAccessible(true);
        fa.setInt(svc, 3);

        Activity a = Robolectric.buildActivity(MainActivity.class)
                .create().start().resume().get();
        refreshSubtitle(a);

        String sub = findByPrefix(a.getWindow().getDecorView(),
                "网关未就绪", "网关运行中");
        if (sub == null || !sub.startsWith("网关运行中")) {
            throw new AssertionError("有号可用时应显示「网关运行中」，实际是「" + sub + "」");
        }
        if (!sub.contains("3 个账号")) {
            throw new AssertionError("副标题应含账号数，实际是「" + sub + "」");
        }
        System.out.println(">>> 有号副标题（正确）: " + sub);
    }

    @Test
    public void statusLightDistinguishesThreeStates() throws Exception {
        // 状态灯必须三态可分：红=没起 / 黄=起了但空池 / 绿=可服务。
        // 若把"没起"和"空池"用同一种颜色，运维无法判断该排障还是该加号。
        Object svc = instanceForTest();

        setGatewayState(svc, true, true);
        Activity a1 = Robolectric.buildActivity(MainActivity.class)
                .create().start().resume().get();
        refreshSubtitle(a1);
        int cServable = dotColor(a1);

        setGatewayState(svc, true, false);
        Activity a2 = Robolectric.buildActivity(MainActivity.class)
                .create().start().resume().get();
        refreshSubtitle(a2);
        int cEmpty = dotColor(a2);

        setGatewayState(svc, false, false);
        Activity a3 = Robolectric.buildActivity(MainActivity.class)
                .create().start().resume().get();
        refreshSubtitle(a3);
        int cDown = dotColor(a3);

        System.out.println(">>> 状态灯: 可服务=" + Integer.toHexString(cServable)
                + " 空池=" + Integer.toHexString(cEmpty)
                + " 未起=" + Integer.toHexString(cDown));

        if (cServable == cEmpty || cEmpty == cDown || cServable == cDown) {
            throw new AssertionError("状态灯三态未能全部区分："
                + Integer.toHexString(cServable) + " / "
                + Integer.toHexString(cEmpty) + " / " + Integer.toHexString(cDown));
        }
    }

    /** 取状态灯当前颜色（反射读 statusDot 的背景 GradientDrawable 颜色不便，
     *  改为按内容特征找：状态灯是一个 8dp 左右的圆形 View，无子节点）。 */
    private static int dotColor(Activity a) throws Exception {
        Field f = a.getClass().getDeclaredField("statusDot");
        f.setAccessible(true);
        View dot = (View) f.get(a);
        if (dot == null) throw new AssertionError("找不到 statusDot");
        if (!(dot.getBackground() instanceof android.graphics.drawable.GradientDrawable)) {
            throw new AssertionError("statusDot 背景不是 GradientDrawable");
        }
        // GradientDrawable 无公开取色 API；用反射读 mFillPaint 里的颜色。
        android.graphics.drawable.GradientDrawable g =
                (android.graphics.drawable.GradientDrawable) dot.getBackground();
        try {
            java.lang.reflect.Field pf = g.getClass().getDeclaredField("mFillPaint");
            pf.setAccessible(true);
            Object paint = pf.get(g);
            java.lang.reflect.Method gc = paint.getClass().getMethod("getColor");
            gc.setAccessible(true);
            return (Integer) gc.invoke(paint);
        } catch (Throwable t) {
            throw new AssertionError("无法读取 GradientDrawable 颜色：" + t);
        }
    }
}
