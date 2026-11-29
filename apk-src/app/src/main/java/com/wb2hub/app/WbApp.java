// WbApp.java — 应用级 Application：持有 GatewayService 的常驻绑定。
//
// ★ 为什么需要这个类（3.39 新建）：
//
// 目标是让进程「有活跃客户端」。Android 的行为是：
//
//   dumpsys activity services 里 bindings=空  → 系统认为没人要这个服务 →
//   进程可被降到 PROCESS_STATE_CACHED_EMPTY，内存紧张时优先换出/杀掉。
//
// 实测（荣耀 MagicOS，dumpsys activity processes 的 Proc #0 行）：
//
//   面板在前台（Activity 绑着服务）     → oom_adj = 50
//   面板退后台（MainActivity onPause 解绑）→ oom_adj = 200
//
// 200 比 50 更危险，而本应用就是**常驻网关**：用户装它就是为了 API 一直可用，
// 面板退到后台并不等于用户不用了。所以「绑定」应当跟随**进程**生命周期，
// 而不是**界面**生命周期 —— 这正是 Application 该承担的角色。
//
// 之前 MainActivity 在 onPause/onDestroy 解绑，本类与之共存不冲突：
// Activity 的连接用于它自己的强类型交互；本类的连接只为一个目的——让系统
// 始终认为有客户端持有服务（Application 活多久，这条连接就活多久）。
//
// 注意：不解绑是本类的**设计目标**，不是遗漏。不要在这里补 unbindService。
package com.wb2hub.app;

import android.app.Application;
import android.content.ComponentName;
import android.content.Context;
import android.content.Intent;
import android.content.ServiceConnection;
import android.os.Build;
import android.os.IBinder;
import android.util.Log;

public class WbApp extends Application {

    // TAG 用 WB2HubKeep 而不是 WB2Hub：后者被 Go 网关进程大量占用
    // （每条请求日志都是 Log.i("WB2Hub", ...)），混在一起会让本类的
    // 绑定状态日志在 logcat 里根本看不见——排查时白等。
    private static final String TAG = "WB2HubKeep";

    /** keepAliveBound 已持有常驻绑定（避免重复 bind）。 */
    private boolean keepAliveBound = false;

    private final ServiceConnection keepAliveConn = new ServiceConnection() {
        @Override
        public void onServiceConnected(ComponentName name, IBinder service) {
            Log.i(TAG, "keep-alive binding established");
        }

        @Override
        public void onServiceDisconnected(ComponentName name) {
            // 服务进程被杀（或重启）时系统回调这里。连接本身会被系统回收，
            // 但进程若还活着应当立刻重绑 —— 否则又会退回「没有客户端」的状态。
            keepAliveBound = false;
            Log.w(TAG, "keep-alive binding lost, rebinding");
            bindKeepAlive();
        }
    };

    @Override
    public void onCreate() {
        super.onCreate();
        // 启动服务并建立常驻绑定。放在 Application.onCreate 而不是某个 Activity，
        // 是为了让「进程一启动就有绑定」，不依赖用户去点开面板。
        bindKeepAlive();
    }

    /**
     * bindKeepAlive 起服务 + 建立常驻绑定。
     *
     * 为什么先 startForegroundService 再 bind：
     *   BIND_AUTO_CREATE 虽然会在服务不存在时创建它，但那样创建出来的服务
     *   不会走 startForeground，Android 8+ 会因「后台服务超时」把它回收。
     *   显式 start 一次让 onStartCommand 执行 → 自己转前台，绑定才是稳定的。
     *
     * 两步都是幂等的：服务已存在时 start 只是又投递一次 onStartCommand
     * （startGateway 内部有存活检查），bind 则复用已有连接。
     */
    private void bindKeepAlive() {
        if (keepAliveBound) return;
        Intent svc = new Intent(this, GatewayService.class);
        try {
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
                startForegroundService(svc);
            } else {
                startService(svc);
            }
        } catch (Throwable t) {
            // 少数 ROM 在后台禁止拉起前台服务（抛 IllegalStateException /
            // ForegroundServiceStartNotAllowedException）。只记日志：
            // 面板打开时 MainActivity 仍会绑，功能不受影响。
            Log.w(TAG, "startForegroundService failed in Application: " + t);
        }
        try {
            keepAliveBound = bindService(svc, keepAliveConn, Context.BIND_AUTO_CREATE);
            Log.i(TAG, "keep-alive bindService -> " + keepAliveBound);
        } catch (Throwable t) {
            keepAliveBound = false;
            Log.w(TAG, "bindService failed in Application: " + t);
        }
    }
}