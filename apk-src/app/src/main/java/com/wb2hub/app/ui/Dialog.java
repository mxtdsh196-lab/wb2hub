// Dialog.java — 深色玻璃风格的弹层与轻提示。
//
// 系统 AlertDialog 在深色主题下会出现"白底白字"或"亮底突刺"，且无法定制圆角与
// 描边；这里全部用 android.app.Dialog + 自绘内容视图实现，视觉与页面一致。
//
// 三类弹层覆盖面板全部交互：
//   - info：单确认（结果、错误详情、长文本）
//   - confirm：两按钮（危险操作二次确认，危险按钮为红色，避免误触）
//   - prompt：单行输入（自定义停用原因等）
//   - promptBig：多行输入（粘贴凭证 JSON 等长文本）
package com.wb2hub.app.ui;

import android.content.Context;
import android.graphics.Typeface;
import android.text.InputType;
import android.view.Gravity;
import android.view.View;
import android.view.ViewGroup;
import android.view.Window;
import android.view.WindowManager;
import android.widget.EditText;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;
import android.widget.Toast;

public final class Dialog {

    private Dialog() {}

    /** OnInput 输入确认回调。 */
    public interface OnInput {
        void onInput(String text);
    }

    /** OnConfirm 二选一回调。 */
    public interface OnConfirm {
        void onConfirm(boolean yes);
    }

    // ── 结果/长文本 ─────────────────────────────────────────────────────────

    /** info 展示一段文本（可滚动），单按钮关闭。 */
    public static void info(Context c, String title, String message) {
        info(c, title, message, null);
    }

    /**
     * info 带关闭回调。
     *
     * 用 ScrollView 包正文：日志/任务结果可能上千行，不滚动会把按钮挤出屏幕。
     */
    public static void info(Context c, String title, String message, Runnable onClose) {
        android.app.Dialog d = new android.app.Dialog(c);
        LinearLayout root = panel(c);

        root.addView(heading(c, title));
        root.addView(body(c, message == null ? "" : message));
        root.addView(Ui.gap(c, Design.GAP_LG));

        LinearLayout row = Ui.row(c);
        row.addView(Ui.spacer(c));
        TextView ok = Ui.text(c, "关闭", Design.FS_SMALL, Design.TEXT_ON_ACCENT());
        Ui.asPrimaryButton(c, ok);
        ok.setOnClickListener(v -> {
            d.dismiss();
            if (onClose != null) onClose.run();
        });
        row.addView(ok);
        root.addView(row);

        show(c, d, root);
    }

    // ── 危险操作确认 ────────────────────────────────────────────────────────

    /**
     * confirm 二次确认。
     *
     * @param danger true 时确认按钮为红色（删除账号等不可逆操作）
     * @param yesLabel 确认按钮文案，明确动词（"移除"而非"确定"）降低误操作
     */
    public static void confirm(Context c, String title, String message, String yesLabel,
                               boolean danger, OnConfirm cb) {
        android.app.Dialog d = new android.app.Dialog(c);
        LinearLayout root = panel(c);
        root.addView(heading(c, title));
        root.addView(body(c, message == null ? "" : message));
        root.addView(Ui.gap(c, Design.GAP_LG));

        LinearLayout row = Ui.row(c);
        TextView no = Ui.text(c, "取消", Design.FS_SMALL, Design.TEXT_SECONDARY());
        no.setBackground(Ui.solid(Design.GLASS_FILL(), Design.RADIUS_INPUT,
            Design.GLASS_STROKE(), Design.STROKE_HAIR, c));
        no.setPadding(Ui.dp(c, 16f), Ui.dp(c, 11f), Ui.dp(c, 16f), Ui.dp(c, 11f));
        no.setGravity(Gravity.CENTER);
        no.setOnClickListener(v -> {
            d.dismiss();
            cb.onConfirm(false);
        });
        row.addView(no);
        row.addView(Ui.gap(c, Design.GAP_SM));

        TextView yes = Ui.text(c, yesLabel == null ? "确定" : yesLabel, Design.FS_SMALL,
            Design.TEXT_ON_ACCENT());
        yes.setBackground(Ui.solid(danger ? Design.DANGER() : Design.ACCENT(),
            Design.RADIUS_INPUT, c));
        yes.setPadding(Ui.dp(c, 16f), Ui.dp(c, 11f), Ui.dp(c, 16f), Ui.dp(c, 11f));
        yes.setGravity(Gravity.CENTER);
        yes.setOnClickListener(v -> {
            d.dismiss();
            cb.onConfirm(true);
        });
        row.addView(yes);
        root.addView(row);

        show(c, d, root);
    }

    // ── 单行输入 ────────────────────────────────────────────────────────────

    /** prompt 单行输入（如自定义停用原因），确定时回传文本。 */
    public static void prompt(Context c, String title, String hint, String initial,
                              OnInput cb) {
        android.app.Dialog d = new android.app.Dialog(c);
        LinearLayout root = panel(c);
        root.addView(heading(c, title));
        root.addView(Ui.gap(c, Design.GAP));

        EditText input = new EditText(c);
        input.setText(initial == null ? "" : initial);
        input.setHint(hint == null ? "" : hint);
        input.setInputType(InputType.TYPE_CLASS_TEXT);
        input.setTextSize(Design.FS_BODY);
        input.setTextColor(Design.TEXT_PRIMARY());
        input.setHintTextColor(Design.TEXT_TERTIARY());
        input.setBackground(Ui.solid(Design.GLASS_FILL(), Design.RADIUS_INPUT,
            Design.GLASS_STROKE(), Design.STROKE_HAIR, c));
        input.setPadding(Ui.dp(c, 14f), Ui.dp(c, 12f), Ui.dp(c, 14f), Ui.dp(c, 12f));
        root.addView(input, Ui.lp(ViewGroup.LayoutParams.MATCH_PARENT,
            ViewGroup.LayoutParams.WRAP_CONTENT));
        root.addView(Ui.gap(c, Design.GAP_LG));

        LinearLayout row = Ui.row(c);
        TextView no = Ui.text(c, "取消", Design.FS_SMALL, Design.TEXT_SECONDARY());
        no.setBackground(Ui.solid(Design.GLASS_FILL(), Design.RADIUS_INPUT,
            Design.GLASS_STROKE(), Design.STROKE_HAIR, c));
        no.setPadding(Ui.dp(c, 16f), Ui.dp(c, 11f), Ui.dp(c, 16f), Ui.dp(c, 11f));
        no.setGravity(Gravity.CENTER);
        no.setOnClickListener(v -> d.dismiss());
        row.addView(no);
        row.addView(Ui.spacer(c));

        TextView ok = Ui.text(c, "确定", Design.FS_SMALL, Design.TEXT_ON_ACCENT());
        Ui.asPrimaryButton(c, ok);
        ok.setOnClickListener(v -> {
            String t = input.getText().toString().trim();
            d.dismiss();
            cb.onInput(t);
        });
        row.addView(ok);
        root.addView(row);

        show(c, d, root);
        input.requestFocus();
    }

    // ── 多行输入 ────────────────────────────────────────────────────────────

    /**
     * promptBig 多行文本输入（如粘贴凭证 JSON）。
     *
     * 与 prompt 的差别不只是行数：
     *
     *   · **高度固定**（约 8 行）。prompt 是 WRAP_CONTENT，粘贴一段 1.2KB 的凭证
     *     JSON 后会撑到整屏、把按钮挤出可视区，用户既看不到"确定"也看不到自己在粘什么。
     *     固定高度 + 内部滚动让弹窗尺寸可预期。
     *
     *   · TYPE_TEXT_FLAG_MULTI_LINE 且**必须**关掉 singleLine/imeOptions 的
     *     收键盘位：默认单行 EditText 会把换行当成"回车提交"，粘贴多行 JSON 时
     *     内容会在第一个换行处被截断——这是最容易踩的坑（表现为"导入失败：不是合法 JSON"，
     *     而用户看不出内容被截了）。
     *
     *   · 等宽字体：JSON 用非等宽字体时缩进层级糊成一片，用户无法核对有没有粘漏。
     */
    public static void promptBig(Context c, String title, String hint, String initial,
                                 OnInput cb) {
        android.app.Dialog d = new android.app.Dialog(c);
        LinearLayout root = panel(c);
        root.addView(heading(c, title));
        root.addView(Ui.gap(c, Design.GAP));

        EditText input = new EditText(c);
        input.setText(initial == null ? "" : initial);
        input.setHint(hint == null ? "" : hint);
        input.setInputType(InputType.TYPE_CLASS_TEXT
            | InputType.TYPE_TEXT_FLAG_MULTI_LINE
            | InputType.TYPE_TEXT_FLAG_NO_SUGGESTIONS);
        input.setSingleLine(false);
        input.setMaxLines(8);
        // gravity=top：多行输入框里文字默认垂直居中，光标会停在中间，很别扭。
        input.setGravity(Gravity.TOP | Gravity.START);
        input.setTextSize(Design.FS_MICRO);
        input.setTextColor(Design.TEXT_PRIMARY());
        input.setHintTextColor(Design.TEXT_TERTIARY());
        input.setTypeface(Typeface.MONOSPACE);
        input.setBackground(Ui.solid(Design.GLASS_FILL(), Design.RADIUS_INPUT,
            Design.GLASS_STROKE(), Design.STROKE_HAIR, c));
        input.setPadding(Ui.dp(c, 14f), Ui.dp(c, 12f), Ui.dp(c, 14f), Ui.dp(c, 12f));
        input.setVerticalScrollBarEnabled(true);
        // 固定高度而非 wrap_content：见方法注释（长文本会撑爆弹窗）。
        root.addView(input, Ui.lp(ViewGroup.LayoutParams.MATCH_PARENT, Ui.dp(c, 180f)));
        root.addView(Ui.gap(c, Design.GAP_LG));

        LinearLayout row = Ui.row(c);
        TextView no = Ui.text(c, "取消", Design.FS_SMALL, Design.TEXT_SECONDARY());
        no.setBackground(Ui.solid(Design.GLASS_FILL(), Design.RADIUS_INPUT,
            Design.GLASS_STROKE(), Design.STROKE_HAIR, c));
        no.setPadding(Ui.dp(c, 16f), Ui.dp(c, 11f), Ui.dp(c, 16f), Ui.dp(c, 11f));
        no.setGravity(Gravity.CENTER);
        no.setOnClickListener(v -> d.dismiss());
        row.addView(no);
        row.addView(Ui.spacer(c));

        // 从剪贴板重新粘贴：用户可能先复制了别的东西，或首次自动预填被自己删掉了。
        // 放这里比让他退出去重新走一遍「导入」入口便宜得多。
        TextView paste = Ui.text(c, "粘贴", Design.FS_SMALL, Design.ACCENT());
        Ui.asGhostButton(c, paste);
        paste.setOnClickListener(v -> {
            android.content.ClipboardManager cm = (android.content.ClipboardManager)
                c.getSystemService(Context.CLIPBOARD_SERVICE);
            if (cm == null || !cm.hasPrimaryClip()) {
                Toast.makeText(c, "剪贴板为空", Toast.LENGTH_SHORT).show();
                return;
            }
            android.content.ClipData clip = cm.getPrimaryClip();
            CharSequence cs = clip == null || clip.getItemCount() == 0
                ? "" : clip.getItemAt(0).coerceToText(c);
            input.setText(cs == null ? "" : cs.toString());
            input.setSelection(input.getText().length());
        });
        row.addView(paste);
        row.addView(Ui.gap(c, Design.GAP_SM));

        TextView ok = Ui.text(c, "导入", Design.FS_SMALL, Design.TEXT_ON_ACCENT());
        Ui.asPrimaryButton(c, ok);
        ok.setOnClickListener(v -> {
            String t = input.getText().toString().trim();
            d.dismiss();
            cb.onInput(t);
        });
        row.addView(ok);
        root.addView(row);

        show(c, d, root);
    }

    // ── 自定义内容弹层 ──────────────────────────────────────────────────────

    /** OnOk 自定义弹层的确定回调；返回 false 表示**校验失败、保持弹层打开**。 */
    public interface OnOk {
        boolean onOk();
    }

    /**
     * custom 用自绘内容构建弹层（模型轮转等多选界面用）。
     *
     * 为什么不复用 prompt/promptBig：那两者的内容是固定的（一个输入框），
     * 而多选列表需要任意视图树。但它们共用同一套底板 —— 深色玻璃圆角、
     * 340dp 宽度上限、dim 背景 —— 所以这里把底板与底栏抽出来，只让调用方提供
     * 中间内容。样式集中在一处，避免每个复杂弹层各抄一份、随时间漂移。
     *
     * 内容高度用 MaxHeightScrollView 封顶（480dp）：候选列表可能上百条，
     * 不封顶会把取消/确定按钮顶出屏幕（同 body() 的坑）。
     *
     * @param onOk 返回 false 则不关闭弹层 —— 内容里含输入框时，必然需要
     *             「校验失败让用户改」的能力；若一律先 dismiss 再回调，
     *             用户输错了要重新点开一遍。
     */
    public static android.app.Dialog custom(Context c, String title, View content, String okLabel, OnOk onOk) {
        android.app.Dialog d = new android.app.Dialog(c);
        LinearLayout root = panel(c);
        root.addView(heading(c, title));

        ScrollView sv = new MaxHeightScrollView(c, 480f);
        sv.addView(content);
        root.addView(sv);
        root.addView(Ui.gap(c, Design.GAP_LG));

        LinearLayout row = Ui.row(c);
        TextView no = Ui.text(c, "取消", Design.FS_SMALL, Design.TEXT_SECONDARY());
        no.setBackground(Ui.solid(Design.GLASS_FILL(), Design.RADIUS_INPUT,
            Design.GLASS_STROKE(), Design.STROKE_HAIR, c));
        no.setPadding(Ui.dp(c, 16f), Ui.dp(c, 11f), Ui.dp(c, 16f), Ui.dp(c, 11f));
        no.setGravity(Gravity.CENTER);
        no.setOnClickListener(v -> d.dismiss());
        row.addView(no);
        row.addView(Ui.spacer(c));

        TextView ok = Ui.text(c, okLabel == null ? "确定" : okLabel, Design.FS_SMALL,
            Design.TEXT_ON_ACCENT());
        Ui.asPrimaryButton(c, ok);
        ok.setOnClickListener(v -> {
            if (onOk == null || onOk.onOk()) d.dismiss();
        });
        row.addView(ok);
        root.addView(row);

        show(c, d, root);
        // 返回 dialog 句柄：内容里的选项点击后需要**立即关层**（如"选择浏览器"
        // 点一下即生效），调用方没有句柄就只能干等用户再点一次"关闭"。
        return d;
    }

    // ── 轻提示 ──────────────────────────────────────────────────────────────

    public static void toast(Context c, String msg) {
        Toast.makeText(c, msg == null ? "" : msg, Toast.LENGTH_SHORT).show();
    }

    public static void toastLong(Context c, String msg) {
        Toast.makeText(c, msg == null ? "" : msg, Toast.LENGTH_LONG).show();
    }

    // ── 内部构造 ────────────────────────────────────────────────────────────

    private static LinearLayout panel(Context c) {
        LinearLayout l = Ui.column(c);
        l.setBackground(Ui.glass(c, Design.RADIUS_CARD, true));
        int p = Ui.dp(c, Design.PAD_CARD + 4);
        l.setPadding(p, p, p, p);
        return l;
    }

    private static TextView heading(Context c, String title) {
        TextView t = Ui.text(c, title == null ? "" : title, Design.FS_TITLE, Design.TEXT_PRIMARY());
        t.setTypeface(Typeface.create(Typeface.DEFAULT, Typeface.BOLD));
        t.setPadding(0, 0, 0, Ui.dp(c, Design.GAP_SM));
        return t;
    }

    private static View body(final Context c, String message) {
        TextView t = Ui.text(c, message, Design.FS_SMALL, Design.TEXT_SECONDARY());
        t.setLineSpacing(Ui.dp(c, 3f), 1f);
        t.setTextIsSelectable(true); // 错误信息常需复制去搜索，允许选中

        // 正文高度上限 320dp：日志/任务结果可能上千行，不封顶会把按钮挤出屏幕。
        // ScrollView 本身没有 setMaxHeight，用一个固定的 MaxHeightScrollView。
        ScrollView sv = new MaxHeightScrollView(c, 320f);
        sv.addView(t);
        return sv;
    }

    /** MaxHeightScrollView 带高度上限的滚动容器（弹层正文用）。 */
    private static final class MaxHeightScrollView extends ScrollView {
        private final int capPx;

        MaxHeightScrollView(Context c, float capDp) {
            super(c);
            this.capPx = Ui.dp(c, capDp);
        }

        @Override
        protected void onMeasure(int wSpec, int hSpec) {
            int cap = android.view.View.MeasureSpec.makeMeasureSpec(
                capPx, android.view.View.MeasureSpec.AT_MOST);
            super.onMeasure(wSpec, cap);
        }
    }

    private static void show(Context c, android.app.Dialog d, View content) {
        d.requestWindowFeature(Window.FEATURE_NO_TITLE);
        d.setContentView(content);
        Window w = d.getWindow();
        if (w != null) {
            w.setBackgroundDrawable(new android.graphics.drawable.ColorDrawable(0x00000000));
            w.addFlags(WindowManager.LayoutParams.FLAG_DIM_BEHIND);
            WindowManager.LayoutParams attrs = w.getAttributes();
            attrs.dimAmount = 0.65f;
            w.setAttributes(attrs);
            // 宽度取「340dp」与「屏宽 - 32dp」的较小值：小屏机上不贴边，大屏上不过宽。
            int want = Ui.dp(c, 340f);
            int max = screenWidth(c) - Ui.dp(c, 32f);
            w.setLayout(want > max ? max : want, WindowManager.LayoutParams.WRAP_CONTENT);
        }
        d.show();
    }

    private static int screenWidth(Context c) {
        return c.getResources().getDisplayMetrics().widthPixels;
    }
}
