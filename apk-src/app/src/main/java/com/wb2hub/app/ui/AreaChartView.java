// AreaChartView.java — 带轴刻度的面积折线图（2.56 新增）。
//
// 参照 Operit「Token 使用统计」页的周期总览图：折线 + 渐变填充 + 左侧 3 档刻度
// （0 / 中值 / 峰值）+ 底部起止日期。比 BarChartView 更适合"连续周期"的趋势。
//
// 绘制要点：
//   - 左侧刻度用 compact 单位（1.25B / 0.625B / 0），不写全数字（省宽度）；
//   - 面积渐变从强调色 30% → 2%，底部贴近零线；
//   - 数据点画小圆点（>=2 个点时），单点退化为水平线；
//   - 全零序列退化为居中基线，不画误导曲线。
package com.wb2hub.app.ui;

import android.content.Context;
import android.graphics.Canvas;
import android.graphics.LinearGradient;
import android.graphics.Paint;
import android.graphics.Path;
import android.graphics.RectF;
import android.graphics.Shader;
import android.view.View;

public class AreaChartView extends View {

    private float[] values = new float[0];
    private String[] labels = new String[0];
    private int accent = Design.ACCENT();

    private final Paint linePaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Paint fillPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Paint gridPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Paint textPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Paint dotPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Path line = new Path();
    private final Path area = new Path();
    private final RectF dot = new RectF();

    public AreaChartView(Context c) {
        super(c);
        setWillNotDraw(false);
        linePaint.setStyle(Paint.Style.STROKE);
        linePaint.setStrokeWidth(Ui.dp(c, 2f));
        linePaint.setStrokeCap(Paint.Cap.ROUND);
        linePaint.setStrokeJoin(Paint.Join.ROUND);
        fillPaint.setStyle(Paint.Style.FILL);
        gridPaint.setStyle(Paint.Style.STROKE);
        gridPaint.setStrokeWidth(Ui.dp(c, 1f));
        gridPaint.setColor(Design.DIVIDER());
        textPaint.setColor(Design.TEXT_TERTIARY());
        textPaint.setTextSize(Ui.sp(c, Design.FS_MICRO));
        dotPaint.setStyle(Paint.Style.FILL);
    }

    public void setData(float[] v, String[] lbl, int accent) {
        this.values = v == null ? new float[0] : v;
        this.labels = lbl == null ? new String[0] : lbl;
        this.accent = accent;
        linePaint.setColor(accent);
        dotPaint.setColor(accent);
        invalidate();
    }

    @Override
    protected void onMeasure(int widthSpec, int heightSpec) {
        int h = Ui.dp(getContext(), 150f);
        setMeasuredDimension(MeasureSpec.getSize(widthSpec), h);
    }

    @Override
    protected void onDraw(Canvas canvas) {
        super.onDraw(canvas);
        float w = getWidth(), h = getHeight();
        if (w <= 0 || h <= 0) return;

        Context c = getContext();
        float axisW = Ui.dp(c, 44f);          // 左侧刻度区
        float padTop = Ui.dp(c, 6f);
        float padBottom = Ui.dp(c, 18f);      // 底部日期区
        float left = axisW, right = w - Ui.dp(c, 4f);
        float top = padTop, bottom = h - padBottom;

        float max = 0;
        for (float v : values) if (v > max) max = v;

        // 3 档刻度：0 / 半值 / 峰值（画网格线 + 左侧文字）
        float[] ticks = {0f, max / 2f, max};
        textPaint.setTextAlign(Paint.Align.RIGHT);
        for (float t : ticks) {
            float y = bottom - (bottom - top) * (max > 0 ? t / max : 0f);
            canvas.drawLine(left, y, right, y, gridPaint);
            canvas.drawText(fmtCompact(t), axisW - Ui.dp(c, 4f), y + Ui.dp(c, 3.5f), textPaint);
        }

        if (values.length < 2) {
            linePaint.setPathEffect(null);
            canvas.drawLine(left, (top + bottom) / 2f, right, (top + bottom) / 2f, linePaint);
            return;
        }
        if (max <= 0) {
            canvas.drawLine(left, bottom, right, bottom, linePaint);
            return;
        }

        int n = values.length;
        float stepX = (right - left) / (n - 1);
        line.reset();
        area.reset();
        float[] ys = new float[n];
        for (int i = 0; i < n; i++) {
            float x = left + i * stepX;
            float y = bottom - (bottom - top) * (values[i] / max);
            ys[i] = y;
            if (i == 0) {
                line.moveTo(x, y);
                area.moveTo(x, bottom);
                area.lineTo(x, y);
            } else {
                line.lineTo(x, y);
                area.lineTo(x, y);
            }
        }
        area.lineTo(right, bottom);
        area.close();

        fillPaint.setShader(new LinearGradient(0, top, 0, bottom,
            Design.alpha(accent, 0.30f), Design.alpha(accent, 0.02f), Shader.TileMode.CLAMP));
        canvas.drawPath(area, fillPaint);
        canvas.drawPath(line, linePaint);

        // 数据点
        float r = Ui.dp(c, 2.6f);
        for (int i = 0; i < n; i++) {
            float x = left + i * stepX;
            dot.set(x - r, ys[i] - r, x + r, ys[i] + r);
            canvas.drawCircle(x, ys[i], r, dotPaint);
        }

        // 底部起止日期
        if (labels.length == n) {
            textPaint.setTextAlign(Paint.Align.LEFT);
            canvas.drawText(shortDate(labels[0]), left, h - Ui.dp(c, 4f), textPaint);
            textPaint.setTextAlign(Paint.Align.RIGHT);
            canvas.drawText(shortDate(labels[n - 1]), right, h - Ui.dp(c, 4f), textPaint);
        }
    }

    private static String shortDate(String d) {
        if (d == null) return "";
        int i = d.indexOf('-');
        return (i >= 0 && d.length() >= i + 6) ? d.substring(i + 1) : d;
    }

    /** fmtCompact 数值紧凑化并带单位：1.2B / 625M / 12K / 0。 */
    static String fmtCompact(float v) {
        if (v >= 1_000_000_000) return trim(v / 1_000_000_000f) + "B";
        if (v >= 1_000_000) return trim(v / 1_000_000f) + "M";
        if (v >= 1_000) return trim(v / 1_000f) + "K";
        return trim(v);
    }

    static String trim(float v) {
        if (v == Math.floor(v)) return Long.toString((long) v);
        String s = String.format(java.util.Locale.US, "%.1f", v);
        if (s.endsWith(".0")) s = s.substring(0, s.length() - 2);
        return s;
    }
}