// HealthRingView.java — 健康度环形图（自绘）。
//
// 面板首页的核心视觉：一眼看出"账号池还好不好"。相比数字，环形的价值在于
// **不需要读数字就能感知**状态（弧长 + 颜色双通道编码）。
//
// 绘制要点：
//   - 底弧用低对比灰（TRACK），前景弧用语义色（绿/黄/红），不依赖文字
//   - 圆头笔帽（ROUND）让弧端圆润，符合 M3 的形状语言
//   - 起点 -90°（12 点方向），顺时针增长，符合进度类仪表的普遍心智
//   - 中心两行文字：大号百分比 + 小号说明（可空）
package com.wb2hub.app.ui;

import android.content.Context;
import android.graphics.Canvas;
import android.graphics.LinearGradient;
import android.graphics.Paint;
import android.graphics.RectF;
import android.graphics.Shader;
import android.graphics.Typeface;
import android.view.View;

public class HealthRingView extends View {
    private final Paint trackPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Paint arcPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Paint bigPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Paint smallPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final RectF oval = new RectF();

    private float ratio = 0f;      // 0..1
    private String caption = "";   // 环下方/中心的说明文字
    private String centerText = "";// 覆盖默认百分比的中心文本（非空则用它）
    private float thicknessDp = 13f;

    public HealthRingView(Context c) {
        super(c);
        trackPaint.setStyle(Paint.Style.STROKE);
        trackPaint.setStrokeCap(Paint.Cap.ROUND);
        trackPaint.setColor(Design.TRACK());

        arcPaint.setStyle(Paint.Style.STROKE);
        arcPaint.setStrokeCap(Paint.Cap.ROUND);
        arcPaint.setColor(Design.OK());

        bigPaint.setColor(Design.TEXT_PRIMARY());
        bigPaint.setTextAlign(Paint.Align.CENTER);
        bigPaint.setTypeface(Typeface.create(Typeface.DEFAULT, Typeface.BOLD));
        bigPaint.setTextSize(Ui.sp(c, Design.FS_HUGE));
        // ★ 2.75：环心百分比也走等宽数字（同 StatChipView 的理由：轮询刷新不跳宽）。
        bigPaint.setFontFeatureSettings("tnum");

        smallPaint.setColor(Design.TEXT_SECONDARY());
        smallPaint.setTextAlign(Paint.Align.CENTER);
        smallPaint.setTextSize(Ui.sp(c, Design.FS_TINY));
    }

    public void setRatio(float r) {
        this.ratio = Math.max(0f, Math.min(1f, r));
        invalidate();
    }

    public void setCaption(String s) {
        this.caption = s == null ? "" : s;
        invalidate();
    }

    /** 覆盖中心文本（如无账号时显示 "—" 而不是误导性的 0%）。 */
    public void setCenterText(String s) {
        this.centerText = s == null ? "" : s;
        invalidate();
    }

    public void setThicknessDp(float dp) {
        this.thicknessDp = dp;
        invalidate();
    }

    /** setData 一次性设置（减少 invalidate 次数）。 */
    public void setData(float ratio, String caption, String centerText) {
        this.ratio = Math.max(0f, Math.min(1f, ratio));
        this.caption = caption == null ? "" : caption;
        this.centerText = centerText == null ? "" : centerText;
        invalidate();
    }

    @Override
    protected void onDraw(Canvas canvas) {
        super.onDraw(canvas);
        float w = getWidth(), h = getHeight();
        float stroke = Ui.dp(getContext(), thicknessDp);
        // 环外留 1dp 余量，避免圆头笔帽被裁掉（ROUND 会让弧超出几何边界）。
        float inset = stroke / 2f + Ui.dp(getContext(), 2);
        float size = Math.min(w, h) - inset * 2;
        if (size <= 0) return;
        float cx = w / 2f, cy = h / 2f;
        oval.set(cx - size / 2f, cy - size / 2f, cx + size / 2f, cy + size / 2f);

        trackPaint.setStrokeWidth(stroke);
        arcPaint.setStrokeWidth(stroke);
        int color = Design.healthColor(ratio);
        arcPaint.setColor(color);

        // 底弧：整圈。
        canvas.drawArc(oval, 0f, 360f, false, trackPaint);

        // 前景弧：从 12 点顺时针 + **渐变描边**（2.67 视觉升级）。
        // 设计参考（Dribbble gauge/ring 常见手法）：单一纯色弧显得平，加一段
        // 同色系明度渐变（起点浅 → 终点深）能产生"流动/有质感"的观感，且不引入
        // 第二种语义色（色相仍是 healthColor，语义未被稀释）。
        if (ratio > 0f) {
            float sweep = 360f * ratio;
            // 用左下→右上的线性渐变近似弧上"由浅到深"（SweepGradient 在部分 ROM
            // 上有接缝 artifact，线性渐变更稳且视觉差别很小）。
            arcPaint.setShader(new LinearGradient(
                cx - size / 2f, cy - size / 2f, cx + size / 2f, cy + size / 2f,
                Design.mix(color, 0xFFFFFFFF, 0.30f), color,
                Shader.TileMode.CLAMP));
            canvas.drawArc(oval, -90f, Math.max(sweep, 1.5f), false, arcPaint);
            arcPaint.setShader(null);
        }

        // 中心文本：大号主值 + 小号说明。
        // 说明文字的基线不再用"主值字号 × 1.4"硬算（不同 ROM 字体度量差异会让它
        // 忽远忽近），改用 FontMetrics 实测高度定位，间距稳定。
        String main = centerText.isEmpty()
            ? Math.round(ratio * 100) + "%"
            : centerText;
        Paint.FontMetrics fm = bigPaint.getFontMetrics();
        float blockH = (fm.descent - fm.ascent);
        if (caption.isEmpty()) {
            // 只有主值：整体垂直居中。
            float mainY = cy - (fm.ascent + fm.descent) / 2f;
            canvas.drawText(main, cx, mainY, bigPaint);
        } else {
            Paint.FontMetrics sm = smallPaint.getFontMetrics();
            float smallH = sm.descent - sm.ascent;
            float gap = Ui.dp(getContext(), 3f);
            float total = blockH + gap + smallH;
            float top = cy - total / 2f;
            float mainY = top - fm.ascent;
            canvas.drawText(main, cx, mainY, bigPaint);
            float capY = top + blockH + gap - sm.ascent;
            canvas.drawText(caption, cx, capY, smallPaint);
        }
    }

    @Override
    protected void onMeasure(int widthMeasureSpec, int heightMeasureSpec) {
        int w = resolveSize(Ui.dp(getContext(), 150), widthMeasureSpec);
        int h = resolveSize(Ui.dp(getContext(), 150), heightMeasureSpec);
        setMeasuredDimension(w, h);
    }
}
