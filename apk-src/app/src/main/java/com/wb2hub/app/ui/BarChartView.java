// BarChartView.java — 简单柱状图（自绘），2.55 新增。
//
// 用途：用量页画"每日 token 用量"（一柱一天），比折线更适合"离散日"的语义，
// 且柱与柱之间的空隙天然表达"这天有/没有数据"。
//
// 绘制要点：
//   - 值全零/单柱时退化处理，不画误导图形；
//   - 顶部标注最大值（让人不用猜量级）；
//   - 柱色由调用方给（token=强调色，可换成按域分色）。
package com.wb2hub.app.ui;

import android.content.Context;
import android.graphics.Canvas;
import android.graphics.Paint;
import android.graphics.RectF;
import android.view.View;

public class BarChartView extends View {

    private float[] values = new float[0];
    private String[] labels = new String[0];   // 与 values 同长，可空
    private int accent = Design.ACCENT();
    private String unit = "";

    private final Paint barPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Paint textPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final RectF rf = new RectF();

    public BarChartView(Context c) {
        super(c);
        setWillNotDraw(false);
        textPaint.setColor(Design.TEXT_TERTIARY());
        textPaint.setTextSize(Ui.sp(c, Design.FS_MICRO));
    }

    /** setData 传序列（旧 → 新）+ 可选标签（如日期）。 */
    public void setData(float[] v, String[] lbl, int accent, String unit) {
        this.values = v == null ? new float[0] : v;
        this.labels = lbl == null ? new String[0] : lbl;
        this.accent = accent;
        this.unit = unit == null ? "" : unit;
        barPaint.setColor(accent);
        invalidate();
    }

    @Override
    protected void onMeasure(int widthSpec, int heightSpec) {
        int h = Ui.dp(getContext(), 96f);
        setMeasuredDimension(MeasureSpec.getSize(widthSpec), h);
    }

    @Override
    protected void onDraw(Canvas canvas) {
        super.onDraw(canvas);
        float w = getWidth(), h = getHeight();
        if (w <= 0 || h <= 0) return;

        float padTop = Ui.dp(getContext(), 14f);      // 给顶部数值标注留位
        float padBottom = Ui.dp(getContext(), 14f);   // 给底部日期留位
        float top = padTop, bottom = h - padBottom;
        float baseH = bottom - top;

        if (values.length == 0) {
            textPaint.setTextAlign(Paint.Align.LEFT);
            canvas.drawText("暂无用量数据", 0, (top + bottom) / 2f, textPaint);
            return;
        }

        float max = 0;
        for (float v : values) if (v > max) max = v;
        if (max <= 0) {
            textPaint.setTextAlign(Paint.Align.LEFT);
            canvas.drawText("暂无量", 0, (top + bottom) / 2f, textPaint);
            return;
        }

        int n = values.length;
        float gap = Ui.dp(getContext(), 2f);
        float barW = Math.max(Ui.dp(getContext(), 2f), (w - gap * (n - 1)) / n);

        // 柱条
        for (int i = 0; i < n; i++) {
            float left = i * (barW + gap);
            float bh = baseH * (values[i] / max);
            if (bh < Ui.dp(getContext(), 2f)) bh = Ui.dp(getContext(), 2f); // 有值至少 2dp
            rf.set(left, bottom - bh, left + barW, bottom);
            float r = Math.min(barW * 0.3f, Ui.dp(getContext(), 3f));
            canvas.drawRoundRect(rf, r, r, barPaint);
        }

        // 顶部标注最大值
        textPaint.setTextAlign(Paint.Align.LEFT);
        canvas.drawText("峰值 " + fmtCompact(max) + unit, 0, top - Ui.dp(getContext(), 3f), textPaint);

        // 底部首尾日期（中间太挤，只标两端）
        if (labels.length == n && n > 0) {
            textPaint.setTextAlign(Paint.Align.LEFT);
            canvas.drawText(shortDate(labels[0]), 0, h - Ui.dp(getContext(), 2f), textPaint);
            if (n > 1) {
                textPaint.setTextAlign(Paint.Align.RIGHT);
                canvas.drawText(shortDate(labels[n - 1]), w, h - Ui.dp(getContext(), 2f), textPaint);
            }
        }
    }

    /** shortDate 2026-10-16 → 10-16。 */
    private static String shortDate(String d) {
        if (d == null) return "";
        int i = d.indexOf('-');
        if (i >= 0 && d.length() >= i + 6) return d.substring(i + 1);
        return d;
    }

    /** fmtCompact 数值紧凑化：1234→1.2K，1234567→1.2M。 */
    private static String fmtCompact(float v) {
        if (v >= 1_000_000) return trim(v / 1_000_000f) + "M";
        if (v >= 1_000) return trim(v / 1_000f) + "K";
        return trim(v);
    }

    private static String trim(float v) {
        if (v == Math.floor(v)) return Long.toString((long) v);
        String s = String.format(java.util.Locale.US, "%.1f", v);
        if (s.endsWith(".0")) s = s.substring(0, s.length() - 2);
        return s;
    }
}