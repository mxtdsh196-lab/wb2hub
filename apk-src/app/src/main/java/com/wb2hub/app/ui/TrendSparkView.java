// TrendSparkView.java — 迷你趋势折线（自绘 sparkline）。
//
// 用途：把「服务成功率 / 在途请求数」等随时间变化的单一指标压缩成一行不占地方
// 的小图，放在卡片标题右侧。手机屏幕纵向空间宝贵，趋势用微型图比再开一页更合适。
//
// 绘制要点：
//   - 面积渐变（上深下透明）让折线有"落在地面上"的体积感，比纯线更容易读出高低
//   - 只有一个数据点时画一条水平线而非点：单点画点会让人误以为是交互控件
//   - 数据不足或全零时退化为一条居中的基准线，不画误导性的曲线
package com.wb2hub.app.ui;

import android.content.Context;
import android.graphics.Canvas;
import android.graphics.LinearGradient;
import android.graphics.Paint;
import android.graphics.Path;
import android.graphics.Shader;
import android.view.View;

public class TrendSparkView extends View {
    private final Paint linePaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Paint fillPaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Paint basePaint = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Path path = new Path();
    private final Path area = new Path();

    private float[] values = new float[0];
    private int accent = Design.ACCENT();

    public TrendSparkView(Context c) {
        super(c);
        linePaint.setStyle(Paint.Style.STROKE);
        linePaint.setStrokeWidth(Ui.dp(c, 2f));
        linePaint.setStrokeCap(Paint.Cap.ROUND);
        linePaint.setStrokeJoin(Paint.Join.ROUND);

        fillPaint.setStyle(Paint.Style.FILL);

        basePaint.setStyle(Paint.Style.STROKE);
        basePaint.setStrokeWidth(Ui.dp(c, 1f));
        basePaint.setColor(Design.TRACK());
    }

    /** setData 传入序列（旧 → 新）；null/空则画基准线。 */
    public void setData(float[] v, int accent) {
        this.values = v == null ? new float[0] : v;
        this.accent = accent;
        linePaint.setColor(accent);
        invalidate();
    }

    @Override
    protected void onDraw(Canvas canvas) {
        float w = getWidth(), h = getHeight();
        if (w <= 0 || h <= 0) return;

        float pad = Ui.dp(getContext(), 3f);
        float top = pad, bottom = h - pad;
        float baseY = h / 2f;

        if (values.length < 2) {
            canvas.drawLine(0, baseY, w, baseY, basePaint);
            return;
        }

        float min = Float.MAX_VALUE, max = -Float.MAX_VALUE;
        for (float v : values) {
            if (v < min) min = v;
            if (v > max) max = v;
        }
        float span = max - min;
        // 全平序列：居中画水平线，避免除零并把"没有变化"如实呈现。
        if (span <= 1e-6f) {
            canvas.drawLine(0, baseY, w, baseY, linePaint);
            return;
        }

        float stepX = w / (values.length - 1);
        path.reset();
        area.reset();
        for (int i = 0; i < values.length; i++) {
            float x = i * stepX;
            // 归一化后留 8% 上下留白，防止极值点贴边被裁。
            float t = (values[i] - min) / span;
            float y = bottom - (bottom - top) * (0.08f + t * 0.84f);
            if (i == 0) {
                path.moveTo(x, y);
                area.moveTo(x, bottom);
                area.lineTo(x, y);
            } else {
                path.lineTo(x, y);
                area.lineTo(x, y);
            }
        }
        area.lineTo(w, bottom);
        area.close();

        // 渐变填充：每次 setData 后重设（视图可能被 resize，shader 需按新高度重建）。
        fillPaint.setShader(new LinearGradient(0, top, 0, bottom,
            Design.alpha(accent, 0.30f), Design.alpha(accent, 0.02f), Shader.TileMode.CLAMP));
        canvas.drawPath(area, fillPaint);
        canvas.drawPath(path, linePaint);
    }

    @Override
    protected void onMeasure(int widthMeasureSpec, int heightMeasureSpec) {
        setMeasuredDimension(
            resolveSize(Ui.dp(getContext(), 72), widthMeasureSpec),
            resolveSize(Ui.dp(getContext(), 28), heightMeasureSpec));
    }
}
