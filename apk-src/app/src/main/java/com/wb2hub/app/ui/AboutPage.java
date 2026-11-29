// AboutPage.java — 「介绍」页（2.77）。
//
// 为什么单开一页：介绍（应用定位/能力/上游域/接入方式/FAQ）此前挂在设置页底部，
// 而设置页是"运维面板"，介绍是"给第一次用的人看的" —— 两者受众与阅读时机完全不同
// （用户明确要求把它提出来、做成底栏可见的主项）。
//
// ★ 与 AdvancedSettingsPage 同构：内容仍由 SettingsPage 构建（aboutCard /
//   showReadme / checkVersion 都在那边，且用到 api/端口的字段），本页只当宿主。
//   这样告一段落不必把那段文案与 FAQ 复制一份、日后改一处漏一处。
//   attachAboutTo() 挂载前会把内容从旧父级摘掉，保证任一时刻只有一个父级。
package com.wb2hub.app.ui;

import android.content.Context;
import android.view.View;
import android.widget.LinearLayout;
import android.widget.ScrollView;

import com.wb2hub.app.MainActivity;
import com.wb2hub.app.net.GatewayApi;

public class AboutPage extends Page {

    private final SettingsPage owner;

    public AboutPage(MainActivity host, GatewayApi api, SettingsPage owner) {
        super(host);
        this.owner = owner;
    }

    @Override
    public String title() { return "介绍"; }

    @Override
    protected View build(Context c) {
        LinearLayout col = Ui.column(c);
        int p = Ui.dp(c, Design.PAD_PAGE);
        col.setPadding(p, p, p, Ui.dp(c, 26f));

        // 介绍内容（由 SettingsPage 构建并移交）。
        owner.attachAboutTo(col);

        ScrollView sv = new ScrollView(c);
        sv.setClipToPadding(false);
        sv.addView(col);
        return sv;
    }

    @Override
    public void onEnter() {
        // 兜底：确保视图已构建（attachAboutTo 已执行）。
        view();
        // 介绍里的"版本/端口"随网关状态变化，进入时刷一次（与旧设置页 onEnter 同源）。
        owner.refreshAbout();
    }
}
