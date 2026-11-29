// PlaygroundPage.java — 多轮对话测试台（2.67 新功能）。
//
// ── 与「调试」页的区别 ─────────────────────────────────────────────────
//
// 调试页是**单轮**探活（发一句看返回，确认链路通不通）。本页是**多轮对话**：
// 保留上下文连续追问，用来验证"模型在多轮下的表现"（指令跟随、上下文保持、
// 角色扮演等）—— 这是选型与排障时最常需要、而调试页做不到的场景。
//
// ── 设计要点 ───────────────────────────────────────────────────────────
//
//   - **对话历史保存在内存**（切页不丢，退出应用即清）：这是测试台，不是聊天
//     应用，不需要落盘；避免引入"历史同步"这类与测试无关的复杂度。
//   - 每轮记录 role/content，可**一键清空**重开；
//   - 可展开看**原始 JSON**（messages 原样），便于核对网关是否真的收到了历史；
//   - system 提示词独立输入，追加在 messages[0]（不在气泡里显示，避免噪音）。
package com.wb2hub.app.ui;

import android.content.Context;
import android.view.Gravity;
import android.view.View;
import android.view.ViewGroup;
import android.widget.EditText;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;

import com.wb2hub.app.Bg;
import com.wb2hub.app.MainActivity;
import com.wb2hub.app.net.GatewayApi;
import com.wb2hub.app.net.Json;

import java.util.ArrayList;
import java.util.List;
import java.util.Map;

public class PlaygroundPage extends Page {

    private final GatewayApi api;

    private EditText modelBox;
    private EditText sysBox;
    private EditText inputBox;
    private LinearLayout chatBox;
    private ScrollView chatScroll;
    private TextView statusLine;

    /** turns 对话轮次（role/content）。仅内存：切页保留，退出即清。 */
    private final List<Map<String, String>> turns = new ArrayList<>();

    public PlaygroundPage(MainActivity host, GatewayApi api) {
        super(host);
        this.api = api;
    }

    @Override
    public String title() { return "对话测试台"; }

    @Override
    protected View build(Context c) {
        LinearLayout col = Ui.column(c);
        int p = Ui.dp(c, Design.PAD_PAGE);
        col.setPadding(p, p, p, Ui.dp(c, 20f));

        LinearLayout head = Ui.row(c);
        head.addView(Ui.heading(c, "多轮对话"));
        head.addView(Ui.spacer(c));
        // ★3.21：重发上一条 —— 排障时最常用的动作。
        //
        // 为什么加在这里而不是日志页：日志环只存**摘要**（req={bytes=... msgs=N}），
        // 不含原始 body（那是刻意的隐私设计，见 upstream.reqDigest 注释）。
        // 所以「用原 body 重发」在日志页做不到；而本页本来就握着完整
        // turns（模型 + system + 每轮内容），重放是它的天然能力。
        TextView retry = Ui.text(c, "重发", Design.FS_MICRO, Design.ACCENT());
        Ui.asGhostButton(c, retry);
        retry.setOnClickListener(v -> retryLast());
        head.addView(retry);
        head.addView(Ui.gap(c, 6f));
        TextView clear = Ui.text(c, "清空", Design.FS_MICRO, Design.DANGER());
        Ui.asGhostButton(c, clear);
        clear.setOnClickListener(v -> {
            turns.clear();
            renderChat();
            statusLine.setText("已清空对话");
        });
        head.addView(clear);
        col.addView(head);

        TextView hint = Ui.micro(c, "连续追问以验证模型在多轮下的表现（历史保存在内存，退出即清）。");
        hint.setPadding(0, Ui.dp(c, 4f), 0, Ui.dp(c, Design.GAP_SM));
        col.addView(hint);

        // 模型
        col.addView(Ui.micro(c, "模型（点「模型」页可查可用名）"));
        modelBox = input(c, "cn:fast-model", false);
        col.addView(modelBox, Ui.lp(ViewGroup.LayoutParams.MATCH_PARENT, Ui.dp(c, 44f)));
        col.addView(Ui.gap(c, Design.GAP_SM));

        // system
        col.addView(Ui.micro(c, "系统提示词（可空，仅首轮有意义）"));
        sysBox = input(c, "你是一个简洁的中文助手", false);
        col.addView(sysBox, Ui.lp(ViewGroup.LayoutParams.MATCH_PARENT, Ui.dp(c, 44f)));
        col.addView(Ui.gap(c, Design.GAP_SM));

        // 对话流（可滚动，定高）
        chatBox = Ui.column(c);
        chatBox.setPadding(Ui.dp(c, 2f), Ui.dp(c, 2f), Ui.dp(c, 2f), Ui.dp(c, 2f));
        chatScroll = new ScrollView(c);
        chatScroll.setBackground(Ui.solid(Design.GLASS_FILL(), Design.RADIUS_INPUT,
            Design.GLASS_STROKE(), Design.STROKE_HAIR, c));
        chatScroll.addView(chatBox);
        col.addView(chatScroll, new LinearLayout.LayoutParams(
            ViewGroup.LayoutParams.MATCH_PARENT, 0, 1f));

        statusLine = Ui.micro(c, "尚未开始对话。");
        statusLine.setPadding(0, Ui.dp(c, 6f), 0, Ui.dp(c, 6f));
        col.addView(statusLine);

        // 输入行
        LinearLayout row = Ui.row(c);
        inputBox = input(c, "输入消息，回车发送", false);
        inputBox.setSingleLine(true);
        row.addView(inputBox, Ui.lpw(1f));
        row.addView(Ui.gap(c, Design.GAP_SM));
        TextView send = Ui.text(c, "发送", Design.FS_SMALL, Design.TEXT_ON_ACCENT());
        Ui.asPrimaryButton(c, send);
        send.setOnClickListener(v -> sendTurn());
        row.addView(send);
        col.addView(row);

        renderChat();
        return col;
    }

    private EditText input(Context c, String hint, boolean multiline) {
        EditText e = new EditText(c);
        e.setHint(hint);
        e.setTextSize(Design.FS_SMALL);
        e.setTextColor(Design.TEXT_PRIMARY());
        e.setHintTextColor(Design.TEXT_TERTIARY());
        e.setBackground(Ui.solid(Design.GLASS_FILL(), Design.RADIUS_INPUT,
            Design.GLASS_STROKE(), Design.STROKE_HAIR, c));
        e.setPadding(Ui.dp(c, 13f), Ui.dp(c, 10f), Ui.dp(c, 13f), Ui.dp(c, 10f));
        if (multiline) e.setGravity(Gravity.TOP | Gravity.START);
        else e.setSingleLine(true);
        return e;
    }

    /** renderChat 重绘对话气泡（user 右对齐、assistant 左对齐）。 */
    private void renderChat() {
        if (chatBox == null) return;
        Context c = ctx;
        chatBox.removeAllViews();
        if (turns.isEmpty()) {
            TextView empty = Ui.micro(c, "（还没有对话。输入一句话开始）");
            empty.setPadding(Ui.dp(c, 10f), Ui.dp(c, 10f), Ui.dp(c, 10f), Ui.dp(c, 10f));
            chatBox.addView(empty);
            return;
        }
        for (Map<String, String> t : turns) {
            String role = t.get("role");
            if ("system".equals(role)) continue; // system 不入气泡（避免噪音）
            boolean isUser = "user".equals(role);
            TextView bubble = Ui.text(c, t.get("content"),
                Design.FS_SMALL, isUser ? Design.TEXT_ON_ACCENT() : Design.TEXT_PRIMARY());
            bubble.setTextIsSelectable(true);
            bubble.setPadding(Ui.dp(c, 11f), Ui.dp(c, 9f), Ui.dp(c, 11f), Ui.dp(c, 9f));
            bubble.setBackground(Ui.solid(isUser ? Design.ACCENT() : Design.TRACK(),
                Design.RADIUS_INPUT, c));
            LinearLayout line = Ui.row(c);
            // 气泡最宽约占 82%：太满会让"左右谁说的"看不出来。
            if (isUser) {
                line.addView(Ui.spacer(c));
                line.addView(bubble, Ui.lpw(0.82f));
            } else {
                line.addView(bubble, Ui.lpw(0.82f));
                line.addView(Ui.spacer(c));
            }
            line.setPadding(0, Ui.dp(c, 3f), 0, Ui.dp(c, 3f));
            chatBox.addView(line);
        }
        // 滚到底（新消息可见）。★ 2.68：改用 handler.post —— 页面 onLeave 时
// stopAll() 会清掉 handler 上所有待执行回调，从而**不会**在页面已离开后
// 操作已分离的视图树（View.post 的 Runnable 不受 stopAll 管辖）。
        final ScrollView sc = chatScroll;
        handler.post(() -> sc.fullScroll(View.FOCUS_DOWN));
    }

    /** inFlight 是否有请求在飞（防止二次点击造成条目错位）。 */
    private boolean inFlight = false;

    /** sendTurn 发一轮：把 user 加入历史 → 请求 → 把 assistant 加入历史。 */
    /** retryLast 重发最后一条用户消息（3.21）。
     *
     * 语义：把最后一条 user **之后**的所有内容（失败的占位、旧的 assistant 回复）
     * 砍掉，然后用当前模型/系统提示词重发这一条。
     *
     * 为什么砍掉而不是原样重发：重发一条已带 assistant 回复的历史，
     * 模型看到的是「我已经答过了」，会倾向于复读或敷衍 —— 得不到有意义的对比。
     * 砍到 user 为止，才是真正的「同一问题再问一次」。
     *
     * 与 sendTurn 共用 inFlight 守卫：重发本质就是一次新请求，
     * 飞行中重入会打乱 turns 的顺序（同 sendTurn 注释里的 P0）。
     */
    private void retryLast() {
        if (inFlight) { toast("上一轮还在进行中，请稍候"); return; }

        // 从尾部往前找最后一条 user
        int lastUser = -1;
        for (int i = turns.size() - 1; i >= 0; i--) {
            if ("user".equals(turns.get(i).get("role"))) {
                lastUser = i;
                break;
            }
        }
        if (lastUser < 0) { toast("还没有可重发的消息"); return; }

        final String model = modelBox.getText().toString().trim();
        if (model.isEmpty()) { toast("请填模型名"); return; }

        final String text = turns.get(lastUser).get("content");
        if (text == null || text.trim().isEmpty()) { toast("最后一条是空消息"); return; }

        // 砍掉该 user 之后的一切（保留 system + 这条 user）
        while (turns.size() > lastUser + 1) {
            turns.remove(turns.size() - 1);
        }
        renderChat();
        statusLine.setText("重发中…（第 " + turnCount() + " 轮）");
        inFlight = true;

        final List<Map<String, String>> snapshot = new ArrayList<>(turns);
        final Map<String, String> mine = turns.get(lastUser);
        Bg.run(host, "pg-retry", () -> api.chatMulti(model, snapshot, 0.7, 0), (d, err) -> {
            inFlight = false;
            if (err != null) {
                statusLine.setText("重发失败：" + DashboardPage.messageOf(err));
                renderChat();
                return;
            }
            if (!turns.contains(mine)) {
                statusLine.setText("已完成（期间对话已被清空，本条已丢弃）");
                return;
            }
            String content = extractContent(d);
            Map<String, String> am = new java.util.LinkedHashMap<>();
            am.put("role", "assistant");
            am.put("content", content);
            turns.add(am);
            renderChat();
            statusLine.setText("重发完成 · " + turns.size() + " 条消息");
        });
    }

    private void sendTurn() {
        // ★ 防重入（2.68 修 P0）：请求飞行中再点「发送」会再 append 一条 user 并
        // 发第二个请求，而两个回调都执行 turns.remove(size-1) —— 删掉的是「最后
        // 一条」而非「本次那条」，条目错位；更糟的是与「清空」并发时 size()==0
        // → remove(-1) 抛 IndexOutOfBoundsException 崩溃。
        if (inFlight) { toast("上一轮还在进行中，请稍候"); return; }

        final String model = modelBox.getText().toString().trim();
        final String text = inputBox.getText().toString().trim();
        if (model.isEmpty()) { toast("请填模型名"); return; }
        if (text.isEmpty()) { toast("请输入消息"); return; }

        // system 只在**首次**注入（后续轮次已在 turns 里，不必重复）。
        if (turns.isEmpty()) {
            String sys = sysBox.getText().toString().trim();
            if (!sys.isEmpty()) {
                Map<String, String> sm = new java.util.LinkedHashMap<>();
                sm.put("role", "system");
                sm.put("content", sys);
                turns.add(sm);
            }
        }
        Map<String, String> um = new java.util.LinkedHashMap<>();
        um.put("role", "user");
        um.put("content", text);
        turns.add(um);
        // ★ 记下本次那条的**对象引用**，回调里按引用删（而不是按下标）——
        // 这样即便 turns 在飞行中被「清空」或改动，也不会误删别人的条目。
        final Map<String, String> mine = um;
        inputBox.setText("");
        renderChat();
        statusLine.setText("请求中…（第 " + turnCount() + " 轮）");
        inFlight = true;

        // 快照当前 turns 交给后台线程（避免请求飞行中又被改动）。
        final List<Map<String, String>> snapshot = new ArrayList<>(turns);
        Bg.run(host, "pg", () -> api.chatMulti(model, snapshot, 0.7, 0), (d, err) -> {
            inFlight = false;
            if (err != null) {
                statusLine.setText("失败：" + DashboardPage.messageOf(err));
                // 按引用撤回本次那条 user（清空过也不怕：remove 找不到就是 no-op）。
                turns.remove(mine);
                renderChat();
                return;
            }
            // ★ 成功回调也要防"清空后仍 append"（2.68）：若这条 user 已被清掉，
            // 说明用户中途清空了对话，此次响应已无归属 —— 直接丢弃，避免在空列表
            // 里凭空出现一条 assistant（上下文错位，且用户会困惑）。
            if (!turns.contains(mine)) {
                statusLine.setText("已完成（期间对话已被清空，本条已丢弃）");
                return;
            }
            String content = extractContent(d);
            Map<String, String> am = new java.util.LinkedHashMap<>();
            am.put("role", "assistant");
            am.put("content", content);
            turns.add(am);
            renderChat();
            statusLine.setText("完成（第 " + turnCount() + " 轮）· " + turns.size() + " 条消息");
        });
    }

    /** turnCount 已完成的用户轮次数（不含 system）。 */
    private int turnCount() {
        int n = 0;
        for (Map<String, String> t : turns) {
            if ("user".equals(t.get("role"))) n++;
        }
        return n;
    }

    /** extractContent 从 OpenAI 响应里取正文（兼容 content 为空时回落 text）。 */
    private static String extractContent(Map<String, Object> d) {
        List<Map<String, Object>> choices = Json.arrOfMaps(d, "choices");
        if (choices.isEmpty()) return "（空响应）";
        Map<String, Object> msg = Json.map(choices.get(0), "message");
        String content = Json.str(msg, "content", "");
        if (content.isEmpty()) content = Json.str(choices.get(0), "text", "");
        return content.isEmpty() ? "（空内容）" : content;
    }

    @Override
    public void onEnter() { renderChat(); }

    @Override
    public void onLeave() { stopAll(); }
}