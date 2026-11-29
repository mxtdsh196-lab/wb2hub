// AdvancedSettingsPage.java — 「高级设置」独立页（2.69）。
//
// 为什么单开一页：设置页原有 10 张卡，滚动很长，日常要动的「网关 / 保活 / 密钥」
//得和「登录浏览器 /模型轮转 /外观背景」这类低频项抢视线。搬进抽屉
// 的独立页后，设置页只剩三张卡 + 一个跳转入口。
//
// ★ 实现要点（为什么不把这段内容**重写**在本类里）：
//   高级项的构建与"随数据刷新"逻辑（遮罩档位重着色、轮转摘要、frp 状态、
//   列表）全都依赖 SettingsPage 的字段与回调。在这里重建一套 = 把
//   同一套逻辑写两遍，日后接口字段一改必漏一处。故让 SettingsPage 亲自构建
//   这段视图（settingsPage.buildAdvanced），本类只当"宿主"。
//
//   唯一风险是"同一批子视图被两棵树引用"：规避方式是**任一时刻只有一个父级**——
//   SettingsPage.build 构建完就把它从自己的树里摘下（见 attachAdvancedTo 注释），
//   本页接管后设置页那侧不再持有它。
package com.wb2hub.app.ui;

import android.content.Context;
import android.view.View;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;

import com.wb2hub.app.MainActivity;
import com.wb2hub.app.net.GatewayApi;

public class AdvancedSettingsPage extends Page {

    @SuppressWarnings("unused")
    private final GatewayApi api;
    private final SettingsPage owner;

    public AdvancedSettingsPage(MainActivity host, GatewayApi api, SettingsPage owner) {
        super(host);
        this.api = api;
        this.owner = owner;
    }

    @Override
    public String title() { return "高级设置"; }

    @Override
    protected View build(Context c) {
        LinearLayout col = Ui.column(c);
        int p = Ui.dp(c, Design.PAD_PAGE);
        col.setPadding(p, p, p, Ui.dp(c, 26f));

        TextView tip = Ui.micro(c, "以下都是低频或影响面较大的选项（登录浏览器 / 模型轮转 / "
            + "外观背景）。日常要改的「网关 /保活 /密钥」在「设置」页。");
        tip.setLineSpacing(Ui.dp(c, 3f), 1f);
        col.addView(tip);
        col.addView(Ui.gap(c, Design.GAP));

        // 把高级内容从设置页接管过来（设置页已在构建时把它摘下，不会有两个父级）。
        owner.attachAdvancedTo(col);

        ScrollView sv = new ScrollView(c);
        sv.setClipToPadding(false);
        sv.addView(col);
        return sv;
    }

    @Override
    public void onEnter() {
        // MainActivity.switchTo 先取 view() 再 onEnter()，此处的 view() 是兜底，
        // 保证首次进入时视图已构建（attachAdvancedTo 已执行）。
        view();
        owner.refreshAdvanced();
    }
}
