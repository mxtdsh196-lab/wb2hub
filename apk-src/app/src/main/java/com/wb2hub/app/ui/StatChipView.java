// StatChipView.java — 指标小卡（数字 + 标签 + 语义色）。
//
// 面板首页四联指标（总数/可用/冷却/禁用）的载体。自绘而非 TextView 组合的原因：
// 需要「数字大、标签小、色条在左」的紧凑布局，用组合视图要嵌三层且边距难调，
// 直接 onDraw 一次画完最省且不会有测量误差。
package com.wb2hub.app.ui;

import android.content.Context;
import android.graphics.Canvas;
import android.graphics.Paint;
import android.graphics.RectF;
import android.graphics.Typeface;
import android.graphics.drawable.GradientDrawable;
import android.view.View;

public class StatChipView extends View {
    private final Paint numPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Paint lblPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Paint barPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Paint bgPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final RectF rf = new RectF();

    private String value = "0";
    private String label = "";
    private int accent = Design.ACCENT();

    /**
     * 紧凑模式（3.45）：用于「上游域」这种一个域一格、格子多的网格。
     *
     * 默认高度 72dp 是给四联指标（总数/可用/冷却/禁用）与流量卡用的 ——
     * 它们每屏只有 2~4 格，留白是为了可读。但「上游域」现在有 8 个域，
     * 8 × 72dp + 行距 = 整张卡几乎一屏，把下面的卡片全顶出视野。
     *
     * 只降高度与内边距、把主数值从 FS_HUGE 降到 FS_TITLE，**不改布局结构、
     * 不做滑动、不改分组**：格子数与语义都没变，只是不再浪费纵向空间。
     */
    private boolean compact;

    public StatChipView(Context c) {
        super(c);
        numPaint.setColor(Design.TEXT_PRIMARY());
        numPaint.setTypeface(Typeface.create(Typeface.DEFAULT, Typeface.BOLD));
        numPaint.setTextSize(Ui.sp(c, Design.FS_HUGE));
        // ★ 2.75：等宽数字（tabular）。这四个指标每 3s 轮询刷新，比例字体下
        //   数字一变宽度就跳，四个卡的数字基线会「呼吸」；tnum 固定每字等宽。
        numPaint.setFontFeatureSettings("tnum");

        lblPaint.setColor(Design.TEXT_SECONDARY());
        lblPaint.setTextSize(Ui.sp(c, Design.FS_MICRO));

        bgPaint.setColor(Design.GLASS_FILL());

        // ★ 阴影修正（2.69）：此前两代都在和系统 elevation 阴影搏斗 ——
        // 2.67 把"onDraw 手画圆角 + 手写 ViewOutlineProvider"改成"圆角 background
        // 自动派生 outline"，圆角是吻合了，但**四角仍有一块灰、四边没有**。
        //
        // 根因不在圆角是否吻合：系统阴影沿 outline 轮廓的**法线**向外扩散，
        // 直边外侧扩散距离固定，圆角外侧是对角扩散、45° 处最远 —— 所以在
        // 「米黄底 + 近白 chip」这种低对比亮色风格里，就表现为"角上糊一块"。
        // 这与 outline 正确与否无关，是系统绘制方式决定的。
        //
        // 正解：**不设 elevation**，改用"空白描边"定形 —— 亮色扁平风格里
        // 卡片靠底色差与一圈浅描边就能立住，阴影只会添脏。onDraw 仍只画内容。
        GradientDrawable bg = new GradientDrawable();
        bg.setShape(GradientDrawable.RECTANGLE);
        bg.setColor(Design.GLASS_FILL());
        bg.setCornerRadius(Ui.dp(c, CHIP_RADIUS_DP));
        // 浅描边让 chip 在米黄底上有清晰边界（替代原来靠阴影做的"浮起感"）。
        bg.setStroke(Math.max(1, Ui.dp(c, 1f)), Design.GLASS_STROKE());
        setBackground(bg);
    }

    /** 指标卡圆角（dp）。与 CardView 的大圆角区分：小卡用小一档的圆角。 */
    private static final float CHIP_RADIUS_DP = 18f;

    /**
     * setCompact 切换紧凑模式（3.45）。只在构造后、首次布局前调用即可。
     *
     * 数值字号从 FS_HUGE(28) 降到 FS_TITLE(18)：格子高度压到 52dp 后，
     * 28sp 会顶到标签上。标签仍是 FS_MICRO，不受影响。
     */
    public void setCompact(boolean on) {
        if (compact == on) return;
        compact = on;
        numPaint.setTextSize(Ui.sp(getContext(), on ? Design.FS_TITLE : Design.FS_HUGE));
        requestLayout();
        invalidate();
    }

    public void set(String value, String label, int accent) {
        this.value = value == null ? "0" : value;
        this.label = label == null ? "" : label;
        this.accent = accent;
        invalidate();
    }

    /** setValue 只更新数字（轮询刷新时用，波形不闪）。 */
    public void setValue(String v) {
        this.value = v == null ? "0" : v;
        invalidate();
    }

    @Override
    protected void onDraw(Canvas canvas) {
        float w = getWidth(), h = getHeight();
        // ★ 不再画玻璃底（2.67）：底改由 background（圆角 GradientDrawable）承担，
        // 这样 elevation 阴影与实体圆角同源、自动吻合（见构造函数注释）。
        float pad = Ui.dp(getContext(), compact ? 9f : 13f);

        // 左侧语义色条（3dp 宽）：让四个指标即使数字相近也能靠颜色区分语义。
        float barW = Ui.dp(getContext(), 3);
        barPaint.setColor(accent);
        rf.set(pad, pad, pad + barW, h - pad);
        canvas.drawRoundRect(rf, barW / 2, barW / 2, barPaint);

        float textX = pad + barW + Ui.dp(getContext(), 9);
        // 数字基线：从底部往上排，保证底部留白一致（不同字号的标签长度不一）。
        float lblY = h - pad - Ui.dp(getContext(), 1);
        float numY = lblY - lblPaint.getTextSize() - Ui.dp(getContext(), 2);
        canvas.drawText(value, textX, numY, numPaint);
        canvas.drawText(label, textX, lblY, lblPaint);
    }

    @Override
    protected void onMeasure(int widthMeasureSpec, int heightMeasureSpec) {
        setMeasuredDimension(
            resolveSize(Ui.dp(getContext(), 80), widthMeasureSpec),
            // compact 54dp 的来历：上内边距 9 + 数值 18sp 行高 ~21 + 标签 12sp 行高 ~14
            // + 下内边距 9 ≈ 53，取 54 留 1dp 余量。再小数值就会压到标签上。
            resolveSize(Ui.dp(getContext(), compact ? 54f : 72f), heightMeasureSpec));
    }
}
