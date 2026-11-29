// HourHeatmapView.java — 活跃时段热力图（24 小时 × 单行），2.62 新增。
//
// ── 为什么单独做一个视图 ────────────────────────────────────────────────
// 现有 HeatmapView 是 GitHub 贡献图形态（7 行星期 × N 列周），表达"哪天活跃"。
// 但"活跃时段"是另一维度：一天 24 小时，用**单行 24 格**一眼看出"我一般几点用"，
// 塞进 7×N 网格反而错位。两者语义不同，故新视图而非复用。
//
// 绘制要点：
//   - 24 格等宽铺满整行，格色按该小时用量 5 档着色（0 用极淡底）；
//   - 格下每 6 小时标一次刻度（0/6/12/18/24），避免 24 个标签挤在一起；
//   - 顶部标注最活跃时段（"峰值 14–15 时"），不用用户自己数格子。
package com.wb2hub.app.ui;

import android.content.Context;
import android.graphics.Canvas;
import android.graphics.Paint;
import android.graphics.RectF;
import android.view.View;

public class HourHeatmapView extends View {

    /** hours[i] = 第 i 小时（0..23）的值。 */
    private float[] hours = new float[0];
    private int accent = Design.INFO();

    private final Paint cellPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Paint textPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final RectF rf = new RectF();

    public HourHeatmapView(Context c) {
        super(c);
        setWillNotDraw(false);
        textPaint.setColor(Design.TEXT_TERTIARY());
        textPaint.setTextSize(Ui.sp(c, Design.FS_MICRO));
    }

    /** setData 传 24 个值（索引=小时，0..23）。 */
    public void setData(float[] vals, int accent) {
        this.hours = vals == null ? new float[0] : vals;
        this.accent = accent;
        requestLayout();
        invalidate();
    }

    @Override
    protected void onMeasure(int widthSpec, int heightSpec) {
        int w = MeasureSpec.getSize(widthSpec);
        int h = Ui.dp(getContext(), 52f); // 格 + 刻度 + 峰值标注
        setMeasuredDimension(w, h);
    }

    @Override
    protected void onDraw(Canvas canvas) {
        super.onDraw(canvas);
        float w = getWidth(), h = getHeight();
        if (w <= 0 || h <= 0 || hours.length == 0) return;
        Context c = getContext();

        float topLabel = Ui.dp(c, 14f);  // 顶部峰值标注
        float gap = Ui.dp(c, 1.5f);
        float labelH = Ui.dp(c, 12f);    // 底部刻度
        int n = hours.length;
        float cellW = (w - gap * (n - 1)) / n;
        float cellH = h - topLabel - labelH;
        if (cellH <= 0) return;

        float max = 0;
        int peakHour = 0;
        for (int i = 0; i < n; i++) {
            if (hours[i] > max) { max = hours[i]; peakHour = i; }
        }
        if (max <= 0) max = 1;

        float radius = Math.min(cellW * 0.3f, Ui.dp(c, 2.5f));
        for (int i = 0; i < n; i++) {
            float x = i * (cellW + gap);
            cellPaint.setColor(levelColor(hours[i], max, accent));
            rf.set(x, topLabel, x + cellW, topLabel + cellH);
            canvas.drawRoundRect(rf, radius, radius, cellPaint);
        }

        // 峰值标注
        if (max > 0) {
            textPaint.setTextAlign(Paint.Align.LEFT);
            canvas.drawText("峰值 " + peakHour + "–" + ((peakHour + 1) % 24) + " 时",
                0, Ui.dp(c, 9f), textPaint);
        }

        // 底部刻度：每 6 小时
        textPaint.setTextAlign(Paint.Align.LEFT);
        for (int i = 0; i <= 24; i += 6) {
            float x = Math.min(i, n - 1) * (cellW + gap);
            String lb = i + "时";
            Paint.Align a = i == 0 ? Paint.Align.LEFT
                : (i >= 24 ? Paint.Align.RIGHT : Paint.Align.CENTER);
            textPaint.setTextAlign(a);
            float tx = i == 0 ? 0 : (i >= 24 ? w : x + cellW / 2f);
            canvas.drawText(lb, tx, h - Ui.dp(c, 2f), textPaint);
        }
    }

    /** levelColor 按值/max 分 5 档（0 用极淡底，其余用强调色不同透明度）。 */
    private int levelColor(float v, float max, int accent) {
        if (v <= 0) return Design.TRACK();
        float r = v / max;
        if (r < 0.25f) return Design.alpha(accent, 0.25f);
        if (r < 0.5f) return Design.alpha(accent, 0.45f);
        if (r < 0.75f) return Design.alpha(accent, 0.65f);
        return accent;
    }
}