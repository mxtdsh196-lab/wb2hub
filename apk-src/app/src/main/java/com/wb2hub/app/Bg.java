// Bg.java — 轻量后台任务执行器。
//
// 面板每个页面的数据加载都是"网络请求 → 回主线程刷 UI"两步。没有协程/AsyncTask，
// 这个类把两步固定下来，顺带做三件容易漏掉的事：
//
//   1) 回调投递到主线程 —— 忘记 post 是 Android 最常见的一类崩溃（CalledFromWrongThread）。
//   2) Activity 销毁后丢弃回调 —— 请求可能比页面活得久（切页/旋转），
//      回调进来时 View 已 detach，直接刷 UI 会 NPE 或泄漏整个 Activity。
//   3) 同一 key 的重复请求合并 —— 轮询与手动刷新可能同时触发，用 in-flight 标记挡掉，
//      避免对本地网关堆并发。
//
// 这不是通用线程池，页面级并发（最多几页同时刷）用 new Thread 足够，
// 池化反而让"哪个线程在跑什么"难排查。
package com.wb2hub.app;

import android.app.Activity;
import android.os.Handler;
import android.os.Looper;

import java.util.Collections;
import java.util.HashSet;
import java.util.Set;
import java.util.concurrent.atomic.AtomicBoolean;

public final class Bg {

    /** Task 一个后台计算（在工作线程执行，返回值交给回调）。 */
    public interface Task<T> {
        T run() throws Exception;
    }

    /** Done 主线程回调。 */
    public interface Done<T> {
        void onDone(T value, Exception error);
    }

    private static final Handler MAIN = new Handler(Looper.getMainLooper());
    /** 正在执行中的任务键（跨页面唯一即可，见 run 的 key 参数）。 */
    private static final Set<String> IN_FLIGHT = Collections.synchronizedSet(new HashSet<>());

    private Bg() {}

    /**
     * run 在后台线程执行 task，结果回主线程。
     *
     * @param host 归属 Activity：onDestroy 后回调被丢弃（防泄漏 + 防 NPE）
     * @param key  去重键；同名任务在跑时本次直接跳过。传 null 表示不去重
     */
    public static <T> void run(final Activity host, final String key, final Task<T> task,
                               final Done<T> done) {
        if (key != null && !IN_FLIGHT.add(key)) {
            // 已有同名任务在跑：不重复发请求，也不回调（调用方无需处理"被跳过"分支）。
            return;
        }
        final AtomicBoolean posted = new AtomicBoolean(false);
        Thread t = new Thread(() -> {
            T value = null;
            Exception err = null;
            try {
                value = task.run();
            } catch (Exception e) {
                err = e;
            } finally {
                if (key != null) IN_FLIGHT.remove(key);
            }
            final T v = value;
            final Exception e2 = err;
            MAIN.post(() -> {
                if (posted.getAndSet(true)) return;
                if (host.isFinishing() || host.isDestroyed()) return;
                done.onDone(v, e2);
            });
        }, key == null ? "wb2hub-bg" : "wb2hub-" + key);
        t.setDaemon(true);
        t.start();
    }

    /** runMain 投递到主线程（跨线程更新 UI 的简写）。 */
    public static void runMain(Runnable r) {
        if (Looper.myLooper() == Looper.getMainLooper()) {
            r.run();
        } else {
            MAIN.post(r);
        }
    }

    /** busy 查询某 key 是否在跑（页面用它决定是否显示加载指示）。 */
    public static boolean busy(String key) {
        return IN_FLIGHT.contains(key);
    }
}
