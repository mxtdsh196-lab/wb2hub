// ComboChartView.java — 柱状 + 折线组合图（2.62 新增）。
//
// ── 为什么需要它 ────────────────────────────────────────────────────────
// 用户反馈用量页「周期总览」应是「柱状 + 折线」而不是纯面积折线：
//   · 只有 1 个数据桶时，面积折线退化成一条横线（完全没有信息量）；
//   · 柱状图表达「离散周期用量」更直观。
// 本视图 = 柱（Token 用量，左轴）+ 折线（积分 / 累计，右轴），两条序列各自独立刻度。
//
// ── 绘制要点 ────────────────────────────────────────────────────────────
//   · 双轴：左轴给柱（Token），右轴给折线；两序列量纲不同，不能共用一套刻度；
//   · 单桶也画一根柱（居中），不再退化；
//   · 顶部图例（色块 + 名称），让人一眼分清柱/线代表什么；
//   · 全零序列各自退化，不画误导图形。
package com.wb2hub.app.ui;

import android.content.Context;
import android.graphics.Canvas;
import android.graphics.LinearGradient;
import android.graphics.Paint;
import android.graphics.Path;
import android.graphics.RectF;
import android.graphics.Shader;
import android.view.View;

public class ComboChartView extends View {

    private float[] bars = new float[0];
    private float[] lineVals = new float[0];
    private String[] labels = new String[0];
    private int barColor = Design.ACCENT();
    private int lineColor = Design.WARN();
    private String barName = "Token";
    private String lineName = "积分";

    private final Paint barPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Paint linePaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Paint areaPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Paint gridPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Paint textPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Paint dotPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Paint legendPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Path linePath = new Path();
    private final Path areaPath = new Path();
    private final RectF rect = new RectF();

    public ComboChartView(Context c) {
        super(c);
        setWillNotDraw(false);
        linePaint.setStyle(Paint.Style.STROKE);
        linePaint.setStrokeWidth(Ui.dp(c, 2f));
        linePaint.setStrokeCap(Paint.Cap.ROUND);
        linePaint.setStrokeJoin(Paint.Join.ROUND);
        linePaint.setColor(lineColor);
        areaPaint.setStyle(Paint.Style.FILL);
        gridPaint.setStyle(Paint.Style.STROKE);
        gridPaint.setStrokeWidth(Ui.dp(c, 1f));
        gridPaint.setColor(Design.DIVIDER());
        textPaint.setColor(Design.TEXT_TERTIARY());
        textPaint.setTextSize(Ui.sp(c, Design.FS_MICRO));
        dotPaint.setStyle(Paint.Style.FILL);
        dotPaint.setColor(lineColor);
        legendPaint.setStyle(Paint.Style.FILL);
    }

    /**
     * setData 设置两条序列（等长）。
     *
     * @param bars     柱序列（左轴，如每周期 Token 用量）
     * @param lineVals 折线序列（右轴，如每周期积分 / 累计），可传 null
     * @param labels   与序列同长的标签（底部日期）
     */
    public void setData(float[] bars, float[] lineVals, String[] labels,
                        int barColor, int lineColor, String barName, String lineName) {
        this.bars = bars == null ? new float[0] : bars;
        this.lineVals = lineVals == null ? new float[0] : lineVals;
        this.labels = labels == null ? new String[0] : labels;
        this.barColor = barColor;
        this.lineColor = lineColor;
        this.barName = barName == null ? "" : barName;
        this.lineName = lineName == null ? "" : lineName;
        barPaint.setColor(barColor);
        linePaint.setColor(lineColor);
        dotPaint.setColor(lineColor);
        invalidate();
    }

    @Override
    protected void onMeasure(int widthSpec, int heightSpec) {
        int h = Ui.dp(getContext(), 172f);
        setMeasuredDimension(MeasureSpec.getSize(widthSpec), h);
    }

    @Override
    protected void onDraw(Canvas canvas) {
        super.onDraw(canvas);
        float w = getWidth(), h = getHeight();
        if (w <= 0 || h <= 0) return;

        Context c = getContext();
        // ★ 2.87 修「左侧刻度被裁」：左轴宽不能写死 44dp。
        //
        // 旧实现固定 44dp，而 "692.1M" 在 12sp 下实测约 48dp →
        // 超出部分被 drawText 的右对齐基准推到屏幕外（截图里看到 "592.1M"）。
        //
        // 现在：先用**实际要画的标签**测最大宽度，再据此定轴宽。
        // 上限压到 76dp —— 若数据量级极端（如 12345.6G），宁可缩字号也不挤掉绘图区。
        float axisL = measureAxisLeft(c, barMaxGuess());
        float axisR = Ui.dp(c, 38f);   // 右轴（线刻度）
        float padTop = Ui.dp(c, 24f);  // 图例区
        float padBottom = Ui.dp(c, 2f);
        float left = axisL, right = w - axisR;
        float top = padTop, bottom = h - padBottom - Ui.dp(c, 16f);
        float baseH = bottom - top;

        if (bars.length == 0 && lineVals.length == 0) {
            textPaint.setTextAlign(Paint.Align.LEFT);
            canvas.drawText("暂无数据", 0, (top + bottom) / 2f, textPaint);
            return;
        }

        float barMax = 0;
        for (float v : bars) if (v > barMax) barMax = v;
        float lineMax = 0;
        for (float v : lineVals) if (v > lineMax) lineMax = v;

        // ★ 2.88 修「峰值贴顶 / 折线冲出画布」：
        //
        // 旧实现把 barMax 与 lineMax 各自直接映射到 baseH，于是**最大值那一点
        // 正好落在绘图区顶边**。问题有两层：
        //   ① 柱顶是圆角，半圆会被裁；折线有 2dp 线宽，上半也溢出；
        //   ② 峰值数字（右上角标注）与图例区重叠，看起来像"线冲出图表"。
        //
        // 给 12% 顶部余量：最大值只到 88% 高度，上面留出线宽 + 呼吸空间。
        // 用 1/0.88 反推而不是直接乘，保证刻度值（如 barMax）仍然显示**真实值**，
        // 不会被"为了好看"篡改成虚假刻度。
        final float HEAD_ROOM = 0.12f;
        float barScale = barMax > 0 ? barMax / (1f - HEAD_ROOM) : 0;
        float lineScale = lineMax > 0 ? lineMax / (1f - HEAD_ROOM) : 0;

        // 左轴 3 档网格 + 刻度（柱口径）
        textPaint.setTextAlign(Paint.Align.RIGHT);
        for (int i = 0; i <= 2; i++) {
            float frac = i / 2f;
            float y = bottom - baseH * frac;
            canvas.drawLine(left, y, right, y, gridPaint);
            canvas.drawText(AreaChartView.fmtCompact(barMax * frac),
                axisL - Ui.dp(c, 5f), y + Ui.dp(c, 3.5f), textPaint);
        }

        int cnt = bars.length > 0 ? bars.length : lineVals.length;
        // ★ 统一坐标系（2.62 修"日期与柱偏移"）：柱 / 折线 / 日期标签三者必须共用
        // 同一套 x 定位，否则单桶时柱在中间而日期贴最左，看起来错位。
        // 口径：把绘图区按桶数等分成 cnt 个 slot，第 i 个桶的所有元素都以其 slot
        // **中心**对齐（柱居中于 slot，折线点取 slot 中心，日期标签也取 slot 中心）。
        float slot = (right - left) / Math.max(1, cnt);
        float barW = Math.min(slot * 0.62f, Ui.dp(c, 34f));
        if (barW < Ui.dp(c, 3f)) barW = Ui.dp(c, 3f);

        // 柱（居中于各自的 slot）
        float corner = Math.min(barW * 0.28f, Ui.dp(c, 3f));
        for (int i = 0; i < bars.length; i++) {
            float x = slotCenter(i, left, slot) - barW / 2f;
            float bh = barScale > 0 ? baseH * (bars[i] / barScale) : 0;
            if (bars[i] > 0 && bh < Ui.dp(c, 2f)) bh = Ui.dp(c, 2f);
            rect.set(x, bottom - bh, x + barW, bottom);
            // 柱用强调色的柔和渐变（上深下浅），比纯色更有层次
            barPaint.setShader(new LinearGradient(0, bottom - bh, 0, bottom,
                barColor, Design.alpha(barColor, 0.55f), Shader.TileMode.CLAMP));
            canvas.drawRoundRect(rect, corner, corner, barPaint);
        }
        barPaint.setShader(null);

        // 折线（右轴口径）：点取 slot 中心，与柱对齐
        if (lineVals.length >= 2 && lineMax > 0) {
            int m = lineVals.length;
            linePath.reset();
            areaPath.reset();
            float[] ys = new float[m];
            float[] xs = new float[m];
            for (int i = 0; i < m; i++) {
                float x = slotCenter(i, left, slot);
                xs[i] = x;
                float y = bottom - baseH * (lineVals[i] / lineScale);
                ys[i] = y;
                if (i == 0) {
                    linePath.moveTo(x, y);
                    areaPath.moveTo(x, bottom);
                    areaPath.lineTo(x, y);
                } else {
                    linePath.lineTo(x, y);
                    areaPath.lineTo(x, y);
                }
            }
            areaPath.lineTo(xs[m - 1], bottom);
            areaPath.close();
            areaPaint.setShader(new LinearGradient(0, top, 0, bottom,
                Design.alpha(lineColor, 0.18f), Design.alpha(lineColor, 0.01f),
                Shader.TileMode.CLAMP));
            canvas.drawPath(areaPath, areaPaint);
            canvas.drawPath(linePath, linePaint);
            float r = Ui.dp(c, 2.6f);
            for (int i = 0; i < m; i++) {
                canvas.drawCircle(xs[i], ys[i], r, dotPaint);
            }
        } else if (lineVals.length == 1 && lineMax > 0) {
            // 单桶折线：画一个点，与柱同处 slot 中心
            float x = slotCenter(0, left, slot);
            float y = bottom - baseH * (lineVals[0] / lineScale);
            canvas.drawCircle(x, y, Ui.dp(c, 3.2f), dotPaint);
        }

        // 右轴刻度（线口径，中值 + 峰值）
        if (lineMax > 0) {
            textPaint.setTextAlign(Paint.Align.LEFT);
            canvas.drawText(AreaChartView.fmtCompact(lineMax),
                w - axisR + Ui.dp(c, 4f), top + Ui.dp(c, 3.5f), textPaint);
            canvas.drawText(AreaChartView.fmtCompact(lineMax / 2f),
                w - axisR + Ui.dp(c, 4f), (top + bottom) / 2f + Ui.dp(c, 3.5f), textPaint);
        }

        // 图例
        float lx = 0, ly = Ui.dp(c, 6f);
        legendPaint.setColor(barColor);
        canvas.drawRoundRect(lx, ly, lx + Ui.dp(c, 10f), ly + Ui.dp(c, 10f),
            Ui.dp(c, 2f), Ui.dp(c, 2f), legendPaint);
        textPaint.setTextAlign(Paint.Align.LEFT);
        canvas.drawText(barName, lx + Ui.dp(c, 14f), ly + Ui.dp(c, 9f), textPaint);
        float secondX = lx + Ui.dp(c, 14f) + textPaint.measureText(barName) + Ui.dp(c, 12f);
        if (lineMax > 0) {
            legendPaint.setColor(lineColor);
            canvas.drawCircle(secondX, ly + Ui.dp(c, 5f), Ui.dp(c, 5f), legendPaint);
            canvas.drawText(lineName, secondX + Ui.dp(c, 9f), ly + Ui.dp(c, 9f), textPaint);
        }

        // 底部首尾日期：与柱/线共用 slot 中心坐标系（2.62 修偏移）。
        if (labels.length > 0) {
            textPaint.setTextAlign(Paint.Align.CENTER);
            canvas.drawText(shortDate(labels[0]), slotCenter(0, left, slot),
                h - Ui.dp(c, 3f), textPaint);
            if (labels.length > 1) {
                canvas.drawText(shortDate(labels[labels.length - 1]),
                    slotCenter(labels.length - 1, left, slot),
                    h - Ui.dp(c, 3f), textPaint);
            }
        }
    }

    /** slotCenter 第 i 个桶在其 slot 内的中心 x（柱/线/日期共用同一坐标系）。 */
    /**
     * measureAxisLeft 按实际刻度文字测出左轴需要多宽。
     *
     * 为什么不能沿用固定值：
     *   刻度文本是 "692.1M"/"438.1" 这类长度不定的串，12sp 等宽数字下
     *   6 字符 约 48dp、7 字符 约 56dp，固定 44dp 一定裁字。
     *
     * @param maxVal 预估的最大刻度值（拿不到精确值时传 0，按 3 档的常见形态估）
     */
    private float measureAxisLeft(Context c, float maxVal) {
        String[] samples;
        if (maxVal > 0) {
            samples = new String[]{
                AreaChartView.fmtCompact(maxVal),
                AreaChartView.fmtCompact(maxVal / 2f),
                "0",
            };
        } else {
            samples = new String[]{"999.9M", "499.9M", "0"};
        }
        float maxW = 0;
        for (String s : samples) {
            maxW = Math.max(maxW, textPaint.measureText(s));
        }
        float need = maxW + Ui.dp(c, 8f);      // 右对齐后留 8dp 文字-轴线间隙
        float min = Ui.dp(c, 40f);
        float max = Ui.dp(c, 76f);
        return Math.max(min, Math.min(max, need));
    }

    /** barMaxGuess 在 super.onDraw 之前拿不到数据，这里从字段安全取。 */
    private float barMaxGuess() {
        float m = 0;
        if (bars != null) {
            for (float v : bars) if (v > m) m = v;
        }
        return m;
    }

    private static float slotCenter(int i, float left, float slot) {
        return left + (i + 0.5f) * slot;
    }

    /** shortDate 2026-10-16 → 10-16。 */
    private static String shortDate(String d) {
        if (d == null) return "";
        int i = d.indexOf('-');
        return (i >= 0 && d.length() >= i + 6) ? d.substring(i + 1) : d;
    }
}
