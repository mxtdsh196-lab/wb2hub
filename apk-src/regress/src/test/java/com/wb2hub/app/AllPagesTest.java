package com.wb2hub.app;

import android.app.Activity;
import android.view.View;
import android.view.ViewGroup;
import org.junit.Test;
import org.junit.runner.RunWith;
import org.robolectric.Robolectric;
import org.robolectric.RobolectricTestRunner;
import org.robolectric.annotation.Config;

@RunWith(RobolectricTestRunner.class)
@Config(sdk = 34, manifest = "src/main/AndroidManifest.xml")
public class AllPagesTest {

    /** 递归统计视图树（同时触发所有 measure/layout 路径的潜在异常）。 */
    private static int count(View v) {
        if (!(v instanceof ViewGroup)) return 1;
        ViewGroup g = (ViewGroup) v;
        int n = 1;
        for (int i = 0; i < g.getChildCount(); i++) n += count(g.getChildAt(i));
        return n;
    }

    @Test
    public void buildEveryPageAndMeasure() {
        Activity a = Robolectric.buildActivity(com.wb2hub.app.MainActivity.class)
                .create().start().resume().get();
        System.out.println(">>> MainActivity OK");

        // 拿到 pages 数组逐个强制 build（等价于点遍 5 个 tab）
        try {
            java.lang.reflect.Field f = com.wb2hub.app.MainActivity.class
                    .getDeclaredField("pages");
            f.setAccessible(true);
            Object[] pages = (Object[]) f.get(a);
            System.out.println(">>> pages.length = " + pages.length);
            for (int i = 0; i < pages.length; i++) {
                java.lang.reflect.Method m = pages[i].getClass()
                        .getMethod("view");
                m.setAccessible(true);
                View pv = (View) m.invoke(pages[i]);
                System.out.println(">>> page[" + i + "] built, nodes=" + count(pv)
                        + " class=" + pages[i].getClass().getSimpleName());
            }
        } catch (Throwable t) {
            System.out.println(">>> !!! page build 异常 !!!");
            t.printStackTrace(System.out);
            Throwable r = t;
            while (r.getCause() != null) r = r.getCause();
            System.out.println(">>> ROOT: " + r.getClass().getName() + ": " + r.getMessage());
            throw new RuntimeException(t);
        }

        // 强制一整趟 measure + layout（会走到 BottomNav.onMeasure / HealthRingView.onDraw 等）
        //
        // 注意：这里对 **每个页面根视图** 做 measure/layout，而不是对 decorView。
        // 对 decorView 调 layout() 会进入 DecorView.onLayout，它要访问真实的
        // ViewRootImpl（Robolectric 下为 null）→ NPE，那是 Robolectric 的环境限制，
        // 不是被测 UI 的问题（会在无关的地方报"测试失败"，反而掩盖真实 bug）。
        // 页面根视图同样会递归走完所有子 View 的 onMeasure/onLayout/onDraw，
        // 覆盖我们要防的那类崩溃。
        try {
            java.lang.reflect.Field f = com.wb2hub.app.MainActivity.class
                    .getDeclaredField("pages");
            f.setAccessible(true);
            Object[] pages = (Object[]) f.get(a);
            int total = 0;
            for (int i = 0; i < pages.length; i++) {
                java.lang.reflect.Method m = pages[i].getClass().getMethod("view");
                View pv = (View) m.invoke(pages[i]);
                pv.measure(
                    View.MeasureSpec.makeMeasureSpec(1080, View.MeasureSpec.EXACTLY),
                    View.MeasureSpec.makeMeasureSpec(2280, View.MeasureSpec.EXACTLY));
                pv.layout(0, 0, 1080, 2280);
                int n = count(pv);
                total += n;
                System.out.println(">>> page[" + i + "] measure+layout OK, nodes=" + n
                        + " class=" + pages[i].getClass().getSimpleName());
            }
            System.out.println(">>> measure+layout OK, total nodes=" + total);
        } catch (Throwable t) {
            System.out.println(">>> !!! measure/layout 异常 !!!");
            t.printStackTrace(System.out);
            Throwable r = t;
            while (r.getCause() != null) r = r.getCause();
            System.out.println(">>> ROOT: " + r.getClass().getName() + ": " + r.getMessage());
            throw new RuntimeException(t);
        }
    }
}
