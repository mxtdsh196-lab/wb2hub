package com.wb2hub.app;

import android.accessibilityservice.AccessibilityService;
import android.content.Intent;
import android.util.Log;
import android.view.accessibility.AccessibilityEvent;

/**
 * WbAccessibilityService ——纯保活用的无障碍服务：不读屏、不拦截、不注入。
 *
 * ── 为什么需要它（4.0）──────────────────────────────────────────────
 *
 * 进程被系统回收这件事，代码侧已经试过并且用尽的手段：
 *
 *   START_STICKY / onTaskRemoved重启 / bindService常驻 / WakeLock
 *   → 全部只在"进程还活着"时有效。
 *
 * 实测（dumpsys activity processes）：
 *
 *   面板在前台 oom_adj≈0；退后台 adj≈200（cached）；带前台 Activity 时 0
 *   isFreezeExempt=false → 随时可能被 App Freezer 冻住
 *
 * 而**无障碍服务**是 system_server 用 bind 连接的：
 *
 *   1) 进程 importance 提到 bound 档（不再是 cached 200）
 *   2) 豁免 App Freezer（不会被冻住，goroutine 不会停摆）
 *   3) 进程被杀后系统会**自动重新绑定**（等于系统级看门狗）
 *
 * 这正是"李跳跳"这类软件长期不被清的机制——不是黑科技，是系统给的绑定关系。
 *
 * ── 隐私边界（必须诚实）────────────────────────────────────────────
 *
 * canRetrieveWindowContent=false，且本类不调用 getRootInActiveWindow()/
 * getWindows()，也不读任何节点文本。onAccessibilityEvent 是**空实现**：
 * 我们只要那条 bind 连接，不碰屏幕内容。
 *
 * 用户在 设置→无障碍 里开启后才会生效；关闭即恢复普通后台进程。
 */
public class WbAccessibilityService extends AccessibilityService {

    private static final String TAG = "WB2HubKeep";

    /** 连接建立：系统已持有绑定，此时进程优先级应已提升。 */
    @Override
    protected void onServiceConnected() {
        super.onServiceConnected();
        Log.i(TAG, "a11y connected：系统已持有绑定（进程优先级提升，且豁免 App Freezer）");
    }

    /** 空实现：不读事件、不读节点。 */
    @Override
    public void onAccessibilityEvent(AccessibilityEvent event) {
        // 故意留空：本服务只为拿到系统绑定，不消费任何无障碍事件。
    }

    @Override
    public void onInterrupt() {
        // 系统要求实现，无需处理。
    }

    /** 被系统解绑（用户关闭服务/系统回收）：留一条日志便于排障。 */
    @Override
    public boolean onUnbind(Intent intent) {
        Log.i(TAG, "a11y unbound：系统已释绑（进程将回到普通后台优先级）");
        return super.onUnbind(intent);
    }
}