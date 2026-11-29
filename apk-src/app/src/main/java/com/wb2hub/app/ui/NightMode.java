// NightMode.java — 明/暗主题开关（2.78）。
//
// ── 为什么需要这个类（而不是改系统主题）────────────────────────────────────
//
// 本工程 UI **全部由代码构建**：颜色是在**构建时**读进 TextView / Paint 的，
// 不像 XML 布局 + 主题那样能在系统换 uiMode 时自动重解析。所以"夜间"只能：
//   1. 把调色板从"编译期常量"改成**运行时查表**（见 Design.pick / Design.onDark）；
//   2. 落盘用户选择；
//   3. 切换后**重建页面视图**（旧视图还持着旧颜色，重绘也救不回来）。
//
// ── 关键约束（改这里之前先读）────────────────────────────────────────────
//
//   ★ `Design.applyPalette()` 必须在**构建任何 UI 之前**调用。因为 Design 的
//     常量（如 Design.TEXT_PRIMARY()）取值发生在**调用 getter 的那一刻**；如果
//     视图已经建好才切开关，那些视图里存的仍是旧值 —— 这就是为什么要重建页面。
//
//   ★ 首次启动时也要调一次（在 MainActivity.onCreate 里，setContentView 之前），
//     否则用户上次选了夜间、这次启动仍是亮色，直到他去抽屉里切一下。
package com.wb2hub.app.ui;

import android.content.Context;
import android.content.SharedPreferences;

public final class NightMode {
    private NightMode() {}

    private static final String PREFS = "wb2hub_theme";
    private static final String KEY_DARK = "dark";

    /** isOn 当前是否为夜间（读落盘偏好）。 */
    public static boolean isOn(Context c) {
        return prefs(c).getBoolean(KEY_DARK, false);
    }

    /** setOn 落盘偏好（**不**改调色板，改调色板用 apply()）。 */
    public static void setOn(Context c, boolean dark) {
        prefs(c).edit().putBoolean(KEY_DARK, dark).apply();
    }

    /**
     * apply 把落盘偏好应用到调色板开关（构建 UI 之前调用）。
     *
     * @return 应用后的值（true=暗），便于调用方判断是否需要重建界面。
     */
    public static boolean apply(Context c) {
        boolean dark = isOn(c);
        Design.onDark = dark;
        return dark;
    }

    /** toggleOn 落盘 + 应用一步到位（供调用方省一次读盘）。 */
    public static void toggleOn(Context c, boolean dark) {
        setOn(c, dark);
        Design.onDark = dark;
    }

    private static SharedPreferences prefs(Context c) {
        return c.getSharedPreferences(PREFS, Context.MODE_PRIVATE);
    }
}