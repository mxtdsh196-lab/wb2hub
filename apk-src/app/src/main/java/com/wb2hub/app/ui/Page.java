// Page.java — 页面基类。
//
// 五个页面共享同一套生命周期约定，抽成基类避免每页重复：
//
//   onCreateView  构建视图树（只跑一次）
//   onEnter       页面变为可见（首次 + 每次切回）：起轮询 / 拉数据
//   onLeave       页面不可见：停轮询（省电，且避免后台刷 UI）
//
// 轮询用 handler 自建循环而非基类统一管理：各页轮询周期与"要不要轮询"差异很大
// （总览 3s、日志 2s、设置不轮询），统一调度器反而要写一堆条件。
// 基类只提供 post/stop 两个原语与"离开即停"的保证。
package com.wb2hub.app.ui;

import android.app.Activity;
import android.content.Context;
import android.os.Handler;
import android.os.Looper;
import android.view.View;

public abstract class Page {

    protected final Activity host;
    protected final Handler handler = new Handler(Looper.getMainLooper());
    protected final Context ctx;
    private View root;

    protected Page(Activity host) {
        this.host = host;
        this.ctx = host;
    }

    /** title 顶部标题栏文字。 */
    public abstract String title();

    /** build 构建页面视图（可能被多次调用，需幂等：每次都返回同一实例）。 */
    protected abstract View build(Context c);

    /** onEnter 页面进入前台（拉数据 / 起轮询）。 */
    public void onEnter() {}

    /** onLeave 页面离开前台（停轮询）。 */
    public void onLeave() {}

    /** onBack 返回键处理；返回 true 表示已消费。 */
    public boolean onBack() { return false; }

    /** view 取页面根视图（首次访问时构建）。 */
    public final View view() {
        if (root == null) {
            root = build(ctx);
        }
        return root;
    }

    // ── 轮询原语 ────────────────────────────────────────────────────────────

    /** post 投递到主线程。 */
    protected void post(Runnable r) {
        handler.post(r);
    }

    /** tick 安排一次延迟执行（用于自建轮询循环）。 */
    protected void tick(Runnable r, long delayMs) {
        handler.postDelayed(r, delayMs);
    }

    /** stopAll 清掉本页所有待执行回调（onLeave 时调用）。 */
    protected void stopAll() {
        handler.removeCallbacksAndMessages(null);
    }

    /** toast 轻提示。 */
    protected void toast(String s) {
        Dialog.toast(ctx, s);
    }
}
