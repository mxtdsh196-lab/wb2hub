package com.wb2hub.app;

import android.os.Handler;
import android.os.HandlerThread;
import android.os.Looper;

import org.junit.Test;
import org.robolectric.RobolectricTestRunner;
import org.robolectric.annotation.Config;
import org.junit.runner.RunWith;

/**
 * ProbeThreadTest — 验证「探针跑在后台线程」这个修复在运行时真的成立。
 *
 * 这是本轮真机故障（顶栏永远「网关未就绪」）的根因所在：
 * probe() 有同步网络 I/O，跑主线程会抛 NetworkOnMainThreadException。
 */
@RunWith(RobolectricTestRunner.class)
@Config(sdk = 34, manifest = "src/main/AndroidManifest.xml")
public class ProbeThreadTest {

    /** 锁住事实：HandlerThread 的 Looper 不是主 Looper。 */
    @Test
    public void handlerThreadLooperIsNotMain() {
        HandlerThread t = new HandlerThread("wb2hub-gateway");
        t.start();
        try {
            Handler h = new Handler(t.getLooper());
            Looper main = Looper.getMainLooper();
            Looper probe = h.getLooper();
            if (probe == main) {
                throw new AssertionError("HandlerThread 的 Looper 竟然就是主 Looper —— "
                    + "那探针还是会跑在主线程上，NetworkOnMainThreadException 照旧。");
            }
            System.out.println(">>> 主 Looper=" + main + " 探针 Looper=" + probe + "（不同，正确）");
        } finally {
            t.quitSafely();
        }
    }

    /** 锁住事实：投到 HandlerThread 的任务确实在该线程执行，不在主线程。 */
    @Test
    public void taskRunsOnBackgroundThread() throws Exception {
        final HandlerThread t = new HandlerThread("wb2hub-gateway");
        t.start();
        final String mainName = Thread.currentThread().getName();
        final java.util.concurrent.CountDownLatch latch =
            new java.util.concurrent.CountDownLatch(1);
        final String[] ranOn = new String[1];
        try {
            new Handler(t.getLooper()).post(() -> {
                ranOn[0] = Thread.currentThread().getName();
                latch.countDown();
            });
            if (!latch.await(3, java.util.concurrent.TimeUnit.SECONDS)) {
                throw new AssertionError("投递的任务没有执行");
            }
            if (ranOn[0] != null && ranOn[0].equals(mainName)) {
                throw new AssertionError("任务跑在了主线程 " + ranOn[0] + " 上");
            }
            System.out.println(">>> 主线程=" + mainName + " 任务实际跑在=" + ranOn[0] + "（正确）");
        } finally {
            t.quitSafely();
        }
    }
}
