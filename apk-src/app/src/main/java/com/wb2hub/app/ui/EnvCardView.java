// EnvCardView.java — 环境配置卡片（局域网/公网地址 + 密钥 + 一键复制）。
//
// 手机做反代的核心交付物是"一条别人能用的地址"。本卡片把这组信息（base URL、
// API key、端口、局域网 IP 列表）收在一张卡里，并给每个字段一个复制按钮——
// 用户在电脑上配客户端时，最痛的是手抄密钥。
package com.wb2hub.app.ui;

import android.content.ClipData;
import android.content.ClipboardManager;
import android.content.Context;
import android.view.Gravity;
import android.widget.LinearLayout;
import android.widget.TextView;
import android.widget.Toast;

import java.util.List;

public class EnvCardView extends LinearLayout {

    private final TextView baseUrlView;
    private final TextView keyView;
    private final TextView lanView;
    private final TextView hintView;

    public EnvCardView(Context c) {
        super(c);
        setOrientation(VERTICAL);
        setBackground(Ui.glass(c));
        setPadding(Ui.dp(c, Design.PAD_CARD), Ui.dp(c, Design.PAD_CARD),
            Ui.dp(c, Design.PAD_CARD), Ui.dp(c, Design.PAD_CARD));
        // 2.69：不设 elevation（系统阴影在圆角外侧糊灰，见 Ui.card 注释）。

        LinearLayout head = Ui.row(c);
        TextView title = Ui.heading(c, "接入地址");
        head.addView(title);
        head.addView(Ui.spacer(c));
        head.addView(Ui.badge(c, "局域网", Design.INFO()));
        addView(head);

        hintView = Ui.micro(c, "");
        hintView.setPadding(0, Ui.dp(c, 6f), 0, Ui.dp(c, 10f));
        addView(hintView);

        // 注意：field() 内部已经把「标签 + 值」的容器 addView 进本卡片了，
        // 这里**绝对不能再 addView 它的返回值** —— 返回的是值 TextView，
        // 其父容器是 field() 内部的 box，重复 addView 会抛
        // "The specified child already has a parent"（启动即闪退）。
        baseUrlView = field(c, "服务地址");
        addView(Ui.gap(c, 8f));

        keyView = field(c, "API Key");
        addView(Ui.gap(c, 8f));

        lanView = field(c, "可选地址");
    }

    /** field 生成「标签 + 可点复制的值」一行。 */
    private TextView field(Context c, String label) {
        LinearLayout box = Ui.column(c);
        TextView lb = Ui.micro(c, label);
        box.addView(lb);

        TextView v = Ui.body(c, "—");
        v.setTypeface(android.graphics.Typeface.MONOSPACE);
        v.setTextSize(Design.FS_SMALL);
        v.setTextColor(Design.TEXT_PRIMARY());
        v.setBackground(Ui.solid(Design.FIELD_BG(), 12f, c));
        v.setPadding(Ui.dp(c, 12f), Ui.dp(c, 10f), Ui.dp(c, 12f), Ui.dp(c, 10f));
        v.setGravity(Gravity.CENTER_VERTICAL);
        v.setOnClickListener(x -> copy(v.getText().toString()));
        box.addView(v);

        // label 与值打包成一个字段容器加进卡片；复制热区绑在值上（点值即复制），
        // 不额外放按钮，减少视觉噪声。整行提示"点击复制"便于无障碍读出。
        v.setContentDescription(label + "，点击复制");
        addView(box);
        return v;
    }

    /**
     * set 填充数据。
     *
     * @param baseUrl   主推地址（局域网 IPv4 + 端口）
     * @param apiKey    已掩码或完整密钥（面板展示用掩码，复制用完整值见 setKeyRaw）
     * @param lanIps    其余可用局域网地址
     * @param listening 网关是否在监听 0.0.0.0（否则局域网不可达，需提示改配置）
     */
    public void set(String baseUrl, String apiKey, List<String> lanIps, boolean listening) {
        baseUrlView.setText(baseUrl == null || baseUrl.isEmpty() ? "—" : baseUrl);
        keyView.setText(apiKey == null || apiKey.isEmpty() ? "—" : apiKey);

        if (lanIps == null || lanIps.isEmpty()) {
            lanView.setText("—");
        } else if (lanIps.size() == 1) {
            lanView.setText(lanIps.get(0));
        } else {
            StringBuilder b = new StringBuilder();
            for (int i = 0; i < lanIps.size() && i < 3; i++) {
                if (i > 0) b.append("  ·  ");
                b.append(lanIps.get(i));
            }
            lanView.setText(b.toString());
        }

        if (!listening) {
            hintView.setText("网关当前只监听 127.0.0.1，其他设备无法接入；"
                + "到「设置 → 监听地址」改为 0.0.0.0:7863 后重启网关。");
            hintView.setTextColor(Design.WARN());
        } else {
            hintView.setText("同一 WiFi 下的电脑/平板可直接使用上面的地址调用，无需安装任何东西。");
            hintView.setTextColor(Design.TEXT_TERTIARY());
        }
    }

    private void copy(String text) {
        if (text == null || text.isEmpty() || "—".equals(text)) return;
        Context c = getContext();
        ClipboardManager cm = (ClipboardManager) c.getSystemService(Context.CLIPBOARD_SERVICE);
        if (cm == null) return;
        cm.setPrimaryClip(ClipData.newPlainText("wb2hub", text));
        Toast.makeText(c, "已复制：" + abbreviate(text), Toast.LENGTH_SHORT).show();
    }

    private static String abbreviate(String s) {
        return s.length() > 32 ? s.substring(0, 32) + "…" : s;
    }
}
