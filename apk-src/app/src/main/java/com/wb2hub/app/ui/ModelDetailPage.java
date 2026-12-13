// ModelDetailPage.java — 模型参数详情**独立页**（2.80）。
//
// 用户要求："就是点进进入新页面看具体参数"（不是弹层）。
//
// ── 为什么单开一页而不是弹层 ─────────────────────────────────────────────
//   参数有 7 组、二三十行，弹层高度受限（Dialog.custom 封顶 480dp）必然要滚两屏；
//   独立页能用满整屏、可自然滚动/返回，也和其他页共用同一套返回语义。
//
// ── 数据从哪来（不重复请求）──────────────────────────────────────────────
//   模型列表来自 ModelsPage 的 /v1/models（已缓存在 all），健康度来自 /v1/stats
//   （statsByModel）。点卡片时由 ModelsPage 调 MainActivity.prepareModelDetail(m, st)
//   把这条记录暂存，本页在 onEnter 里取。这样：**零额外网络**，且不需要把 Map
//   深拷贝一份（同一引用只读）。
//
//   ★ 这也意味着本页**不能**单独进入（没有选中模型时显示空态并提示回上一页）——
//     这是刻意的：参数只对"某一条模型"有意义。
package com.wb2hub.app.ui;

import android.content.ClipData;
import android.content.ClipboardManager;
import android.content.Context;
import android.view.View;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;

import com.wb2hub.app.MainActivity;
import com.wb2hub.app.net.Json;

import java.util.ArrayList;
import java.util.Arrays;
import java.util.HashSet;
import java.util.List;
import java.util.Map;
import java.util.Set;

public class ModelDetailPage extends Page {

    private final MainActivity main;
    private LinearLayout body;

    public ModelDetailPage(MainActivity host) {
        super(host);
        this.main = host;
    }

    @Override
    public String title() { return "模型参数"; }

    @Override
    protected View build(Context c) {
        LinearLayout col = Ui.column(c);
        int p = Ui.dp(c, Design.PAD_PAGE);
        col.setPadding(p, p, p, Ui.dp(c, 26f));

        body = Ui.column(c);
        col.addView(body);

        ScrollView sv = new ScrollView(c);
        sv.addView(col);
        return sv;
    }

    @Override
    public void onEnter() {
        render();
    }

    @Override
    public void onLeave() { stopAll(); }

    /** render 按当前选中模型重建内容（每次进入都刷，参数可能已随列表更新）。 */
    private void render() {
        if (body == null) return;
        body.removeAllViews();
        Context c = ctx;

        Map<String, Object> m = main.pendingModel();
        Map<String, Object> st = main.pendingModelStats();

        // 空态：没有选中（例如从别处切进来）。给出回退路径而不是空白页。
        if (m == null) {
            body.addView(Ui.text(c, "还没有选择模型。", Design.FS_SMALL, Design.TEXT_SECONDARY()));
            body.addView(Ui.gap(c, Design.GAP));
            TextView back = Ui.text(c, "回到模型广场", Design.FS_MICRO, Design.ACCENT());
            Ui.asGhostButton(c, back);
            back.setOnClickListener(v -> main.openModels());
            LinearLayout row = Ui.row(c);
            row.addView(back);
            body.addView(row);
            return;
        }

        String id = Json.str(m, "id", "");
        String label = modelChipLabel(m, id);

        // ── 头部：名称 + id + 返回 ──
        TextView name = Ui.text(c, label, Design.FS_TITLE, Design.TEXT_PRIMARY());
        name.setTypeface(android.graphics.Typeface.create(
            android.graphics.Typeface.DEFAULT, android.graphics.Typeface.BOLD));
        body.addView(name);
        TextView idv = Ui.text(c, id, Design.FS_MICRO, Design.TEXT_SECONDARY());
        idv.setTextIsSelectable(true);
        idv.setPadding(0, Ui.dp(c, 2f), 0, 0);
        body.addView(idv);

        LinearLayout actions = Ui.row(c);
        actions.setPadding(0, Ui.dp(c, Design.GAP_SM), 0, 0);
        TextView copy = Ui.text(c, "复制 ID", Design.FS_MICRO, Design.ACCENT());
        Ui.asGhostButton(c, copy);
        copy.setOnClickListener(v -> {
            ClipboardManager cm = (ClipboardManager) c.getSystemService(Context.CLIPBOARD_SERVICE);
            if (cm != null) {
                cm.setPrimaryClip(ClipData.newPlainText("wb2hub-model-id", id));
                toast("已复制模型 id：" + id);
            }
        });
        actions.addView(copy);
        actions.addView(Ui.gap(c, Design.GAP_SM));
        TextView back = Ui.text(c, "返回广场", Design.FS_MICRO, Design.TEXT_SECONDARY());
        Ui.asGhostButton(c, back);
        back.setOnClickListener(v -> main.openModels());
        actions.addView(back);
        actions.addView(Ui.spacer(c));
        body.addView(actions);
        body.addView(Ui.gap(c, Design.GAP));

        // ── 分组展示（每组一张卡，避免"一大坨"）──
        String realm = id.contains(":") ? id.substring(0, id.indexOf(':')) : "";
        LinearLayout basic = detailCard(c, "基本");
        addRow(basic, "域", realm.isEmpty() ? "—" : Design.realmLabel(realm));
        addRow(basic, "归属", ownedByLabel(Json.str(m, "owned_by", "")));
        addRow(basic, "厂商", vendorText(Json.str(m, "vendor", "")));
        body.addView(basic);

        LinearLayout spec = detailCard(c, "规格");
        long ctxLen = Json.num(m, "context_length", 0);
        addRow(spec, "上下文", ctxLen > 0 ? ModelFmt.tokens(ctxLen) + "（" + ctxLen + "）" : "—");
        long out = Json.num(m, "max_output_tokens", 0);
        addRow(spec, "最大输出", out > 0 ? ModelFmt.tokens(out) + "（" + out + "）" : "—");
        String rate = ModelFmt.rate(m);
        addRow(spec, "倍率/积分", rate.isEmpty() ? "—" : rate);
        body.addView(spec);

        LinearLayout cap = detailCard(c, "能力");
        addRow(cap, "图片输入", yesNo(Json.bool(m, "supports_images", false)));
        addRow(cap, "推理", yesNo(Json.bool(m, "supports_reasoning", false)));
        // ★3.83：字段名是 supports_tools（后端发的就是它）。
        // 读 supports_tool_call 是个不存在的字段 —— 详情页会一直显示「不支持」。
        addRow(cap, "工具调用", yesNo(
            Json.bool(m, "supports_tools", false) || Json.bool(m, "supports_tool_call", false)));
        body.addView(cap);

        // 路由（仅虚拟路由模型）
        if ("rotate".equals(Json.str(m, "owned_by", ""))) {
            LinearLayout rt = detailCard(c, "路由");
            addRow(rt, "策略", ModelFmt.strategy(Json.str(m, "rotate_strategy", "")));
            Object v = m.get("rotate_models");
            if (v instanceof List) {
                StringBuilder b = new StringBuilder();
                for (Object o : (List<?>) v) {
                    if (b.length() > 0) b.append('\n');
                    b.append("· ").append(String.valueOf(o));
                }
                addRow(rt, "候选模型", b.toString());
            }
            body.addView(rt);
        }

        // 本进程用量（交叉引用 /v1/stats）
        LinearLayout us = detailCard(c, "本进程用量");
        if (st == null || Json.num(st, "requests", 0) <= 0) {
            addRow(us, "状态", "本进程暂无该模型的请求记录");
        } else {
            long req = Json.num(st, "requests", 0);
            long succ = Json.num(st, "success", 0);
            addRow(us, "请求次数", String.valueOf(req));
            addRow(us, "成功次数", String.valueOf(succ));
            addRow(us, "成功率", Math.round(succ * 100.0 / req) + "%");

            // B2（2.86）：估算积分消耗。
            //
            // 口径：总 token” ÷ 1000 × credit_rate（见 ModelFmt.cost 注释）。
            // 数据全在本地（模型卡已带倍率、stats 已带 token 数），不发新请求。
            long tok = Json.num(st, "total_tokens", 0);
            if (tok <= 0) {
                // 旧版 stats 可能只给分项，自己加
                tok = Json.num(st, "prompt_tokens", 0) + Json.num(st, "completion_tokens", 0);
            }
            String costTxt = ModelFmt.costText(m, tok);
            if (!costTxt.isEmpty()) {
                addRow(us, "估算消耗", costTxt + "（本进程累计）");
            }
            for (Map.Entry<String, Object> e : st.entrySet()) {
                String k = e.getKey();
                if ("model".equals(k) || "requests".equals(k) || "success".equals(k)
                    || "heartbeat".equals(k) || "heartbeat_miss".equals(k)) continue;
                addRow(us, k, ModelFmt.value(e.getValue()));
            }
        }
        body.addView(us);

        // 描述
        String desc = Json.str(m, "description", "");
        desc = desc.replaceFirst("^\\[x[0-9.]+\\s*credits?\\]\\s*", "").trim();
        if (!desc.isEmpty()) {
            LinearLayout dc = detailCard(c, "描述");
            TextView d = Ui.text(c, desc, Design.FS_SMALL, Design.TEXT_SECONDARY());
            d.setLineSpacing(Ui.dp(c, 3f), 1f);
            dc.addView(d);
            body.addView(dc);
        }

        // 其余原始字段（兜底：网关以后加字段这里自动出现，不用改代码）
        // ★3.83：把已在上面结构化展示过的字段都排掉，避免详情页
        // 底部又冒出一堆重复的 JSON 原始键。
        Set<String> shown = new HashSet<>(Arrays.asList(
            "id", "name", "description", "context_length", "max_output_tokens",
            "supports_images", "supports_reasoning", "supports_tool_call",
            "supports_tools",
            "credit_rate", "credits", "rotate_models", "rotate_strategy",
            // 3.83 小浣熊/LobsterAI 倍率与计费（已由 ModelFmt.rate 统一渲染）
            "billing_multiplier", "billing_effective_multiplier",
            "billing_status", "billing_note", "billing_category",
            "tags", "xhx_source",
            "vendor", "owned_by"));
        List<String> rest = new ArrayList<>();
        for (Map.Entry<String, Object> e : m.entrySet()) {
            if (shown.contains(e.getKey())) continue;
            String v = ModelFmt.value(e.getValue());
            if (v.isEmpty()) continue;
            rest.add(e.getKey() + " = " + v);
        }
        if (!rest.isEmpty()) {
            LinearLayout rc = detailCard(c, "原始字段");
            TextView r = Ui.text(c, String.join("\n", rest), Design.FS_MICRO, Design.TEXT_SECONDARY());
            r.setTypeface(android.graphics.Typeface.MONOSPACE);
            r.setTextIsSelectable(true);
            r.setLineSpacing(Ui.dp(c, 3f), 1f);
            rc.addView(r);
            body.addView(rc);
        }
    }

    /** detailCard 一个带标题的详情卡。 */
    private LinearLayout detailCard(Context c, String heading) {
        LinearLayout card = Ui.card(c);
        card.addView(Ui.heading(c, heading));
        LinearLayout.LayoutParams lp = Ui.lp(LinearLayout.LayoutParams.MATCH_PARENT,
            LinearLayout.LayoutParams.WRAP_CONTENT);
        lp.bottomMargin = Ui.dp(c, Design.GAP);
        card.setLayoutParams(lp);
        return card;
    }

    /** addRow 一行"标签 → 值"（标签定宽，值可换行、可选中复制）。 */
    private void addRow(LinearLayout card, String label, String value) {
        Context c = ctx;
        LinearLayout row = Ui.row(c);
        row.setGravity(android.view.Gravity.TOP);
        row.setPadding(0, Ui.dp(c, 4f), 0, Ui.dp(c, 4f));
        TextView l = Ui.text(c, label, Design.FS_SMALL, Design.TEXT_SECONDARY());
        l.setMinWidth(Ui.dp(c, 72f));
        row.addView(l);
        TextView v = Ui.tnum(Ui.text(c, value == null || value.isEmpty() ? "—" : value,
            Design.FS_SMALL, Design.TEXT_PRIMARY()));
        v.setTextIsSelectable(true);
        v.setLayoutParams(Ui.lpw(1f));
        row.addView(v);
        card.addView(row);
    }

    private static String yesNo(boolean b) { return b ? "支持" : "不支持"; }

    /** vendorText 上游 vendor 常是内部单字母代号，直接显示会让人困惑。 */
    private static String vendorText(String v) {
        if (v == null) return "—";
        v = v.trim();
        if (v.isEmpty()) return "—";
        if (v.length() <= 2 && v.matches("^[A-Za-z0-9]+$")) return "（上游内部代号 " + v + "）";
        return v;
    }

    /** ownedByLabel owned_by 代号 → 人话。 */
    private static String ownedByLabel(String ownedBy) {
        if (ownedBy == null || ownedBy.isEmpty()) return "—";
        return "rotate".equals(ownedBy) ? "虚拟路由（rotate）" : ownedBy;
    }

    /** modelChipLabel 可读名优先，缺失回落剥前缀 id（与模型广场同口径）。 */
    private static String modelChipLabel(Map<String, Object> m, String id) {
        String name = Json.str(m, "name", "");
        name = name == null ? "" : name.trim();
        if (!name.isEmpty()) return name;
        int i = id.indexOf(':');
        return i > 0 ? id.substring(i + 1) : id;
    }
}