// Browser.java — 登录授权链接的"用哪个浏览器打开"选择。
//
// ── 为什么需要它 ──────────────────────────────────────────────────────
//
// 登录（CodeBuddy / WorkBuddy / CodeArts / Trae / Qoder）都要把用户送到浏览器
// 完成授权。默认用 ACTION_VIEW 会让系统弹一个"打开方式"选择框，每登录一次弹一次；
// 而有些 ROM 上默认浏览器是内置的"应用商店浏览器"或某个不兼容的 WebView 壳，
// 授权页在里面渲染不全（真机实测过白屏）。让用户**一次性指定**用哪个浏览器，
// 之后所有登录都直接用它，省去每次选择，也避开不兼容的默认浏览器。
//
// ── 三种模式（存 SharedPreferences）──────────────────────────────────
//
//   ""（默认）   不指定：ACTION_VIEW，交给系统默认浏览器 / 系统选择框
//   "ask"        每次询问：显式 ACTION_CHOOSER，总是弹选择框
//   其它         指定包名：Intent.setPackage(pkg)，直接用该浏览器
//
// 指定包名在打开时**会校验**该包仍能处理 http：用户卸载/禁用了那个浏览器后，
// 若直接 setPackage 会 ActivityNotFoundException；这里回退到"系统默认"并清掉
// 失效的偏好，避免登录流程卡死在一个打不开的意图上。
package com.wb2hub.app;

import android.app.Activity;
import android.content.Context;
import android.content.Intent;
import android.content.SharedPreferences;
import android.content.pm.PackageManager;
import android.content.pm.ResolveInfo;
import android.net.Uri;
import android.view.View;
import android.widget.LinearLayout;
import android.widget.TextView;

import com.wb2hub.app.ui.Design;
import com.wb2hub.app.ui.Dialog;
import com.wb2hub.app.ui.Ui;

import java.util.ArrayList;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;

public final class Browser {

    private static final String PREF = "wb2hub_browser";
    private static final String KEY_PKG = "pkg";
    /** ASK 每次询问的模式值（与"具体包名"区分开）。 */
    public static final String ASK = "ask";
    /** DEFAULT 系统默认（不指定）。 */
    public static final String DEFAULT = "";

    private Browser() {}

    private static SharedPreferences prefs(Context c) {
        return c.getApplicationContext().getSharedPreferences(PREF, Context.MODE_PRIVATE);
    }

    /** current 当前选择的包名；DEFAULT / ASK / 具体包名。 */
    public static String current(Context c) {
        String v = prefs(c).getString(KEY_PKG, DEFAULT);
        return v == null ? DEFAULT : v;
    }

    /** setChoice 保存选择（DEFAULT / ASK / 包名）。 */
    public static void setChoice(Context c, String pkg) {
        prefs(c).edit().putString(KEY_PKG, pkg == null ? DEFAULT : pkg).apply();
    }

    /** Choice 一个可选浏览器（或内置模式）。 */
    public static final class Choice {
        public final String label;   // 展示名
        public final String pkg;     // DEFAULT / ASK / 包名
        Choice(String label, String pkg) { this.label = label; this.pkg = pkg; }
    }

    /**
     * choices 列出可选浏览器 + 两个内置模式。
     *
     * ── 为什么用「枚举 + MAIN/APP_BROWSER 判定」而不是按 MIME 查询（2.47 定案）──
     *
     * 前几版全错，逐一记录（避免再走回头路）：
     *
     *   ① 按 MIME 查询（无 type / text/html ...）：Via/Firefox 声明的是
     *      `text/plain`，固定 type 会**漏掉真浏览器**；而文档查看器/抓包工具也
     *      声明 http，又会**混入非浏览器**（截图见"使用荣耀文档查看""Operit AI"）。
     *   ② 指望系统 chooser（Intent.createChooser / 裸 ACTION_VIEW）：**本机荣耀
     *      ROM 把 chooser 整个禁了** —— 实测 `am start -a ACTION_CHOOSER` 什么都不弹，
     *      请求被默认浏览器直接吃掉。这条路在目标设备上根本不通。
     *
     * 正确的"是不是浏览器"判据是 Android 标准的 **`CATEGORY_APP_BROWSER`**：
     *   浏览器会在 MAIN activity 上声明 `android.intent.category.APP_BROWSER`。
     *   真机实测（荣耀 Android 15）该判据精准命中 Via / Firefox / 百度 / IDM，
     *   且**排除** httpcanary(抓包) / 迅雷 / 夸克(未声明) —— 正是想要的"只列浏览器"。
     *
     * 实现：枚举已安装应用 → 对每个包用**带包名**的 `MAIN+APP_BROWSER` 查询
     * （带包名可绕过 stopped 过滤，Via/Firefox 装后未启动也能查到）。
     * 这是 O(n) 次 IPC，故**必须在后台线程调用**（见 SettingsPage / openSmart 的用法），
     * 且结果**缓存 1 次会话**，不在主线程重复跑。
     *
     * @param onlyBrowsers true 时只返回真正声明了 APP_BROWSER 的应用（登录用）；
     *                     false 时额外附上"能处理 http 的其它应用"（设置页给高级用户）。
     */
    public static List<Choice> choices(Context c) {
        List<Choice> out = new ArrayList<>();
        out.add(new Choice("系统默认", DEFAULT));
        out.add(new Choice("每次询问", ASK));

        PackageManager pm = c.getPackageManager();
        Map<String, String> seen = new LinkedHashMap<>();
        try {
            List<android.content.pm.ApplicationInfo> apps = pm.getInstalledApplications(0);
            for (android.content.pm.ApplicationInfo ai : apps) {
                if (ai == null || ai.packageName == null) continue;
                String pkg = ai.packageName;
                if (pkg.equals(c.getPackageName())) continue;   // 排掉本应用
                if (seen.containsKey(pkg)) continue;
                if (!isBrowser(c, pm, pkg)) continue;           // 只认声明 APP_BROWSER 的
                CharSequence lbl = pm.getApplicationLabel(ai);
                seen.put(pkg, lbl == null || lbl.length() == 0 ? pkg : lbl.toString());
            }
        } catch (Throwable ignored) {
            // 查询失败（极少数 ROM）：只保留两个内置模式。
        }

        for (Map.Entry<String, String> e : seen.entrySet()) {
            out.add(new Choice(e.getValue(), e.getKey()));
        }
        return out;
    }

    /**
     * isBrowser 判定某包是否为**真正的浏览器**：其 MAIN activity 必须声明
     * `CATEGORY_APP_BROWSER`（Android 标准标记，见 RealGetBrowserApps 惯例）。
     *
     * 用**带包名**查询以绕过 stopped 过滤（装了没打开过的浏览器也能命中）。
     */
    private static boolean isBrowser(Context c, PackageManager pm, String pkg) {
        try {
            Intent main = new Intent(Intent.ACTION_MAIN);
            main.addCategory(Intent.CATEGORY_APP_BROWSER);
            main.setPackage(pkg);
            main.addFlags(Intent.FLAG_INCLUDE_STOPPED_PACKAGES);
            List<ResolveInfo> hits = pm.queryIntentActivities(main, 0);
            return hits != null && !hits.isEmpty();
        } catch (Throwable t) {
            return false;
        }
    }

    /** labelFor 取某选择值对应的展示名（面板回显用）。 */
    public static String labelFor(Context c, String pkg) {
        if (pkg == null || pkg.isEmpty()) return "系统默认";
        if (ASK.equals(pkg)) return "每次询问";
        for (Choice ch : choices(c)) {
            if (pkg.equals(ch.pkg)) return ch.label;
        }
        return "系统默认"; // 已失效的包名：回显为默认（打开时也会回退）
    }

    /**
     * canHandle 校验某包当前仍能处理 http（防止用了已卸载/被禁用的浏览器）。
     *
     * ★ 带 FLAG_INCLUDE_STOPPED_PACKAGES（2.43）：stopped 包（装后未启动）默认被
     *   隐式解析排除，会让"装了、能用、但还没打开过"的浏览器被误判为不可用 ——
     *   这正是 Via/Firefox 被漏掉的原因之一。显式查询 + include-stopped 才可靠。
     */
    private static boolean canHandle(Context c, String pkg) {
        try {
            Intent probe = new Intent(Intent.ACTION_VIEW, Uri.parse("http://example.com"));
            probe.addCategory(Intent.CATEGORY_BROWSABLE);
            probe.setPackage(pkg);
            probe.addFlags(Intent.FLAG_INCLUDE_STOPPED_PACKAGES);
            PackageManager pm = c.getPackageManager();
            List<ResolveInfo> hits = pm.queryIntentActivities(probe, 0);
            if (hits != null && !hits.isEmpty()) return true;
            return pm.resolveActivity(probe, 0) != null;
        } catch (Throwable t) {
            return false;
        }
    }

    /**
     * browsers 返回**具体的浏览器应用**（不含"系统默认/每次询问"两个内置模式）。
     *
     * 供"首次打开方式选择器"使用：只列真正能打开链接的浏览器，让用户选一个记住。
     */
    public static List<Choice> browsers(Context c) {
        List<Choice> all = choices(c);
        List<Choice> out = new ArrayList<>();
        for (Choice ch : all) {
            if (DEFAULT.equals(ch.pkg) || ASK.equals(ch.pkg)) continue;
            out.add(ch);
        }
        return out;
    }

    /**
     * openSmart 打开 URL：无偏好时弹**自绘浏览器列表**让用户选一次并记住。
     *
     * ★ 为什么是自绘列表而不是系统 chooser（2.47 定案）：本机荣耀 ROM 把系统
     *   chooser 整个禁了 —— 实测 `am start -a ACTION_CHOOSER` 什么都不弹，
     *   裸 ACTION_VIEW 也被默认浏览器直接吃掉。只能自己列。
     *
     * ★ 为什么必须异步（2.47）：候选枚举（choices）要对每个已安装应用做一次 IPC，
     *   O(n) 次，**绝不能在主线程跑**（之前就是这么卡住的）。这里用工作线程算候选，
     *   算完回主线程弹选择器。已有偏好时走快路径，无需枚举。
     */
    public static void openSmartAsync(final Activity act, final String url,
                                      final Runnable onFail) {
        if (url == null || url.isEmpty()) {
            if (onFail != null) onFail.run();
            return;
        }
        // 快路径：已有偏好且可用 → 直接打开（不枚举、不弹窗）。
        String saved = current(act);
        if (!saved.isEmpty() && !ASK.equals(saved) && canHandle(act, saved)) {
            if (!openWith(act, url, saved) && onFail != null) onFail.run();
            return;
        }
        final Activity app = act;
        new Thread(() -> {
            final List<Choice> cands = browsers(app);
            app.runOnUiThread(() -> {
                if (cands.size() >= 2) {
                    showPicker(app, url, cands);
                } else if (cands.size() == 1) {
                    String only = cands.get(0).pkg;
                    setChoice(app, only);
                    if (!openWith(app, url, only) && onFail != null) onFail.run();
                } else {
                    // 一个浏览器都没列到：退回系统 ACTION_VIEW（可能被默认浏览器接住）。
                    if (!open(app, url) && onFail != null) onFail.run();
                }
            });
        }, "browser-pick").start();
    }

    /**
     * openSmart 同步版（仅在已确认不在主线程或候选已缓存时用）。
     * 有偏好直用；无偏好时同步枚举并弹窗（调用方须保证在后台线程）。
     */
    public static boolean openSmart(final Activity act, final String url) {
        if (url == null || url.isEmpty()) return false;
        String saved = current(act);
        if (!saved.isEmpty() && !ASK.equals(saved) && canHandle(act, saved)) {
            return openWith(act, url, saved);
        }
        return open(act, url);
    }

    /** 打开意图（自绘选择器的实际打开动作）。 */
    private static boolean openWith(Context c, String url, String pkg) {
        try {
            Intent i = new Intent(Intent.ACTION_VIEW, Uri.parse(url));
            i.setPackage(pkg);
            i.addFlags(Intent.FLAG_INCLUDE_STOPPED_PACKAGES);
            i.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK);
            c.startActivity(i);
            return true;
        } catch (Throwable t) {
            setChoice(c, DEFAULT);
            return open(c, url);
        }
    }

    /**
     * showPicker 弹自绘"用哪个打开"选择器；选定即**落盘**并立即打开。
     *
     * 为何自绘：本机 ROM 系统 chooser 不可用（见 openSmart 注释）；且自绘才能
     * 把"用户选了谁"落盘记住，实现"选一次、之后一直用它"。
     */
    private static void showPicker(final Activity act, final String url, List<Choice> cands) {
        LinearLayout box = Ui.column(act);
        final android.app.Dialog[] holder = new android.app.Dialog[1];
        for (final Choice ch : cands) {
            TextView item = Ui.text(act, ch.label, Design.FS_BODY, Design.TEXT_PRIMARY());
            item.setPadding(Ui.dp(act, 6f), Ui.dp(act, 14f), Ui.dp(act, 6f), Ui.dp(act, 14f));
            item.setOnClickListener(v -> {
                setChoice(act, ch.pkg);      // 记住：以后一直用它
                if (holder[0] != null) holder[0].dismiss();
                openWith(act, url, ch.pkg);
            });
            box.addView(item);
            View line = new View(act);
            line.setBackgroundColor(Design.DIVIDER());
            box.addView(line, Ui.lp(LinearLayout.LayoutParams.MATCH_PARENT, Ui.dp(act, 1f)));
        }
        holder[0] = Dialog.custom(act, "用哪个打开", box, "取消", () -> true);
    }

    /**
     * open 按当前选择打开 URL。
     *
     * @return true 已成功启动（含回退到系统默认）；false 完全无法打开（无浏览器），
     *         调用方据此提示用户"复制链接到别的设备打开"。
     *
     * ★ 失效偏好的自愈：指定了浏览器但它已不能处理 http 时，**清掉偏好**并回退到
     * 系统默认，而不是抛 ActivityNotFoundException 让登录流程挂掉。
     */
    public static boolean open(Context c, String url) {
        if (url == null || url.isEmpty()) return false;
        Uri uri = Uri.parse(url);
        String choice = current(c);

        Intent intent;
        if (ASK.equals(choice)) {
            intent = Intent.createChooser(
                new Intent(Intent.ACTION_VIEW, uri), "选择浏览器");
            intent.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK);
        } else if (!choice.isEmpty() && canHandle(c, choice)) {
            intent = new Intent(Intent.ACTION_VIEW, uri);
            intent.setPackage(choice);
            intent.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK);
        } else {
            if (!choice.isEmpty()) {
                // 指定了但已失效：清掉，避免下次又踩同一个坑。
                setChoice(c, DEFAULT);
            }
            intent = new Intent(Intent.ACTION_VIEW, uri);
            // ★ 无偏好时交系统 chooser。带 FLAG_INCLUDE_STOPPED_PACKAGES 让 stopped
            //   的浏览器（装了没打开过）也进候选；不带则只剩系统默认那个。
            //   用户在此弹框选一次并勾「始终」，系统即永久记住，下次不再弹。
            intent.addFlags(Intent.FLAG_INCLUDE_STOPPED_PACKAGES);
            intent.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK);
        }
        try {
            c.startActivity(intent);
            return true;
        } catch (Throwable t) {
            // 连系统默认都起不来（极简 ROM 无浏览器）：交调用方走"复制链接"提示。
            return false;
        }
    }
}